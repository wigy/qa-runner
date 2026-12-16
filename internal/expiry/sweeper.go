package expiry

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// SweepResult summarises one sweep.
type SweepResult struct {
	Checked int
	Expired int
	Failed  int
}

// Sweeper expires deployments past their deadline.
type Sweeper struct {
	Source  DeploymentSource
	Expirer Expirer
	Now     func() time.Time
	Log     *slog.Logger

	// Orphan cleanup (see CleanOrphans). Inventory and Known may be nil only
	// if CleanOrphans is never called.
	Inventory ResourceInventory
	Known     KnownDeployments
	Grace     time.Duration // default DefaultGrace
	DryRun    bool          // only log what would be removed
}

func (s *Sweeper) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Sweeper) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Sweep expires every active deployment whose ExpiresAt is not after now.
// A failure on one deployment is logged and counted; the sweep continues.
func (s *Sweeper) Sweep(ctx context.Context) (SweepResult, error) {
	var res SweepResult
	list, err := s.Source.ListActive(ctx)
	if err != nil {
		return res, fmt.Errorf("list active deployments: %w", err)
	}
	now := s.now()
	log := s.log()
	for _, d := range list {
		switch d.Status {
		case "closed", "expired", "failed":
			continue // inactive; Source should not return these
		}
		res.Checked++
		if d.ExpiresAt.After(now) {
			continue
		}
		if err := s.Expirer.Expire(ctx, d.ID); err != nil {
			res.Failed++
			log.Error("expire deployment failed", "id", d.ID, "err", err)
			continue
		}
		res.Expired++
		log.Info("deployment expired", "id", d.ID, "expires_at", d.ExpiresAt, "age", now.Sub(d.ExpiresAt))
	}
	log.Info("expiry sweep done", "checked", res.Checked, "expired", res.Expired, "failed", res.Failed)
	return res, nil
}
