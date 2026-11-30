package restic

import (
	"slices"
	"strings"
	"testing"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/localfs"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/scrub"
)

const (
	testSourcePassword = "source-repo-password"
	testSourceSecret   = "source-remote-secret-key"
)

// nasRemote is the remote of a copy's source, with a secret of its own.
func nasRemote() *syncrv1.RemoteDefinition {
	return &syncrv1.RemoteDefinition{
		Alias: "nas", BackendType: "sftp",
		Options: map[string]string{"host": "nas.example", "user": "backup"},
		Secrets: map[string]string{"pass": testSourceSecret},
	}
}

// sourceRepo is a copy's source on remote nas.
func sourceRepo() *syncrv1.ResticRepository {
	return &syncrv1.ResticRepository{Location: &syncrv1.Location{Remote: "nas", Path: "/srv/restic"}, Password: testSourcePassword}
}

// copySpec copies from sourceRepo into remoteRepo; mutate changes the
// operation.
func copySpec(mutate ...func(*syncrv1.ResticCopy)) *syncrv1.JobSpec {
	op := &syncrv1.ResticCopy{Repository: remoteRepo(), FromRepository: sourceRepo()}
	for _, m := range mutate {
		m(op)
	}
	return specWith([]*syncrv1.RemoteDefinition{s3Remote(), nasRemote()}, func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticCopy{ResticCopy: op}
	})
}

// TestCopyArgs: restic copy gets the destination as --repo, the source as
// --from-repo after the verb, the filters, the snapshot IDs after "--",
// --verbose (for the skipped snapshots), both passwords and both remotes.
func TestCopyArgs(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	_, _, err := te.run(copySpec(func(op *syncrv1.ResticCopy) {
		op.Tags, op.Host, op.Paths = []string{"daily", "photos"}, "nas-01", []string{"/srv/photos", `C:\Users\ada`}
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := append(remoteGlobals(true), "--verbose", "copy", "--from-repo=rclone:nas:/srv/restic",
		"--tag=daily", "--tag=photos", "--host=nas-01", "--path=/srv/photos", `--path=C:\Users\ada`)
	if got := te.sup.spec.Args; !slices.Equal(got, want) {
		t.Errorf("args =\n%q\nwant\n%q", got, want)
	}
	env := te.sup.spec.Env
	if env["RESTIC_PASSWORD"] != testPassword || env["RESTIC_FROM_PASSWORD"] != testSourcePassword ||
		env["RCLONE_CONFIG_BK_SECRET_ACCESS_KEY"] != testSecret || env["RCLONE_CONFIG_NAS_PASS"] != testSourceSecret {
		t.Errorf("env = %v", env)
	}

	// Chosen snapshots: after "--", without filters.
	if _, _, err := te.run(copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{testSnapID1} })); err != nil {
		t.Fatal(err)
	}
	if want := append(remoteGlobals(true), "--verbose", "copy", "--from-repo=rclone:nas:/srv/restic", "--", testSnapID1); !slices.Equal(te.sup.spec.Args, want) {
		t.Errorf("args of chosen snapshots =\n%q\nwant\n%q", te.sup.spec.Args, want)
	}

	// Without filters: every snapshot, no "--".
	if _, _, err := te.run(copySpec()); err != nil {
		t.Fatal(err)
	}
	if got := te.sup.spec.Args; slices.Contains(got, "--") || got[len(got)-1] != "--from-repo=rclone:nas:/srv/restic" {
		t.Errorf("args without filters = %q", got)
	}
}

// TestCopyLocalRepositories: local repositories are resolved and claimed;
// rclone is started only for a repository on a remote.
func TestCopyLocalRepositories(t *testing.T) {
	t.Parallel()
	claims := &localfs.Claims{}
	te := newTestEnv(t, func(c *Config) { c.Claims = claims })
	src, dst := te.local("nas"), te.local("offsite")
	spec := specWith(nil, func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticCopy{ResticCopy: &syncrv1.ResticCopy{Repository: localRepo(dst), FromRepository: &syncrv1.ResticRepository{
			Location: &syncrv1.Location{Path: src}, Password: testSourcePassword,
		}}}
	})
	if _, _, err := te.run(spec); err != nil {
		t.Fatal(err)
	}
	want := []string{"--repo=" + dst, "--json", "--verbose", "copy", "--from-repo=" + src}
	if got := te.sup.spec.Args; !slices.Equal(got, want) {
		t.Errorf("args = %q, want %q", got, want)
	}

	// A source another job holds exclusively (a restore into it) is in use.
	held := claims.Take(kindRestore)
	if err := held.Add(src, true); err != nil {
		t.Fatal(err)
	}
	_, _, err := te.run(spec)
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY)
	if !strings.Contains(err.Error(), "source repository") {
		t.Errorf("error = %v, want it to name the source", err)
	}
	held.Release()

	// A source outside the worker's folders is refused.
	spec.GetResticCopy().FromRepository.Location.Path = "/elsewhere/restic"
	_, _, err = te.run(spec)
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED)
	if !strings.Contains(err.Error(), "source repository path") {
		t.Errorf("error = %v, want it to name the source", err)
	}
}

