package localfs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestPlace: a place records where a path led, and Check fails with
// ErrMoved once a link on it leads elsewhere, also when only a link before
// the last component changed; a change below the path is no move.
func TestPlace(t *testing.T) {
	t.Parallel()
	base := realTempDir(t)
	mkdirs(t, filepath.Join(base, "a", "sub"), filepath.Join(base, "b", "sub"))
	link := filepath.Join(base, "link")
	symlink(t, filepath.Join(base, "a"), link)

	for _, tt := range []struct{ path, target string }{
		{filepath.Join(link, "x", ".."), filepath.Join(base, "a")},
		{filepath.Join(link, "sub"), filepath.Join(base, "a", "sub")},
		{filepath.Join(link, "new", "file"), filepath.Join(base, "a", "new", "file")},
		{filepath.Join(base, "a"), filepath.Join(base, "a")},
	} {
		p, err := Locate(tt.path)
		if err != nil || p.Path != filepath.Clean(tt.path) || p.Target != tt.target {
			t.Errorf("Locate(%s) = %+v, %v; want target %s", tt.path, p, err, tt.target)
			continue
		}
		if err := p.Check(); err != nil {
			t.Errorf("Check(%s) = %v", tt.path, err)
		}
	}
	for _, path := range []string{"", "relative"} {
		if _, err := Locate(path); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("Locate(%q) = %v", path, err)
		}
	}

	sub, err := Locate(filepath.Join(link, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	mkdirs(t, filepath.Join(base, "a", "sub", "added"))
	if err := sub.Check(); err != nil {
		t.Errorf("after a change below the path: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(base, "b"), link)
	var pe *PathError
	if err := sub.Check(); !errors.Is(err, ErrMoved) || !errors.As(err, &pe) || pe.Path != sub.Path {
		t.Errorf("after the link changed: %v", err)
	}
}

// TestIsLink: only the last component of a path counts.
func TestIsLink(t *testing.T) {
	t.Parallel()
	base := realTempDir(t)
	mkdirs(t, filepath.Join(base, "dir", "sub"))
	link := filepath.Join(base, "link")
	symlink(t, filepath.Join(base, "dir"), link)
	for path, want := range map[string]bool{
		link:                        true,
		filepath.Join(link, "sub"):  false,
		filepath.Join(base, "dir"):  false,
		filepath.Join(base, "none"): false,
	} {
		if got := IsLink(path); got != want {
			t.Errorf("IsLink(%s) = %v, want %v", path, got, want)
		}
	}
}

// TestHolds: the first folder that a folder holds, as written or through a
// link, but not the folder itself.
func TestHolds(t *testing.T) {
	t.Parallel()
	base := realTempDir(t)
	data, other := filepath.Join(base, "var", "syncr"), filepath.Join(base, "other")
	mkdirs(t, data, other)
	link := filepath.Join(base, "link")
	symlink(t, filepath.Join(base, "var"), link)
	inner := []string{filepath.Join(base, "none"), data}
	for outer, want := range map[string]string{
		filepath.Join(base, "var"): data,
		link:                       data,
		data:                       "",
		other:                      "",
	} {
		if got, err := Holds(outer, inner); err != nil || got != want {
			t.Errorf("Holds(%s) = %q, %v; want %q", outer, got, err, want)
		}
	}
}
