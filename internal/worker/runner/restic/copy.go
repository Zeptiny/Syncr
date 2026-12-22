package restic

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/scrub"
)

// copyRunner runs restic_copy. restic copy prints no JSON, and its text
// gives each snapshot's paths, host and user name as they are, so a line
// break in one of them (a snapshot made outside Syncr) can print a line
// that looks like any line of restic's. The runner never reads that text
// for what the copy did: it lists snapshots with "restic --no-lock
// snapshots --json", whose JSON escapes every value, and applies restic's
// own rule to the listings (copyTally):
//
//  1. before the copy, the source with the copy's own arguments (its
//     filter flags, or its snapshot IDs: the snapshots the copy selects),
//     then the destination with the copy's filter flags (none with
//     snapshot IDs), as restic copy reads it to find the copies made
//     before;
//  2. restic copy, with the stale-lock handling of every job (execJob);
//  3. after it, the destination again, with the same flags; also after a
//     copy that failed or was stopped once restic ran (mayHaveSaved), to
//     keep what it saved (runner.Result.Kept). When the job's context
//     ends before or during this listing, it runs once more within what
//     is left of StoppedCopyLimit (copyListings.after).
//
// The listings take no lock, so they never meet one, and a copy that
// exited with 11 changed nothing, so the first listing of the destination
// still holds for the run after a stale lock was removed. They run with
// the job's remotes, scratch directory and claim, each with its own
// repository's password (aside); the destination's keep only the
// snapshots that may be copies of the source's (their original or ID is
// a source snapshot's persistent ID), so they cost memory in proportion
// to the source's selection. A listing longer than the supervisor
// delivers in one line (32 MiB on the worker) cannot be read, nor one in
// which restic reports that it left snapshots out (listSnapshots).
//
// restic copy's own reports of the named snapshots it did not find are
// final (copyListings.settle): when it found none of them the job is
// NOT_FOUND, and the source snapshots it did not find count neither as
// copied nor as skipped.
//
// A listing that fails does not stop the copy, which restic decides on
// its own: a copy that succeeded then reports no counts (Output is nil)
// and a warning that says why, rather than counts that may be wrong, and
// a failed one keeps nothing. A copy that restic completed succeeds even
// when the job was cancelled, reached its time limit or met a shutdown
// during the last listing: what restic copied is in the destination.
// Counts are right as long as nothing outside the job changes either
// repository while it runs (Syncr runs one job at a time on each).
type copyRunner struct{ e *engine }

// Kind implements runner.Runner.
func (r *copyRunner) Kind() string { return kindCopy }

