package localfs

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestClaims: jobs share folders, but a folder claimed exclusively (a
// restore's target, a local move's sides) overlaps no other job's folder,
// in either order, as written or through a link; a failed Add changes
// nothing, and Release gives the folders back.
func TestClaims(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	data, docs := filepath.Join(root, "data"), filepath.Join(root, "docs")
	mkdirs(t, filepath.Join(data, "a"), docs)
	link := filepath.Join(docs, "to-a")
	symlink(t, filepath.Join(data, "a"), link)

	var c Claims
	backup := c.Take("restic_backup")
	defer backup.Release()
	if err := backup.Add(data, false); err != nil {
		t.Fatal(err)
	}
	copyJob := c.Take("rclone_transfer")
	if err := copyJob.Add(filepath.Join(data, "a"), false); err != nil {
		t.Errorf("shared folders: %v", err)
	}
	copyJob.Release()
	copyJob.Release() // twice is fine

	restore := c.Take("restic_restore")
	for _, path := range []string{filepath.Join(data, "a", "new"), root, link} {
		err := restore.Add(path, true)
		var ie *InUseError
		if !errors.Is(err, ErrInUse) || !errors.As(err, &ie) || ie.Other != data || ie.OtherKind != "restic_backup" || !ie.Exclusive {
			t.Errorf("Add(%s, exclusive) = %v, want in use by the backup", path, err)
		}
	}
	if err := restore.Add(docs, true); err != nil {
		t.Errorf("a folder beside it: %v", err)
	}
	// The backup now meets the restore's folder.
	err := backup.Add(filepath.Join(docs, "x"), false)
	if !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "restic_restore") || !strings.Contains(err.Error(), "it restores into or moves that folder") {
		t.Errorf("Add beside an exclusive claim = %v", err)
	}
	restore.Release()
	if err := backup.Add(filepath.Join(docs, "x"), false); err != nil {
		t.Errorf("after the release: %v", err)
	}
	if err := restore.Add(docs, false); err == nil {
		t.Error("Add after Release succeeded")
	}
	if err := backup.Add("relative", false); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Add(relative) = %v", err)
	}
}

// TestClaimsLinksOnThePath: a path that goes through a link in a folder
// another job holds exclusively overlaps it, in either order, although
// neither the path nor where it leads lies there: the job could change the
// link. A folder that jobs share does not matter: they never change links.
func TestClaimsLinksOnThePath(t *testing.T) {
	t.Parallel()
	root := realTempDir(t)
	target, other := filepath.Join(root, "target"), filepath.Join(root, "other")
	mkdirs(t, target, other)
	symlink(t, other, filepath.Join(target, "second"))
	symlink(t, filepath.Join("target", "..", "target", "second"), filepath.Join(root, "first"))
	path := filepath.Join(root, "first", "new")
	want := []string{filepath.Join(root, "first"), filepath.Join(target, "second")}
	if got := linksOn(path); !slices.Equal(got, want) {
		t.Errorf("linksOn(%s) = %q, want %q", path, got, want)
	}

	var c Claims
	restore, transfer := c.Take("restic_restore"), c.Take("rclone_transfer")
	if err := restore.Add(target, true); err != nil {
		t.Fatal(err)
	}
	if err := transfer.Add(path, false); !errors.Is(err, ErrInUse) {
		t.Errorf("a path through the restore's target: %v", err)
	}
	restore.Release()
	if err := transfer.Add(path, false); err != nil {
		t.Fatal(err)
	}
	restore = c.Take("restic_restore")
	defer restore.Release()
	if err := restore.Add(target, true); !errors.Is(err, ErrInUse) {
		t.Errorf("a restore into a folder the transfer's path goes through: %v", err)
	}
	if err := restore.Add(target, false); err != nil {
		t.Errorf("shared: %v", err)
	}
}
