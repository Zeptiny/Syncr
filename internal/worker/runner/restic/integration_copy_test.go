//go:build integration

package restic

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
)

const itSourcePassword = "integration-source-password"

// copyFrom runs a copy from src into the harness's repository and returns
// its output and warnings.
func (h *harness) copyFrom(src *syncrv1.ResticRepository, mutate ...func(*syncrv1.ResticCopy)) (*syncrv1.ResticCopyOutput, []string) {
	h.t.Helper()
	op := &syncrv1.ResticCopy{Repository: h.repo(itPassword), FromRepository: src}
	for _, m := range mutate {
		m(op)
	}
	res, _ := h.mustRun(func(s *syncrv1.JobSpec) { s.Operation = &syncrv1.JobSpec_ResticCopy{ResticCopy: op} })
	return res.Output.GetResticCopy(), res.Warnings
}

// chunkerPolynomial reads the chunker polynomial of the repository in dir.
func (h *harness) chunkerPolynomial(dir, password string) string {
	h.t.Helper()
	cmd := exec.Command(h.cfg.ResticPath, "-r", dir, "--no-cache", "--no-lock", "cat", "config")
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+password)
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("cat config of %s: %v", dir, err)
	}
	var cfg struct {
		Polynomial string `json:"chunker_polynomial"`
	}
	if err := json.Unmarshal(out, &cfg); err != nil || cfg.Polynomial == "" {
		h.t.Fatalf("config of %s = %s, %v", dir, out, err)
	}
	return cfg.Polynomial
}

// holdLockOn starts a restic that locks the repository in dir (as
// holdLock does) and returns once its lock file is there.
func (h *harness) holdLockOn(dir, password string) *exec.Cmd {
	h.t.Helper()
	cmd := exec.Command(h.cfg.ResticPath, "-r", dir, "--no-cache", "backup", "--stdin", "--stdin-filename=held")
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+password)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if entries, _ := os.ReadDir(filepath.Join(dir, "locks")); len(entries) > 0 {
			return cmd
		}
		if time.Now().After(deadline) {
			h.t.Fatal("the holder did not lock the repository")
		}
	}
}

// TestIntegrationCopy copies between two repositories of a worker with the
// pinned restic: everything, again (all skipped), with a filter and by ID;
// the destination is created with the source's chunker parameters. A wrong
// source password and locks in the source are reported as such.
func TestIntegrationCopy(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	srcDir := h.local("nas")
	src := &syncrv1.ResticRepository{Location: &syncrv1.Location{Path: srcDir}, Password: itSourcePassword}
	h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticInit{ResticInit: &syncrv1.ResticInit{Repository: src}}
	})
	// The destination (on the harness's rclone remote) gets the source's
	// chunker parameters.
	if _, err := h.prober().Init(ctx, itProbeID, h.remotes(), &syncrv1.ProbeResticInit{Repository: h.repo(itPassword), FromRepository: src}); err != nil {
		t.Fatalf("init with chunker parameters: %v", err)
	}
	if a, b := h.chunkerPolynomial(srcDir, itSourcePassword), h.chunkerPolynomial(h.repoDir, itPassword); a != b {
		t.Errorf("chunker polynomials %s and %s differ", a, b)
	}

	backup := func(dir string, tags ...string) string {
		t.Helper()
		data := h.local(dir)
		writeFile(t, filepath.Join(data, "f.bin"), randomBytes(t, 50_000))
		res, _ := h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticBackup{ResticBackup: &syncrv1.ResticBackup{Repository: src, Paths: []string{data}, Host: "nas-01", Tags: tags}}
		})
		return res.Output.GetResticBackup().GetSnapshotId()
	}
	daily := backup("photos", "daily")
	weekly := backup("docs", "weekly")

	out, warnings := h.copyFrom(src)
	if out.GetCopiedCount() != 2 || out.GetSkippedCount() != 0 || len(warnings) != 0 {
		t.Fatalf("first copy = %v, warnings %q", out, warnings)
	}
	dest := h.snapshots(&syncrv1.ResticSnapshots{})
	if len(dest) != 2 {
		t.Fatalf("%d snapshots in the destination, want 2", len(dest))
	}
	for _, c := range out.GetCopied() {
		if !strings.HasPrefix(daily, c.GetSourceSnapshotId()) && !strings.HasPrefix(weekly, c.GetSourceSnapshotId()) {
			t.Errorf("copied %v from an unknown snapshot", c)
		}
		if !slices.ContainsFunc(dest, func(s *syncrv1.ResticSnapshot) bool { return strings.HasPrefix(s.GetId(), c.GetSnapshotId()) }) {
			t.Errorf("copied %v to a snapshot the destination does not list", c)
		}
	}

	if out, _ := h.copyFrom(src); out.GetCopiedCount() != 0 || out.GetSkippedCount() != 2 {
		t.Errorf("second copy = %v, want everything skipped", out)
	}

	backup("photos", "daily")
	if out, _ := h.copyFrom(src, func(op *syncrv1.ResticCopy) { op.Tags = []string{"daily"} }); out.GetCopiedCount() != 1 || out.GetSkippedCount() != 1 {
		t.Errorf("copy of the daily snapshots = %v, want 1 copied and 1 skipped", out)
	}
	if out, _ := h.copyFrom(src, func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{weekly} }); out.GetCopiedCount() != 0 || out.GetSkippedCount() != 1 {
		t.Errorf("copy of one snapshot = %v, want it skipped", out)
	}
	if n := len(h.snapshots(&syncrv1.ResticSnapshots{})); n != 3 {
		t.Errorf("%d snapshots in the destination, want 3", n)
	}

	// A wrong source password.
	_, _, err := h.run(ctx, func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticCopy{ResticCopy: &syncrv1.ResticCopy{
			Repository: h.repo(itPassword), FromRepository: &syncrv1.ResticRepository{Location: src.GetLocation(), Password: "not-the-password"},
		}}
	})
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_WRONG_PASSWORD)

	// A stale exclusive lock in the source (its restic was killed) is
	// removed, and the copy runs again.
	backup("photos", "daily")
	holder := h.exclusiveLock(srcDir, itSourcePassword)
	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait()
	out, warnings = h.copyFrom(src)
	if out.GetCopiedCount() != 1 || !slices.Equal(warnings, []string{"removed 1 stale lock left by an earlier restic run, then ran restic again"}) {
		t.Errorf("copy after a stale lock = %v, warnings %q", out, warnings)
	}

	// A backup running on the source holds a lock that is not exclusive:
	// the copy, which only takes a read lock there, runs beside it.
	h.holdLockOn(srcDir, itSourcePassword)
	if out, warnings := h.copyFrom(src); out.GetSkippedCount() != 4 || len(warnings) != 0 {
		t.Errorf("a copy beside a backup of its source = %v, warnings %q", out, warnings)
	}
}

