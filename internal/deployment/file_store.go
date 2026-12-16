package deployment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	fileStoreVersion = 1
	storeFileName    = "deployments.json"
	// DefaultRetention is how long terminal records are kept.
	DefaultRetention = 7 * 24 * time.Hour
)

type fileFormat struct {
	Version     int           `json:"version"`
	Deployments []*Deployment `json:"deployments"`
}

// FileStoreOptions configure a FileStore.
type FileStoreOptions struct {
	// Retention is how long terminal records are kept; 0 means DefaultRetention.
	// It must be well above Shipwerk's poll interval.
	Retention time.Duration
	Now       func() time.Time // defaults to time.Now
}

// FileStore is a Store persisted as one JSON file, rewritten atomically on
// every mutation. Records are held in memory.
type FileStore struct {
	path      string
	retention time.Duration
	now       func() time.Time

	mu   sync.RWMutex
	byID map[string]*Deployment
}

var _ Store = (*FileStore)(nil)

// OpenFileStore opens (or creates) the store in dir. A corrupt file or an
// unknown version is an error. Expired terminal records are purged.
func OpenFileStore(dir string, opts FileStoreOptions) (*FileStore, error) {
	if opts.Retention <= 0 {
		opts.Retention = DefaultRetention
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("deployment store: %w", err)
	}
	s := &FileStore{path: filepath.Join(dir, storeFileName), retention: opts.Retention, now: opts.Now, byID: map[string]*Deployment{}}
	data, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("deployment store: %w", err)
	default:
		var f fileFormat
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, fmt.Errorf("deployment store %s is corrupt: %w", s.path, err)
		}
		if f.Version != fileStoreVersion {
			return nil, fmt.Errorf("deployment store %s has unsupported version %d (want %d)", s.path, f.Version, fileStoreVersion)
		}
		for _, d := range f.Deployments {
			if d == nil || d.ID == "" {
				return nil, fmt.Errorf("deployment store %s is corrupt: record without id", s.path)
			}
			s.byID[d.ID] = d
		}
	}
	if _, err := s.Purge(s.now()); err != nil {
		return nil, err
	}
	return s, nil
}

// Purge removes terminal records older than the retention period and
// returns how many were removed.
func (s *FileStore) Purge(now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := map[string]*Deployment{}
	for id, d := range s.byID {
		if !d.IsTerminal() {
			continue
		}
		at := d.UpdatedAt
		if d.FinishedAt != nil {
			at = *d.FinishedAt
		}
		if now.Sub(at) > s.retention {
			removed[id] = d
		}
	}
	if len(removed) == 0 {
		return 0, nil
	}
	for id := range removed {
		delete(s.byID, id)
	}
	if err := s.persistLocked(); err != nil {
		for id, d := range removed {
			s.byID[id] = d
		}
		return 0, err
	}
	return len(removed), nil
}

func (s *FileStore) Create(_ context.Context, d *Deployment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byID[d.ID]; ok {
		return ErrExists
	}
	s.byID[d.ID] = d.clone()
	if err := s.persistLocked(); err != nil {
		delete(s.byID, d.ID)
		return err
	}
	return nil
}

func (s *FileStore) Get(_ context.Context, id string) (*Deployment, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	return d.clone(), nil
}

func (s *FileStore) Update(_ context.Context, d *Deployment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.byID[d.ID]
	if !ok {
		return ErrNotFound
	}
	s.byID[d.ID] = d.clone()
	if err := s.persistLocked(); err != nil {
		s.byID[d.ID] = old
		return err
	}
	return nil
}

// List returns all deployments ordered by creation time, then id.
func (s *FileStore) List(_ context.Context) ([]*Deployment, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Deployment, 0, len(s.byID))
	for _, d := range s.byID {
		out = append(out, d.clone())
	}
	sortDeployments(out)
	return out, nil
}

func (s *FileStore) CountActive(_ context.Context) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, d := range s.byID {
		if d.IsActive() {
			n++
		}
	}
	return n, nil
}

func sortDeployments(out []*Deployment) {
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
}

// persistLocked writes the file atomically: temp file in the same
// directory, fsync, rename, fsync of the directory.
func (s *FileStore) persistLocked() error {
	list := make([]*Deployment, 0, len(s.byID))
	for _, d := range s.byID {
		list = append(list, d)
	}
	sortDeployments(list)
	data, err := json.MarshalIndent(fileFormat{Version: fileStoreVersion, Deployments: list}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, storeFileName+".tmp-*")
	if err != nil {
		return fmt.Errorf("deployment store: %w", err)
	}
	fail := func(err error) error {
		tmp.Close()
		os.Remove(tmp.Name())
		return fmt.Errorf("deployment store: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fail(err)
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}
