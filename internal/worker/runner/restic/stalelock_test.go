package restic

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

// lockedThen scripts a job whose first restic run of verb cannot lock the
// repository (restic 0.19.1's exit_error of testdata/lock_live.err), whose
// restic unlock answers unlock, and whose second run of verb answers again.
func lockedThen(t *testing.T, verb string, unlock, again reply) *scriptSupervisor {
	t.Helper()
	locked := reply{exit: exitLocked, stderr: fixture(t, "lock_live.err")}
	runs := 0
	return &scriptSupervisor{handle: func(c call) reply {
		switch c.verb {
		case "unlock":
			return unlock
		case verb:
			runs++
			if runs == 1 {
				return locked
			}
			return again
		}
		return reply{exit: 1, stderr: []string{"unexpected " + c.verb}}
	}}
}

// TestStaleLockRemovedThenRetried: every job kind that locks its
// repository runs a plain restic unlock (no --remove-all, no --json, with
// the job's environment) after exit code 11, and, as it removed a lock,
// runs again once, with a warning.
func TestStaleLockRemovedThenRetried(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, verb string
		op         func(te *testEnv, s *syncrv1.JobSpec)
		out        string // fixture of the successful run
	}{
		{"prune", "prune", func(_ *testEnv, s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticPrune{ResticPrune: &syncrv1.ResticPrune{Repository: remoteRepo()}}
		}, "prune.out"},
		{"forget", "forget", func(_ *testEnv, s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticForget{ResticForget: &syncrv1.ResticForget{
				Repository: remoteRepo(), Policy: &syncrv1.ResticRetentionPolicy{KeepLast: 3}, Prune: true,
			}}
		}, "forget.out"},
		{"check", "check", func(_ *testEnv, s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticCheck{ResticCheck: &syncrv1.ResticCheck{Repository: remoteRepo()}}
		}, "check_summary.out"},
		{"backup", "backup", func(te *testEnv, s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticBackup{ResticBackup: &syncrv1.ResticBackup{Repository: remoteRepo(), Paths: []string{te.local("src")}}}
		}, "backup_summary.out"},
		{"restore", "restore", func(te *testEnv, s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticRestore{ResticRestore: &syncrv1.ResticRestore{
				Repository: remoteRepo(), SnapshotId: "latest", Target: te.local("restore"),
			}}
		}, "restore_summary.out"},
		{"snapshots", "snapshots", func(_ *testEnv, s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticSnapshots{ResticSnapshots: &syncrv1.ResticSnapshots{Repository: remoteRepo()}}
		}, "snapshots.out"},
		{"repair index", "repair", func(_ *testEnv, s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndex{Repository: remoteRepo()}}
		}, "repair_index.out"},
		{"forget snapshots", "forget", func(_ *testEnv, s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
				Repository: remoteRepo(), SnapshotIds: []string{testSnapID1}, Prune: true,
			}}
		}, ""},
		{"tag", "tag", func(_ *testEnv, s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
				Repository: remoteRepo(), SnapshotIds: []string{testSnapID1}, AddTags: []string{"keep"},
			}}
		}, "tag.out"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out []string
			if tc.out != "" {
				out = fixture(t, tc.out)
			}
			sup := lockedThen(t, tc.verb, reply{stdout: fixture(t, "unlock.out")}, reply{stdout: out})
			te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
			res, _, err := te.run(remoteSpec(func(s *syncrv1.JobSpec) { tc.op(te, s) }))
			if err != nil {
				t.Fatalf("the run after the unlock failed: %v", err)
			}
			if want := []string{"restic " + tc.verb, "restic unlock", "restic " + tc.verb}; !slices.Equal(sup.verbs(), want) {
				t.Fatalf("calls = %q, want %q", sup.verbs(), want)
			}
			if len(res.Warnings) != 1 || res.Warnings[0] != "removed 1 stale lock left by an earlier restic run, then ran restic again" {
				t.Errorf("warnings = %q", res.Warnings)
			}
			if tc.out != "" && res.Output == nil && tc.verb != "prune" {
				t.Errorf("no output after the second run")
			}
			first, unlock := sup.calls[0], sup.calls[1]
			i := slices.Index(unlock.args, "unlock")
			if i < 0 || !slices.Equal(unlock.args[i:], []string{"unlock"}) || slices.Contains(unlock.args, "--json") ||
				!slices.Contains(unlock.args, "--no-cache") || !slices.Contains(unlock.args, "--repo=rclone:bk:bucket/repo one") {
				t.Errorf("unlock args = %q", unlock.args)
			}
			if !maps.Equal(unlock.env, first.env) || unlock.env["RESTIC_PASSWORD"] != testPassword {
				t.Errorf("unlock env = %v, want the job's %v", unlock.env, first.env)
			}
			if !slices.Equal(sup.calls[2].args, first.args) {
				t.Errorf("second run args = %q, want %q", sup.calls[2].args, first.args)
			}
		})
	}
}

