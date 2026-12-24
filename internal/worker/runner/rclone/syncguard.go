package rclone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/rcloneenv"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/scrub"
)

// A one-way sync makes the destination identical to the source, so what
// went wrong with the source (a drive that is not mounted, a mistyped
// path) is repeated on the destination, and rclone reports success. Two
// checks stand in the way: checkEmptySource, before rclone changes
// anything, and the optional delete limit (options.max_delete), which
// rclone enforces while it runs (deleteLimit).

// errFileFound is the cause with which holdsFile stops rclone once the
// listing has shown a file.
var errFileFound = errors.New("the listing found a file")

// sideCheck lists the sides of a sync before it runs.
type sideCheck struct {
	r   *Runner
	dir string
	env *rcloneenv.Env
	sc  *scrub.Scrubber
	// filters is the flag that names the job's filters file, "" without
	// one. low are the job's low-level retries, as a flag.
	filters, low string
	// tries is how often a listing is tried, as rclone tries the sync:
	// unlike sync, lsf does not repeat itself after an error.
	tries int
}

// defaultRetries is rclone's --retries.
const defaultRetries = 3

func newSideCheck(r *Runner, dir string, args []string, opts *syncrv1.RcloneTransferOptions, env *rcloneenv.Env, sc *scrub.Scrubber) *sideCheck {
	c := &sideCheck{r: r, dir: dir, env: env, sc: sc, tries: defaultRetries}
	if i := slices.IndexFunc(args, func(a string) bool { return strings.HasPrefix(a, filterFrom) }); i >= 0 {
		c.filters = args[i]
	}
	if opts != nil && opts.LowLevelRetries != nil {
		c.low = "--low-level-retries=" + strconv.Itoa(int(opts.GetLowLevelRetries()))
	}
	if opts.GetRetries() > 0 {
		c.tries = int(opts.GetRetries())
	}
	return c
}

// emptySource refuses (SOURCE_EMPTY) a sync whose source holds no file
// while its destination does: the sync would delete all of them. Both are
// listed recursively with the sync's own filters, so files the filters
// protect on the destination do not count, and only up to the first file. A
// sync whose two sides are empty, or whose destination does not exist yet,
// has nothing to lose and runs. A side that cannot be listed fails the job:
// rclone could find it empty a moment later.
func (c *sideCheck) emptySource(ctx context.Context, source *syncrv1.Location, src, dst string) error {
	found, err := c.holdsFile(ctx, src)
	switch {
	case runner.Canceled(err):
		return err
	case err != nil:
		return runner.Errorf(runner.CodeOf(err), "cannot list the source: %w", err)
	case found:
		return nil
	}
	found, err = c.holdsFile(ctx, dst)
	switch {
	case runner.Canceled(err):
		return err
	case err != nil && runner.CodeOf(err) == syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND:
		return nil
	case err != nil:
		return runner.Errorf(runner.CodeOf(err), "cannot list the destination: %w", err)
	case !found:
		return nil
	}
	what := "holds no file"
	if c.filters != "" {
		what = "holds no file that the job's filters keep"
	}
	path := source.GetPath()
	if path == "" {
		path = "/"
	}
	return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_SOURCE_EMPTY,
		"the source folder %q is empty: it %s, at any depth, so the sync would delete every file in the destination; nothing was changed. "+
			"Check that its drive is mounted and the path is right; to empty the destination on purpose, allow an empty source in the job's options", path, what)
}

// msgSingleFile begins the message with which rclone 1.76.1 refuses to list
// a path that names a file, when there are filters (exit code 1). sync takes
// such a source: it copies the file, whatever the filters say, and deletes
// nothing.
const msgSingleFile = "can't limit to single files when using filters: "

// holdsFile reports whether the folder at the rclone path holds a file, at
// any depth, that the filters keep, or is a file itself. A listing that
// fails for a reason that may pass is tried again.
func (c *sideCheck) holdsFile(ctx context.Context, path string) (found bool, err error) {
	for try := 1; ; try++ {
		var again bool
		if found, again, err = c.list(ctx, path); !again || try >= c.tries {
			return found, err
		}
	}
}