func TestCopyRejectsSpecs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		spec *syncrv1.JobSpec
	}{
		{"no operation", specWith(nil, func(s *syncrv1.JobSpec) { s.Operation = &syncrv1.JobSpec_ResticCopy{} })},
		{"no source", copySpec(func(op *syncrv1.ResticCopy) { op.FromRepository = nil })},
		{"a source without a password", copySpec(func(op *syncrv1.ResticCopy) { op.FromRepository.Password = "" })},
		{"a source on an undefined remote", copySpec(func(op *syncrv1.ResticCopy) { op.FromRepository.Location.Remote = "other" })},
		{"a short snapshot ID", copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{"948693b6"} })},
		{"a duplicate snapshot ID", copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{testSnapID1, testSnapID1} })},
		{"a tag with a comma", copySpec(func(op *syncrv1.ResticCopy) { op.Tags = []string{"a,b"} })},
		{"a host with a line break", copySpec(func(op *syncrv1.ResticCopy) { op.Host = "a\nb" })},
		{"an empty path", copySpec(func(op *syncrv1.ResticCopy) { op.Paths = []string{""} })},
		{"too many paths", copySpec(func(op *syncrv1.ResticCopy) { op.Paths = slices.Repeat([]string{"/a"}, 101) })},
		{"snapshots and a filter", copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds, op.Host = []string{testSnapID1}, "nas-01" })},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := newTestEnv(t)
			_, _, err := te.run(tc.spec)
			mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC)
			if te.sup.called != 0 {
				t.Error("restic ran")
			}
			if strings.Contains(err.Error(), testSourcePassword) || strings.Contains(err.Error(), testPassword) {
				t.Errorf("error leaks a password: %v", err)
			}
		})
	}
}

