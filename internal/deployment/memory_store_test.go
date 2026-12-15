package deployment

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

func newDep(id string) *Deployment {
	return &Deployment{ID: id, Repo: "r", GitHash: "h", State: Queued, CreatedAt: time.Now()}
}

func TestCreateGet(t *testing.T) {
	s := NewMemoryStore()
	if err := s.Create(ctx, newDep("a")); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "a")
	if err != nil || got.ID != "a" || got.Repo != "r" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if err := s.Create(ctx, newDep("a")); !errors.Is(err, ErrExists) {
		t.Errorf("duplicate create: %v", err)
	}
}

func TestGetMissing(t *testing.T) {
	if _, err := NewMemoryStore().Get(ctx, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestUpdate(t *testing.T) {
	s := NewMemoryStore()
	if err := s.Update(ctx, newDep("a")); !errors.Is(err, ErrNotFound) {
		t.Errorf("update missing: %v", err)
	}
	d := newDep("a")
	_ = s.Create(ctx, d)
	_ = d.Transition(Building, time.Now())
	if err := s.Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, "a")
	if got.State != Building {
		t.Errorf("state = %s", got.State)
	}
}

func TestCopySemantics(t *testing.T) {
	s := NewMemoryStore()
	d := newDep("a")
	now := time.Now()
	d.StartedAt = &now
	_ = s.Create(ctx, d)
	d.State = Running // mutate input after create
	*d.StartedAt = time.Time{}

	got, _ := s.Get(ctx, "a")
	if got.State != Queued || got.StartedAt.IsZero() {
		t.Fatalf("store affected by caller mutation: %+v", got)
	}
	got.State = Failed
	*got.StartedAt = time.Time{}
	again, _ := s.Get(ctx, "a")
	if again.State != Queued || again.StartedAt.IsZero() {
		t.Fatalf("store affected by Get result mutation: %+v", again)
	}
	list, _ := s.List(ctx)
	list[0].State = Failed
	again, _ = s.Get(ctx, "a")
	if again.State != Queued {
		t.Fatal("store affected by List result mutation")
	}
}

func TestCountActive(t *testing.T) {
	s := NewMemoryStore()
	for i, st := range []State{Queued, Running, Stopped, Failed, Expired, Stopping} {
		d := newDep(fmt.Sprint(i))
		d.State = st
		_ = s.Create(ctx, d)
	}
	if n, _ := s.CountActive(ctx); n != 3 {
		t.Errorf("active = %d, want 3", n)
	}
	if l, _ := s.List(ctx); len(l) != 6 {
		t.Errorf("list = %d", len(l))
	}
}

func TestConcurrentAccess(t *testing.T) {
	s := NewMemoryStore()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprint(i)
			_ = s.Create(ctx, newDep(id))
			for j := 0; j < 50; j++ {
				d, err := s.Get(ctx, id)
				if err != nil {
					t.Error(err)
					return
				}
				d.Error = fmt.Sprint(j)
				_ = s.Update(ctx, d)
				_, _ = s.List(ctx)
				_, _ = s.CountActive(ctx)
			}
		}(i)
	}
	wg.Wait()
	if n, _ := s.CountActive(ctx); n != 20 {
		t.Errorf("active = %d", n)
	}
}
