//go:build integration

package restic

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
)

// holdLock starts a restic outside the runners that locks the harness's
// repository (restic backup --stdin, waiting for its standard input, which
// stays open) and returns once its lock file is there.
func (h *harness) holdLock(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(h.cfg.ResticPath, "-r", h.repoDir, "--no-cache", "backup", "--stdin", "--stdin-filename=held")
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+itPassword)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	waitForLock(t, h.repoDir)
	return cmd
}

// lockFileName is the name of a lock file restic finished writing: its
// storage ID. restic's local backend first writes a temporary file (the
// name, "-tmp-" and a number) and then renames it, so a restic killed
// before the rename leaves no lock, only that file.
var lockFileName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// waitForLock returns once the repository in dir holds a lock file that
// restic finished writing.
func waitForLock(t testing.TB, dir string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		entries, _ := os.ReadDir(filepath.Join(dir, "locks"))
		if slices.ContainsFunc(entries, func(e os.DirEntry) bool { return lockFileName.MatchString(e.Name()) }) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("restic did not lock %s", dir)
		}
	}
}

// locks lists the lock files of the harness's repository.
func (h *harness) locks(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(h.repoDir, "locks"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func (h *harness) prune() func(*syncrv1.JobSpec) {
	return func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticPrune{ResticPrune: &syncrv1.ResticPrune{Repository: h.repo(itPassword)}}
	}
}

// TestIntegrationStaleLockRetry: a lock left by a restic that was killed on
// this host is stale, so a job removes it with restic unlock and runs
// again; a lock of a restic that still runs stays, and the job fails with
// REPOSITORY_LOCKED, naming that restic. So does the lock of the killed
// restic when the worker's user is another one: restic would call it
// stale, but the worker cannot tell (restic cat lock gives its host and
// user).
func TestIntegrationStaleLockRetry(t *testing.T) {
	t.Run("stale", func(t *testing.T) {
		h := newHarness(t)
		h.init(itPassword)
		src := h.local("data")
		writeFile(t, filepath.Join(src, "a.txt"), randomBytes(t, 100_000))
		h.backup(&syncrv1.ResticBackup{Paths: []string{src}})

		holder := h.holdLock(t)
		if err := holder.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = holder.Wait()
		if n := len(h.locks(t)); n != 1 {
			t.Fatalf("%d locks after the holder was killed, want its stale one", n)
		}

		res, _ := h.mustRun(h.prune())
		if !slices.Equal(res.Warnings, []string{"removed 1 stale lock left by an earlier restic run, then ran restic again"}) {
			t.Errorf("warnings = %q", res.Warnings)
		}
		if got := h.locks(t); len(got) != 0 {
			t.Errorf("locks after the prune = %q", got)
		}
		// A forget of a snapshot meets no lock: no warning.
		snaps := h.snapshots(&syncrv1.ResticSnapshots{})
		res, _ = h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
				Repository: h.repo(itPassword), SnapshotIds: []string{snaps[0].GetId()},
			}}
		})
		if len(res.Warnings) != 0 {
			t.Errorf("warnings without a lock = %q", res.Warnings)
		}
	})

	t.Run("live", func(t *testing.T) {
		h := newHarness(t)
		h.init(itPassword)
		holder := h.holdLock(t)
		held := h.locks(t)

		res, _, err := h.run(t.Context(), h.prune())
		mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
		for _, want := range []string{
			fmt.Sprintf("lock held by PID %d on ", holder.Process.Pid), ", created ", ", storage ID " + held[0][:8],
			"it is not stale, so the worker left it in place",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to say %q", err, want)
			}
		}
		if strings.Contains(err.Error(), "\n") || len(res.Warnings) != 0 {
			t.Errorf("error = %q, warnings %q", err, res.Warnings)
		}
		if got := h.locks(t); !slices.Equal(got, held) {
			t.Errorf("locks = %q, want the live one %q", got, held)
		}
	})

	t.Run("another local user", func(t *testing.T) {
		host, user := localIdentity()
		if host == "" || user == "" {
			t.Skip("no host or user name")
		}
		// The worker takes itself for another user of this host: the lock
		// of the killed restic, made a moment ago by the user who runs the
		// test, is then another local user's recent lock.
		h := newHarnessWith(t, func(_ *harness, cfg *Config) {
			cfg.whoami = func() (string, string) { return host, user + "-other" }
		})
		h.init(itPassword)
		holder := h.holdLock(t)
		if err := holder.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = holder.Wait()
		held := h.locks(t)
		if len(held) != 1 {
			t.Fatalf("locks after the holder was killed = %q, want its stale one", held)
		}

		res, _, err := h.run(t.Context(), h.prune())
		mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
		for _, want := range []string{
			fmt.Sprintf("lock held by PID %d on %s (user %s)", holder.Process.Pid, host, user),
			fmt.Sprintf("; lock %s was made on this worker's machine by user %s less than 30 minutes ago, "+
				"and the worker cannot check that user's restic process, so the worker left the locks in place", held[0][:8], user),
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to say %q", err, want)
			}
		}
		if strings.Contains(err.Error(), "\n") || len(res.Warnings) != 0 {
			t.Errorf("error = %q, warnings %q", err, res.Warnings)
		}
		if got := h.locks(t); !slices.Equal(got, held) {
			t.Errorf("locks = %q, want the one left in place %q", got, held)
		}

		// Nor does a deletion of the data remove that lock and go on: every
		// file stays.
		cfg, err := h.prober().Config(t.Context(), itProbeID, h.remotes(), &syncrv1.ProbeResticConfig{Repository: h.repo(itPassword)})
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = h.deleteData(h.repo(itPassword), cfg.GetId(), false)
		mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
		if !strings.Contains(err.Error(), fmt.Sprintf("lock %s was made on this worker's machine by user %s", held[0][:8], user)) {
			t.Errorf("deletion: %v", err)
		}
		if got := h.locks(t); !slices.Equal(got, held) {
			t.Errorf("locks after the deletion = %q, want %q", got, held)
		}
		for _, name := range resticLayout() {
			if _, err := os.Stat(filepath.Join(h.repoDir, name)); err != nil {
				t.Errorf("after the refused deletion: %v", err)
			}
		}
	})
}

