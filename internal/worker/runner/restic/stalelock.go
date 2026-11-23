package restic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/scrub"
)

// Stale locks. A restic process that ends without removing its lock (it was
// killed, or its machine went down) leaves the lock file in the repository,
// and every restic command that needs a lock that conflicts with it fails
// with exit code 11 until the lock is removed. The job runners give such a
// command one more chance (execJob).
//
// Exit code 11 means that restic did not lock the repository and changed
// nothing (restic 0.19.1): cmd/restic/main.go gives it only to an
// alreadyLockedError (restic.IsAlreadyLocked), which only
// Lock.checkForOtherLocks returns, from restic.NewLock, before NewLock
// writes its own lock file or right after, when NewLock removes that file
// again. NewLock is called only by repository.Lock, when a command opens the
// repository (cmd/restic/lock.go): restic has read the repository's config
// and key by then, and written nothing. So a run that exited with 11 can be
// repeated as it was.

// execJob runs x, the restic invocation of a job, like exec. When restic
// could not lock the repository (exit code 11) for a command that locks
// it (no --no-lock), the worker runs a plain "restic unlock" (never
// --remove-all) on the same repository with the same remotes and
// environment (removeStaleLocks), and only if that removed at least one
// lock runs x once more, with a warning that says so. Plain unlock removes
// only the locks restic calls stale (restic.Lock.Stale): not refreshed for
// 30 minutes, or created on this host by a process that restic cannot
// reach. That last check cannot tell a live process of another user from a
// dead one, so the worker leaves a lock of another user of its own host
// alone (unverifiable).
//
// The job fails with REPOSITORY_LOCKED as before when the worker left the
// lock alone or unlock removed nothing (the message then says why), when
// unlock failed (the message says how) or when the second run exits with
// 11 too. A job cancelled meanwhile ends with ctx's error. The session and
// scrubber returned are those of the last restic run.
func (e *engine) execJob(ctx context.Context, x execution) (runner.Result, *session, *scrub.Scrubber, error) {
	start := time.Now()
	res, s, sc, err := e.exec(ctx, x)
	if !lockFailure(err) || slices.Contains(x.cmd.global, "--no-lock") || ctx.Err() != nil {
		return res, s, sc, err
	}
	// note adds to the message of the failure what the worker found.
	note := func(what string) {
		if ee, ok := errors.AsType[*ExitError](err); ok {
			ee.Message += "; " + what
		}
	}
	if why := e.unverifiable(s.exitMessage()); why != "" {
		note(why + ", so the worker left it in place")
		return res, s, sc, err
	}
	removed, uerr := e.removeStaleLocks(ctx, x)
	switch {
	case runner.Canceled(uerr):
		return res, s, sc, uerr
	case uerr != nil:
		// A failed job reports no warnings: the reason goes into its
		// message.
		e.log.Warn("cannot remove stale restic locks", "job_id", x.logID, "error", uerr.Error())
		note("removing stale locks failed: " + sc.Clip(uerr.Error(), maxTailLineBytes))
		return res, s, sc, err
	case removed == 0:
		note("it is not stale, so the worker left it in place")
		return res, s, sc, err
	}
	e.log.Info("removed stale restic locks; running restic again", "job_id", x.logID, "locks", removed)
	res, s, sc, err = e.exec(ctx, x)
	res.Stats.Elapsed = time.Since(start)
	res.Warnings = append([]string{staleLocksWarning(removed)}, res.Warnings...)
	return res, s, sc, err
}

// unverifiable says why restic's verdict on the lock in message (the
// exit_error of exit code 11) cannot be trusted, or "" when it can. restic
// calls a lock made on its own host stale when it cannot reach the lock's
// process (restic 0.19.1, Lock.processExists): on Unix it sends the process
// SIGHUP, which fails for a live process of another user unless restic runs
// as root; on Windows it opens the process, which another user's can
// refuse. Either way a live lock looks stale, and removing it would let
// this job change the repository under a restic that still works on it. A
// lock of another host, or one not refreshed for 30 minutes, is judged by
// its time alone, which restic can tell (a running restic refreshes its
// lock every 5 minutes), and so is one this worker's user made. A message
// in another form passes: the worker cannot tell more than restic.
func (e *engine) unverifiable(message string) string {
	l, ok := parseLock(message)
	if !ok || l.host == "" {
		return ""
	}
	if age, err := time.ParseDuration(l.age); err == nil && age > staleLockAge {
		return ""
	}
	host, user := e.cfg.whoami()
	if host == "" || l.host != host || l.user == user {
		return ""
	}
	return "it was made on this worker's machine by another user, whose restic process the worker cannot check"
}

// staleLockAge is how long restic 0.19.1 keeps a lock that is not refreshed
// before it calls it stale (restic.StaleLockTimeout).
const staleLockAge = 30 * time.Minute

// lockFailure reports whether err is restic's exit code 11: it could not
// lock the repository.
func lockFailure(err error) bool {
	ee, ok := errors.AsType[*ExitError](err)
	return ok && ee.ExitCode == exitLocked
}

// removeStaleLocks runs "restic unlock" on the repository of x as part of
// x's job (its remotes, secrets, scratch directory and claim) and returns
// how many locks restic removed. Its error is scrubbed, unless it is ctx's.
func (e *engine) removeStaleLocks(ctx context.Context, x execution) (int, error) {
	x.kind = kindUnlock
	x.cmd = command{repo: x.cmd.repo, verb: "unlock", noCache: true, collect: true, plain: true}
	x.emit, x.stdout, x.chunks, x.grace, x.workdir = nil, nil, false, 0, ""
	_, s, sc, err := e.exec(ctx, x)
	switch {
	case runner.Canceled(err):
		return 0, err
	case err != nil:
		return 0, sc.Error(err)
	}
	return removedLocks(s.raw), nil
}

// unlockedLocks matches the line in which restic unlock (without --json)
// says how many locks it removed, see testdata/unlock.out; it prints
// nothing when it removed none.
var unlockedLocks = regexp.MustCompile(`^successfully removed (\d+) locks$`)

// removedLocks returns the number of locks restic unlock's output says it
// removed.
func removedLocks(out []byte) int {
	n := 0
	for line := range bytes.SplitSeq(out, []byte("\n")) {
		if m := unlockedLocks.FindSubmatch(bytes.TrimSpace(line)); m != nil {
			if v, err := strconv.Atoi(string(m[1])); err == nil {
				n += v
			}
		}
	}
	return n
}

// staleLocksWarning is the warning of a job that ran restic again after
// removing n stale locks.
func staleLocksWarning(n int) string {
	if n == 1 {
		return "removed 1 stale lock left by an earlier restic run, then ran restic again"
	}
	return fmt.Sprintf("removed %d stale locks left by earlier restic runs, then ran restic again", n)
}
