package rclone

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

// scriptedRun is what scriptedSupervisor answers one command with.
type scriptedRun struct {
	stdout, stderr []string
	exit           int
}

// scriptedSupervisor answers rclone by the command and the last argument
// (the path it lists or writes) and records what ran. first are the
// answers to a command's first runs, before runs.
type scriptedSupervisor struct {
	runs  map[string]scriptedRun
	first map[string][]scriptedRun
	specs []proc.Spec
}

func (s *scriptedSupervisor) Run(ctx context.Context, spec proc.Spec) (proc.Result, error) {
	s.specs = append(s.specs, spec)
	key := spec.Args[0] + " " + spec.Args[len(spec.Args)-1]
	run := s.runs[key]
	if first := s.first[key]; len(first) > 0 {
		run, s.first[key] = first[0], first[1:]
	}
	for _, l := range run.stdout {
		spec.Stdout(proc.Line{Data: []byte(l)})
		if ctx.Err() != nil {
			return proc.Result{ExitCode: -1}, &proc.CanceledError{Cause: context.Cause(ctx)}
		}
	}
	for _, l := range run.stderr {
		spec.Stderr(proc.Line{Data: []byte(l)})
	}
	if run.exit != 0 {
		return proc.Result{ExitCode: run.exit}, &proc.ExitError{Path: "rclone", ExitCode: run.exit, Err: &exec.ExitError{}}
	}
	return proc.Result{}, nil
}

func (s *scriptedSupervisor) commands() []string {
	out := make([]string, len(s.specs))
	for i, spec := range s.specs {
		out[i] = spec.Args[0]
	}
	return out
}

// syncJob is a sync between two remotes, src:in and dst:out.
func syncJob(opts *syncrv1.RcloneTransferOptions) runner.Job {
	job := transferJob(&syncrv1.Location{Remote: "src", Path: "in"}, &syncrv1.Location{Remote: "dst", Path: "out"},
		sftpRemote("src", "secret-one"), sftpRemote("dst", "secret-two"))
	tr := job.Spec.GetRcloneTransfer()
	tr.Mode, tr.Options = modeSync, opts
	return job
}