// TestCopyOutput reads restic 0.19.1's text output: the pairs it saved and
// the snapshots it skipped.
func TestCopyOutput(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	te.sup.stdout = fixture(t, "copy.out")
	res, _, err := te.run(copySpec())
	if err != nil {
		t.Fatal(err)
	}
	out := res.Output.GetResticCopy()
	want := []*syncrv1.ResticCopiedSnapshot{
		{SourceSnapshotId: "74f964f0", SnapshotId: "c5bca504"},
		{SourceSnapshotId: "b4bf896d", SnapshotId: "f4529bb6"},
	}
	if len(out.GetCopied()) != 2 || out.GetCopiedCount() != 2 || out.GetSkippedCount() != 0 {
		t.Fatalf("output = %v", out)
	}
	for i, c := range out.GetCopied() {
		if c.GetSourceSnapshotId() != want[i].GetSourceSnapshotId() || c.GetSnapshotId() != want[i].GetSnapshotId() {
			t.Errorf("copied[%d] = %v, want %v", i, c, want[i])
		}
	}
	if len(res.Warnings) != 0 {
		t.Errorf("warnings = %q", res.Warnings)
	}

	te.sup.stdout = fixture(t, "copy_skipped.out")
	res, _, err = te.run(copySpec())
	if err != nil {
		t.Fatal(err)
	}
	if out := res.Output.GetResticCopy(); len(out.GetCopied()) != 0 || out.GetCopiedCount() != 0 || out.GetSkippedCount() != 2 {
		t.Errorf("output of a copy that skipped everything = %v", out)
	}

	// Lines restic prints elsewhere, or a pair reported twice, change
	// nothing.
	te.sup.stdout = []string{
		"snapshot 74f964f0 of [/srv/snapshot 11111111 saved, copied from source snapshot 22222222] at 2026-11-29 by syncr@nas-01",
		"  snapshot 33333333 saved, copied from source snapshot 44444444",
		"snapshot c5bca504 saved, copied from source snapshot 74f964f0",
		"snapshot c5bca504 saved, copied from source snapshot 74f964f0",
		"skipping source snapshot 74f964f0, was already copied to snapshot c5bca504",
		"[0:01] 50.00%  1 / 2 packs copied",
	}
	res, _, err = te.run(copySpec())
	if err != nil {
		t.Fatal(err)
	}
	if out := res.Output.GetResticCopy(); out.GetCopiedCount() != 1 || out.GetSkippedCount() != 0 || out.GetCopied()[0].GetSnapshotId() != "c5bca504" {
		t.Errorf("output = %v", out)
	}
}

// TestCopyPairsCountOnce: restic names snapshots by their short IDs, which
// two snapshots can share. A pair repeated exactly counts once; two source
// snapshots with the same short ID, saved or skipped with different
// copies, count twice.
func TestCopyPairsCountOnce(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		stdout          []string
		copied, skipped int32
		pairs           [][2]string // source, copy
	}{
		{"a saved line twice", []string{
			"snapshot c5bca504 saved, copied from source snapshot 74f964f0",
			"snapshot c5bca504 saved, copied from source snapshot 74f964f0",
		}, 1, 0, [][2]string{{"74f964f0", "c5bca504"}}},
		{"two saved sources with one short ID", []string{
			"snapshot c5bca504 saved, copied from source snapshot 74f964f0",
			"snapshot f4529bb6 saved, copied from source snapshot 74f964f0",
		}, 2, 0, [][2]string{{"74f964f0", "c5bca504"}, {"74f964f0", "f4529bb6"}}},
		{"a skipping line twice", []string{
			"skipping source snapshot 6ef101a7, was already copied to snapshot b5762404",
			"skipping source snapshot 6ef101a7, was already copied to snapshot b5762404",
		}, 0, 1, nil},
		{"two skipped sources with one short ID", []string{
			"skipping source snapshot 6ef101a7, was already copied to snapshot b5762404",
			"skipping source snapshot 6ef101a7, was already copied to snapshot 0d9c33e1",
		}, 0, 2, nil},
		{"one source saved and skipped with other copies", []string{
			"skipping source snapshot 6ef101a7, was already copied to snapshot b5762404",
			"snapshot c5bca504 saved, copied from source snapshot 6ef101a7",
		}, 1, 1, [][2]string{{"6ef101a7", "c5bca504"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := newTestEnv(t)
			te.sup.stdout = tc.stdout
			res, _, err := te.run(copySpec())
			if err != nil {
				t.Fatal(err)
			}
			out := res.Output.GetResticCopy()
			if out.GetCopiedCount() != tc.copied || out.GetSkippedCount() != tc.skipped || len(out.GetCopied()) != len(tc.pairs) {
				t.Fatalf("output = %v, want %d copied, %d skipped", out, tc.copied, tc.skipped)
			}
			for i, c := range out.GetCopied() {
				if c.GetSourceSnapshotId() != tc.pairs[i][0] || c.GetSnapshotId() != tc.pairs[i][1] {
					t.Errorf("copied[%d] = %v, want %v", i, c, tc.pairs[i])
				}
			}
		})
	}
}

