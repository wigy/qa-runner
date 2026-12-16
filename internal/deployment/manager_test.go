package deployment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type env struct {
	m        *Manager
	f        *fakes
	clk      *fakeClock
	dir      string
	storeDir string
}

func newEnv(t *testing.T, mut func(*Config)) *env {
	t.Helper()
	return newEnvWith(t, mut, nil)
}

// newEnvWith builds an env whose store comes from mk (given a fresh data dir).
func newEnvWith(t *testing.T, mut func(*Config), mk func(dir string) Store) *env {
	t.Helper()
	cfg := Config{MaxDeployments: 5, MaxQueue: 5, DefaultTTL: 24 * time.Hour, MaxTTL: 72 * time.Hour, WorkDir: t.TempDir()}
	if mut != nil {
		mut(&cfg)
	}
	f := newFakes()
	clk := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	var store Store = NewMemoryStore()
	storeDir := t.TempDir()
	if mk != nil {
		store = mk(storeDir)
	}
	m := NewManager(cfg, store, Deps{Fetcher: f, Manifests: f, Builder: f, Router: f, Initializer: f, Inspector: f, Now: clk.Now})
	t.Cleanup(func() { m.Shutdown(context.Background()) })
	return &env{m, f, clk, cfg.WorkDir, storeDir}
}