func newScriptedRunner(t *testing.T, sup Supervisor) *Runner {
	t.Helper()
	f := newFixture(t, &fakeSupervisor{})
	cfg := f.runner.cfg
	cfg.Supervisor = sup
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSyncRefusesAnEmptySource(t *testing.T) {
	t.Parallel()
	const src, dst = "lsf src:in", "lsf dst:out"
	file := scriptedRun{stdout: []string{"a/b.txt", "c.txt"}}
	missing := scriptedRun{exit: 3, stderr: []string{`{"level":"error","msg":"error listing: directory not found"}`}}
	broken := scriptedRun{exit: 1, stderr: []string{`{"level":"error","msg":"connection refused"}`}}
	busy := scriptedRun{exit: 5, stderr: []string{`{"level":"error","msg":"slow down"}`}}
	single := scriptedRun{exit: 1, stderr: []string{`{"level":"critical","msg":"can't limit to single files when using filters: /srv/dump.sql"}`}}
	// The same words in a file's name say nothing about the source.
	named := scriptedRun{exit: 3, stderr: []string{`{"level":"error","msg":"denied","object":"can't limit to single files when using filters: x"}`}}
	exclude := &syncrv1.RcloneTransferOptions{Filters: []*syncrv1.FilterRule{
		{Action: syncrv1.FilterAction_FILTER_ACTION_EXCLUDE, Pattern: "*.tmp"},
	}}
	tests := []struct {
		name string
		opts *syncrv1.RcloneTransferOptions
		runs map[string]scriptedRun
		// first are the answers before runs'.
		first map[string][]scriptedRun
		// want are the commands that ran; code is 0 for success.
		want []string
		code syncrv1.JobErrorCode
		text []string
	}{
		{name: "files on both sides", runs: map[string]scriptedRun{src: file, dst: file}, want: []string{"lsf", "sync"}},
		{name: "emptied source", runs: map[string]scriptedRun{dst: file}, want: []string{"lsf", "lsf"},
			code: syncrv1.JobErrorCode_JOB_ERROR_CODE_SOURCE_EMPTY,
			text: []string{`the source folder "in" is empty: it holds no file, at any depth`, "nothing was changed", "allow an empty source"}},
		{name: "everything filtered out", opts: exclude, runs: map[string]scriptedRun{dst: file}, want: []string{"lsf", "lsf"},
			code: syncrv1.JobErrorCode_JOB_ERROR_CODE_SOURCE_EMPTY, text: []string{"holds no file that the job's filters keep"}},
		{name: "allowed", opts: &syncrv1.RcloneTransferOptions{AllowEmptySource: true}, runs: map[string]scriptedRun{dst: file}, want: []string{"sync"}},
		{name: "both sides empty", want: []string{"lsf", "lsf", "sync"}},
		{name: "no destination yet", runs: map[string]scriptedRun{dst: missing}, want: []string{"lsf", "lsf", "sync"}},
		{name: "missing source", runs: map[string]scriptedRun{src: missing, dst: file}, want: []string{"lsf"},
			code: syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND, text: []string{"cannot list the source: rclone lsf failed: directory not found"}},
		{name: "source that cannot be listed", runs: map[string]scriptedRun{src: broken, dst: file}, want: []string{"lsf", "lsf", "lsf"},
			code: syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED, text: []string{"cannot list the source", "connection refused"}},
		{name: "destination that cannot be listed", runs: map[string]scriptedRun{dst: broken}, want: []string{"lsf", "lsf", "lsf", "lsf"},
			code: syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED, text: []string{"cannot list the destination", "connection refused"}},
		{name: "listed at the third try", runs: map[string]scriptedRun{src: file, dst: file},
			first: map[string][]scriptedRun{src: {broken, busy}}, want: []string{"lsf", "lsf", "lsf", "sync"}},
		{name: "empty at the second try", runs: map[string]scriptedRun{dst: file},
			first: map[string][]scriptedRun{src: {busy}}, want: []string{"lsf", "lsf", "lsf"}, code: syncrv1.JobErrorCode_JOB_ERROR_CODE_SOURCE_EMPTY},
		{name: "the job's own retries", opts: &syncrv1.RcloneTransferOptions{Retries: ptr[int32](1)}, runs: map[string]scriptedRun{src: busy, dst: file},
			want: []string{"lsf"}, code: syncrv1.JobErrorCode_JOB_ERROR_CODE_TEMPORARY, text: []string{"slow down"}},
		{name: "a single file with filters", opts: exclude, runs: map[string]scriptedRun{src: single, dst: file}, want: []string{"lsf", "sync"}},
		{name: "a file named like that message", opts: exclude, runs: map[string]scriptedRun{src: named, dst: file}, want: []string{"lsf"},
			code: syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sup := &scriptedSupervisor{runs: tt.runs, first: tt.first}
			_, err := newScriptedRunner(t, sup).Run(t.Context(), syncJob(tt.opts), nil)
			if got := sup.commands(); !slices.Equal(got, tt.want) {
				t.Errorf("rclone ran %q, want %q", got, tt.want)
			}
			if tt.code == 0 {
				if err != nil {
					t.Errorf("Run() = %v, want success", err)
				}
				return
			}
			if runner.CodeOf(err) != tt.code {
				t.Fatalf("Run() = %v (code %v), want code %v", err, runner.CodeOf(err), tt.code)
			}
			for _, text := range tt.text {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("Run() = %q, want it to contain %q", err, text)
				}
			}
			for _, spec := range sup.specs {
				filtered := slices.ContainsFunc(spec.Args, func(a string) bool { return strings.HasPrefix(a, filterFrom) })
				if filtered != (len(tt.opts.GetFilters()) > 0) {
					t.Errorf("listing %q: filters file %v, want it like the sync's", spec.Args, filtered)
				}
			}
		})
	}
}

// The check lists with the job's low-level retries, as the sync would.
func TestSyncCheckKeepsLowLevelRetries(t *testing.T) {
	t.Parallel()
	sup := &scriptedSupervisor{runs: map[string]scriptedRun{"lsf src:in": {stdout: []string{"a"}}}}
	if _, err := newScriptedRunner(t, sup).Run(t.Context(), syncJob(&syncrv1.RcloneTransferOptions{LowLevelRetries: ptr[int32](25)}), nil); err != nil {
		t.Fatal(err)
	}
	for _, spec := range sup.specs {
		if !slices.Contains(spec.Args, "--low-level-retries=25") {
			t.Errorf("rclone %q lacks the job's low-level retries", spec.Args)
		}
	}
}

// Only a sync deletes on the destination: a copy or a move from an empty
// folder does nothing, so neither is checked.
func TestOnlySyncChecksTheSource(t *testing.T) {
	t.Parallel()
	for _, mode := range []syncrv1.RcloneTransferMode{modeCopy, modeMove} {
		job := syncJob(nil)
		job.Spec.GetRcloneTransfer().Mode = mode
		sup := &scriptedSupervisor{}
		if _, err := newScriptedRunner(t, sup).Run(t.Context(), job, nil); err != nil {
			t.Errorf("%v: %v", mode, err)
		}
		if len(sup.specs) != 1 {
			t.Errorf("%v: rclone ran %q, want only the transfer", mode, sup.commands())
		}
	}
}

func TestSyncCancelledDuringTheCheck(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(t.Context())
	stopped := errors.New("stopped by the user")
	sup := supervisorFunc(func(ctx context.Context, _ proc.Spec) (proc.Result, error) {
		cancel(stopped)
		return proc.Result{ExitCode: -1}, &proc.CanceledError{Cause: context.Cause(ctx)}
	})
	_, err := newScriptedRunner(t, sup).Run(ctx, syncJob(nil), nil)
	if !runner.Canceled(err) {
		t.Errorf("Run() = %v, want a cancellation", err)
	}
}