// Run implements runner.Runner.
func (r *copyRunner) Run(ctx context.Context, job runner.Job, emit runner.EmitFunc) (runner.Result, error) {
	start := time.Now()
	stopped := r.e.watchStop(ctx)
	defer stopped.release()
	res := runner.Result{ExitCode: -1}
	if job.Spec == nil {
		return res, invalid("job has no spec")
	}
	if !jobIDPattern.MatchString(job.ID) {
		return res, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "invalid job ID %q", job.ID)
	}
	secrets := secretsOf(job.Spec)
	cmd, err := planCopy(r.e, job.Spec)
	if err != nil {
		return res, scrub.New(secrets).Error(err)
	}
	remotes := job.Spec.GetRemotes()
	if _, _, err := r.e.repository(remotes, cmd.repo); err != nil {
		return res, scrub.New(secrets).Error(err)
	}
	if _, _, err := r.e.repositoryAs("source repository", remotes, cmd.fromRepo); err != nil {
		return res, scrub.New(secrets).Error(err)
	}
	claim := r.e.cfg.Claims.Take(kindCopy)
	defer claim.Release()
	scratch, cleanup, err := r.e.scratchDir("restic-"+job.ID, job.ID)
	if err != nil {
		return res, scrub.New(secrets).Error(err)
	}
	defer cleanup()
	x := execution{
		kind: kindCopy, dir: scratch, logID: job.ID,
		remotes: remotes, cmd: cmd, emit: emit, secrets: secrets, claim: claim,
	}

	ids := job.Spec.GetResticCopy().GetSnapshotIds()
	l := &copyListings{e: r.e, x: x, requested: ids, stopped: stopped}
	if err := l.before(ctx); err != nil {
		return res, err // ctx ended: nothing ran
	}
	res, s, sc, err := r.e.execJob(ctx, x)
	if err == nil || mayHaveSaved(err) {
		l.after(ctx)
	}
	l.settle(s.ignored)
	out := l.tally()

	switch {
	case err == nil && len(ids) > 0 && s.noneFound(ids):
		// restic copy found none of the named snapshots, so it copied
		// none, whatever the listing of the source saw.
		err = runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND,
			"requested snapshot(s) not found in the source repository: %s", strings.Join(s.ignored, ", "))
	case err == nil:
		if out == nil {
			// Before the snapshots restic did not find, which the bound
			// on warnings may cut.
			res.Warnings = append(res.Warnings, "the copy succeeded, but the worker could not count the snapshots it copied and skipped: "+l.err.Error())
		}
		res.Output = out
		res.Warnings = append(res.Warnings, s.warnings()...)
	case out != nil && out.GetResticCopy().GetCopiedCount() > 0:
		// restic saves the snapshots of a batch once their data is
		// copied: those it saved before it failed (or was stopped) are in
		// the destination, and the job reports them. It decides each skip
		// as it reaches the source snapshot, so the listings cannot tell
		// which skips it got to: a failed copy reports none.
		out.GetResticCopy().SkippedCount = 0
		res.Output, res.Kept = out, true
		res.Warnings = append(res.Warnings, s.warnings()...)
	}
	if err != nil && !runner.Canceled(err) {
		err = sc.Error(err)
	}
	for i, w := range res.Warnings {
		res.Warnings[i] = sc.String(w)
	}
	res.Warnings = runner.LimitWarnings(res.Warnings)
	res.Stats.Elapsed = time.Since(start)
	return res, err
}

// After its job's context ended (a cancel, its time limit, a worker
// shutdown), a copy that restic ran still lists the destination to report
// what restic copied. At a shutdown the agent waits for its jobs only
// agentShutdownTimeout (cmd/syncr-worker/link.go: the supervisor's grace
// period, proc.DefaultGracePeriod, which the tools get to stop, and 2 s),
// and a job's result, its counts and kept pairs included, reaches the
// outbox only once its runner returned. So such a listing runs only
// within the grace period counted from the moment the context ended (the
// engine has no grace period of its own), less a margin, whatever ended
// it: a restic copy that took longer to stop leaves less, or nothing.
const (
	// StoppedCopyLimit is how long after its job's context ended a copy
	// runner may still list the destination, that listing's own stop
	// included. cmd/syncr-worker checks that it fits in
	// agentShutdownTimeout.
	StoppedCopyLimit = proc.DefaultGracePeriod - time.Second
	// stoppedListingGrace is how long the restic of such a listing may
	// take to stop at its deadline (proc.Spec.GracePeriod).
	stoppedListingGrace = time.Second
	// stoppedListingDeadline is when such a listing must end, counted
	// from the moment the context ended.
	stoppedListingDeadline = StoppedCopyLimit - stoppedListingGrace
)

// stopWatch records when a job's context ended, by the engine's clock.
type stopWatch struct {
	now  func() time.Time
	mu   sync.Mutex
	at   time.Time
	stop func() bool
}

// watchStop starts recording when ctx ends.
func (e *engine) watchStop(ctx context.Context) *stopWatch {
	w := &stopWatch{now: e.cfg.now}
	w.stop = context.AfterFunc(ctx, func() { w.mark() })
	return w
}

// mark records now as the moment the context ended, unless a moment is
// recorded, and returns the moment recorded.
func (w *stopWatch) mark() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.at.IsZero() {
		w.at = w.now()
	}
	return w.at
}

