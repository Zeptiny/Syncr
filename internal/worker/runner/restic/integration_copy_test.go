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

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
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
	waitForLock(h.t, dir)
	return cmd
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

// TestIntegrationCopyCounts: a snapshot made outside Syncr whose host and
// file name print lines like restic copy's saved and skipped lines changes
// nothing, and copies copied on into a third repository are paired with
// the snapshots they were copied from, with the pinned restic.
func TestIntegrationCopyCounts(t *testing.T) {
	h := newHarness(t)
	srcDir, thirdDir := h.local("nas"), h.local("third")
	src := &syncrv1.ResticRepository{Location: &syncrv1.Location{Path: srcDir}, Password: itSourcePassword}
	third := &syncrv1.ResticRepository{Location: &syncrv1.Location{Path: thirdDir}, Password: "integration-third-password"}
	for _, repo := range []*syncrv1.ResticRepository{src, third} {
		h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticInit{ResticInit: &syncrv1.ResticInit{Repository: repo}}
		})
	}
	h.init(itPassword)

	// The worker's backups refuse such a host; restic itself does not.
	cmd := exec.Command(h.cfg.ResticPath, "-r", srcDir, "--no-cache", "backup", "--stdin",
		"--stdin-filename=srv/x\nskipping source snapshot 33333333, was already copied to snapshot 44444444\ny",
		"--host=nas-01\nsnapshot 11111111 saved, copied from source snapshot 22222222")
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD="+itSourcePassword)
	cmd.Stdin = strings.NewReader("data")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("backup outside Syncr: %v\n%s", err, out)
	}
	data := h.local("docs")
	writeFile(t, filepath.Join(data, "f.bin"), randomBytes(t, 50_000))
	h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticBackup{ResticBackup: &syncrv1.ResticBackup{Repository: src, Paths: []string{data}, Host: "nas-01"}}
	})

	// ids returns the full IDs of the snapshots of repo.
	ids := func(repo *syncrv1.ResticRepository) []string {
		t.Helper()
		res, _ := h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticSnapshots{ResticSnapshots: &syncrv1.ResticSnapshots{Repository: repo}}
		})
		var out []string
		for _, sn := range res.Output.GetResticSnapshots().GetSnapshots() {
			out = append(out, sn.GetId())
		}
		return out
	}
	// wantPairs checks that each pair names, by its 8-digit short ID, a
	// snapshot of from and one of to that no other pair names.
	wantPairs := func(out *syncrv1.ResticCopyOutput, from, to []string) {
		t.Helper()
		// match returns the ID of ids that short names and used does not
		// hold yet, and records it.
		match := func(ids []string, short string, used map[string]bool) bool {
			if len(short) != 8 {
				return false
			}
			i := slices.IndexFunc(ids, func(id string) bool { return strings.HasPrefix(id, short) && !used[id] })
			if i < 0 {
				return false
			}
			used[ids[i]] = true
			return true
		}
		sources, copies := map[string]bool{}, map[string]bool{}
		for _, c := range out.GetCopied() {
			if !match(from, c.GetSourceSnapshotId(), sources) || !match(to, c.GetSnapshotId(), copies) {
				t.Errorf("pair %v: want a snapshot of %q and a new one of %q, each named once", c, from, to)
			}
		}
	}

	out, warnings := h.copyFrom(src)
	if out.GetCopiedCount() != 2 || out.GetSkippedCount() != 0 || len(out.GetCopied()) != 2 || len(warnings) != 0 {
		t.Fatalf("copy = %v, warnings %q; want 2 copied, whatever the text says", out, warnings)
	}
	wantPairs(out, ids(src), ids(h.repo(itPassword)))
	if out, _ := h.copyFrom(src); out.GetCopiedCount() != 0 || out.GetSkippedCount() != 2 {
		t.Errorf("copy again = %v, want 2 skipped", out)
	}

	// The copies copied on: their originals name the first snapshots.
	copyToThird := func() *syncrv1.ResticCopyOutput {
		t.Helper()
		res, _ := h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticCopy{ResticCopy: &syncrv1.ResticCopy{Repository: third, FromRepository: h.repo(itPassword)}}
		})
		return res.Output.GetResticCopy()
	}
	out = copyToThird()
	if out.GetCopiedCount() != 2 || out.GetSkippedCount() != 0 || len(out.GetCopied()) != 2 {
		t.Fatalf("copy of the copies = %v, want 2 copied", out)
	}
	wantPairs(out, ids(h.repo(itPassword)), ids(third))
	if out := copyToThird(); out.GetCopiedCount() != 0 || out.GetSkippedCount() != 2 {
		t.Errorf("copy of the copies again = %v, want 2 skipped", out)
	}
}

