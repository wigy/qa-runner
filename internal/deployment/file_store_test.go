package deployment

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func openFS(t *testing.T, dir string, opts FileStoreOptions) *FileStore {
	t.Helper()
	s, err := OpenFileStore(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := openFS(t, dir, FileStoreOptions{})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := &Deployment{ID: "a", Repo: "r", GitHash: "h", State: Queued, TTL: time.Hour, ExpiresAt: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now}
	if err := s.Create(ctx, a); err != nil {
		t.Fatal(err)
	}
	a.State, a.Hostname, a.Addr, a.StartedAt = Running, "a.qa", "x:1", &now
	if err := s.Update(ctx, a); err != nil {
		t.Fatal(err)
	}
	want, _ := s.List(ctx)

	got, _ := openFS(t, dir, FileStoreOptions{}).List(ctx)
	if !reflect.DeepEqual(got, want) || len(got) != 1 || got[0].State != Running {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestAtomicWriteLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	s := openFS(t, dir, FileStoreOptions{})
	for _, id := range []string{"a", "b", "c"} {
		if err := s.Create(ctx, newDep(id)); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != storeFileName {
		t.Errorf("dir entries: %v", entries)
	}
	// A leftover temp file from a crash before rename never affects loading.
	if err := os.WriteFile(filepath.Join(dir, storeFileName+".tmp-123"), []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ := openFS(t, dir, FileStoreOptions{}).List(ctx)
	if len(got) != 3 {
		t.Errorf("got %d records", len(got))
	}
}

func TestCorruptFileFails(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, storeFileName), []byte(`{"version":1,"deployments":[`), 0o600)
	if _, err := OpenFileStore(dir, FileStoreOptions{}); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Errorf("err = %v", err)
	}
}

func TestUnknownVersionFails(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, storeFileName), []byte(`{"version":2,"deployments":[]}`), 0o600)
	if _, err := OpenFileStore(dir, FileStoreOptions{}); err == nil || !strings.Contains(err.Error(), "version 2") {
		t.Errorf("err = %v", err)
	}
}

func TestPurgeOldTerminal(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	s := openFS(t, dir, FileStoreOptions{Retention: 7 * 24 * time.Hour, Now: func() time.Time { return now }})
	old, recent := now.Add(-8*24*time.Hour), now.Add(-time.Hour)
	mk := func(id string, st State, fin *time.Time) {
		if err := s.Create(ctx, &Deployment{ID: id, State: st, CreatedAt: old, UpdatedAt: old, FinishedAt: fin}); err != nil {
			t.Fatal(err)
		}
	}
	mk("old-failed", Failed, &old)
	mk("old-running", Running, nil)
	mk("recent-expired", Expired, &recent)
	n, err := s.Purge(now)
	if err != nil || n != 1 {
		t.Fatalf("purged %d, %v", n, err)
	}
	if _, err := s.Get(ctx, "old-failed"); !errors.Is(err, ErrNotFound) {
		t.Errorf("old-failed still there: %v", err)
	}
	// Purge on load too.
	later := now.Add(7 * 24 * time.Hour)
	s2 := openFS(t, dir, FileStoreOptions{Now: func() time.Time { return later }})
	got, _ := s2.List(ctx)
	if len(got) != 1 || got[0].ID != "old-running" {
		t.Errorf("after reopen: %+v", got)
	}
}

func TestStoreContract(t *testing.T) {
	stores := map[string]func(t *testing.T) Store{
		"memory": func(*testing.T) Store { return NewMemoryStore() },
		"file":   func(t *testing.T) Store { return openFS(t, t.TempDir(), FileStoreOptions{}) },
	}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			if _, err := s.Get(ctx, "x"); !errors.Is(err, ErrNotFound) {
				t.Errorf("get missing: %v", err)
			}
			if err := s.Update(ctx, newDep("x")); !errors.Is(err, ErrNotFound) {
				t.Errorf("update missing: %v", err)
			}
			t0 := time.Now()
			b, a := newDep("b"), newDep("a")
			b.CreatedAt, a.CreatedAt = t0, t0.Add(time.Second)
			for _, d := range []*Deployment{a, b} {
				if err := s.Create(ctx, d); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Create(ctx, newDep("a")); !errors.Is(err, ErrExists) {
				t.Errorf("duplicate: %v", err)
			}
			a.State = Stopped // caller mutation must not leak into the store
			got, _ := s.Get(ctx, "a")
			if got.State != Queued {
				t.Errorf("store aliases input: %s", got.State)
			}
			got.State = Failed
			if err := s.Update(ctx, got); err != nil {
				t.Fatal(err)
			}
			list, _ := s.List(ctx)
			if len(list) != 2 || list[0].ID != "b" || list[1].State != Failed {
				t.Errorf("list: %+v", list)
			}
			if n, _ := s.CountActive(ctx); n != 1 {
				t.Errorf("active = %d", n)
			}
		})
	}
}

func TestNoCredentialsOnDisk(t *testing.T) {
	e := newEnvWith(t, func(c *Config) {}, func(dir string) Store {
		return openFS(t, dir, FileStoreOptions{})
	})
	var storeDir = e.storeDir
	d, err := e.m.Launch(ctx, LaunchRequest{Repo: "r", GitHash: "h", Credentials: Credentials{Token: "s3cret-token"}})
	if err != nil {
		t.Fatal(err)
	}
	e.waitState(t, d.ID, Running)
	data, err := os.ReadFile(filepath.Join(storeDir, storeFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "s3cret-token") || !strings.Contains(string(data), d.ID) {
		t.Errorf("unexpected file content: %s", data)
	}
}
