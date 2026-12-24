package rclone

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
	"github.com/Zeptiny/Syncr/internal/worker/runner/rclonetool"
)

// Limits for RcloneTransferOptions (shared with every rclone run, see
// rclonetool).
const (
	maxTransfers       = rclonetool.MaxTransfers
	maxCheckers        = rclonetool.MaxCheckers
	maxRetries         = rclonetool.MaxRetries
	maxLowLevelRetries = rclonetool.MaxLowLevelRetries
	maxFilters         = rclonetool.MaxFilters
	maxPatternBytes    = rclonetool.MaxPatternBytes
	maxDuration        = rclonetool.MaxDuration
)

// baseFlags make rclone log JSON lines with its stats (rclonetool.BaseFlags).
func baseFlags() []string { return rclonetool.BaseFlags() }

// command returns the rclone command for mode.
func command(mode syncrv1.RcloneTransferMode) (string, error) {
	switch mode {
	case syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_COPY:
		return "copy", nil
	case syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_SYNC:
		return "sync", nil
	case syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_MOVE:
		return "move", nil
	}
	return "", fmt.Errorf("unsupported transfer mode %v", mode)
}

// buildArgs returns rclone's arguments for a transfer from src to dst (both
// already validated rclone paths), and its filter lines, which the caller
// passes in a file (withFilters). Every option maps to one fixed flag; the
// only user-controlled text that reaches the command line is the two paths,
// which follow "--" so they are never parsed as flags.
func buildArgs(mode syncrv1.RcloneTransferMode, opts *syncrv1.RcloneTransferOptions, src, dst string) (args, filters []string, err error) {
	cmd, err := command(mode)
	if err != nil {
		return nil, nil, err
	}
	flags, filters, err := optionFlags(mode, opts)
	if err != nil {
		return nil, nil, err
	}
	args = make([]string, 0, 1+len(baseFlags())+len(flags)+4)
	args = append(args, cmd)
	args = append(args, baseFlags()...)
	args = append(args, flags...)
	return append(args, "--", src, dst), filters, nil
}

// optionFlags validates opts and maps them to flags, and their filter rules
// to filter lines. A nil opts means rclone defaults.
func optionFlags(mode syncrv1.RcloneTransferMode, opts *syncrv1.RcloneTransferOptions) (flags, filters []string, err error) {
	if opts == nil {
		return nil, nil, nil
	}
	var errs []error
	intFlag := func(name string, v *int32, lo, hi int32) {
		if v == nil {
			return
		}
		if *v < lo || *v > hi {
			errs = append(errs, fmt.Errorf("%s must be between %d and %d", name, lo, hi))
			return
		}
		flags = append(flags, "--"+name+"="+strconv.FormatInt(int64(*v), 10))
	}
	boolFlag := func(name string, v bool) {
		if v {
			flags = append(flags, "--"+name)
		}
	}

	intFlag("transfers", opts.Transfers, 1, maxTransfers)
	intFlag("checkers", opts.Checkers, 1, maxCheckers)

	if v := opts.BandwidthLimitBytesPerSecond; v != nil {
		switch {
		case *v < 0:
			errs = append(errs, errors.New("bandwidth_limit_bytes_per_second must not be negative"))
		case *v > 0:
			// A bare number would mean KiB/s; the B suffix means bytes.
			flags = append(flags, "--bwlimit="+strconv.FormatInt(*v, 10)+"B")
		}
	}

	boolFlag("dry-run", opts.GetDryRun())
	if opts.GetChecksum() && opts.GetSizeOnly() {
		errs = append(errs, errors.New("checksum and size_only are mutually exclusive"))
	}
	boolFlag("checksum", opts.GetChecksum())
	boolFlag("size-only", opts.GetSizeOnly())
	boolFlag("ignore-existing", opts.GetIgnoreExisting())
	boolFlag("update", opts.GetUpdate())
	boolFlag("create-empty-src-dirs", opts.GetCreateEmptySrcDirs())
	if opts.GetDeleteEmptySrcDirs() && mode != syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_MOVE {
		errs = append(errs, errors.New("delete_empty_src_dirs is only valid for move"))
	}
	boolFlag("delete-empty-src-dirs", opts.GetDeleteEmptySrcDirs())
	if opts.GetTrackRenames() && mode != syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_SYNC {
		errs = append(errs, errors.New("track_renames is only valid for sync"))
	}
	boolFlag("track-renames", opts.GetTrackRenames())
	if opts.MaxDelete != nil && mode != syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_SYNC {
		errs = append(errs, errors.New("max_delete is only valid for sync"))
	}
	intFlag("max-delete", opts.MaxDelete, 1, math.MaxInt32)
	if opts.GetAllowEmptySource() && mode != syncrv1.RcloneTransferMode_RCLONE_TRANSFER_MODE_SYNC {
		errs = append(errs, errors.New("allow_empty_source is only valid for sync"))
	}
	boolFlag("fast-list", opts.GetFastList())

	if v := opts.MaxTransferBytes; v != nil {
		if *v <= 0 {
			errs = append(errs, errors.New("max_transfer_bytes must be positive"))
		} else {
			flags = append(flags, "--max-transfer="+strconv.FormatInt(*v, 10)+"B")
		}
	}
	if d := opts.GetMaxDuration(); d != nil {
		if err := d.CheckValid(); err != nil {
			errs = append(errs, fmt.Errorf("max_duration: %w", err))
		} else if dur := d.AsDuration(); dur <= 0 || dur > maxDuration {
			errs = append(errs, fmt.Errorf("max_duration must be positive and at most %v", maxDuration))
		} else {
			flags = append(flags, "--max-duration="+dur.String())
		}
	}
	intFlag("retries", opts.Retries, 1, maxRetries)
	intFlag("low-level-retries", opts.LowLevelRetries, 0, maxLowLevelRetries)

	if filters, err = filterLines(opts.GetFilters()); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, nil, err
	}
	return flags, filters, nil
}

// filtersFileName is a transfer's filters file in the job's scratch
// directory, and filterFrom the flag that names it.
const (
	filtersFileName = "filters.txt"
	filterFrom      = "--filter-from="
)

// withFilters writes the filter lines to the filters file in dir, the job's
// scratch directory, and returns args with the flag that names it before
// their "--". Without lines it returns args as they are: rclone moves a
// whole folder at once only when no filter is set. A line break would end a
// rule early, so it is refused: the user's rules have none (filterLines),
// but one that keeps rclone out of the worker's own folders could, from a
// folder's name.
func withFilters(dir string, args, lines []string) ([]string, error) {
	if len(lines) == 0 {
		return args, nil
	}
	for _, l := range lines {
		if strings.ContainsAny(l, "\r\n") {
			return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED, "the filter rule %q contains a line break", l)
		}
	}
	file := filepath.Join(dir, filtersFileName)
	if err := os.WriteFile(file, rclonetool.FiltersFile(lines), 0o600); err != nil {
		return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "write the filters file: %w", err)
	}
	return slices.Insert(slices.Clip(args), slices.Index(args, "--"), filterFrom+file), nil
}

// filterLines checks filter rules and returns them as rclone filter lines
// ("+ pattern" or "- pattern"), in order: the lines of a transfer's and a
// two-way sync's filters file (rclonetool.FilterLines).
func filterLines(rules []*syncrv1.FilterRule) ([]string, error) {
	return rclonetool.FilterLines(rules)
}