func (e *env) launch(t *testing.T) *Deployment {
	t.Helper()
	d, err := e.m.Launch(ctx, LaunchRequest{Repo: "r", GitHash: "h"})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (e *env) waitState(t *testing.T, id string, want State) *Deployment {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		d, err := e.m.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if d.State == want {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("state %s, want %s (error %q)", d.State, want, d.Error)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (e *env) assertCleaned(t *testing.T, id string, wantCalls int) {
	t.Helper()
	if e.f.count("release") != wantCalls || e.f.count("stop") != wantCalls {
		t.Errorf("cleanup calls: %v", e.f.callList())
	}
	if _, err := os.Stat(filepath.Join(e.dir, id)); !os.IsNotExist(err) {
		t.Errorf("checkout still exists: %v", err)
	}
}

// block returns a hook that blocks until released or ctx is cancelled.
func block() (func(context.Context) error, chan struct{}, chan struct{}) {
	entered, release := make(chan struct{}, 10), make(chan struct{})
	return func(c context.Context) error {
		entered <- struct{}{}
		select {
		case <-release:
			return nil
		case <-c.Done():
			return c.Err()
		}
	}, entered, release
}

func TestLaunchReturnsQueued(t *testing.T) {
	e := newEnv(t, nil)
	h, entered, release := block()
	e.f.setHook("fetch", h)
	defer close(release)
	d := e.launch(t)
	if d.State != Queued || d.ID == "" {
		t.Fatalf("got %+v", d)
	}
	<-entered
	if got, _ := e.m.Get(ctx, d.ID); got.State != Building {
		t.Errorf("state %s", got.State)
	}
	if _, err := e.m.Launch(ctx, LaunchRequest{Repo: "", GitHash: "h"}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("empty repo: %v", err)
	}
	if _, err := e.m.Launch(ctx, LaunchRequest{Repo: "r"}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("empty hash: %v", err)
	}
}

func TestHappyPathOrderAndStates(t *testing.T) {
	e := newEnv(t, nil)
	d := e.launch(t)
	got := e.waitState(t, d.ID, Running)
	if got.Hostname != d.ID+".qa.example.com" || got.StartedAt == nil {
		t.Errorf("got %+v", got)
	}
	want := []string{"fetch", "manifest", "allocate", "build", "start", "register", "init"}
	if !reflect.DeepEqual(e.f.callList(), want) {
		t.Errorf("calls %v", e.f.callList())
	}
	if l, _ := e.m.List(ctx); len(l) != 1 {
		t.Errorf("list %d", len(l))
	}
}

func TestSkipsInitWhenNoCommand(t *testing.T) {
	e := newEnv(t, nil)
	e.f.man = &Manifest{}
	d := e.launch(t)
	e.waitState(t, d.ID, Running)
	if e.f.count("init") != 0 {
		t.Errorf("init called: %v", e.f.callList())
	}
}

func TestFailureAtEachStage(t *testing.T) {
	for _, stage := range []string{"fetch", "manifest", "allocate", "build", "start", "register", "init"} {
		t.Run(stage, func(t *testing.T) {
			e := newEnv(t, nil)
			e.f.setErr(stage, errors.New("boom-"+stage))
			d := e.launch(t)
			got := e.waitState(t, d.ID, Failed)
			if !strings.Contains(got.Error, "boom-"+stage) || got.FinishedAt == nil {
				t.Errorf("record %+v", got)
			}
			e.assertCleaned(t, d.ID, 1)
		})
	}
}

func TestCleanupContinuesAfterError(t *testing.T) {
	e := newEnv(t, nil)
	e.f.setErr("release", errors.New("release broke"))
	e.f.setErr("build", errors.New("build broke"))
	d := e.launch(t)
	got := e.waitState(t, d.ID, Failed)
	if !strings.Contains(got.Error, "build broke") {
		t.Errorf("error %q", got.Error)
	}
	e.assertCleaned(t, d.ID, 1)
}

func TestStopRunning(t *testing.T) {
	e := newEnv(t, nil)
	d := e.launch(t)
	e.waitState(t, d.ID, Running)
	if err := e.m.Stop(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := e.m.Get(ctx, d.ID)
	if got.State != Stopped || got.FinishedAt == nil {
		t.Errorf("got %+v", got)
	}
	e.assertCleaned(t, d.ID, 1)
}

func TestStopIdempotent(t *testing.T) {
	e := newEnv(t, nil)
	d := e.launch(t)
	e.waitState(t, d.ID, Running)
	for i := 0; i < 2; i++ {
		if err := e.m.Stop(ctx, d.ID); err != nil {
			t.Fatal(err)
		}
	}
	e.assertCleaned(t, d.ID, 1)
	if got, _ := e.m.Get(ctx, d.ID); got.State != Stopped {
		t.Errorf("state %s", got.State)
	}
}

func TestStopDuringBuildCancelsPipeline(t *testing.T) {
	e := newEnv(t, nil)
	h, entered, release := block()
	defer close(release)
	e.f.setHook("build", h)
	d := e.launch(t)
	<-entered
	if err := e.m.Stop(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := e.m.Get(ctx, d.ID)
	if got.State != Stopped || got.Error != "" {
		t.Errorf("got %+v", got)
	}
	if e.f.count("start") != 0 {
		t.Errorf("pipeline continued: %v", e.f.callList())
	}
	e.assertCleaned(t, d.ID, 1)
}

func TestStopUnknown(t *testing.T) {
	e := newEnv(t, nil)
	if err := e.m.Stop(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestExpireDue(t *testing.T) {
	e := newEnv(t, nil)
	due := e.launch(t)
	e.waitState(t, due.ID, Running)
	stopped := e.launch(t)
	e.waitState(t, stopped.ID, Running)
	if err := e.m.Stop(ctx, stopped.ID); err != nil {
		t.Fatal(err)
	}
	e.clk.Add(time.Hour)
	later, err := e.m.Launch(ctx, LaunchRequest{Repo: "r", GitHash: "h", TTL: 48 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	e.waitState(t, later.ID, Running)

	n, err := e.m.ExpireDue(ctx, e.clk.Now().Add(24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got, _ := e.m.Get(ctx, due.ID); got.State != Expired || got.FinishedAt == nil {
		t.Errorf("due: %+v", got)
	}
	if got, _ := e.m.Get(ctx, later.ID); got.State != Running {
		t.Errorf("later: %s", got.State)
	}
	if got, _ := e.m.Get(ctx, stopped.ID); got.State != Stopped {
		t.Errorf("stopped: %s", got.State)
	}
	e.assertCleaned(t, due.ID, 2) // stop of the other deployment counts too
}

func TestExpireDueQueued(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxDeployments = 1 })
	h, entered, release := block()
	defer close(release)
	e.f.setHook("fetch", h)
	first := e.launch(t)
	<-entered
	queued := e.launch(t)
	n, err := e.m.ExpireDue(ctx, e.clk.Now().Add(25*time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	for _, id := range []string{first.ID, queued.ID} {
		if got, _ := e.m.Get(ctx, id); got.State != Expired {
			t.Errorf("%s: %s", id, got.State)
		}
	}
}

func TestExpireDueErrorIsolation(t *testing.T) {
	e := newEnv(t, nil)
	fs := &failingStore{Store: NewMemoryStore()}
	e.m = NewManager(Config{MaxDeployments: 5, MaxQueue: 5, DefaultTTL: time.Hour, MaxTTL: 72 * time.Hour, WorkDir: e.dir},
		fs, Deps{Fetcher: e.f, Manifests: e.f, Builder: e.f, Router: e.f, Initializer: e.f, Now: e.clk.Now})
	defer e.m.Shutdown(ctx)
	a, b := e.launch(t), e.launch(t)
	e.waitState(t, a.ID, Running)
	e.waitState(t, b.ID, Running)
	fs.mu.Lock()
	fs.failID = a.ID
	fs.mu.Unlock()
	n, err := e.m.ExpireDue(ctx, e.clk.Now().Add(2*time.Hour))
	if err == nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got, _ := e.m.Get(ctx, b.ID); got.State != Expired {
		t.Errorf("b: %s", got.State)
	}
}

func TestTTLValidation(t *testing.T) {
	e := newEnv(t, nil)
	if _, err := e.m.Launch(ctx, LaunchRequest{Repo: "r", GitHash: "h", TTL: 73 * time.Hour}); !errors.Is(err, ErrTTLTooLarge) {
		t.Errorf("got %v", err)
	}
	d := e.launch(t)
	if d.TTL != 24*time.Hour || !d.ExpiresAt.Equal(d.CreatedAt.Add(24*time.Hour)) {
		t.Errorf("default ttl: %+v", d)
	}
	d2, err := e.m.Launch(ctx, LaunchRequest{Repo: "r", GitHash: "h", TTL: 2 * time.Hour})
	if err != nil || !d2.ExpiresAt.Equal(e.clk.Now().Add(2*time.Hour)) {
		t.Errorf("custom ttl: %+v %v", d2, err)
	}
}

func TestCapacityQueueing(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxDeployments = 2; c.MaxQueue = 2; c.Workers = 4 })
	a, b := e.launch(t), e.launch(t)
	e.waitState(t, a.ID, Running)
	e.waitState(t, b.ID, Running)
	c, d := e.launch(t), e.launch(t)
	time.Sleep(50 * time.Millisecond)
	for _, id := range []string{c.ID, d.ID} {
		if got, _ := e.m.Get(ctx, id); got.State != Queued {
			t.Fatalf("%s should be queued, is %s", id, got.State)
		}
	}
	if err := e.m.Stop(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	e.waitState(t, c.ID, Running)
	time.Sleep(50 * time.Millisecond)
	if got, _ := e.m.Get(ctx, d.ID); got.State != Queued {
		t.Fatalf("d should still be queued, is %s", got.State)
	}
	if err := e.m.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	e.waitState(t, d.ID, Running)
}

func TestQueueFull(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxDeployments = 1; c.MaxQueue = 1 })
	e.launch(t)
	e.launch(t) // queued
	if _, err := e.m.Launch(ctx, LaunchRequest{Repo: "r", GitHash: "h"}); !errors.Is(err, ErrQueueFull) {
		t.Errorf("got %v", err)
	}
}

func TestNoQueueMode(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.MaxDeployments = 1; c.MaxQueue = 0 })
	d := e.launch(t)
	if _, err := e.m.Launch(ctx, LaunchRequest{Repo: "r", GitHash: "h"}); !errors.Is(err, ErrQueueFull) {
		t.Errorf("got %v", err)
	}
	e.waitState(t, d.ID, Running)
	if err := e.m.Stop(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	e.launch(t) // slot free again
}

func TestCredentialsNotLeaked(t *testing.T) {
	e := newEnv(t, nil)
	const token = "s3cr3t-token"
	e.f.setErr("fetch", errors.New("clone https://x:"+token+"@host/r failed"))
	d, err := e.m.Launch(ctx, LaunchRequest{Repo: "r", GitHash: "h", Credentials: Credentials{Token: token}})
	if err != nil {
		t.Fatal(err)
	}
	got := e.waitState(t, d.ID, Failed)
	if strings.Contains(got.Error, token) || !strings.Contains(got.Error, "clone") {
		t.Errorf("error %q", got.Error)
	}
	if strings.Contains(Credentials{Token: token}.String(), token) {
		t.Error("String leaks")
	}
}

func TestStopResumesInterruptedTeardown(t *testing.T) {
	e := newEnv(t, nil)
	d := e.launch(t)
	e.waitState(t, d.ID, Running)
	// Simulate a teardown that saved Stopping and then died.
	cur, _ := e.m.store.Get(ctx, d.ID)
	if err := cur.Transition(Stopping, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
	if err := e.m.store.Update(ctx, cur); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Stop(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	e.assertCleaned(t, d.ID, 1)
	if got, _ := e.m.Get(ctx, d.ID); got.State != Stopped {
		t.Errorf("state %s", got.State)
	}
}
