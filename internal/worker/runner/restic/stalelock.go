package restic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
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
// nothing (restic 0.20.0): cmd/restic/main.go gives it only to an
// alreadyLockedError (repository.IsAlreadyLocked), which only
// checkForOtherLocks returns, from newLock (lock_file.go), before newLock
// writes its own lock file or right after, when newLock removes that file
// again. newLock is called only by repository.LockRepo, when a command opens the
// repository (cmd/restic/lock.go): restic has read the repository's config
// and key by then, and written nothing. So a run that exited with 11 can be
// repeated as it was.

// execJob runs x, the restic invocation of a job, like exec. When restic
// could not lock the repository (exit code 11) for a command that locks
// it (no --no-lock), the worker checks every lock of the repository
// (unverifiable), runs a plain "restic unlock" (never --remove-all) on the
// same repository with the same remotes and environment
// (removeStaleLocks), and only if that removed at least one lock runs x
// once more, with a warning that says so. Plain unlock removes only the
// locks restic calls stale (lockHandle.stale): not refreshed for 30
// minutes, or created on this host by a process that restic cannot reach.
// That last check cannot tell a live process of another user from a dead
// one, so the worker leaves the locks in place when another user of its
// own host made one of them, or when it cannot tell.
//
// A copy locks two repositories, its source first, and restic's message
// does not say in which it met the lock. The worker looks for the lock's
// storage ID among the locks of each (lockedRepository), names that
// repository in the message, and checks and unlocks only it, or both when
// it found the lock in neither (every lock of each is checked first).
//
// The job fails with REPOSITORY_LOCKED as before when the worker left the
// locks in place or unlock removed nothing (the message then says why),
// when unlock failed (the message says how) or when the second run exits
// with 11 too. A job cancelled meanwhile ends with ctx's error. The session
// and scrubber returned are those of the last restic run.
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
	repos := []*syncrv1.ResticRepository{x.cmd.repo}
	if x.cmd.fromRepo != nil {
		var where string
		// A cancellation meanwhile ends the job below, at the check of
		// the locks.
		repos, where = e.lockedRepository(ctx, x, s.exitMessage())
		nameRepository(err, where)
	}
	why, cerr := e.unverifiable(ctx, x, repos)
	switch {
	case cerr != nil:
		return res, s, sc, cerr
	case why != "":
		e.log.Info("left restic locks in place", "job_id", x.logID, "reason", why)
		note(sc.Line(why, maxTailLineBytes) + ", so the worker left the locks in place")
		return res, s, sc, err
	}
	removed, uerr := e.removeStaleLocks(ctx, x, repos)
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
	if lockFailure(err) && x.cmd.fromRepo != nil && ctx.Err() == nil {
		_, where := e.lockedRepository(ctx, x, s.exitMessage())
		nameRepository(err, where)
	}
	res.Stats.Elapsed = time.Since(start)
	res.Warnings = append([]string{staleLocksWarning(removed)}, res.Warnings...)
	return res, s, sc, err
}

