package expiry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrOutsideRoot means a path is not a direct, non-symlink child of the
// workspace root.
var ErrOutsideRoot = errors.New("path is not a direct child of the workspace root")

// WorkspaceInventory lists and removes workspace directories, which are the
// direct subdirectories of Root, named by deployment id.
type WorkspaceInventory struct{ Root string }

// List returns the direct child directories of the root. Symlinks and files
// are ignored. CreatedAt is the directory modification time (birth time is
// not portable); this only makes resources look younger, never older.
func (w WorkspaceInventory) List(context.Context) ([]Resource, error) {
	root, err := filepath.Abs(w.Root)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []Resource
	for _, e := range entries {
		if !e.IsDir() { // false for symlinks
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, Resource{Kind: KindWorkspace, ID: filepath.Join(root, e.Name()),
			DeploymentID: e.Name(), CreatedAt: info.ModTime()})
	}
	return out, nil
}

// Remove deletes a workspace directory. The path must be directly under the
// root, must not be a symlink, and must resolve to a location still directly
// under the resolved root.
func (w WorkspaceInventory) Remove(_ context.Context, r Resource) error {
	if r.Kind != KindWorkspace {
		return fmt.Errorf("not a workspace: %q", r.Kind)
	}
	root, err := filepath.Abs(w.Root)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	p := r.ID
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return fmt.Errorf("%w: %q", ErrOutsideRoot, p)
	}
	// The parent may be reached through a symlinked root; compare resolved parents.
	parent, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return err
	}
	name := filepath.Base(p)
	if parent != root || name == "." || name == ".." || name == string(filepath.Separator) {
		return fmt.Errorf("%w: %q", ErrOutsideRoot, p)
	}
	target := filepath.Join(root, name)
	fi, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%w: %q is not a plain directory", ErrOutsideRoot, p)
	}
	return os.RemoveAll(target)
}