// list runs one listing of path and stops rclone at the first file. again
// reports an error that sync would try again: a general or a temporary one
// (exit codes 1 and 5), not a missing folder or one rclone calls final.
func (c *sideCheck) list(ctx context.Context, path string) (found, again bool, err error) {
	lctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// Lines arrive on this goroutine, before the run returns
	// (proc.LineFunc).
	stdout := func(l proc.Line) {
		if !found && len(bytes.TrimSpace(l.Data)) > 0 {
			found = true
			stop(errFileFound)
		}
	}
	single := false
	t := newTracker(nil, c.sc)
	t.observe = func(l logLine) { single = single || strings.HasPrefix(l.Msg, msgSingleFile) }
	args := []string{"lsf", "--use-json-log", "--log-level=NOTICE", "-R", "--files-only"}
	for _, f := range []string{c.filters, c.low} {
		if f != "" {
			args = append(args, f)
		}
	}
	pres, err := c.r.cfg.Supervisor.Run(lctx, proc.Spec{
		Path: c.r.cfg.Binary, Args: append(args, "--", path), Dir: c.dir, Env: c.env.Vars(), Stdout: stdout, Stderr: t.line,
	})
	if ctx.Err() != nil {
		if _, ok := errors.AsType[*proc.CanceledError](err); ok {
			return false, false, err
		}
		// The listing ended before the cancel: nothing else started.
		return false, false, fmt.Errorf("rclone: canceled after a listing: %w", context.Cause(ctx))
	}
	if found || single {
		// Stopped on purpose, or it ended by itself after the file: a
		// failure elsewhere in the folder is the sync's to report.
		return true, false, nil
	}
	_, exited := errors.AsType[*proc.ExitError](err)
	return false, exited && (pres.ExitCode == 1 || pres.ExitCode == 5), c.r.outcome(err, pres, t, "lsf")
}

// Messages of rclone 1.76.1 when a run meets --max-delete: one per file it
// may not delete any more (the file is the log line's object, never part of
// the message), then how many there were.
const msgMaxDelete = "Got fatal error on delete: --max-delete threshold reached"

var notDeletedPattern = regexp.MustCompile(`^Cancelling sync due to fatal error: failed to delete ([0-9]+) files$`) //nolint:misspell // rclone's spelling

// msgNotDeleted begins the message of a file rclone could not delete.
const msgNotDeleted = "Couldn't delete: "

// deleteLimit reads from rclone's log whether the delete limit stopped a
// sync, how many files it did not delete, and the first file whose deletion
// failed.
type deleteLimit struct {
	sc         *scrub.Scrubber
	reached    bool
	notDeleted int64
	failed     string
}

// observe takes one log line (tracker.observe).
func (d *deleteLimit) observe(l logLine) {
	switch {
	case l.Msg == msgMaxDelete:
		d.reached = true
	case d.failed == "" && strings.HasPrefix(l.Msg, msgNotDeleted):
		d.failed = d.sc.Line(l.Object+": "+l.Msg, maxDiagnosticBytes)
	default:
		if m := notDeletedPattern.FindStringSubmatch(l.Msg); m != nil {
			if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
				d.notDeleted = n
			}
		}
	}
}

// failure is the error of a sync that the limit stopped (SAFETY_ABORT).
// rclone copies first and deletes afterwards, so by then the files are
// copied and deleted files, the limit, are gone.
//
// rclone counts a deletion before it tries it, and counts it again when it
// repeats the run. So once a deletion failed, its count says nothing about
// how many files are gone or should go, and a higher limit does not help:
// the error is then why the file could not be deleted (EXECUTION_FAILED).
func (d *deleteLimit) failure(limit int32, deleted int64, dryRun bool) error {
	if d.failed != "" {
		return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED,
			"rclone could not delete files in the destination: %s. Each attempt counts toward the delete limit of %d, so the sync stopped there; "+
				"it had copied its files. Fix the cause and run it again: a higher limit does not help", d.failed, limit)
	}
	would := "more files"
	if d.notDeleted > 0 {
		would = fmt.Sprintf("%d files", deleted+d.notDeleted)
	}
	so := fmt.Sprintf("it had copied its files and deleted %d when it stopped", deleted)
	if dryRun {
		so = "it was a dry run, so nothing was changed"
	}
	return runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_SAFETY_ABORT,
		"the delete limit stopped the sync: it would delete %s in the destination, and the limit is %d; %s. "+
			"If these files should go, raise the limit or run the job once without it", would, limit, so)
}