// left returns how long a listing may still run after the context ended
// (stoppedListingDeadline from that moment), or a value not above zero
// when that time has run out. Call it only once the context ended.
func (w *stopWatch) left() time.Duration {
	return w.mark().Add(stoppedListingDeadline).Sub(w.now())
}

// release stops the recording.
func (w *stopWatch) release() { w.stop() }

// mayHaveSaved reports whether a copy that failed with err may have saved
// snapshots in the destination: restic ran, and did not fail while it
// opened the repositories (exit codes 10, 11 and 12), before it writes
// anything.
func mayHaveSaved(err error) bool {
	if ee, ok := errors.AsType[*ExitError](err); ok {
		switch ee.ExitCode {
		case exitNoRepository, exitLocked, exitWrongPassword:
			return false
		}
		return true
	}
	return runner.Canceled(err)
}

// copyFilters returns the filter flags of a copy's arguments (planCopy):
// those before "--", which only snapshot IDs follow.
func copyFilters(args []string) []string {
	if i := slices.Index(args, "--"); i >= 0 {
		return args[:i:i]
	}
	return args
}

// copyListings are the snapshot listings of one copy job (copyRunner).
type copyListings struct {
	e *engine
	x execution
	// requested are the snapshot IDs the copy names, if any, and stopped
	// records when the job's context ended.
	requested []string
	stopped   *stopWatch
	// src is the source's selection, keys the persistent IDs of its
	// snapshots (listedSnapshot.persistent), and held and saved the
	// destination's snapshots that may be copies of them, before and
	// after the copy. missing are the requested snapshots the source
	// listing could not load.
	src, held, saved []listedSnapshot
	keys             map[string]struct{}
	missing          []string
	// listed says that the destination was listed after the copy, and err
	// why the copy cannot be counted: the first listing that failed.
	listed bool
	err    error
}

// before lists the source's selection and the destination before the
// copy. A listing that fails leaves the copy uncounted (err); only the end
// of ctx stops the job, with an error.
func (l *copyListings) before(ctx context.Context) error {
	cmd := l.x.cmd
	src, missing, err := l.e.listSnapshots(ctx, l.x, snapshotListing{repo: cmd.fromRepo, args: cmd.args, requested: l.requested})
	if err != nil {
		return l.failBefore(ctx, "listing the snapshots of the source repository", err)
	}
	l.src, l.missing = src, missing
	l.keys = make(map[string]struct{}, len(src))
	for _, sn := range src {
		l.keys[sn.persistent()] = struct{}{}
	}
	if l.held, _, err = l.e.listSnapshots(ctx, l.x, snapshotListing{repo: cmd.repo, args: copyFilters(cmd.args), keep: l.mayBeCopy}); err != nil {
		return l.failBefore(ctx, "listing the snapshots of the destination repository before the copy", err)
	}
	return nil
}

// failBefore records that the listing what, before the copy, failed with
// err, and returns err when ctx ended, which ends the job.
func (l *copyListings) failBefore(ctx context.Context, what string, err error) error {
	if ctx.Err() != nil {
		l.fail(what+" was stopped", nil)
		return err
	}
	l.fail(what+" failed", err)
	return nil
}