// unverifiable says why the worker must not run a plain restic unlock on
// repos (the repository of x, or a copy's source, destination or both, as
// lockedRepository found), or "" when it may. Its error is ctx's, when it
// ended meanwhile. Jobs that met a lock ask it (execJob), and so does a
// deletion of the repository's data before its own unlock
// (deletion.checkLocks); a restic_unlock job, which a person started, does
// not.
//
// restic calls a lock made on its own host stale when it cannot reach the
// lock's process (restic 0.20.0, lockHandle.processExists): on Unix it sends the
// process SIGHUP, which fails for a live process of another user unless
// restic runs as root; on Windows it opens the process, which another
// user's can refuse. Either way a live lock looks stale, and removing it
// would let this job change the repository under a restic that still works
// on it. restic's exit_error names only one of the locks it met (it reads
// them in parallel, so which one is not fixed), and unlock removes every
// lock it calls stale, so the worker reads every lock of each repository
// ("restic --no-lock list locks", then "restic --no-lock cat lock" for
// each) and refuses when one was made on its host by another user less
// than staleLockAge before (a time in the future counts as recent). It
// also refuses when it cannot tell: when a listing or a read fails, when a
// lock cannot be parsed, when a repository has more than maxCheckedLocks
// locks, or when it does not know its own host name. A lock of another
// host, or one not refreshed for 30 minutes, is judged by its time alone,
// which restic can tell (a running restic refreshes its lock every 5
// minutes), and one this worker's user made by its process, which restic
// can reach.
func (e *engine) unverifiable(ctx context.Context, x execution, repos []*syncrv1.ResticRepository) (string, error) {
	host, user := e.cfg.whoami()
	if host == "" {
		return "the worker cannot read its own host name to check the locks", nil
	}
	for _, repo := range repos {
		// of and the name a copy's repository in the reasons.
		of, the := "", "the repository"
		if name := repositoryName(x, repo); name != "" {
			of, the = " of the "+name, "the "+name
		}
		s, err := e.aside(ctx, x, listLocks(repo))
		switch {
		case runner.Canceled(err):
			return "", err
		case err != nil:
			return "listing the locks" + of + " failed: " + err.Error(), nil
		}
		ids := lockIDs(s.raw)
		if len(ids) > maxCheckedLocks || s.rawTruncated {
			return fmt.Sprintf("%s has more than %d locks, too many to check", the, maxCheckedLocks), nil
		}
		for _, id := range ids {
			s, err := e.aside(ctx, x, command{
				repo: repo, verb: "cat", global: []string{"--no-lock"}, args: []string{"lock", id}, noCache: true, collect: true, plain: true,
			})
			switch {
			case runner.Canceled(err):
				return "", err
			case err != nil:
				return fmt.Sprintf("reading lock %s%s failed: %s", id[:8], of, err), nil
			}
			l, err := parseLockFile(s.raw)
			if err != nil {
				return fmt.Sprintf("cannot read lock %s%s: %s", id[:8], of, err), nil
			}
			if l.Hostname == host && l.Username != user && time.Since(l.Time) <= staleLockAge {
				return fmt.Sprintf("lock %s%s was made on this worker's machine by user %s less than 30 minutes ago, "+
					"and the worker cannot check that user's restic process", id[:8], of, l.Username), nil
			}
		}
	}
	return "", nil
}

// repositoryName names repo, one of a copy's repositories, in messages:
// "source repository" or "destination repository"; "" for a job on one
// repository.
func repositoryName(x execution, repo *syncrv1.ResticRepository) string {
	switch {
	case x.cmd.fromRepo == nil:
		return ""
	case repo == x.cmd.fromRepo:
		return "source repository"
	}
	return "destination repository"
}

// maxCheckedLocks bounds the locks of a repository the worker reads before
// it unlocks it on its own; it leaves a repository with more alone.
const maxCheckedLocks = 10

// lockFile is a lock as "restic cat lock" prints it (repository.Lock as
// indented JSON, see testdata/cat_lock.out): when it was made or last
// refreshed, by which process of which host and user.
type lockFile struct {
	Time      time.Time `json:"time"`
	Exclusive bool      `json:"exclusive"`
	Hostname  string    `json:"hostname"`
	Username  string    `json:"username"`
	PID       int       `json:"pid"`
}

// parseLockFile reads the collected output of "restic cat lock". A lock
// without a time is an error: it would look older than any other.
func parseLockFile(out []byte) (lockFile, error) {
	var l lockFile
	if err := json.Unmarshal(bytes.TrimSpace(out), &l); err != nil {
		return lockFile{}, errors.New("restic printed no lock in the expected form")
	}
	if l.Time.IsZero() {
		return lockFile{}, errors.New("the lock has no time")
	}
	return l, nil
}

// staleLockAge is how long restic 0.20.0 keeps a lock that is not refreshed
// before it calls it stale (repository.staleLockTimeout).
const staleLockAge = 30 * time.Minute

// lockFailure reports whether err is restic's exit code 11: it could not
// lock the repository.
func lockFailure(err error) bool {
	ee, ok := errors.AsType[*ExitError](err)
	return ok && ee.ExitCode == exitLocked
}

