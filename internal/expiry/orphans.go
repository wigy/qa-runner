package expiry

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Resource kinds.
const (
	KindContainer = "container"
	KindVolume    = "volume"
	KindWorkspace = "workspace"
)

// DefaultGrace is the default age a resource must reach before it can be
// removed as an orphan. It covers launches that created resources but have
// not yet written their record.
const DefaultGrace = 15 * time.Minute

// Resource is something QA Runner created on the host.
type Resource struct {
	Kind         string // container | volume | workspace
	ID           string // container/volume name or workspace path
	DeploymentID string // taken from the label or directory name
	CreatedAt    time.Time
}

// ResourceInventory lists and removes everything QA Runner created. It must
// only ever list resources that carry the QA Runner label or sit in the
// workspace root.
type ResourceInventory interface {
	List(ctx context.Context) ([]Resource, error)
	Remove(ctx context.Context, r Resource) error
}

// KnownDeployments returns the ids of all deployment records, any status.
type KnownDeployments interface {
	IDs(ctx context.Context) (map[string]bool, error)
}

// OrphanResult summarises one orphan pass.
type OrphanResult struct {
	Removed map[string]int // per kind; in dry-run, the would-be removals
	Failed  map[string]int // per kind
}

var kindOrder = []string{KindContainer, KindVolume, KindWorkspace}

func kindRank(k string) int {
	for i, o := range kindOrder {
		if o == k {
			return i
		}
	}
	return len(kindOrder)
}

// CleanOrphans removes resources whose deployment has no record and which are
// at least Grace old. Containers go first, then volumes, then workspaces.
// A removal failure is logged and counted; the pass continues.
func (s *Sweeper) CleanOrphans(ctx context.Context) (OrphanResult, error) {
	res := OrphanResult{Removed: map[string]int{}, Failed: map[string]int{}}
	if s.Inventory == nil || s.Known == nil {
		return res, errors.New("orphan cleanup: inventory and known deployments are required")
	}
	log := s.log()
	known, err := s.Known.IDs(ctx)
	if err != nil {
		return res, fmt.Errorf("list known deployments: %w", err)
	}
	all, err := s.Inventory.List(ctx)
	if err != nil {
		return res, fmt.Errorf("list resources: %w", err)
	}
	grace := s.Grace
	if grace <= 0 {
		grace = DefaultGrace
	}
	now := s.now()
	var orphans []Resource
	for _, r := range all {
		if r.DeploymentID == "" || known[r.DeploymentID] {
			continue
		}
		if now.Sub(r.CreatedAt) < grace {
			continue
		}
		orphans = append(orphans, r)
	}
	for _, kind := range append(append([]string{}, kindOrder...), "") {
		for _, r := range orphans {
			if kind == "" {
				if kindRank(r.Kind) < len(kindOrder) {
					continue
				}
				// Unknown kinds are never removed.
				log.Warn("orphan of unknown kind skipped", "kind", r.Kind, "id", r.ID)
				continue
			}
			if r.Kind != kind {
				continue
			}
			if s.DryRun {
				res.Removed[r.Kind]++
				log.Info("dry-run: would remove orphan", "kind", r.Kind, "id", r.ID, "deployment", r.DeploymentID, "age", now.Sub(r.CreatedAt))
				continue
			}
			if err := s.Inventory.Remove(ctx, r); err != nil {
				res.Failed[r.Kind]++
				log.Error("remove orphan failed", "kind", r.Kind, "id", r.ID, "deployment", r.DeploymentID, "err", err)
				continue
			}
			res.Removed[r.Kind]++
			log.Info("orphan removed", "kind", r.Kind, "id", r.ID, "deployment", r.DeploymentID, "age", now.Sub(r.CreatedAt))
		}
	}
	log.Info("orphan cleanup done", "dry_run", s.DryRun,
		"containers", res.Removed[KindContainer], "volumes", res.Removed[KindVolume], "workspaces", res.Removed[KindWorkspace],
		"failed_containers", res.Failed[KindContainer], "failed_volumes", res.Failed[KindVolume], "failed_workspaces", res.Failed[KindWorkspace])
	return res, nil
}

// RunOnce runs Sweep and then CleanOrphans. A failure of one does not skip
// the other; their errors are joined. It is the job the scheduler runs.
func (s *Sweeper) RunOnce(ctx context.Context) error {
	var errs []error
	if _, err := s.Sweep(ctx); err != nil {
		s.log().Error("expiry sweep failed", "err", err)
		errs = append(errs, err)
	}
	if _, err := s.CleanOrphans(ctx); err != nil {
		s.log().Error("orphan cleanup failed", "err", err)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
