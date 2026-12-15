// Package workspace manages the per-deployment directories that hold
// checked-out source and temporary credential files.
package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

var (
	// ErrInvalidID is returned for deployment IDs that are not safe path components.
	ErrInvalidID = errors.New("workspace: invalid deployment id")
	// ErrExists is returned by Create when the workspace directory already exists.
	ErrExists = errors.New("workspace: already exists")
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Manager creates and removes workspaces under a root directory.
type Manager struct{ root string }

// Workspace describes the directories of one deployment.
type Workspace struct {
	ID         string
	Dir        string
	SourceDir  string
	SecretsDir string
}

// New returns a Manager rooted at root, creating it (mode 0700) if needed.
func New(root string) (*Manager, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("workspace: resolve root: %w", err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("workspace: create root: %w", err)
	}
	return &Manager{root: abs}, nil
}

func validID(id string) bool {
	return id != "." && id != ".." && idPattern.MatchString(id)
}

// path returns the workspace directory for id, ensuring it is a direct child of root.
func (m *Manager) path(id string) (string, error) {
	if !validID(id) {
		return "", ErrInvalidID
	}
	p := filepath.Join(m.root, id)
	if filepath.Dir(filepath.Clean(p)) != m.root {
		return "", ErrInvalidID
	}
	return p, nil
}

// Create makes a fresh workspace. It fails with ErrExists if one is present.
func (m *Manager) Create(deploymentID string) (*Workspace, error) {
	dir, err := m.path(deploymentID)
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, ErrExists
		}
		return nil, fmt.Errorf("workspace: create %s: %w", deploymentID, err)
	}
	ws := &Workspace{
		ID:         deploymentID,
		Dir:        dir,
		SourceDir:  filepath.Join(dir, "src"),
		SecretsDir: filepath.Join(dir, "secrets"),
	}
	for _, d := range []string{ws.SourceDir, ws.SecretsDir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			os.RemoveAll(dir)
			return nil, fmt.Errorf("workspace: create %s: %w", d, err)
		}
	}
	return ws, nil
}

// Remove deletes the workspace tree. A missing workspace is not an error.
// A symlink entry is removed without following it.
func (m *Manager) Remove(deploymentID string) error {
	dir, err := m.path(deploymentID)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("workspace: stat %s: %w", deploymentID, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("workspace: remove %s: %w", deploymentID, err)
		}
		return nil
	}
	// Read-only directories (e.g. git objects) block deletion; make them writable.
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("workspace: remove %s: %w", deploymentID, err)
	}
	return nil
}

// List returns the IDs of existing workspaces.
func (m *Manager) List() ([]string, error) {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return nil, fmt.Errorf("workspace: list: %w", err)
	}
	ids := []string{}
	for _, e := range entries {
		if validID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}