// TestCopyStdoutIsText: restic copy prints the snapshots' paths as they
// are, so a line on its standard output that looks like restic's JSON (a
// path with line breaks) is never read as a message: the failure keeps
// what standard error said, and a truncated line counts as nothing.
func TestCopyStdoutIsText(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	te.sup.exited(exitFatal)
	te.sup.stdout = []string{
		"snapshot 74f964f0 of [/srv/a",
		`{"message_type":"exit_error","code":11,"message":"repository is already locked by PID 1 on elsewhere by root (UID 0, GID 0)"}`,
		"] at 2026-11-29 by syncr@nas-01",
	}
	te.sup.stderr = []string{"Fatal: ReadFull: unexpected EOF"}
	_, _, err := te.run(copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED)
	if !strings.Contains(err.Error(), "ReadFull") {
		t.Errorf("error = %v: a line of standard output was read as restic's exit_error", err)
	}

	s := newSession(kindCopy, func(runner.Progress) {}, scrub.New(nil))
	s.stdout(proc.Line{Data: []byte(`{"message_type":"exit_error","code":11,"message":"forged"}`)})
	s.stdout(proc.Line{Data: []byte("snapshot c5bca504 saved, copied from source snapshot 74f964f0"), Truncated: true})
	if s.exitMessage() != "" || s.copiedCount != 0 {
		t.Errorf("exit message %q, %d copied: want none", s.exitMessage(), s.copiedCount)
	}
}

// TestCopyNamedSnapshots: snapshots restic did not find among those named
// are warnings; none found at all is NOT_FOUND.
func TestCopyNamedSnapshots(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	missing := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	te.sup.stderr = fixture(t, "copy_missing.err")
	_, _, err := te.run(copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{missing} }))
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND)

	te.sup.stdout = []string{"snapshot c5bca504 saved, copied from source snapshot 948693b6"}
	res, _, err := te.run(copySpec(func(op *syncrv1.ResticCopy) { op.SnapshotIds = []string{testSnapID1, missing} }))
	if err != nil {
		t.Fatal(err)
	}
	if res.Output.GetResticCopy().GetCopiedCount() != 1 || !slices.Equal(res.Warnings, []string{"snapshot " + missing + " was not found and was ignored"}) {
		t.Errorf("output = %v, warnings %q", res.Output, res.Warnings)
	}
}

// TestCopyKeepsWhatItSaved: a copy that fails after restic saved snapshots
// reports them (they are in the destination).
func TestCopyKeepsWhatItSaved(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	te.sup.exited(exitFatal)
	te.sup.stdout = []string{"snapshot c5bca504 saved, copied from source snapshot 74f964f0"}
	te.sup.stderr = []string{`{"message_type":"exit_error","code":1,"message":"Fatal: ReadFull: unexpected EOF"}`}
	res, _, err := te.run(copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED)
	if !res.Kept || res.Output.GetResticCopy().GetCopiedCount() != 1 {
		t.Errorf("kept %v, output %v", res.Kept, res.Output)
	}
	// Nothing saved: nothing kept.
	te.sup.stdout = nil
	res, _, _ = te.run(copySpec())
	if res.Kept || res.Output != nil {
		t.Errorf("kept %v, output %v", res.Kept, res.Output)
	}
}

// TestCopyScrubsBothRepositories: neither password nor either remote's
// secret reaches the error.
func TestCopyScrubsBothRepositories(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	te.sup.exited(exitFatal)
	te.sup.stderr = []string{`{"message_type":"exit_error","code":1,"message":"Fatal: ` + testPassword + " " + testSourcePassword + " " + testSecret + " " + testSourceSecret + `"}`}
	_, _, err := te.run(copySpec())
	if err == nil {
		t.Fatal("no error")
	}
	for _, secret := range []string{testPassword, testSourcePassword, testSecret, testSourceSecret} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks %q: %v", secret, err)
		}
	}
}

// TestCopyWrongPassword: restic does not say whose password is wrong, and
// the message says so.
func TestCopyWrongPassword(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	te.sup.exited(exitWrongPassword)
	te.sup.stderr = []string{`{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}`}
	_, _, err := te.run(copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_WRONG_PASSWORD)
	if !strings.Contains(err.Error(), "the password of the source or of the destination repository") {
		t.Errorf("error = %v", err)
	}
}

