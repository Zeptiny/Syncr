package rclone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"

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

// checkEmptySource refuses (SOURCE_EMPTY) a sync whose source holds no file
// while its destination does: the sync would delete all of them. Both are
// listed recursively with the sync's own filters (args, which may name the
// filters file), so files the filters protect on the destination do not
// count, and only up to the first file. A sync whose two sides are empty,
// or whose destination does not exist yet, has nothing to lose and runs. A
// side that cannot be listed fails the job: rclone could find it empty a
// moment later.
func (r *Runner) checkEmptySource(ctx context.Context, dir string, args []string, env *rcloneenv.Env, sc *scrub.Scrubber,
	source *syncrv1.Location, src, dst string,
) error {
	found, err := r.holdsFile(ctx, dir, args, env, sc, src)
	switch {
	case runner.Canceled(err):
		return err
	case err != nil:
		return runner.Errorf(runner.CodeOf(err), "cannot list the source: %w", err)
	case found:
		return nil
	}
	found, err = r.holdsFile(ctx, dir, args, env, sc, dst)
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
	if filterFlag(args) != "" {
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

// filterFlag returns the flag of args that names the filters file, "" when
// the job has no filters (withFilters).
func filterFlag(args []string) string {
	i := slices.IndexFunc(args, func(a string) bool { return len(a) > len(filterFrom) && a[:len(filterFrom)] == filterFrom })
	if i < 0 {
		return ""
	}
	return args[i]
}

// holdsFile reports whether the folder at the rclone path holds a file, at
// any depth, that the filters of args keep; rclone is stopped at the first
// one. A path that names a file lists that file.
func (r *Runner) holdsFile(ctx context.Context, dir string, args []string, env *rcloneenv.Env, sc *scrub.Scrubber, path string) (bool, error) {
	lctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// Lines arrive on this goroutine, before the run returns
	// (proc.LineFunc).
	found := false
	stdout := func(l proc.Line) {
		if !found && len(bytes.TrimSpace(l.Data)) > 0 {
			found = true
			stop(errFileFound)
		}
	}
	list := []string{"lsf", "--use-json-log", "--log-level=NOTICE", "-R", "--files-only"}
	if f := filterFlag(args); f != "" {
		list = append(list, f)
	}
	t := newTracker(nil, sc)
	pres, err := r.cfg.Supervisor.Run(lctx, proc.Spec{
		Path: r.cfg.Binary, Args: append(list, "--", path), Dir: dir, Env: env.Vars(), Stdout: stdout, Stderr: t.line,
	})
	if ctx.Err() != nil {
		if _, ok := errors.AsType[*proc.CanceledError](err); ok {
			return false, err
		}
		// The listing ended before the cancel: nothing else started.
		return false, fmt.Errorf("rclone: canceled after a listing: %w", context.Cause(ctx))
	}
	if found {
		// Stopped on purpose, or it ended by itself after the file: a
		// failure elsewhere in the folder is the sync's to report.
		return true, nil
	}
	return false, r.outcome(err, pres, t, "lsf")
}

// Messages of rclone 1.76.1 when a run meets --max-delete: one per file it
// may not delete any more (the file is the log line's object, never part of
// the message), then how many there were.
const msgMaxDelete = "Got fatal error on delete: --max-delete threshold reached"

var notDeletedPattern = regexp.MustCompile(`^Cancelling sync due to fatal error: failed to delete ([0-9]+) files$`) //nolint:misspell // rclone's spelling

// deleteLimit reads from rclone's log whether the delete limit stopped a
// sync, and how many files it did not delete.
type deleteLimit struct {
	reached    bool
	notDeleted int64
}

// observe takes one log line (tracker.observe).
func (d *deleteLimit) observe(l logLine) {
	if l.Msg == msgMaxDelete {
		d.reached = true
		return
	}
	if m := notDeletedPattern.FindStringSubmatch(l.Msg); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			d.notDeleted = n
		}
	}
}

// failure is the error of a sync that the limit stopped (SAFETY_ABORT).
// rclone copies first and deletes afterwards, so by then the files are
// copied and deleted files, the limit, are gone.
func (d *deleteLimit) failure(limit int32, deleted int64, dryRun bool) error {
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