// TestIntegrationPruneNeedsIndexRepair: a pack file whose size differs
// from its index entry stops a prune (and a forget with prune, after it
// removed its snapshots) with INDEX_REPAIR_NEEDED; restic repair index
// rebuilds the index, after which prune no longer stops there (the pack
// was damaged, so its data is missing from the index now).
func TestIntegrationPruneNeedsIndexRepair(t *testing.T) {
	h := newHarness(t)
	h.init(itPassword)
	src := h.local("data")
	writeFile(t, filepath.Join(src, "a.bin"), randomBytes(t, 300_000))
	first, _ := h.backup(&syncrv1.ResticBackup{Paths: []string{src}})
	writeFile(t, filepath.Join(src, "b.bin"), randomBytes(t, 300_000))
	h.backup(&syncrv1.ResticBackup{Paths: []string{src}})

	// Lengthen the largest pack, as an upload that went wrong would.
	var pack string
	var size int64
	err := filepath.WalkDir(filepath.Join(h.repoDir, "data"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if info, err := d.Info(); err == nil && info.Size() > size {
			pack, size = p, info.Size()
		}
		return nil
	})
	if err != nil || pack == "" {
		t.Fatalf("no pack file: %v", err)
	}
	if err := os.Chmod(pack, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(pack, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("junkjunk"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	_, _, err = h.run(t.Context(), h.prune())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED)
	if want := fmt.Sprintf("pack size does not match calculated size from index (pack %s: calculated size %d does not match real size %d)",
		filepath.Base(pack)[:8], size, size+8); !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to say %q", err, want)
	}

	firstID := first.Output.GetResticBackup().GetSnapshotId()
	res, _, err := h.run(t.Context(), func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
			Repository: h.repo(itPassword), SnapshotIds: []string{firstID}, Prune: true,
		}}
	})
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED)
	if n := len(h.snapshots(&syncrv1.ResticSnapshots{})); n != 1 {
		t.Errorf("%d snapshots after the forget whose prune stopped, want 1", n)
	}
	// The forget was done: the failed job keeps what it removed.
	if got := res.Output.GetResticForgetSnapshots().GetRemovedSnapshotIds(); !res.Kept || !slices.Equal(got, []string{firstID}) {
		t.Errorf("output of the forget whose prune stopped = %v, kept %v", res.Output, res.Kept)
	}

	h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndex{Repository: h.repo(itPassword)}}
	})
	_, _, err = h.run(t.Context(), h.prune())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED)
	if !strings.Contains(err.Error(), "index is not complete") {
		t.Errorf("prune after the repair = %q, want restic's missing data", err)
	}
}