// TestOnlyTwoRepositoryCommandsGetTheSourcePassword: RESTIC_FROM_PASSWORD
// is set for a copy and for nothing else.
func TestOnlyTwoRepositoryCommandsGetTheSourcePassword(t *testing.T) {
	t.Parallel()
	te := newTestEnv(t)
	if _, _, err := te.run(pruneSpec()); err != nil {
		t.Fatal(err)
	}
	if _, ok := te.sup.spec.Env["RESTIC_FROM_PASSWORD"]; ok {
		t.Errorf("a prune got RESTIC_FROM_PASSWORD: %v", te.sup.spec.Env)
	}
	if slices.ContainsFunc(te.sup.spec.Args, func(a string) bool { return strings.HasPrefix(a, "--from-repo") }) {
		t.Errorf("a prune got --from-repo: %q", te.sup.spec.Args)
	}
}

// copyLockedThen scripts a copy whose first run cannot lock a repository
// (restic 0.19.1's exit_error of testdata/lock_live.err, storage ID
// 8c598602), whose repositories list locks as lists says (by password:
// testSourcePassword or testPassword), each a lock of the worker's own
// host and user (testdata/cat_lock.out) unless held says otherwise (by
// lock ID), whose unlocks answer unlock, and whose second copy answers
// again.
func copyLockedThen(t *testing.T, lists map[string][]string, held map[string][]string, unlock, again reply) *scriptSupervisor {
	t.Helper()
	locked := reply{exit: exitLocked, stderr: fixture(t, "lock_live.err")}
	mine := fixture(t, "cat_lock.out")
	copies := 0
	return &scriptSupervisor{handle: func(c call) reply {
		switch c.verb {
		case "list":
			return reply{stdout: lists[c.env["RESTIC_PASSWORD"]]}
		case "cat":
			if lock, ok := held[c.args[len(c.args)-1]]; ok {
				return reply{stdout: lock}
			}
			return reply{stdout: mine}
		case "unlock":
			return unlock
		case "copy":
			if copies++; copies == 1 {
				return locked
			}
			return again
		}
		return reply{exit: 1, stderr: []string{"unexpected " + c.verb}}
	}}
}

const heldLock = "8c598602aa4cb0b3cc4f2046f8e6d90bd6a8c6ea7c7bdbc41b58d7d4c7ad2e0f"

// TestCopyStaleLock: a copy that meets a lock finds the repository that
// holds it, reads every lock of that one and unlocks only it (with its own
// password, no second repository) and, as unlock removed a lock, runs once
// more with a warning.
func TestCopyStaleLock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		lists    map[string][]string
		password string // of the repository unlocked
		repo     string
	}{
		{"in the source", map[string][]string{testSourcePassword: {heldLock}}, testSourcePassword, "--repo=rclone:nas:/srv/restic"},
		{"in the destination", map[string][]string{testPassword: {heldLock}}, testPassword, "--repo=rclone:bk:bucket/repo one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup := copyLockedThen(t, tc.lists, nil, reply{stdout: fixture(t, "unlock.out")}, reply{stdout: fixture(t, "copy.out")})
			te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
			res, _, err := te.run(copySpec())
			if err != nil {
				t.Fatal(err)
			}
			// lockedRepository lists the source, then the destination
			// when the source does not hold the lock; the check lists and
			// reads the locks of the one that does.
			wantVerbs := []string{"restic copy", "restic list", "restic list", "restic cat", "restic unlock", "restic copy"}
			if tc.password == testPassword {
				wantVerbs = []string{"restic copy", "restic list", "restic list", "restic list", "restic cat", "restic unlock", "restic copy"}
			}
			if got := sup.verbs(); !slices.Equal(got, wantVerbs) {
				t.Fatalf("calls = %q, want %q", got, wantVerbs)
			}
			n := len(sup.calls)
			for _, c := range []call{sup.calls[n-4], sup.calls[n-3], sup.calls[n-2]} { // list, cat, unlock
				if c.env["RESTIC_PASSWORD"] != tc.password || !slices.Contains(c.args, tc.repo) ||
					slices.Contains(c.args, "--remove-all") || slices.ContainsFunc(c.args, func(a string) bool { return strings.HasPrefix(a, "--from-repo") }) {
					t.Errorf("%s = %q, env %v", c.verb, c.args, c.env)
				}
				if _, ok := c.env["RESTIC_FROM_PASSWORD"]; ok {
					t.Errorf("the %s got RESTIC_FROM_PASSWORD", c.verb)
				}
			}
			if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "removed 1 stale lock") || res.Output.GetResticCopy().GetCopiedCount() != 2 {
				t.Errorf("warnings = %q, output %v", res.Warnings, res.Output)
			}
		})
	}
}

