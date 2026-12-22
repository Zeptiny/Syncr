//go:build linux

package filelock

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// TestReleaseWithACopiedDescriptor: a released lock is free at once even
// while a copy of its descriptor is open, as in a child process that was
// forked but has not executed its program yet.
func TestReleaseWithACopiedDescriptor(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".lock")
	release, ok, err := TryLock(path)
	if err != nil || !ok {
		t.Fatalf("TryLock() = %v, %v", ok, err)
	}
	fd, err := syscall.Dup(descriptorOf(t, path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()

	if err := release(); err != nil {
		t.Fatal(err)
	}
	release, ok, err = TryLock(path)
	if err != nil || !ok {
		t.Fatalf("TryLock() after the release = %v, %v; want the lock", ok, err)
	}
	if err := release(); err != nil {
		t.Error(err)
	}
}

// descriptorOf returns this process's descriptor of the open file path.
func descriptorOf(t *testing.T, path string) int {
	t.Helper()
	const dir = "/proc/self/fd"
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil && target == path {
			fd, err := strconv.Atoi(e.Name())
			if err != nil {
				t.Fatal(err)
			}
			return fd
		}
	}
	t.Fatalf("no descriptor of %s", path)
	return -1
}
