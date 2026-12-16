package deployment

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// seed stores a record in the given state, with a checkout directory.
func (e *env) seed(t *testing.T, id string, st State, expiresIn time.Duration) {
	t.Helper()
	now := e.clk.Now()
	d := &Deployment{ID: id, Repo: "r", GitHash: "h", State: st, Hostname: id + ".qa", Addr: "10.0.0.1:80",
		TTL: 24 * time.Hour, ExpiresAt: now.Add(expiresIn), CreatedAt: now, UpdatedAt: now}
	if err := e.m.store.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(e.dir, id), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (e *env) recover(t *testing.T) {
	t.Helper()
	if err := e.m.Recover(ctx, e.clk.Now()); err != nil {
		t.Fatal(err)
	}
}

func (e *env) state(t *testing.T, id string) *Deployment {
	t.Helper()
	d, err := e.m.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRecoverQueuedFails(t *testing.T) {
	e := newEnv(t, nil)
	e.seed(t, "q", Queued, time.Hour)
	e.recover(t)
	d := e.state(t, "q")
	if d.State != Failed || d.Error != "runner restarted before launch; relaunch required" || d.FinishedAt == nil {
		t.Errorf("got %+v", d)
	}
	if e.f.count("fetch") != 0 {
		t.Error("queued record must not be launched")
	}
	// The checkout dir (if any) is cleaned as an orphan.
	if _, err := os.Stat(filepath.Join(e.dir, "q")); !os.IsNotExist(err) {
		t.Errorf("checkout remains: %v", err)
	}
}

func TestRecoverMidLaunchCleansAndFails(t *testing.T) {
	e := newEnv(t, nil)
	for _, st := range []State{Building, Starting, InitializingData} {
		e.seed(t, string(st), st, time.Hour)
	}
	e.recover(t)
	for _, st := range []State{Building, Starting, InitializingData} {
		d := e.state(t, string(st))
		if d.State != Failed || d.Error != "runner restarted during launch" {
			t.Errorf("%s: %+v", st, d)
		}
		if _, err := os.Stat(filepath.Join(e.dir, string(st))); !os.IsNotExist(err) {
			t.Errorf("%s checkout remains", st)
		}
	}
	if e.f.count("release") != 3 || e.f.count("stop") != 3 {
		t.Errorf("calls: %v", e.f.callList())
	}
}

func TestRecoverStopping(t *testing.T) {
	e := newEnv(t, nil)
	e.seed(t, "s", Stopping, time.Hour)
	e.seed(t, "x", Stopping, -time.Minute)
	e.recover(t)
	if st := e.state(t, "s").State; st != Stopped {
		t.Errorf("s: %s", st)
	}
	if st := e.state(t, "x").State; st != Expired {
		t.Errorf("x: %s", st)
	}
	e.assertCleaned(t, "s", 2)
}

func TestRecoverRunningAlive(t *testing.T) {
	e := newEnv(t, nil)
	e.seed(t, "r", Running, time.Hour)
	e.f.setIDs("r")
	e.recover(t)
	if st := e.state(t, "r").State; st != Running {
		t.Errorf("state %s", st)
	}
	if len(e.f.regs) != 1 || e.f.regs[0] != "r.qa=10.0.0.1:80" {
		t.Errorf("registers: %v", e.f.regs)
	}
	if e.f.count("stop") != 0 || e.f.count("release") != 0 {
		t.Errorf("unexpected cleanup: %v", e.f.callList())
	}
	if _, err := os.Stat(filepath.Join(e.dir, "r")); err != nil {
		t.Errorf("checkout of live deployment removed: %v", err)
	}
}

func TestRecoverRunningMissingContainer(t *testing.T) {
	e := newEnv(t, nil)
	e.seed(t, "r", Running, time.Hour)
	e.recover(t)
	d := e.state(t, "r")
	if d.State != Failed || d.Error != "service lost" {
		t.Errorf("got %+v", d)
	}
	e.assertCleaned(t, "r", 1)
}

func TestRecoverRunningPastExpiry(t *testing.T) {
	e := newEnv(t, nil)
	e.seed(t, "r", Running, -time.Minute)
	e.f.setIDs("r")
	e.recover(t)
	if st := e.state(t, "r").State; st != Expired {
		t.Errorf("state %s", st)
	}
	e.assertCleaned(t, "r", 1)
	if len(e.f.regs) != 0 {
		t.Errorf("registered expired deployment: %v", e.f.regs)
	}
}

func TestRecoverOrphans(t *testing.T) {
	e := newEnv(t, nil)
	e.seed(t, "r", Running, time.Hour)
	e.f.setIDs("r", "ghost")
	if err := os.MkdirAll(filepath.Join(e.dir, "stray"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.recover(t)
	if st := e.state(t, "r").State; st != Running {
		t.Errorf("r: %s", st)
	}
	if e.f.count("stop") != 2 || e.f.count("release") != 2 { // ghost and stray
		t.Errorf("calls: %v", e.f.callList())
	}
	if _, err := os.Stat(filepath.Join(e.dir, "stray")); !os.IsNotExist(err) {
		t.Errorf("stray dir remains: %v", err)
	}
}

func TestRecoverIdempotent(t *testing.T) {
	e := newEnv(t, nil)
	e.seed(t, "q", Queued, time.Hour)
	e.seed(t, "b", Building, time.Hour)
	e.seed(t, "r", Running, time.Hour)
	e.f.setIDs("r", "ghost")
	e.recover(t)
	before, _ := e.m.List(ctx)
	e.f.setIDs("r") // ghost was removed by the first run
	calls := len(e.f.callList())
	e.recover(t)
	after, _ := e.m.List(ctx)
	if len(before) != len(after) {
		t.Fatal("record count changed")
	}
	for i := range before {
		if *before[i] != *after[i] && (before[i].State != after[i].State || before[i].Error != after[i].Error) {
			t.Errorf("record changed: %+v -> %+v", before[i], after[i])
		}
	}
	// Second run only re-registers the live route and lists ids.
	for _, c := range e.f.callList()[calls:] {
		if c == "stop" || c == "release" {
			t.Errorf("second recover cleaned again: %v", e.f.callList()[calls:])
		}
	}
}
