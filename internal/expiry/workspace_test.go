package expiry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceInventoryListsOnlyDirectChildren(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "a", "nested"), 0o755)
	os.MkdirAll(filepath.Join(root, "b"), 0o755)
	os.WriteFile(filepath.Join(root, "file"), nil, 0o644)
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(root, "link"))
	got, err := WorkspaceInventory{Root: root}.List(context.Background())
	if err != nil || len(got) != 2 {
		t.Fatalf("err=%v got=%v", err, got)
	}
	for _, r := range got {
		if r.Kind != KindWorkspace || r.ID != filepath.Join(root, r.DeploymentID) || r.CreatedAt.IsZero() {
			t.Fatalf("bad resource %+v", r)
		}
	}
}

func TestWorkspaceRemoveRejectsOutsideRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "keep"), nil, 0o644)
	os.MkdirAll(filepath.Join(root, "a", "nested"), 0o755)
	os.Symlink(outside, filepath.Join(root, "link"))
	os.Symlink(outside, filepath.Join(root, "linkdir"))
	inv := WorkspaceInventory{Root: root}
	ctx := context.Background()
	for _, p := range []string{
		outside,
		root,
		filepath.Join(root, "a", "nested"),
		filepath.Join(root, "..", filepath.Base(outside)),
		filepath.Join(root, "a", "..", "..", "x"),
		filepath.Join(root, "link"),
		filepath.Join(root, "link", "keep"),
		"relative",
		"",
	} {
		err := inv.Remove(ctx, Resource{Kind: KindWorkspace, ID: p})
		if err == nil {
			t.Errorf("Remove(%q) succeeded", p)
		}
	}
	if err := inv.Remove(ctx, Resource{Kind: KindContainer, ID: filepath.Join(root, "a")}); err == nil {
		t.Error("wrong kind accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatal("outside file removed")
	}
	if _, err := os.Stat(filepath.Join(root, "a", "nested")); err != nil {
		t.Fatal("nested removed")
	}
	// A valid direct child is removed.
	if err := inv.Remove(ctx, Resource{Kind: KindWorkspace, ID: filepath.Join(root, "a")}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("not removed")
	}
}
