package expiry

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeInv struct {
	res     []Resource
	removed []Resource
	fail    map[string]bool
}

func (f *fakeInv) List(context.Context) ([]Resource, error) { return f.res, nil }
func (f *fakeInv) Remove(_ context.Context, r Resource) error {
	f.removed = append(f.removed, r)
	if f.fail[r.ID] {
		return errors.New("boom")
	}
	return nil
}

type fakeKnown struct {
	ids map[string]bool
	err error
}

func (f fakeKnown) IDs(context.Context) (map[string]bool, error) { return f.ids, f.err }

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func orphanSweeper(inv ResourceInventory, known KnownDeployments) *Sweeper {
	s := sweeper(fakeSource{}, &fakeExpirer{})
	s.Inventory, s.Known = inv, known
	return s
}

var old = now.Add(-time.Hour)

func three(dep string, at time.Time) []Resource {
	return []Resource{
		{KindWorkspace, "/ws/" + dep, dep, at},
		{KindVolume, "vol-" + dep, dep, at},
		{KindContainer, "ctr-" + dep, dep, at},
	}
}

func TestOrphanRemovedAfterGrace(t *testing.T) {
	inv := &fakeInv{res: three("x", old)}
	res, err := orphanSweeper(inv, fakeKnown{ids: map[string]bool{}}).CleanOrphans(context.Background())
	if err != nil || len(inv.removed) != 3 {
		t.Fatalf("err=%v removed=%v", err, inv.removed)
	}
	for _, k := range kindOrder {
		if res.Removed[k] != 1 {
			t.Fatalf("res=%+v", res)
		}
	}
}

func TestOrphanWithinGraceKept(t *testing.T) {
	inv := &fakeInv{res: three("x", now.Add(-14*time.Minute))}
	orphanSweeper(inv, fakeKnown{ids: map[string]bool{}}).CleanOrphans(context.Background())
	if len(inv.removed) != 0 {
		t.Fatalf("removed=%v", inv.removed)
	}
	// Exactly at grace is removed.
	inv = &fakeInv{res: three("x", now.Add(-DefaultGrace))}
	orphanSweeper(inv, fakeKnown{ids: map[string]bool{}}).CleanOrphans(context.Background())
	if len(inv.removed) != 3 {
		t.Fatalf("removed=%v", inv.removed)
	}
}

func TestKnownDeploymentNeverRemoved(t *testing.T) {
	for _, st := range []string{"starting", "running", "failed", "closed", "expired"} {
		t.Run(st, func(t *testing.T) {
			inv := &fakeInv{res: three(st, old)}
			// KnownDeployments includes records of any status.
			orphanSweeper(inv, fakeKnown{ids: map[string]bool{st: true}}).CleanOrphans(context.Background())
			if len(inv.removed) != 0 {
				t.Fatalf("removed=%v", inv.removed)
			}
		})
	}
}

func TestUnattributableNeverRemoved(t *testing.T) {
	inv := &fakeInv{res: []Resource{{KindContainer, "c", "", old}, {"image", "i", "x", old}}}
	orphanSweeper(inv, fakeKnown{ids: map[string]bool{}}).CleanOrphans(context.Background())
	if len(inv.removed) != 0 {
		t.Fatalf("removed=%v", inv.removed)
	}
}

func TestRemovalOrder(t *testing.T) {
	inv := &fakeInv{res: append(three("a", old), three("b", old)...)}
	orphanSweeper(inv, fakeKnown{ids: map[string]bool{}}).CleanOrphans(context.Background())
	var kinds []string
	for _, r := range inv.removed {
		kinds = append(kinds, r.Kind)
	}
	want := []string{"container", "container", "volume", "volume", "workspace", "workspace"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds=%v", kinds)
	}
}

func TestRemoveErrorContinues(t *testing.T) {
	inv := &fakeInv{res: three("x", old), fail: map[string]bool{"ctr-x": true}}
	res, err := orphanSweeper(inv, fakeKnown{ids: map[string]bool{}}).CleanOrphans(context.Background())
	if err != nil || len(inv.removed) != 3 || res.Failed[KindContainer] != 1 || res.Removed[KindVolume] != 1 || res.Removed[KindWorkspace] != 1 {
		t.Fatalf("err=%v removed=%v res=%+v", err, inv.removed, res)
	}
}

func TestDryRunRemovesNothing(t *testing.T) {
	inv := &fakeInv{res: three("x", old)}
	s := orphanSweeper(inv, fakeKnown{ids: map[string]bool{}})
	buf := &syncBuf{}
	s.Log = slog.New(slog.NewTextHandler(buf, nil))
	s.DryRun = true
	s.CleanOrphans(context.Background())
	if len(inv.removed) != 0 {
		t.Fatalf("removed=%v", inv.removed)
	}
	for _, id := range []string{"ctr-x", "vol-x", "/ws/x"} {
		if !strings.Contains(buf.String(), id) {
			t.Fatalf("log missing %s: %s", id, buf.String())
		}
	}
}

func TestRunOnceSweepFailureStillCleansOrphans(t *testing.T) {
	inv := &fakeInv{res: three("x", old)}
	s := orphanSweeper(inv, fakeKnown{ids: map[string]bool{}})
	s.Source = fakeSource{err: errors.New("db down")}
	if err := s.RunOnce(context.Background()); err == nil || len(inv.removed) != 3 {
		t.Fatalf("err=%v removed=%v", err, inv.removed)
	}

	// And the other way round: orphan pass fails, sweep still runs.
	ex := &fakeExpirer{}
	s = orphanSweeper(&fakeInv{}, fakeKnown{err: errors.New("down")})
	s.Source = fakeSource{list: []Deployment{{"a", "running", now.Add(-time.Hour)}}}
	s.Expirer = ex
	s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := s.RunOnce(context.Background()); err == nil || len(ex.calls) != 1 {
		t.Fatalf("err=%v calls=%v", err, ex.calls)
	}
}
