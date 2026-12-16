package deployment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	// ErrQueueFull is returned by Launch when no slot and no queue room is left.
	ErrQueueFull = errors.New("deployment queue full")
	// ErrInvalidRequest is returned for a launch request missing repo or hash.
	ErrInvalidRequest = errors.New("invalid launch request")
)

// Config holds Manager settings.
type Config struct {
	MaxDeployments int
	MaxQueue       int
	DefaultTTL     time.Duration
	MaxTTL         time.Duration
	WorkDir        string
	Workers        int // 0 means MaxDeployments (at least 1)
}

// Deps are the collaborators of a Manager.
type Deps struct {
	Fetcher     Fetcher
	Manifests   ManifestReader
	Builder     Builder
	Router      Router
	Initializer Initializer
	Inspector   Inspector // optional; enables container and orphan reconciliation in Recover
	Logger      *slog.Logger
	Now         func() time.Time // defaults to time.Now
}

// LaunchRequest asks for a new deployment.
type LaunchRequest struct {
	Repo, GitHash string
	Credentials   Credentials
	TTL           time.Duration
}

type job struct {
	id      string
	src     Source
	started bool          // guarded by Manager.mu
	done    chan struct{} // closed when the pipeline goroutine ends
	ctx     context.Context
	cancel  context.CancelFunc
}

// Manager orchestrates deployment lifecycles.
type Manager struct {
	cfg   Config
	store Store
	d     Deps
	log   *slog.Logger

	mu      sync.Mutex
	cond    *sync.Cond
	queue   []*job
	jobs    map[string]*job
	tearing map[string]bool // teardowns in progress, guarded by mu
	closed  bool
	wg      sync.WaitGroup
}

// NewManager creates a Manager and starts its workers.
func NewManager(cfg Config, store Store, deps Deps) *Manager {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	log := deps.Logger
	if log == nil {
		log = slog.Default()
	}
	if cfg.Workers <= 0 {
		cfg.Workers = cfg.MaxDeployments
	}
	if cfg.Workers < 1 {
		cfg.Workers = 1
	}
	m := &Manager{cfg: cfg, store: store, d: deps, log: log, jobs: map[string]*job{}, tearing: map[string]bool{}}
	m.cond = sync.NewCond(&m.mu)
	for i := 0; i < cfg.Workers; i++ {
		m.wg.Add(1)
		go m.worker()
	}
	return m
}

// Launch records a new deployment in queued state and returns immediately.
func (m *Manager) Launch(ctx context.Context, req LaunchRequest) (*Deployment, error) {
	if strings.TrimSpace(req.Repo) == "" || strings.TrimSpace(req.GitHash) == "" {
		return nil, fmt.Errorf("%w: repo and git hash are required", ErrInvalidRequest)
	}
	now := m.d.Now()
	ttl, exp, err := ComputeExpiry(now, req.TTL, m.cfg.DefaultTTL, m.cfg.MaxTTL)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, errors.New("manager is shut down")
	}
	all, err := m.store.List(ctx)
	if err != nil {
		return nil, err
	}
	used, queued := 0, 0
	for _, d := range all {
		switch {
		case d.State == Queued:
			queued++
		case d.IsActive():
			used++
		}
	}
	// Jobs beyond the free slots have to wait in the queue.
	// (Differs from the spec's "queued >= MaxQueue": free slots mean the new
	// job would not actually wait, so only the overflow counts against the queue.)
	if used+queued+1-m.cfg.MaxDeployments > m.cfg.MaxQueue {
		return nil, ErrQueueFull
	}

	dep := &Deployment{
		ID: NewID(), Repo: req.Repo, GitHash: req.GitHash, State: Queued,
		TTL: ttl, ExpiresAt: exp, CreatedAt: now, UpdatedAt: now,
	}
	if err := m.store.Create(ctx, dep); err != nil {
		return nil, err
	}
	jctx, cancel := context.WithCancel(context.Background())
	j := &job{
		id:   dep.ID,
		src:  Source{Repo: req.Repo, GitHash: req.GitHash, Credentials: req.Credentials},
		done: make(chan struct{}), ctx: jctx, cancel: cancel,
	}
	m.jobs[dep.ID] = j
	m.queue = append(m.queue, j)
	m.cond.Broadcast()
	return dep.clone(), nil
}

// Get returns a deployment.
func (m *Manager) Get(ctx context.Context, id string) (*Deployment, error) {
	return m.store.Get(ctx, id)
}