// TestLockNotStale: when restic unlock removes nothing, the job fails with
// REPOSITORY_LOCKED, its message names the holder of the lock in one line,
// and restic does not run again.
func TestLockNotStale(t *testing.T) {
	t.Parallel()
	sup := lockedThen(t, "prune", reply{}, reply{})
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	res, _, err := te.run(pruneSpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
	want := "restic prune: repository is locked by another operation (exit code 11): " +
		"lock held by PID 2567758 on worker-01 (user syncr), created 2026-11-22 00:45:02 (just now), storage ID 8c598602; " +
		"it is not stale, so the worker left it in place"
	if !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "\n") {
		t.Errorf("error = %q, want %q", err, want)
	}
	if !errors.Is(err, ErrRepositoryLocked) || res.ExitCode != exitLocked || len(res.Warnings) != 0 {
		t.Errorf("err = %v, exit %d, warnings %q", err, res.ExitCode, res.Warnings)
	}
	if got := sup.verbs(); !slices.Equal(got, []string{"restic prune", "restic unlock"}) {
		t.Errorf("calls = %q", got)
	}
}

// TestLockedAgainAfterUnlock: a second run that cannot lock the repository
// either fails with REPOSITORY_LOCKED, naming the lock it met, and keeps
// the warning about the lock removed before.
func TestLockedAgainAfterUnlock(t *testing.T) {
	t.Parallel()
	again := reply{exit: exitLocked, stderr: fixture(t, "lock_exclusive.err")}
	sup := lockedThen(t, "forget", reply{stdout: []string{"successfully removed 2 locks"}}, again)
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	res, _, err := te.run(remoteSpec(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForget{ResticForget: &syncrv1.ResticForget{
			Repository: remoteRepo(), Policy: &syncrv1.ResticRetentionPolicy{KeepDaily: 7},
		}}
	}))
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
	if want := "exclusive lock held by PID 2567961 on worker-01 (user syncr), created 2026-11-22 00:45:07 (2s ago), storage ID db1319a1"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want %q", err, want)
	}
	if len(res.Warnings) != 1 || res.Warnings[0] != "removed 2 stale locks left by earlier restic runs, then ran restic again" {
		t.Errorf("warnings = %q", res.Warnings)
	}
	if got := sup.verbs(); !slices.Equal(got, []string{"restic forget", "restic unlock", "restic forget"}) {
		t.Errorf("calls = %q", got)
	}
}

// TestStaleLockUnlockFails: an unlock that fails leaves the job's own
// failure, whose message says why no stale lock was removed (a failed job
// reports no warnings).
func TestStaleLockUnlockFails(t *testing.T) {
	t.Parallel()
	sup := lockedThen(t, "prune", reply{exit: 1, stderr: []string{"Fatal: unable to open repository at rclone:bk:bucket/repo one: " + testSecret}}, reply{})
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	res, _, err := te.run(pruneSpec())
	mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
	if strings.Contains(err.Error(), "not stale") || strings.Contains(err.Error(), testSecret) ||
		!strings.Contains(err.Error(), "storage ID 8c598602; removing stale locks failed: restic unlock: command failed (exit code 1)") {
		t.Errorf("error = %q", err)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("warnings = %q", res.Warnings)
	}
	if got := sup.verbs(); !slices.Equal(got, []string{"restic prune", "restic unlock"}) {
		t.Errorf("calls = %q", got)
	}
}