// removeStaleLocks runs "restic unlock" on each of repos (the repository of
// x, or a copy's source or destination) as part of x's job (its remotes,
// secrets, scratch directory and claim, the repository's own password, and
// no second repository) and returns how many locks restic removed. Its
// error is scrubbed, unless it is ctx's.
func (e *engine) removeStaleLocks(ctx context.Context, x execution, repos []*syncrv1.ResticRepository) (int, error) {
	removed := 0
	for _, repo := range repos {
		s, err := e.aside(ctx, x, command{repo: repo, verb: "unlock", noCache: true, collect: true, plain: true})
		if err != nil {
			return removed, err
		}
		removed += removedLocks(s.raw)
	}
	return removed, nil
}

// aside runs cmd, a command on one repository of x's job, with x's remotes,
// secrets, scratch directory and claim, outside its progress (the locks
// and unlocks here, a copy's snapshot listings). The session keeps
// standard output as text when cmd collects it, and the last JSON array
// it printed. Its error is scrubbed, unless it is ctx's.
func (e *engine) aside(ctx context.Context, x execution, cmd command) (*session, error) {
	return e.asideWithin(ctx, x, cmd, 0)
}

// asideWithin is aside with grace, if positive, bounding how long restic
// may take to stop once ctx ends (proc.Spec.GracePeriod).
func (e *engine) asideWithin(ctx context.Context, x execution, cmd command, grace time.Duration) (*session, error) {
	x.kind, x.cmd = kindUnlock, cmd
	x.emit, x.stdout, x.chunks, x.grace, x.workdir = nil, nil, false, grace, ""
	_, s, sc, err := e.exec(ctx, x)
	switch {
	case runner.Canceled(err):
		return s, err
	case err != nil:
		return s, sc.Error(err)
	}
	return s, nil
}

// listLocks is "restic --no-lock list locks" on repo, which prints the
// IDs of its lock files (lockIDs).
func listLocks(repo *syncrv1.ResticRepository) command {
	return command{repo: repo, verb: "list", global: []string{"--no-lock"}, args: []string{"locks"}, noCache: true, collect: true}
}

// lockedRepository tells which of a copy's repositories holds the lock of
// message (the exit_error of exit code 11): the one whose lock files
// ("restic --no-lock list locks") include the lock's storage ID, the
// source first, as restic locks it first. It returns the repositories to
// check and unlock and their name for the failure's message: the source or the
// destination, or both when the message names no storage ID or neither
// lists it any more (it was removed meanwhile, or listing failed).
func (e *engine) lockedRepository(ctx context.Context, x execution, message string) ([]*syncrv1.ResticRepository, string) {
	both := []*syncrv1.ResticRepository{x.cmd.fromRepo, x.cmd.repo}
	l, ok := parseLock(message)
	if !ok || l.storage == "" {
		return both, "source or destination repository"
	}
	for _, r := range []struct {
		repo *syncrv1.ResticRepository
		name string
	}{{x.cmd.fromRepo, "source repository"}, {x.cmd.repo, "destination repository"}} {
		s, err := e.aside(ctx, x, listLocks(r.repo))
		if err != nil {
			if runner.Canceled(err) {
				break
			}
			e.log.Warn("cannot list the locks of a restic repository", "job_id", x.logID, "repository", r.name, "error", err.Error())
			continue
		}
		if slices.ContainsFunc(lockIDs(s.raw), func(id string) bool { return strings.HasPrefix(id, l.storage) }) {
			return []*syncrv1.ResticRepository{r.repo}, r.name
		}
	}
	return both, "source or destination repository"
}

// nameRepository starts the message of err, restic's exit 11 of a copy,
// with the repository that holds the lock, e.g. "source repository: lock
// held by PID 4242 ...".
func nameRepository(err error, where string) {
	if ee, ok := errors.AsType[*ExitError](err); ok && where != "" {
		ee.Message = where + ": " + ee.Message
	}
}

// lockIDs returns the lock file IDs restic list locks printed, one per
// line, see testdata/list_locks.out.
func lockIDs(out []byte) []string {
	var ids []string
	for line := range bytes.SplitSeq(out, []byte("\n")) {
		if id := bytes.TrimSpace(line); resticIDPattern.Match(id) {
			ids = append(ids, string(id))
		}
	}
	return ids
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
