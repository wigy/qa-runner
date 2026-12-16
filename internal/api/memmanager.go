package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// MemManager is an in-memory Manager that only records deployments (status
// queued); it builds nothing. Stand-in until the Deployment Manager exists.
type MemManager struct {
	settings Settings
	now      func() time.Time

	mu   sync.Mutex
	deps map[string]Deployment
}

// NewMemManager creates a MemManager. A nil now uses time.Now.
func NewMemManager(settings Settings, now func() time.Time) *MemManager {
	if now == nil {
		now = time.Now
	}
	return &MemManager{settings: settings, now: now, deps: map[string]Deployment{}}
}

func (m *MemManager) Launch(_ context.Context, r LaunchRequest) (Deployment, error) {
	ttl := r.TTL
	if ttl <= 0 {
		ttl = m.settings.DefaultTTL()
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Deployment{}, err
	}
	now := m.now()
	exp := now.Add(ttl)
	d := Deployment{
		ID: hex.EncodeToString(b[:]), Repo: r.Repo, Hash: r.Hash,
		Status: StatusQueued, ExpiresAt: &exp, CreatedAt: now,
	}
	m.mu.Lock()
	m.deps[d.ID] = d
	m.mu.Unlock()
	return d, nil
}

func (m *MemManager) Get(_ context.Context, id string) (Deployment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deps[id]
	if !ok {
		return Deployment{}, ErrNotFound
	}
	return d, nil
}

func (m *MemManager) Stop(_ context.Context, id string) (Deployment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deps[id]
	if !ok {
		return Deployment{}, ErrNotFound
	}
	d.Status = StatusStopped
	m.deps[id] = d
	return d, nil
}

// Restart launches the same repo and hash again if the original is expired,
// stopped or failed.
func (m *MemManager) Restart(ctx context.Context, id, credentials string, ttl time.Duration) (Deployment, error) {
	old, err := m.Get(ctx, id)
	if err != nil {
		return Deployment{}, err
	}
	switch old.Status {
	case StatusExpired, StatusStopped, StatusFailed:
	default:
		return Deployment{}, ErrConflict
	}
	return m.Launch(ctx, LaunchRequest{Repo: old.Repo, Credentials: credentials, Hash: old.Hash, TTL: ttl})
}

// SetStatus changes the status of a deployment (for tests and simulation).
func (m *MemManager) SetStatus(id string, s Status) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deps[id]
	if !ok {
		return ErrNotFound
	}
	d.Status = s
	m.deps[id] = d
	return nil
}