type supervisorFunc func(context.Context, proc.Spec) (proc.Result, error)

func (f supervisorFunc) Run(ctx context.Context, spec proc.Spec) (proc.Result, error) {
	return f(ctx, spec)
}

// The lines are rclone 1.76.1's, of a sync that would delete 10 files with
// --max-delete=3 (shortened to one refused file).
func TestSyncStopsAtTheDeleteLimit(t *testing.T) {
	t.Parallel()
	const (
		deleted = `{"level":"info","msg":"Deleted","object":"f2","objectType":"*local.Object","source":"operations/operations.go:592"}`
		refused = `{"level":"error","msg":"Got fatal error on delete: --max-delete threshold reached","object":"f5","objectType":"*local.Object","source":"operations/operations.go:629"}`
		gaveUp  = `{"level":"error","msg":"Cancelling sync due to fatal error: failed to delete 7 files","source":"sync/sync.go:313"}` //nolint:misspell // rclone's spelling
		stats   = `{"level":"notice","msg":"\nTransferred: 2 B","stats":{"bytes":2,"checks":10,"deletes":3,"errors":8,"fatalError":true,"transfers":1}}`
	)
	limit := func(mutate ...func(*syncrv1.RcloneTransferOptions)) *syncrv1.RcloneTransferOptions {
		o := &syncrv1.RcloneTransferOptions{MaxDelete: ptr[int32](3)}
		for _, m := range mutate {
			m(o)
		}
		return o
	}
	file := scriptedRun{stdout: []string{"a.txt"}}
	run := func(t *testing.T, opts *syncrv1.RcloneTransferOptions, sync scriptedRun) (runner.Result, []string, error) {
		t.Helper()
		sup := &scriptedSupervisor{runs: map[string]scriptedRun{"lsf src:in": file, "sync dst:out": sync}}
		res, err := newScriptedRunner(t, sup).Run(t.Context(), syncJob(opts), nil)
		return res, sup.specs[len(sup.specs)-1].Args, err
	}

	res, args, err := run(t, limit(), scriptedRun{exit: 7, stderr: []string{deleted, refused, gaveUp, stats}})
	if !slices.Contains(args, "--max-delete=3") {
		t.Errorf("args = %q, want --max-delete=3", args)
	}
	if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_SAFETY_ABORT ||
		!strings.Contains(err.Error(), "it would delete 10 files in the destination, and the limit is 3; it had copied its files and deleted 3 when it stopped") {
		t.Errorf("Run() = %v (code %v)", err, runner.CodeOf(err))
	}
	if res.ExitCode != 7 || res.Stats.Deletes != 3 {
		t.Errorf("result = %+v, want rclone's exit code and counters", res)
	}

	_, _, err = run(t, limit(func(o *syncrv1.RcloneTransferOptions) { o.DryRun = true }), scriptedRun{exit: 7, stderr: []string{refused, gaveUp, stats}})
	if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_SAFETY_ABORT || !strings.Contains(err.Error(), "it was a dry run, so nothing was changed") {
		t.Errorf("dry run = %v (code %v)", err, runner.CodeOf(err))
	}

	// Files that cannot be deleted use up the limit, a try at a time: the
	// reason counts then, scrubbed, not how many rclone thinks it deleted.
	failed := `{"level":"error","msg":"Couldn't delete: 403 denied for secret-two","object":"x1","objectType":"*sftp.Object"}`
	_, _, err = run(t, limit(), scriptedRun{exit: 7, stderr: []string{failed, refused, gaveUp, stats}})
	if msg := fmt.Sprint(err); runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED ||
		!strings.Contains(msg, "could not delete files in the destination: x1: Couldn't delete: 403 denied") ||
		strings.Contains(msg, "it would delete") || strings.Contains(msg, "secret-two") {
		t.Errorf("failed deletions = %v (code %v)", err, runner.CodeOf(err))
	}

	// Another fatal error, or a file named like the message, is not the limit.
	named := `{"level":"error","msg":"Failed to copy: denied","object":"Got fatal error on delete: --max-delete threshold reached"}`
	_, _, err = run(t, limit(), scriptedRun{exit: 7, stderr: []string{named, stats}})
	if runner.CodeOf(err) != syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED {
		t.Errorf("Run() = %v (code %v), want EXECUTION_FAILED", err, runner.CodeOf(err))
	}
}

func TestSyncNamesTheRootOfARemote(t *testing.T) {
	t.Parallel()
	job := syncJob(nil)
	job.Spec.GetRcloneTransfer().Source.Path = ""
	sup := &scriptedSupervisor{runs: map[string]scriptedRun{"lsf dst:out": {stdout: []string{"a"}}}}
	_, err := newScriptedRunner(t, sup).Run(t.Context(), job, nil)
	if err == nil || !strings.Contains(err.Error(), `the source folder "/" is empty`) {
		t.Errorf("Run() = %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(t.TempDir(), "*")); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
}