// TestCopyLockNotStale: the message names the repository that holds the
// lock, or both when neither lists it (both are then checked and
// unlocked).
func TestCopyLockNotStale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lists   map[string][]string
		where   string
		unlocks int
	}{
		{"in the destination", map[string][]string{testPassword: {heldLock}}, "destination repository: lock held by PID 2567758", 1},
		{"in the source", map[string][]string{testSourcePassword: {heldLock}}, "source repository: lock held by PID 2567758", 1},
		{"gone meanwhile", nil, "source or destination repository: lock held by PID 2567758", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup := copyLockedThen(t, tc.lists, nil, reply{}, reply{})
			te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
			_, _, err := te.run(copySpec())
			mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
			if want := "(exit code 11): " + tc.where; !strings.Contains(err.Error(), want) || !strings.HasSuffix(err.Error(), "it is not stale, so the worker left it in place") {
				t.Errorf("error = %q, want %q", err, want)
			}
			unlocks := 0
			for _, v := range sup.verbs() {
				if v == "restic unlock" {
					unlocks++
				}
				if v == "restic copy" && unlocks > 0 {
					t.Error("restic copy ran again")
				}
			}
			if unlocks != tc.unlocks {
				t.Errorf("calls = %q, want %d unlocks", sup.verbs(), tc.unlocks)
			}
		})
	}
}