// after lists the destination after restic ran, unless an earlier listing
// failed. When ctx ended before or during the listing (a cancel, the
// job's time limit, a shutdown), it lists once more with a context of its
// own that ends stoppedListingDeadline after ctx ended, and not at all
// when that time has run out: what restic saved is in the destination,
// and the runner must still return within StoppedCopyLimit.
func (l *copyListings) after(ctx context.Context) {
	if l.err != nil {
		return
	}
	ls := snapshotListing{repo: l.x.cmd.repo, args: copyFilters(l.x.cmd.args), keep: l.mayBeCopy}
	if ctx.Err() == nil {
		saved, _, err := l.e.listSnapshots(ctx, l.x, ls)
		switch {
		case err == nil:
			l.saved, l.listed = saved, true
			return
		case ctx.Err() == nil:
			l.fail("listing the snapshots of the destination repository after the copy failed", err)
			return
		}
	}
	left := l.stopped.left()
	if left <= 0 {
		l.fail("the job was stopped too long ago to list the snapshots of the destination repository after the copy", nil)
		return
	}
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), left)
	defer cancel()
	ls.grace = stoppedListingGrace
	saved, _, err := l.e.listSnapshots(lctx, l.x, ls)
	switch {
	case err == nil:
		l.saved, l.listed = saved, true
	case lctx.Err() != nil:
		l.fail("listing the snapshots of the destination repository after the job was stopped did not finish in time", nil)
	default:
		l.fail("listing the snapshots of the destination repository after the job was stopped failed", err)
	}
}

// settle takes restic copy's own reports of the named snapshots it did
// not find (ignored: the IDs as given, which are full) as final, once the
// copy ran:
//
//   - a source snapshot restic copy did not find is left out of the
//     tally: restic neither copied nor skipped it, whatever the listing
//     saw;
//   - a named snapshot the source listing could not load (missing) must
//     be one restic copy did not find either; otherwise restic may have
//     copied it, and the copy cannot be counted.
func (l *copyListings) settle(ignored []string) {
	if l.err != nil {
		return
	}
	for _, id := range l.missing {
		if !slices.Contains(ignored, id) {
			l.fail(fmt.Sprintf("restic snapshots could not load the snapshot %s of the source repository, "+
				"which restic copy did not report missing", shortSnapshotID(id)), nil)
			return
		}
	}
	l.src = slices.DeleteFunc(l.src, func(sn listedSnapshot) bool { return slices.Contains(ignored, sn.ID) })
}

// fail records why the copy cannot be counted, unless a reason is
// recorded: msg, and err if not nil.
func (l *copyListings) fail(msg string, err error) {
	if l.err != nil {
		return
	}
	if err != nil {
		l.err = fmt.Errorf("%s: %w", msg, err)
	} else {
		l.err = errors.New(msg)
	}
	l.e.log.Warn("cannot count the snapshots of a restic copy", "job_id", l.x.logID, "error", l.err.Error())
}

// mayBeCopy reports whether sn, a snapshot of the destination, may be a
// copy of one of the source's selection: its original or its own ID is the
// persistent ID of one of them.
func (l *copyListings) mayBeCopy(sn listedSnapshot) bool {
	_, original := l.keys[sn.Original]
	_, id := l.keys[sn.ID]
	return original || id
}

// tally is what the copy did according to the listings (copyTally), or
// nil when one of them failed or did not run.
func (l *copyListings) tally() *syncrv1.JobOutput {
	if !l.listed || l.err != nil {
		return nil
	}
	return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticCopy{ResticCopy: copyTally(l.src, l.held, l.saved)}}
}

// snapshotListing is a snapshot listing of a copy (listSnapshots).
type snapshotListing struct {
	repo *syncrv1.ResticRepository
	args []string
	// keep selects the snapshots kept; nil keeps all.
	keep func(listedSnapshot) bool
	// requested are the snapshot IDs args names (the source's, of a copy
	// of chosen snapshots). restic reports one it cannot load and goes on
	// with the others, so such a report leaves the listing complete, and
	// the ID is returned as missing.
	requested []string
	// grace, if positive, bounds how long restic may take to stop once
	// ctx ends (proc.Spec.GracePeriod).
	grace time.Duration
}