// TestLockOfAnotherLocalUser: restic cannot tell whether another user's
// restic on the worker's own machine still runs (it cannot signal the
// process, and calls its lock stale), so the worker does not unlock then,
// unless the lock is older than restic's 30 minutes. Locks of this user and
// of other hosts are unlocked as before.
func TestLockOfAnotherLocalUser(t *testing.T) {
	t.Parallel()
	old := []string{`{"message_type":"exit_error","code":11,"message":"unable to create lock in backend: repository is already locked by PID 4242 on worker-01 by ada (UID 1001, GID 1001)\nlock was created at 2026-11-22 00:00:00 (31m0.5s ago)\nstorage ID 0a1b2c3d\nthe ` + "`unlock`" + ` command can be used to remove stale locks"}`}
	tests := []struct {
		name, host, user string
		stderr           []string
		unlocks          bool
	}{
		{"another user of this host", "worker-01", "root", fixture(t, "lock_live.err"), false},
		{"this user", "worker-01", "syncr", fixture(t, "lock_live.err"), true},
		{"another host", "nas-01", "root", fixture(t, "lock_live.err"), true},
		{"a lock older than 30 minutes", "worker-01", "root", old, true},
		{"no host name of its own", "", "root", fixture(t, "lock_live.err"), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := 0
			sup := &scriptSupervisor{handle: func(c call) reply {
				if c.verb == "unlock" {
					return reply{}
				}
				runs++
				return reply{exit: exitLocked, stderr: tc.stderr}
			}}
			te := newTestEnv(t, func(c *Config) {
				c.Supervisor = sup
				c.whoami = func() (string, string) { return tc.host, tc.user }
			})
			_, _, err := te.run(pruneSpec())
			mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED)
			want := []string{"restic prune"}
			if tc.unlocks {
				want = append(want, "restic unlock")
			}
			if got := sup.verbs(); !slices.Equal(got, want) {
				t.Fatalf("calls = %q, want %q", got, want)
			}
			if mine := strings.Contains(err.Error(), "it was made on this worker's machine by another user, whose restic process the worker cannot check, so the worker left it in place"); mine == tc.unlocks {
				t.Errorf("error = %q", err)
			}
		})
	}
}

// TestStaleLockCancelled: a job cancelled while its unlock runs ends with
// the cancellation, and restic does not run again.
func TestStaleLockCancelled(t *testing.T) {
	t.Parallel()
	sup := lockedThen(t, "prune", reply{err: &proc.CanceledError{Cause: context.Canceled}}, reply{})
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	_, _, err := te.run(pruneSpec())
	if !runner.Canceled(err) {
		t.Fatalf("error = %v, want the cancellation", err)
	}
	if got := sup.verbs(); !slices.Equal(got, []string{"restic prune", "restic unlock"}) {
		t.Errorf("calls = %q", got)
	}
}

// TestRemoteSourceStaleLock: a backup of a remote runs only its restic step
// again; the mirror is synced once.
func TestRemoteSourceStaleLock(t *testing.T) {
	t.Parallel()
	e := newRSEnv(t, bothMethods())
	base := e.sup.script
	backups := 0
	e.sup.script = func(ctx context.Context, spec proc.Spec) (proc.Result, error) {
		switch {
		case spec.Path == fakeResticBin && slices.Contains(spec.Args, "unlock"):
			replayLines(spec.Stdout, fixture(t, "unlock.out")...)
			return proc.Result{}, nil
		case commandOf(spec) == "restic backup":
			if backups++; backups == 1 {
				replayLines(spec.Stderr, fixture(t, "lock_live.err")...)
				return proc.Result{ExitCode: exitLocked}, &proc.ExitError{Path: spec.Path, ExitCode: exitLocked}
			}
		}
		return base(ctx, spec)
	}
	res, _, err := e.run(remoteBackup())
	if err != nil {
		t.Fatal(err)
	}
	if got := e.sup.commands(); !slices.Equal(got, []string{"rclone lsf", "rclone sync", "restic backup", "restic ?", "restic backup"}) {
		t.Errorf("commands = %q", got)
	}
	if out := res.Output.GetResticBackup(); out.GetSnapshotId() == "" || out.GetRemoteSource().GetMethod() != mirrorMethod {
		t.Errorf("output = %v", out)
	}
	if len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "removed 1 stale lock") || res.Stats.Phase != "backup" {
		t.Errorf("warnings = %q, stats %+v", res.Warnings, res.Stats)
	}
}

// exitMessage returns the message of the exit_error in testdata/name.
func exitMessage(t *testing.T, name string) string {
	t.Helper()
	for _, l := range fixture(t, name) {
		var m message
		if json.Unmarshal([]byte(l), &m) == nil && m.MessageType == "exit_error" {
			return m.Message
		}
	}
	t.Fatalf("no exit_error in %s", name)
	return ""
}

