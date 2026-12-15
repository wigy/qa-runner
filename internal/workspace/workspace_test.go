package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func newMgr(t *testing.T) (*Manager, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "ws")
	m, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	return m, m.root
}

func TestCreateLayoutAndPerms(t *testing.T) {
	m, root := newMgr(t)
	ws, err := m.Create("abc")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, got, want string }{
		{"dir", ws.Dir, filepath.Join(root, "abc")},
		{"src", ws.SourceDir, filepath.Join(root, "abc", "src")},
		{"secrets", ws.SecretsDir, filepath.Join(root, "abc", "secrets")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("path = %s, want %s", tc.got, tc.want)
			}
			fi, err := os.Stat(tc.got)
			if err != nil || !fi.IsDir() {
				t.Fatalf("not a directory: %v", err)
			}
			if fi.Mode().Perm() != 0o700 {
				t.Fatalf("mode = %o", fi.Mode().Perm())
			}
		})
	}
	if ws.ID != "abc" {
		t.Fatalf("ID = %q", ws.ID)
	}
}

func TestCreateInvalidID(t *testing.T) {
	m, root := newMgr(t)
	bad := []string{"", ".", "..", "a/b", "../x", "-x", "a/../b", "/abs", ".hidden", "a b", strings.Repeat("a", 129)}
	for _, id := range bad {
		t.Run(id, func(t *testing.T) {
			if _, err := m.Create(id); !errors.Is(err, ErrInvalidID) {
				t.Fatalf("err = %v, want ErrInvalidID", err)
			}
		})
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Fatalf("root not empty: %v", entries)
	}
	if entries, _ := os.ReadDir(filepath.Dir(root)); len(entries) != 1 {
		t.Fatalf("created something outside root: %v", entries)
	}
}

func TestCreateTwiceFails(t *testing.T) {
	m, _ := newMgr(t)
	if _, err := m.Create("abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create("abc"); !errors.Is(err, ErrExists) {
		t.Fatalf("err = %v, want ErrExists", err)
	}
}

func TestRemoveDeletesReadOnlyTree(t *testing.T) {
	m, _ := newMgr(t)
	ws, _ := m.Create("abc")
	ro := filepath.Join(ws.SourceDir, "objects")
	if err := os.Mkdir(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(ro, "obj")
	if err := os.WriteFile(f, []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove("abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(ws.Dir); !os.IsNotExist(err) {
		t.Fatalf("dir still exists: %v", err)
	}
}

func TestRemoveIdempotent(t *testing.T) {
	m, _ := newMgr(t)
	for i := 0; i < 2; i++ {
		if err := m.Remove("missing"); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Remove("../x"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("err = %v, want ErrInvalidID", err)
	}
}

func TestRemoveSymlinkDoesNotFollow(t *testing.T) {
	m, root := newMgr(t)
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "evil")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove("evil"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatalf("link still exists: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("outside file gone: %v", err)
	}
}

func TestList(t *testing.T) {
	m, _ := newMgr(t)
	if ids, err := m.List(); err != nil || len(ids) != 0 {
		t.Fatalf("empty list = %v, %v", ids, err)
	}
	for _, id := range []string{"a", "b", "c"} {
		if _, err := m.Create(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Remove("b"); err != nil {
		t.Fatal(err)
	}
	ids, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(ids)
	if want := []string{"a", "c"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("List = %v, want %v", ids, want)
	}
}