// listSnapshots runs "restic --no-lock snapshots --json" with ls.args on
// ls.repo as part of x's job (aside: its remotes, secrets, scratch
// directory and claim, the repository's own password and no second
// repository) and returns the listed snapshots that ls.keep accepts, in
// restic's order (oldest first), and the requested snapshots restic
// reported it could not load. restic exits 0 when it leaves snapshots
// out (session.listingReport), so a listing in which it reports that of
// any other snapshot, or that it could not list them all, fails. Its
// error is scrubbed, unless it is ctx's.
func (e *engine) listSnapshots(ctx context.Context, x execution, ls snapshotListing) ([]listedSnapshot, []string, error) {
	cmd := command{repo: ls.repo, verb: "snapshots", global: []string{"--no-lock"}, args: ls.args, listing: true}
	s, err := e.asideWithin(ctx, x, cmd, ls.grace)
	switch {
	case err != nil:
		return nil, nil, err
	case s.unlisted != "":
		return nil, nil, fmt.Errorf("restic snapshots could not list every snapshot: %s", s.unlisted)
	case s.leftOutOver:
		return nil, nil, fmt.Errorf("restic snapshots could not load more than %d snapshots", maxLeftOut)
	}
	var missing []string
	for _, id := range s.leftOut {
		if !slices.Contains(ls.requested, id) {
			return nil, nil, fmt.Errorf("restic snapshots could not load the snapshot %s", shortSnapshotID(id))
		}
		missing = append(missing, id)
	}
	switch {
	case s.array == nil:
		return nil, nil, errors.New("restic snapshots printed no listing")
	case s.arrayTruncated:
		return nil, nil, errors.New("the snapshot listing is too long for the worker to read")
	}
	var out []listedSnapshot
	var bad error
	if _, err := decodeArray(s.array, func(sn listedSnapshot) {
		if !resticIDPattern.MatchString(sn.ID) || (sn.Original != "" && !resticIDPattern.MatchString(sn.Original)) {
			bad = errors.New("restic snapshots listed a snapshot without a valid ID")
		}
		if ls.keep == nil || ls.keep(sn) {
			out = append(out, sn)
		}
	}); err != nil {
		return nil, nil, fmt.Errorf("parse restic snapshots result: %w", err)
	}
	if bad != nil {
		return nil, nil, bad
	}
	return out, missing, nil
}

// listedSnapshot is the part of an entry of "restic snapshots --json"
// (restic 0.19.1's data.Snapshot with its ID, see testdata/copy_src.out)
// that restic copy compares: the snapshot's ID, the ID of the snapshot it
// was copied from, if any, and the fields of similarSnapshots.
type listedSnapshot struct {
	ID       string    `json:"id"`
	Original string    `json:"original"`
	Time     time.Time `json:"time"`
	Tree     string    `json:"tree"`
	Paths    []string  `json:"paths"`
	Hostname string    `json:"hostname"`
	Username string    `json:"username"`
	UID      uint32    `json:"uid"`
	GID      uint32    `json:"gid"`
	Excludes []string  `json:"excludes"`
	Tags     []string  `json:"tags"`
}

// persistent is the ID restic copy looks a source snapshot's copies up by
// (collectAllSnapshots) and records as the original of the copy it saves
// (copySaveSnapshot): the snapshot's own original, if it is a copy, or its
// ID. A copy of a copy records the first snapshot's ID, not the ID of the
// snapshot it was copied from.
func (sn listedSnapshot) persistent() string {
	if sn.Original != "" {
		return sn.Original
	}
	return sn.ID
}

// nullID is the ID restic does not file a destination snapshot's original
// under (restic.ID.IsNull).
const nullID = "0000000000000000000000000000000000000000000000000000000000000000"