func TestLockHolder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, message, want string
	}{
		{"restic 0.19.1, a backup's lock", exitMessage(t, "lock_live.err"),
			"lock held by PID 2567758 on worker-01 (user syncr), created 2026-11-22 00:45:02 (just now), storage ID 8c598602"},
		{"restic 0.19.1, an exclusive lock", exitMessage(t, "lock_exclusive.err"),
			"exclusive lock held by PID 2567961 on worker-01 (user syncr), created 2026-11-22 00:45:07 (2s ago), storage ID db1319a1"},
		{"an old lock on Windows",
			"unable to create lock in backend: repository is already locked exclusively by PID 812 on OFFICE-PC by OFFICE-PC\\ada smith (UID 0, GID 0)\n" +
				"lock was created at 2026-11-20 09:15:00 (49h2m30.5s ago)\nstorage ID 1a2b3c4d\nthe `unlock` command can be used to remove stale locks",
			"exclusive lock held by PID 812 on OFFICE-PC (user OFFICE-PC\\ada smith), created 2026-11-20 09:15:00 (49h3m ago), storage ID 1a2b3c4d"},
		{"no host name, no age", "repository is already locked by PID 7 on  by root (UID 0, GID 0)",
			"lock held by PID 7 (user root)"},
	}
	for _, tc := range tests {
		got, ok := lockHolder(tc.message)
		if !ok || got != tc.want {
			t.Errorf("%s: lockHolder = %q, %v; want %q", tc.name, got, ok, tc.want)
		}
	}
	for _, msg := range []string{"", "Fatal: details from restic", "lock was created at 2026-11-22 00:45:02 (1s ago)"} {
		if got, ok := lockHolder(msg); ok {
			t.Errorf("lockHolder(%q) = %q, want no holder", msg, got)
		}
	}
	if got := lockAge("soon"); got != "soon ago" {
		t.Errorf("lockAge(soon) = %q", got)
	}
}

func TestRemovedLocks(t *testing.T) {
	t.Parallel()
	for out, want := range map[string]int{
		strings.Join(fixture(t, "unlock.out"), "\n"): 1,
		"":                                 0,
		"successfully removed 12 locks\n":  12,
		"not successfully removed 3 locks": 0,
	} {
		if got := removedLocks([]byte(out)); got != want {
			t.Errorf("removedLocks(%q) = %d, want %d", out, got, want)
		}
	}
}

// TestIndexRepairNeeded: restic 0.19.1's prune that stops at a pack whose
// size differs from its index entry, and names repair index on a line of
// its own, fails with INDEX_REPAIR_NEEDED; nothing else does.
func TestIndexRepairNeeded(t *testing.T) {
	t.Parallel()
	prune := pruneSpec()
	forget := remoteSpec(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForget{ResticForget: &syncrv1.ResticForget{
			Repository: remoteRepo(), Policy: &syncrv1.ResticRetentionPolicy{KeepLast: 1}, Prune: true,
		}}
	})
	forgetSnapshots := remoteSpec(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
			Repository: remoteRepo(), SnapshotIds: []string{testSnapID1}, Prune: true,
		}}
	})
	check := remoteSpec(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticCheck{ResticCheck: &syncrv1.ResticCheck{Repository: remoteRepo()}}
	})
	mismatch := fixture(t, "prune_size_mismatch.err")
	exitLine := mismatch[2]
	tests := []struct {
		name           string
		spec           *syncrv1.JobSpec
		stdout, stderr []string
		want           syncrv1.JobErrorCode
	}{
		{"prune", prune, fixture(t, "prune_size_mismatch.out"), mismatch, syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED},
		{"forget with prune", forget, nil, fixture(t, "forget_prune_size_mismatch.err"), syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED},
		{"forget snapshots with prune", forgetSnapshots, nil, fixture(t, "forget_prune_size_mismatch.err"), syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED},
		{"a check", check, nil, mismatch, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED},
		{"no hint", prune, nil, []string{mismatch[0], exitLine}, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED},
		{"the hint inside a line", prune, nil, []string{mismatch[0], "rclone: pack /data/Run 'restic repair index'", exitLine},
			syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED},
		{"another failure", prune, nil, []string{mismatch[1], `{"message_type":"exit_error","code":1,"message":"Fatal: index is not complete"}`},
			syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED},
		{"a longer message", prune, nil, []string{mismatch[1],
			`{"message_type":"exit_error","code":1,"message":"Fatal: pack size does not match calculated size from index, and more"}`},
			syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := newTestEnv(t)
			te.sup.exited(exitFatal)
			te.sup.stdout, te.sup.stderr = tc.stdout, tc.stderr
			_, _, err := te.run(tc.spec)
			mustFail(t, err, tc.want)
			if ee, ok := errors.AsType[*ExitError](err); !ok || ee.ExitCode != exitFatal {
				t.Errorf("errors.As(*ExitError) = %+v, %v", ee, ok)
			}
			if tc.want != syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED {
				return
			}
			want := "(exit code 1): Fatal: pack size does not match calculated size from index " +
				"(pack 766d7134: calculated size 300127 does not match real size 300135); " +
				"restic says to repair the index (restic repair index), then prune again"
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}
