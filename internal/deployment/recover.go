package deployment

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// Recover reconciles stored records with reality after a runner restart.
// Call it exactly once at startup, after opening the persistent Store and
// before serving requests (for example in cmd/qa-runner, right after
// NewManager):
//
//	if err := mgr.Recover(ctx, time.Now()); err != nil { log.Printf(...) }
//
// It is idempotent. Slot accounting needs no rebuilding because it is derived
// from the stored records, which Recover leaves consistent.
func (m *Manager) Recover(ctx context.Context, now time.Time) error {
	all, err := m.store.List(ctx)
	if err != nil {
		return fmt.Errorf("recover: %w", err)
	}
	var errs []error
	var live map[string]bool // ids with containers/routes; nil without Inspector
	if m.d.Inspector != nil {
		ids, err := m.d.Inspector.ListDeploymentIDs(ctx)
		if err != nil {
			return fmt.Errorf("recover: inspect: %w", err)
		}
		live = map[string]bool{}
		for _, id := range ids {
			live[id] = true
		}
	}

	var failedQueued, failedLaunch, stopped, lost, expired, kept, orphans int
	cleaned := map[string]bool{}
	keep := map[string]bool{}
	finishFailed := func(id, msg string, cleanup bool) {
		if cleanup {
			_ = m.cleanup(ctx, id)
			cleaned[id] = true
		}
		err := m.mutate(id, func(d *Deployment) error {
			if err := d.Transition(Failed, now); err != nil {
				return err
			}
			d.Error = msg
			return nil
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("recover %s: %w", id, err))
		}
	}

	for _, d := range all {
		if d.IsTerminal() {
			continue
		}
		id := d.ID
		switch d.State {
		case Queued:
			// Credentials are never persisted, so it cannot be launched.
			finishFailed(id, "runner restarted before launch; relaunch required", false)
			failedQueued++
		case Building, Starting, InitializingData:
			finishFailed(id, "runner restarted during launch", true)
			failedLaunch++
		case Stopping:
			final := Stopped
			if !d.ExpiresAt.After(now) {
				final = Expired
			}
			cleaned[id] = true
			if err := m.teardown(ctx, id, final); err != nil {
				errs = append(errs, fmt.Errorf("recover %s: %w", id, err))
			}
			stopped++
		case Running:
			switch {
			case live != nil && !live[id]:
				finishFailed(id, "service lost", true)
				lost++
			case !d.ExpiresAt.After(now):
				cleaned[id] = true
				if err := m.teardown(ctx, id, Expired); err != nil {
					errs = append(errs, fmt.Errorf("recover %s: %w", id, err))
				}
				expired++
			default:
				if err := m.d.Router.Register(ctx, d.Hostname, Handle{Addr: d.Addr}); err != nil {
					errs = append(errs, fmt.Errorf("recover %s: register route: %w", id, err))
				}
				keep[id] = true
				kept++
			}
		}
	}

	// Orphans: resources without an active record.
	orphanIDs := map[string]bool{}
	for id := range live {
		if !keep[id] && !cleaned[id] {
			orphanIDs[id] = true
		}
	}
	entries, err := os.ReadDir(m.cfg.WorkDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, fmt.Errorf("recover: read workdir: %w", err))
	}
	for _, e := range entries {
		if e.IsDir() && !keep[e.Name()] && !cleaned[e.Name()] {
			orphanIDs[e.Name()] = true
		}
	}
	for id := range orphanIDs {
		if err := m.cleanup(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("recover orphan %s: %w", id, err))
		}
		orphans++
	}
	m.log.Info("recovery complete",
		"queued_failed", failedQueued, "mid_launch_failed", failedLaunch, "stopping_finished", stopped,
		"running_kept", kept, "running_lost", lost, "running_expired", expired, "orphans_cleaned", orphans)
	return errors.Join(errs...)
}