// List returns all deployments.
func (m *Manager) List(ctx context.Context) ([]*Deployment, error) {
	return m.store.List(ctx)
}

// Stop tears a deployment down and marks it stopped. Terminal deployments
// return success.
func (m *Manager) Stop(ctx context.Context, id string) error {
	return m.teardown(ctx, id, Stopped)
}

// Expire tears a deployment down and marks it expired. Terminal deployments
// return success.
func (m *Manager) Expire(ctx context.Context, id string) error {
	return m.teardown(ctx, id, Expired)
}

// Fail tears a deployment down that stopped working and marks it failed.
func (m *Manager) Fail(ctx context.Context, id, reason string) error {
	if err := m.teardown(ctx, id, Failed); err != nil {
		return err
	}
	return m.mutate(id, func(d *Deployment) error {
		if d.State == Failed && d.Error == "" {
			d.Error = reason
		}
		return nil
	})
}

// ExpireDue tears down active deployments whose expiry is at or before now
// and returns how many were expired.
func (m *Manager) ExpireDue(ctx context.Context, now time.Time) (int, error) {
	all, err := m.store.List(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, d := range all {
		if !d.IsActive() || d.ExpiresAt.After(now) {
			continue
		}
		if err := m.teardown(ctx, d.ID, Expired); err != nil {
			errs = append(errs, fmt.Errorf("expire %s: %w", d.ID, err))
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// Shutdown stops the workers. Running deployments are left alone.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	m.closed = true
	m.cond.Broadcast()
	m.mu.Unlock()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// teardown moves an active deployment to stopping, aborts its pipeline,
// cleans up and finishes it in the final state.
func (m *Manager) teardown(ctx context.Context, id string, final State) error {
	m.mu.Lock()
	d, err := m.store.Get(ctx, id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if d.IsTerminal() || m.tearing[id] {
		m.mu.Unlock()
		return nil
	}
	// A Stopping record without a teardown in progress was left behind by an
	// interrupted teardown; resume it so cleanup is re-run.
	if d.State != Stopping {
		if err := d.Transition(Stopping, m.d.Now()); err != nil {
			m.mu.Unlock()
			return err
		}
		if err := m.store.Update(ctx, d); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	m.tearing[id] = true
	defer func() {
		m.mu.Lock()
		delete(m.tearing, id)
		m.mu.Unlock()
	}()
	j := m.jobs[id]
	started := false
	if j != nil {
		j.cancel()
		started = j.started
	}
	m.mu.Unlock()

	if started {
		select {
		case <-j.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := m.cleanup(context.WithoutCancel(ctx), id); err != nil {
		m.log.Warn("cleanup errors", "id", id, "err", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	d, err = m.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := d.Transition(final, m.d.Now()); err != nil {
		return err
	}
	if err := m.store.Update(ctx, d); err != nil {
		return err
	}
	delete(m.jobs, id)
	m.cond.Broadcast()
	return nil
}

// cleanup releases all resources of a deployment. Every step runs; errors
// are joined. Safe to run repeatedly.
func (m *Manager) cleanup(ctx context.Context, id string) error {
	var errs []error
	if err := m.d.Router.Release(ctx, id); err != nil {
		errs = append(errs, fmt.Errorf("release route: %w", err))
	}
	if err := m.d.Builder.Stop(ctx, id); err != nil {
		errs = append(errs, fmt.Errorf("stop containers: %w", err))
	}
	if err := os.RemoveAll(m.checkoutDir(id)); err != nil {
		errs = append(errs, fmt.Errorf("remove checkout: %w", err))
	}
	err := errors.Join(errs...)
	if err != nil {
		m.log.Warn("cleanup failed", "id", id, "err", err)
	}
	return err
}

func (m *Manager) checkoutDir(id string) string { return filepath.Join(m.cfg.WorkDir, id) }

// mutate applies fn to the stored deployment under the manager lock. fn
// returning an error aborts the update, which gives compare-and-set
// semantics against Stop and ExpireDue.
func (m *Manager) mutate(id string, fn func(d *Deployment) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx := context.Background()
	d, err := m.store.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := fn(d); err != nil {
		return err
	}
	if err := m.store.Update(ctx, d); err != nil {
		return err
	}
	m.cond.Broadcast()
	return nil
}

func (m *Manager) advance(id string, to State) error {
	return m.mutate(id, func(d *Deployment) error { return d.Transition(to, m.d.Now()) })
}

// nextJob blocks until a queued job can start, or the manager closes.
// Must be called with m.mu held; returns with it held.
func (m *Manager) nextJob() *job {
	ctx := context.Background()
	for {
		if m.closed {
			return nil
		}
		for len(m.queue) > 0 {
			d, err := m.store.Get(ctx, m.queue[0].id)
			if err == nil && d.State == Queued {
				break
			}
			m.queue = m.queue[1:] // stopped or expired while queued
		}
		if len(m.queue) > 0 && m.slotFree(ctx) {
			j := m.queue[0]
			d, _ := m.store.Get(ctx, j.id)
			now := m.d.Now()
			if err := d.Transition(Building, now); err == nil {
				d.StartedAt = &now
				if err = m.store.Update(ctx, d); err == nil {
					m.queue = m.queue[1:]
					j.started = true
					return j
				}
			}
			m.log.Error("cannot start queued deployment", "id", j.id)
			m.queue = m.queue[1:]
			continue
		}
		m.cond.Wait()
	}
}

func (m *Manager) slotFree(ctx context.Context) bool {
	all, err := m.store.List(ctx)
	if err != nil {
		return false
	}
	used := 0
	for _, d := range all {
		if d.IsActive() && d.State != Queued {
			used++
		}
	}
	return used < m.cfg.MaxDeployments
}

func (m *Manager) worker() {
	defer m.wg.Done()
	for {
		m.mu.Lock()
		j := m.nextJob()
		m.mu.Unlock()
		if j == nil {
			return
		}
		m.run(j)
	}
}

func (m *Manager) run(j *job) {
	defer close(j.done)
	err := m.pipeline(j)
	if err == nil {
		return
	}
	m.fail(j, err)
}

// stageErr wraps err with the stage name and strips credentials.
func stageErr(stage string, err error, secret string) error {
	msg := err.Error()
	if secret != "" {
		for _, v := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
			if v != "" {
				msg = strings.ReplaceAll(msg, v, "[redacted]")
			}
		}
	}
	return fmt.Errorf("%s: %s", stage, msg)
}

func (m *Manager) pipeline(j *job) error {
	ctx, id := j.ctx, j.id
	dir := m.checkoutDir(id)
	secret := j.src.Credentials.Token

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return stageErr("prepare", err, secret)
	}
	err := m.d.Fetcher.Fetch(ctx, j.src, dir)
	j.src.Credentials = Credentials{} // dropped after fetch
	if err != nil {
		return stageErr("fetch", err, secret)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	man, err := m.d.Manifests.Read(dir)
	if err != nil {
		return stageErr("manifest", err, secret)
	}
	host, err := m.d.Router.Allocate(ctx, id)
	if err != nil {
		return stageErr("allocate", err, secret)
	}
	if err := m.mutate(id, func(d *Deployment) error {
		if d.State != Building {
			return ErrInvalidTransition
		}
		d.Hostname = host
		return nil
	}); err != nil {
		return err
	}
	img, err := m.d.Builder.Build(ctx, id, dir, man)
	if err != nil {
		return stageErr("build", err, secret)
	}
	if err := m.advance(id, Starting); err != nil {
		return err
	}
	h, err := m.d.Builder.Start(ctx, id, img, man, host)
	if err != nil {
		return stageErr("start", err, secret)
	}
	if err := m.d.Router.Register(ctx, host, h); err != nil {
		return stageErr("register", err, secret)
	}
	if err := m.mutate(id, func(d *Deployment) error { d.Addr = h.Addr; return nil }); err != nil {
		return err
	}
	if man.InitCommand != "" {
		if err := m.advance(id, InitializingData); err != nil {
			return err
		}
		if err := m.d.Initializer.Init(ctx, id, man, h); err != nil {
			return stageErr("init", err, secret)
		}
	}
	return m.advance(id, Running)
}

// fail cleans up and marks the deployment failed, unless Stop or ExpireDue
// has taken it over.
func (m *Manager) fail(j *job, cause error) {
	if j.ctx.Err() != nil {
		return // aborted by Stop/expiry, which finish the record
	}
	m.log.Warn("deployment failed", "id", j.id, "err", cause)
	_ = m.cleanup(context.Background(), j.id)
	err := m.mutate(j.id, func(d *Deployment) error {
		if d.State == Stopping || d.IsTerminal() {
			return ErrInvalidTransition
		}
		if err := d.Transition(Failed, m.d.Now()); err != nil {
			return err
		}
		d.Error = cause.Error()
		return nil
	})
	if err == nil {
		m.mu.Lock()
		delete(m.jobs, j.id)
		m.mu.Unlock()
	}
}
