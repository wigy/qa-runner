package api

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMemManager(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	m := NewMemManager(stdSettings(), func() time.Time { return now })
	ctx := context.Background()

	a, err := m.Launch(ctx, LaunchRequest{Repo: "r", Hash: "h", TTL: 48 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := m.Launch(ctx, LaunchRequest{Repo: "r", Hash: "h"})
	if a.ID == "" || a.ID == b.ID {
		t.Errorf("ids not unique: %q %q", a.ID, b.ID)
	}
	if a.Status != StatusQueued {
		t.Errorf("status = %s", a.Status)
	}
	if a.ExpiresAt == nil || !a.ExpiresAt.Equal(now.Add(48*time.Hour)) {
		t.Errorf("expires = %v", a.ExpiresAt)
	}
	if !b.ExpiresAt.Equal(now.Add(24 * time.Hour)) {
		t.Errorf("default expires = %v", b.ExpiresAt)
	}
	got, err := m.Get(ctx, a.ID)
	if err != nil || got.ID != a.ID {
		t.Errorf("get: %v %v", got, err)
	}
	if _, err := m.Get(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get unknown: %v", err)
	}
	if _, err := m.Stop(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("stop unknown: %v", err)
	}
	s, err := m.Stop(ctx, a.ID)
	if err != nil || s.Status != StatusStopped {
		t.Errorf("stop: %v %v", s, err)
	}
}