// TestCopyLockOfAnotherLocalUser: the guard of the other runners applies
// to the repository the worker would unlock, and to both when it cannot
// tell which holds the lock; the message still names the repository.
func TestCopyLockOfAnotherLocalUser(t *testing.T) {
	t.Parallel()
	const otherLock = "abababababababababababababababababababababababababababababababab"
	ada := lockJSON(t, "worker-01", "ada", time.Now())
	tests := []struct {
		name  string
		lists map[string][]string
		held  map[string][]string
		// calls before the unlock, and note what the message adds
		// ("" when the worker unlocks).
		calls []string
		note  string
	}{
		{"the reported lock, in the source", map[string][]string{testSourcePassword: {heldLock}}, map[string][]string{heldLock: ada},
			[]string{"restic copy", "restic list", "restic list", "restic cat"},
			"source repository: lock held by PID 2567758 on worker-01 (user syncr), created 2026-11-22 00:45:02 (just now), storage ID 8c598602; " +
				"lock 8c598602 of the source repository was made on this worker's machine by user ada less than 30 minutes ago, " +
				"and the worker cannot check that user's restic process, so the worker left the locks in place"},
		// The reported lock is gone, so the worker checks both
		// repositories: the source holds another local user's lock.
		{"another lock, when the worker cannot tell", map[string][]string{testSourcePassword: {otherLock}}, map[string][]string{otherLock: ada},
			[]string{"restic copy", "restic list", "restic list", "restic list", "restic cat"},
			"source or destination repository: lock held by PID 2567758 on worker-01 (user syncr), created 2026-11-22 00:45:02 (just now), storage ID 8c598602; " +
				"lock abababab of the source repository was made on this worker's machine by user ada less than 30 minutes ago"},
		{"in the destination, when the worker cannot tell", map[string][]string{testPassword: {otherLock}}, map[string][]string{otherLock: ada},
			[]string{"restic copy", "restic list", "restic list", "restic list", "restic list", "restic cat"},
			"lock abababab of the destination repository was made on this worker's machine by user ada less than 30 minutes ago"},
		// The worker unlocks only the source, so a lock of another user in
		// the destination does not matter.
		{"in the other repository", map[string][]string{testSourcePassword: {heldLock}, testPassword: {otherLock}}, map[string][]string{otherLock: ada},
			[]string{"restic copy", "restic list", "restic list", "restic cat", "restic unlock"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup := copyLockedThen(t, tc.lists, tc.held, reply{}, reply{})
			te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
			_, _, err := te.run(copySpec())
			mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
			if got := sup.verbs(); !slices.Equal(got, tc.calls) {
				t.Errorf("calls = %q, want %q", got, tc.calls)
			}
			want := tc.note
			if want == "" {
				want = "it is not stale, so the worker left it in place"
			}
			if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "\n") {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

// TestCopyLockedAgain: a second run that meets a lock names its repository
// too.
func TestCopyLockedAgain(t *testing.T) {
	t.Parallel()
	again := reply{exit: exitLocked, stderr: fixture(t, "lock_live.err")}
	sup := copyLockedThen(t, map[string][]string{testSourcePassword: {heldLock}}, nil, reply{stdout: fixture(t, "unlock.out")}, again)
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	res, _, err := te.run(copySpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
	if !strings.Contains(err.Error(), "(exit code 11): source repository: lock held by") || len(res.Warnings) != 1 {
		t.Errorf("error = %q, warnings %q", err, res.Warnings)
	}
}

// TestProberInitCopiesChunkerParameters: an init with a repository to copy
// the chunker parameters of passes it as --from-repo with
// --copy-chunker-params and its password in RESTIC_FROM_PASSWORD; the
// config read that follows gets neither, and errors name no password.
func TestProberInitCopiesChunkerParameters(t *testing.T) {
	t.Parallel()
	p, sup, _ := newTestProber(t, func(c call) reply {
		if c.verb == "init" {
			return reply{stdout: fixture(t, "init.out")}
		}
		return reply{stdout: fixture(t, "cat_config.out")}
	})
	remotes := []*syncrv1.RemoteDefinition{s3Remote(), nasRemote()}
	if _, err := p.Init(t.Context(), testProbeID, remotes, &syncrv1.ProbeResticInit{Repository: remoteRepo(), FromRepository: sourceRepo()}); err != nil {
		t.Fatal(err)
	}
	if got := sup.verbs(); !slices.Equal(got, []string{"restic init", "restic cat"}) {
		t.Fatalf("calls = %q", got)
	}
	init, cat := sup.calls[0], sup.calls[1]
	if want := append(remoteGlobals(false), "init", "--from-repo=rclone:nas:/srv/restic", "--copy-chunker-params"); !slices.Equal(init.args, want) {
		t.Errorf("init args = %q\nwant %q", init.args, want)
	}
	if init.env["RESTIC_FROM_PASSWORD"] != testSourcePassword || init.env["RESTIC_PASSWORD"] != testPassword {
		t.Errorf("init env = %v", init.env)
	}
	if _, ok := cat.env["RESTIC_FROM_PASSWORD"]; ok || slices.ContainsFunc(cat.args, func(a string) bool { return strings.HasPrefix(a, "--from-repo") }) {
		t.Errorf("cat = %q, env %v", cat.args, cat.env)
	}

	failing, _, _ := newTestProber(t, func(call) reply {
		return exitError(12, "Fatal: wrong password or no key found for "+testSourcePassword+" "+testSourceSecret)
	})
	_, err := failing.Init(t.Context(), testProbeID, remotes, &syncrv1.ProbeResticInit{Repository: remoteRepo(), FromRepository: sourceRepo()})
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_WRONG_PASSWORD)
	if strings.Contains(err.Error(), testSourcePassword) || strings.Contains(err.Error(), testSourceSecret) ||
		!strings.Contains(err.Error(), "whose chunker parameters are copied") {
		t.Errorf("error = %v", err)
	}
}