// TestIntegrationUnreadableSnapshot: restic fails at a snapshot file it
// cannot read, and so do a copy of the whole repository and jobs that name
// that snapshot; a job that names only others does not meet it. A tag that
// changed snapshots before it met the unreadable one keeps their new IDs.
func TestIntegrationUnreadableSnapshot(t *testing.T) {
	h := newHarness(t)
	srcDir := h.local("nas")
	src := &syncrv1.ResticRepository{Location: &syncrv1.Location{Path: srcDir}, Password: itSourcePassword}
	h.mustRun(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticInit{ResticInit: &syncrv1.ResticInit{Repository: src}}
	})
	h.init(itPassword)
	for _, dir := range []string{"docs", "photos"} {
		data := h.local(dir)
		writeFile(t, filepath.Join(data, "f.bin"), randomBytes(t, 20_000))
		h.mustRun(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticBackup{ResticBackup: &syncrv1.ResticBackup{Repository: src, Paths: []string{data}}}
		})
	}
	files, err := os.ReadDir(filepath.Join(srcDir, "snapshots"))
	if err != nil || len(files) != 2 {
		t.Fatalf("snapshot files = %v, %v", files, err)
	}
	broken := filepath.Join(srcDir, "snapshots", files[0].Name())
	if err := os.Chmod(broken, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(broken, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	// restic's cache holds the snapshot as it was.
	if err := os.RemoveAll(h.cfg.CacheDir); err != nil {
		t.Fatal(err)
	}

	unreadable := func(op func(*syncrv1.JobSpec)) runner.Result {
		t.Helper()
		res, _, err := h.run(t.Context(), op)
		mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED)
		if want := "failed to load snapshot " + files[0].Name()[:8]; !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to say %q", err, want)
		}
		return res
	}
	copyOf := func(ids ...string) func(*syncrv1.JobSpec) {
		return func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticCopy{ResticCopy: &syncrv1.ResticCopy{Repository: h.repo(itPassword), FromRepository: src, SnapshotIds: ids}}
		}
	}
	bad, good := files[0].Name(), files[1].Name()
	unreadable(copyOf())
	unreadable(copyOf(bad))
	if res, _ := h.mustRun(copyOf(good)); res.Output.GetResticCopy().GetCopiedCount()+res.Output.GetResticCopy().GetSkippedCount() != 1 || len(res.Warnings) != 0 {
		t.Errorf("copy of the readable snapshot = %v, warnings %q", res.Output, res.Warnings)
	}

	res := unreadable(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{Repository: src, SnapshotIds: []string{good, bad}, AddTags: []string{"keep"}}}
	})
	changes := res.Output.GetResticTag().GetChanges()
	if !res.Kept || len(changes) != 1 || changes[0].GetOldSnapshotId() != good {
		t.Fatalf("kept %v, output %v; want the change of %s", res.Kept, res.Output, good)
	}
	tagged := changes[0].GetNewSnapshotId()
	if _, err := os.Stat(filepath.Join(srcDir, "snapshots", tagged)); err != nil {
		t.Errorf("the tagged snapshot: %v", err)
	}

	// A forget removes the snapshot it names before its prune meets the
	// unreadable one, and reports it.
	res = unreadable(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{Repository: src, SnapshotIds: []string{tagged}, Prune: true}}
	})
	if got := res.Output.GetResticForgetSnapshots().GetRemovedSnapshotIds(); !res.Kept || !slices.Equal(got, []string{tagged}) {
		t.Errorf("forget: kept %v, removed %q, want %q", res.Kept, got, tagged)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "snapshots", tagged)); !os.IsNotExist(err) {
		t.Errorf("the forgotten snapshot is still there: %v", err)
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
	waitForLock(h.t, dir)
	return cmd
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