// TestIntegrationCopyLocked: a live exclusive lock in either repository
// fails the copy with REPOSITORY_LOCKED, naming the repository.
func TestIntegrationCopyLocked(t *testing.T) {
	h := newHarness(t)
	srcDir := h.local("nas")
	src := &syncrv1.ResticRepository{Location: &syncrv1.Location{Path: srcDir}, Password: itSourcePassword}
	h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticInit{ResticInit: &syncrv1.ResticInit{Repository: src}}
	})
	h.init(itPassword)
	for _, tc := range []struct {
		name, dir, password, where string
	}{
		{"source", srcDir, itSourcePassword, "source repository: exclusive lock held by PID"},
		{"destination", h.repoDir, itPassword, "destination repository: exclusive lock held by PID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stop := h.holdExclusiveLock(tc.dir, tc.password)
			defer stop()
			_, _, err := h.run(t.Context(), func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticCopy{ResticCopy: &syncrv1.ResticCopy{Repository: h.repo(itPassword), FromRepository: src}}
			})
			mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
			if !strings.Contains(err.Error(), tc.where) || !strings.Contains(err.Error(), "it is not stale, so the worker left it in place") {
				t.Errorf("error = %q, want it to say %q", err, tc.where)
			}
		})
	}
}

// exclusiveLock starts "restic key passwd" on the repository in dir, which
// holds an exclusive lock while it waits for the new password on its
// standard input (which stays open), and returns once its lock file is
// there.
func (h *harness) exclusiveLock(dir, password string) *exec.Cmd {
	h.t.Helper()
	cmd := exec.Command(h.cfg.ResticPath, "-r", dir, "--no-cache", "key", "passwd")
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+password)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		h.t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if entries, _ := os.ReadDir(filepath.Join(dir, "locks")); len(entries) > 0 {
			return cmd
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("restic key passwd did not lock %s", dir)
		}
	}
}

// holdExclusiveLock is exclusiveLock with a function that ends the holder
// and removes the lock it leaves.
func (h *harness) holdExclusiveLock(dir, password string) func() {
	h.t.Helper()
	cmd := h.exclusiveLock(dir, password)
	return func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		unlock := exec.Command(h.cfg.ResticPath, "-r", dir, "--no-cache", "unlock", "--remove-all")
		unlock.Env = append(os.Environ(), "RESTIC_PASSWORD="+password)
		if out, err := unlock.CombinedOutput(); err != nil {
			h.t.Errorf("unlock %s: %v\n%s", dir, err, out)
		}
	}
}