// copyTally applies restic copy's rule (restic 0.19.1, cmd_copy.go) to the
// listings of a copy: src, the source snapshots it selected, and held and
// saved, the destination's snapshots that may be copies of them, before
// and after the copy. For a source snapshot Y with persistent ID P:
//
//   - restic skips Y when the destination held a snapshot X filed under P
//     (X's original, unless it is null, or X's ID is P) that is similar
//     to Y (similarSnapshots);
//   - restic saves each other Y as a new snapshot whose original is P,
//     with Y's fields but for its parent.
//
// So a snapshot of saved that held lacks, whose original is P and that is
// similar to Y, is Y's copy: Y counts as copied, with the pair of their
// short IDs. Each such snapshot pairs with one source snapshot, and the
// source snapshots are taken in the order of their listing (oldest
// first); two source snapshots with the same persistent ID and the same
// fields cannot be told apart, so their copies may be paired the other way
// round. Otherwise Y counts as skipped when held has a snapshot X as
// above, and as neither when it has none (a copy that failed before it
// saved Y). A Y listed twice counts once.
//
// Only listings are compared, so no text restic prints can change the
// counts. Their JSON replaces invalid UTF-8 with U+FFFD, so two fields
// restic tells apart may look equal here; looking for Y's copy first keeps
// a snapshot that restic copied from counting as skipped.
func copyTally(src, held, saved []listedSnapshot) *syncrv1.ResticCopyOutput {
	out := &syncrv1.ResticCopyOutput{}
	known := make(map[string]struct{}, len(held))
	filed := make(map[string][]int, len(held))
	for i, x := range held {
		known[x.ID] = struct{}{}
		if x.Original != "" && x.Original != nullID {
			filed[x.Original] = append(filed[x.Original], i)
		}
		filed[x.ID] = append(filed[x.ID], i)
	}
	made := make(map[string][]int)
	for i, x := range saved {
		if _, ok := known[x.ID]; !ok && x.Original != "" {
			made[x.Original] = append(made[x.Original], i)
		}
	}
	paired := make(map[int]bool)
	counted := make(map[string]bool, len(src))
	for _, y := range src {
		if counted[y.ID] {
			continue
		}
		counted[y.ID] = true
		p := y.persistent()
		if i := slices.IndexFunc(made[p], func(i int) bool { return !paired[i] && similarSnapshots(saved[i], y) }); i >= 0 {
			x := saved[made[p][i]]
			paired[made[p][i]] = true
			if out.CopiedCount < math.MaxInt32 {
				out.CopiedCount++
			}
			if len(out.Copied) < maxCopiedSnapshots {
				out.Copied = append(out.Copied, &syncrv1.ResticCopiedSnapshot{SourceSnapshotId: y.ID[:8], SnapshotId: x.ID[:8]})
			}
			continue
		}
		if slices.ContainsFunc(filed[p], func(i int) bool { return similarSnapshots(held[i], y) }) && out.SkippedCount < math.MaxInt32 {
			out.SkippedCount++
		}
	}
	return out
}

// maxCopiedSnapshots bounds the snapshot pairs a copy reports; it counts
// them all (ResticCopyOutput.copied_count).
const maxCopiedSnapshots = 1000

// similarSnapshots is restic 0.19.1's similarSnapshots(dst, src): dst, a
// destination snapshot, counts as a copy of src when everything but their
// parents and originals matches. As in restic, every path and tag of src
// must be among dst's, which have as many, and the excludes match in
// order.
func similarSnapshots(dst, src listedSnapshot) bool {
	if !dst.Time.Equal(src.Time) || dst.Tree != src.Tree || dst.Hostname != src.Hostname ||
		dst.Username != src.Username || dst.UID != src.UID || dst.GID != src.GID ||
		len(dst.Paths) != len(src.Paths) || len(dst.Excludes) != len(src.Excludes) ||
		len(dst.Tags) != len(src.Tags) {
		return false
	}
	return containsAll(dst.Paths, src.Paths) && containsAll(dst.Tags, src.Tags) && slices.Equal(dst.Excludes, src.Excludes)
}

// containsAll reports whether every element of want is in have (restic's
// Snapshot.HasPaths, and HasTags for lists of the same length).
func containsAll(have, want []string) bool {
	if len(want) == 0 {
		return true
	}
	set := make(map[string]struct{}, len(have))
	for _, h := range have {
		set[h] = struct{}{}
	}
	for _, w := range want {
		if _, ok := set[w]; !ok {
			return false
		}
	}
	return true
}
