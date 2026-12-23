package restic

import (
	"context"
	"slices"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/proc"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

// TestGoneSnapshots: a forget or a tag gives restic only those of its
// snapshots that are there, fails NOT_FOUND without running it when none is
// left, and gives it all of them when the look-up fails. An operation that
// names no snapshot looks nothing up.
func TestGoneSnapshots(t *testing.T) {
	t.Parallel()
	ids := []string{testSnapID1, testSnapID2}
	specs := map[string]*syncrv1.JobSpec{
		"forget": remoteSpec(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{Repository: remoteRepo(), SnapshotIds: ids}}
		}),
		"tag": remoteSpec(func(s *syncrv1.JobSpec) {
			s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{Repository: remoteRepo(), SnapshotIds: ids, AddTags: []string{"keep"}}}
		}),
	}
	for verb, spec := range specs {
		for _, tc := range []struct {
			name   string
			lookup reply
			want   []string // the snapshots restic gets; nil: it does not run
			warned []string
		}{
			{"all there", reply{stdout: []string{srcDocs, testSnapID2, testSnapID1}}, ids, nil},
			{"one gone", reply{stdout: []string{srcDocs, testSnapID2}}, []string{testSnapID2}, []string{testSnapID1}},
			{"none left", reply{stdout: []string{srcDocs}}, nil, nil},
			{"an empty repository", reply{}, nil, nil},
			{"the look-up fails", exitError(exitFatal, "Fatal: unable to list files"), ids, nil},
		} {
			t.Run(verb+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				sup := &scriptSupervisor{handle: func(c call) reply {
					if isLookup(c.args) {
						return tc.lookup
					}
					return reply{stdout: []string{`{"message_type":"summary","changed_snapshots":0}`}}
				}}
				te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
				res, _, err := te.run(spec)
				if want := append(remoteGlobals(false), "--no-lock", "list", "snapshots"); !slices.Equal(sup.calls[0].args, want) {
					t.Errorf("look-up args = %q, want %q", sup.calls[0].args, want)
				}
				if tc.want == nil {
					mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND)
					if len(sup.calls) != 1 || res.Output != nil || !strings.HasSuffix(err.Error(), "not found: "+strings.Join(ids, ", ")) {
						t.Errorf("error = %v, output %v, calls %q", err, res.Output, sup.verbs())
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				args := sup.calls[1].args
				if i := slices.Index(args, "--"); len(sup.calls) != 2 || sup.calls[1].verb != verb || !slices.Equal(args[i+1:], tc.want) {
					t.Errorf("calls %q, args = %q, want the snapshots %q", sup.verbs(), args, tc.want)
				}
				if len(res.Warnings) != len(tc.warned) || (len(tc.warned) > 0 && !strings.Contains(res.Warnings[0], tc.warned[0])) {
					t.Errorf("warnings = %q, want one for each of %q", res.Warnings, tc.warned)
				}
			})
		}
	}

	// A job cancelled during the look-up stays cancelled.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sup := &scriptSupervisor{handle: func(call) reply {
		cancel()
		return reply{err: &proc.CanceledError{Path: fakeResticBin, ExitCode: -1, Cause: context.Canceled}}
	}}
	te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
	if _, err := te.runners[kindTag].Run(ctx, runnerJob(specs["tag"]), func(runner.Progress) {}); !runner.Canceled(err) || len(sup.calls) != 1 {
		t.Errorf("cancelled: %v, calls %q", err, sup.verbs())
	}
}

// TestSnapshotLookup: only the IDs of snapshot files count, whole or by
// their prefix.
func TestSnapshotLookup(t *testing.T) {
	t.Parallel()
	_, l := lookUpSnapshots(remoteRepo(), []string{testSnapID1, testSnapID2[:8], "deadbeef"})
	for _, line := range []string{"", "deadbeef", testSnapID1 + "\r", "  " + testSnapID2, "Fatal: deadbeef"} {
		l.line(proc.Line{Data: []byte(line)})
	}
	if got := l.gone(); !slices.Equal(got, []string{"deadbeef"}) {
		t.Errorf("gone = %q", got)
	}
}
