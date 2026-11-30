package restic

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/link"
	"github.com/Zeptiny/Syncr/internal/worker/runner/scrub"
)

const (
	testSnapID1 = "948693b6b1b380704c307d1746e8b2b7d40369f114b769b5137413675f86e5a2"
	testSnapID2 = "cc7da9aec0bcd42dd3a3aef12feb51fe767b9edf66c435cb3d02d2f52678adab"
)

func TestDay2Args(t *testing.T) {
	t.Parallel()

	t.Run("unlock runs unlock, then list", func(t *testing.T) {
		t.Parallel()
		for _, removeAll := range []bool{false, true} {
			t.Run(fmt.Sprintf("remove_all=%v", removeAll), func(t *testing.T) {
				t.Parallel()
				var calls []call
				sup := &scriptSupervisor{handle: func(c call) reply {
					calls = append(calls, c)
					return reply{}
				}}
				te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
				spec := remoteSpec(func(s *syncrv1.JobSpec) {
					s.Operation = &syncrv1.JobSpec_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlock{
						Repository: remoteRepo(), RemoveAll: removeAll,
					}}
				})
				if _, _, err := te.run(spec); err != nil {
					t.Fatal(err)
				}
				if got := sup.verbs(); !slices.Equal(got, []string{"restic unlock", "restic list"}) {
					t.Fatalf("verbs = %v", got)
				}
				// restic unlock says what it removed only without --json.
				wantUnlock := append(slices.DeleteFunc(remoteGlobals(false), func(a string) bool { return a == "--json" }), "unlock")
				if removeAll {
					wantUnlock = append(wantUnlock, "--remove-all")
				}
				if !slices.Equal(calls[0].args, wantUnlock) {
					t.Errorf("unlock args = %q, want %q", calls[0].args, wantUnlock)
				}
				wantList := append(remoteGlobals(false), "--no-lock", "list", "locks")
				if !slices.Equal(calls[1].args, wantList) {
					t.Errorf("list args = %q, want %q", calls[1].args, wantList)
				}
			})
		}
	})

	t.Run("repair index, forget snapshots, tag", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name   string
			build  func() *syncrv1.JobSpec
			want   []string
			stdout []string
		}{
			{
				name: "repair index default",
				build: func() *syncrv1.JobSpec {
					return remoteSpec(func(s *syncrv1.JobSpec) {
						s.Operation = &syncrv1.JobSpec_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndex{
							Repository: remoteRepo(),
						}}
					})
				},
				want: append(remoteGlobals(true), "repair", "index"),
			},
			{
				name: "repair index read all packs",
				build: func() *syncrv1.JobSpec {
					return remoteSpec(func(s *syncrv1.JobSpec) {
						s.Operation = &syncrv1.JobSpec_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndex{
							Repository: remoteRepo(), ReadAllPacks: true,
						}}
					})
				},
				want: append(remoteGlobals(true), "repair", "index", "--read-all-packs"),
			},
			{
				name: "forget snapshots minimal",
				build: func() *syncrv1.JobSpec {
					return remoteSpec(func(s *syncrv1.JobSpec) {
						s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
							Repository: remoteRepo(), SnapshotIds: []string{testSnapID1},
						}}
					})
				},
				want: append(remoteGlobals(true), "forget", "--", testSnapID1),
			},
			{
				name: "forget snapshots full",
				build: func() *syncrv1.JobSpec {
					return remoteSpec(func(s *syncrv1.JobSpec) {
						s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
							Repository: remoteRepo(), SnapshotIds: []string{testSnapID1, testSnapID2}, Prune: true, DryRun: true,
						}}
					})
				},
				want: append(remoteGlobals(true), "forget", "--prune", "--dry-run", "--", testSnapID1, testSnapID2),
			},
			{
				name: "tag add and remove without set",
				build: func() *syncrv1.JobSpec {
					return remoteSpec(func(s *syncrv1.JobSpec) {
						s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
							Repository:  remoteRepo(),
							SnapshotIds: []string{testSnapID1, testSnapID2},
							AddTags:     []string{"offsite", "verified"},
							RemoveTags:  []string{"temp"},
						}}
					})
				},
				want:   append(remoteGlobals(true), "tag", "--add=offsite", "--add=verified", "--remove=temp", "--", testSnapID1, testSnapID2),
				stdout: []string{`{"message_type":"summary","changed_snapshots":0}`},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				te := newTestEnv(t)
				te.sup.exited(0).stdout = tc.stdout
				if _, _, err := te.run(tc.build()); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(te.sup.spec.Args, tc.want) {
					t.Errorf("args =\n  %q\nwant\n  %q", te.sup.spec.Args, tc.want)
				}
				for _, a := range te.sup.spec.Args {
					if strings.HasPrefix(a, "--set") {
						t.Errorf("unexpected --set flag in %q", te.sup.spec.Args)
					}
				}
			})
		}
	})

}

func TestDay2InvalidSpecs(t *testing.T) {
	t.Parallel()
	inv := syncrv1.JobErrorCode_JOB_ERROR_CODE_INVALID_SPEC
	tooMany := make([]string, maxSnapshotIDs+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("%064x", i+1)
	}
	tests := []struct {
		name  string
		build func(te *testEnv) *syncrv1.JobSpec
		code  syncrv1.JobErrorCode
	}{
		{"forget snapshots empty", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
					Repository: remoteRepo(),
				}}
			})
		}, inv},
		{"forget snapshots too many", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
					Repository: remoteRepo(), SnapshotIds: tooMany,
				}}
			})
		}, inv},
		{"forget snapshots short id", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1[:8]},
				}}
			})
		}, inv},
		{"forget snapshots latest", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
					Repository: remoteRepo(), SnapshotIds: []string{"latest"},
				}}
			})
		}, inv},
		{"forget snapshots duplicate", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1, testSnapID1},
				}}
			})
		}, inv},
		{"tag empty snapshot ids", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), AddTags: []string{"a"},
				}}
			})
		}, inv},
		{"tag too many snapshot ids", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), SnapshotIds: tooMany, AddTags: []string{"a"},
				}}
			})
		}, inv},
		{"tag short snapshot id", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1[:8]}, AddTags: []string{"a"},
				}}
			})
		}, inv},
		{"tag duplicate snapshot id", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1, testSnapID1}, AddTags: []string{"a"},
				}}
			})
		}, inv},
		{"tag without add or remove", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1},
				}}
			})
		}, inv},
		{"tag add reserved prefix", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1}, AddTags: []string{link.RemoteSourceTagPrefix + "123"},
				}}
			})
		}, inv},
		{"tag remove reserved prefix", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1}, RemoveTags: []string{link.RemoteSourceTagPrefix + "123"},
				}}
			})
		}, inv},
		{"tag overlapping add and remove", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1}, AddTags: []string{"dup"}, RemoveTags: []string{"dup"},
				}}
			})
		}, inv},
		{"tag comma", func(*testEnv) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1}, AddTags: []string{"a,b"},
				}}
			})
		}, inv},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := newTestEnv(t)
			spec := tc.build(te)
			_, err := te.runners[kindOf(spec)].Run(t.Context(), runnerJob(spec), func(_ runnerProgress) {})
			mustFail(t, err, tc.code)
			if te.sup.called != 0 {
				t.Errorf("restic started for invalid spec: args=%q", te.sup.spec.Args)
			}
		})
	}

	// Wrong operation for each new runner.
	wrong := remoteSpec(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticPrune{ResticPrune: &syncrv1.ResticPrune{Repository: remoteRepo()}}
	})
	te := newTestEnv(t)
	for _, kind := range []string{kindUnlock, kindRepairIndex, kindForgetSnapshots, kindTag} {
		_, err := te.runners[kind].Run(t.Context(), runnerJob(wrong), func(runnerProgress) {})
		mustFail(t, err, inv)
	}
}

func TestDay2Outputs(t *testing.T) {
	t.Parallel()

	t.Run("repair index fixture", func(t *testing.T) {
		t.Parallel()
		for _, readAll := range []bool{false, true} {
			te := newTestEnv(t)
			te.sup.exited(0).stdout = fixture(t, "repair_index.out")
			spec := remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndex{
					Repository: remoteRepo(), ReadAllPacks: readAll,
				}}
			})
			res, _, err := te.run(spec)
			if err != nil {
				t.Fatal(err)
			}
			out := res.Output.GetResticRepairIndex()
			if out == nil || out.GetReadAllPacks() != readAll {
				t.Errorf("output = %v, want read_all_packs=%v", out, readAll)
			}
		}
	})

	t.Run("tag fixture and edge cases", func(t *testing.T) {
		t.Parallel()
		tagSpec := func() *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
					Repository: remoteRepo(), SnapshotIds: []string{testSnapID1}, AddTags: []string{"t1"},
				}}
			})
		}

		// Golden fixture.
		te := newTestEnv(t)
		te.sup.exited(0).stdout = fixture(t, "tag.out")
		res, _, err := te.run(tagSpec())
		if err != nil {
			t.Fatal(err)
		}
		got := res.Output.GetResticTag()
		want := []*syncrv1.ResticTagChange{{
			OldSnapshotId: "c2a38b549bc2f894584555fdf2cfb5403d2f93af0673982a2bdd5200cfa78a81",
			NewSnapshotId: "6ef101a7329b92e1ae88c1c9fbfd460a62c4353c4fc9ac528ff49027d018da38",
		}}
		if got.GetChangedSnapshots() != 1 || !slices.EqualFunc(got.GetChanges(), want, func(a, b *syncrv1.ResticTagChange) bool { return proto.Equal(a, b) }) || len(res.Warnings) != 0 {
			t.Errorf("tag output = %v, warnings = %q", got, res.Warnings)
		}

		// No-op (already tagged, no ignored).
		te = newTestEnv(t)
		te.sup.exited(0).stdout = []string{`{"message_type":"summary","changed_snapshots":0}`}
		res, _, err = te.run(tagSpec())
		if err != nil || res.Output.GetResticTag().GetChangedSnapshots() != 0 || len(res.Warnings) != 0 {
			t.Errorf("noop tag = %v, %v, warnings=%q", res.Output, err, res.Warnings)
		}

		// Partial ignore: 1 changed + 1 ignored -> succeeds with warning.
		te = newTestEnv(t)
		te.sup.exited(0)
		te.sup.stdout = fixture(t, "tag.out")
		te.sup.stderr = []string{`Ignoring "` + testSnapID2 + `": failed to load snapshot [null]: open /repo/snapshots/` + testSnapID2 + `: no such file or directory`}
		res, _, err = te.run(tagSpec())
		if err != nil {
			t.Fatalf("partial ignore failed: %v", err)
		}
		if res.Output.GetResticTag().GetChangedSnapshots() != 1 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], testSnapID2) {
			t.Errorf("partial ignore = %v, warnings=%q", res.Output, res.Warnings)
		}

		// All ignored: changed=0 + Ignoring stderr -> NOT_FOUND.
		te = newTestEnv(t)
		te.sup.exited(0)
		te.sup.stdout = []string{`{"message_type":"summary","changed_snapshots":0}`}
		te.sup.stderr = []string{`Ignoring "` + testSnapID1 + `": failed to load snapshot [null]: no such file`}
		res, _, err = te.run(tagSpec())
		mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND)
		if res.Output != nil {
			t.Errorf("output must be nil on failure: %v", res.Output)
		}

		// Missing summary without ignored -> INTERNAL.
		te = newTestEnv(t)
		te.sup.exited(0)
		_, _, err = te.run(tagSpec())
		mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL)
	})

	t.Run("forget snapshots cases", func(t *testing.T) {
		t.Parallel()
		forgetSnapSpec := func(ids ...string) *syncrv1.JobSpec {
			return remoteSpec(func(s *syncrv1.JobSpec) {
				s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
					Repository: remoteRepo(), SnapshotIds: ids,
				}}
			})
		}

		// restic 0.19.1 prints empty stdout for explicit IDs without --keep-*.
		te := newTestEnv(t)
		te.sup.exited(0)
		res, _, err := te.run(forgetSnapSpec(testSnapID1, testSnapID2))
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Output.GetResticForgetSnapshots().GetRemovedSnapshotIds(); !slices.Equal(got, []string{testSnapID1, testSnapID2}) || len(res.Warnings) != 0 {
			t.Errorf("removed = %v, warnings = %q", got, res.Warnings)
		}

		// Partial ignore (including short prefix in Ignoring): derives removed and emits warning.
		te = newTestEnv(t)
		te.sup.exited(0)
		te.sup.stderr = []string{`Ignoring "` + testSnapID2[:8] + `": failed to load snapshot`}
		res, _, err = te.run(forgetSnapSpec(testSnapID1, testSnapID2))
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Output.GetResticForgetSnapshots().GetRemovedSnapshotIds(); !slices.Equal(got, []string{testSnapID1}) || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], testSnapID2[:8]) {
			t.Errorf("partial ignore removed = %v, warnings = %q", got, res.Warnings)
		}

		// All ignored -> NOT_FOUND.
		te = newTestEnv(t)
		te.sup.exited(0)
		te.sup.stderr = []string{
			`Ignoring "` + testSnapID1 + `": failed to load snapshot`,
			`Ignoring "` + testSnapID2 + `": failed to load snapshot`,
		}
		res, _, err = te.run(forgetSnapSpec(testSnapID1, testSnapID2))
		mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND)
		if res.Output != nil {
			t.Errorf("output must be nil on failure: %v", res.Output)
		}

		// JSON array stdout parses remove groups normally.
		te = newTestEnv(t)
		te.sup.exited(0).stdout = fixture(t, "forget.out")
		res, _, err = te.run(forgetSnapSpec(testSnapID1))
		if err != nil {
			t.Fatal(err)
		}
		if out := res.Output.GetResticForgetSnapshots(); !slices.Equal(out.GetRemovedSnapshotIds(), []string{testSnapID1}) || out.GetKeptCount() != 1 {
			t.Errorf("array forget output = %v", out)
		}
	})

	t.Run("unlock reports what it removed and what remains", func(t *testing.T) {
		t.Parallel()
		lock1 := fixture(t, "list_locks.out")[0]
		lock2 := strings.Repeat("ab", 32)
		tests := []struct {
			name          string
			unlock, after []string
			wantRemoved   int32
			wantRemaining int32
		}{
			{"two removed", []string{"successfully removed 2 locks"}, nil, 2, 0},
			{"one removed, one kept", fixture(t, "unlock.out"), []string{lock2, "noise"}, 1, 1},
			{"none removed", nil, []string{lock1}, 0, 1},
			// Another restic locked the repository after the unlock: the
			// removal still counts.
			{"a new lock meanwhile", fixture(t, "unlock.out"), []string{lock2}, 1, 1},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sup := &scriptSupervisor{handle: func(c call) reply {
					switch c.verb {
					case "unlock":
						return reply{stdout: tc.unlock}
					case "list":
						return reply{stdout: tc.after}
					}
					return reply{exit: 1}
				}}
				te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
				res, _, err := te.run(remoteSpec(func(s *syncrv1.JobSpec) {
					s.Operation = &syncrv1.JobSpec_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlock{Repository: remoteRepo()}}
				}))
				if err != nil {
					t.Fatal(err)
				}
				out := res.Output.GetResticUnlock()
				if out.GetRemovedLocks() != tc.wantRemoved || out.GetRemainingLocks() != tc.wantRemaining {
					t.Errorf("unlock output = %v, want removed=%d remaining=%d", out, tc.wantRemoved, tc.wantRemaining)
				}
			})
		}

		// A failure in either step fails the unlock job.
		for failStep := 1; failStep <= 2; failStep++ {
			t.Run(fmt.Sprintf("fail step %d", failStep), func(t *testing.T) {
				t.Parallel()
				step := 0
				sup := &scriptSupervisor{handle: func(call) reply {
					step++
					if step == failStep {
						return exitError(12, "Fatal: wrong password")
					}
					return reply{}
				}}
				te := newTestEnv(t, func(c *Config) { c.Supervisor = sup })
				_, _, err := te.run(remoteSpec(func(s *syncrv1.JobSpec) {
					s.Operation = &syncrv1.JobSpec_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlock{Repository: remoteRepo()}}
				}))
				mustFail(t, err, syncrv1.JobErrorCode_JOB_ERROR_CODE_WRONG_PASSWORD)
				if step != failStep {
					t.Errorf("ran %d steps, expected to stop at step %d", step, failStep)
				}
			})
		}
	})
}

// TestForgetKeptWhenPruneStops: a forget with --prune whose prune stops in
// its plan's checks had removed its snapshots: the failed job keeps the
// forget's output (runner.Result.Kept). Any other failure keeps nothing.
func TestForgetKeptWhenPruneStops(t *testing.T) {
	t.Parallel()
	policy := remoteSpec(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForget{ResticForget: &syncrv1.ResticForget{
			Repository: remoteRepo(), Policy: &syncrv1.ResticRetentionPolicy{KeepLast: 1}, Prune: true,
		}}
	})
	chosen := remoteSpec(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
			Repository: remoteRepo(), SnapshotIds: []string{testSnapID1, testSnapID2}, Prune: true,
		}}
	})
	exitLine := func(msg string) string {
		return `{"message_type":"exit_error","code":1,"message":"` + msg + `"}`
	}
	mismatch := fixture(t, "forget_prune_size_mismatch.err")
	ignored := `Ignoring "` + testSnapID2 + `": no matching ID found for prefix "` + testSnapID2 + `"`
	tests := []struct {
		name           string
		spec           *syncrv1.JobSpec
		stdout, stderr []string
		code           syncrv1.JobErrorCode
		removed        []string // nil: no output kept
		warnings       int
	}{
		{"retention, size mismatch", policy, fixture(t, "forget.out"), mismatch,
			syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED, []string{testSnapID1}, 0},
		{"retention, index not complete", policy, fixture(t, "forget.out"), []string{exitLine("Fatal: index is not complete")},
			syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED, []string{testSnapID1}, 0},
		{"chosen snapshots, packs missing, one not found", chosen, nil, []string{ignored, exitLine("Fatal: packs from index missing in repo")},
			syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED, []string{testSnapID1}, 1},
		{"chosen snapshots, size mismatch", chosen, nil, mismatch,
			syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED, []string{testSnapID1, testSnapID2}, 0},
		{"a removal that failed", policy, fixture(t, "forget.out"), []string{exitLine("failed to remove one or more snapshots")},
			syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED, nil, 0},
		{"another failure of the prune", chosen, nil, []string{exitLine("Fatal: unable to save index")},
			syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED, nil, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := newTestEnv(t)
			te.sup.exited(exitFatal)
			te.sup.stdout, te.sup.stderr = tc.stdout, tc.stderr
			res, _, err := te.run(tc.spec)
			mustFail(t, err, tc.code)
			out := res.Output.GetResticForget()
			if tc.spec.GetResticForgetSnapshots() != nil {
				out = res.Output.GetResticForgetSnapshots()
			}
			if tc.removed == nil {
				if res.Output != nil || res.Kept || len(res.Warnings) != 0 {
					t.Errorf("output = %v, kept %v, warnings %q; want none", res.Output, res.Kept, res.Warnings)
				}
				return
			}
			if !res.Kept || !slices.Equal(out.GetRemovedSnapshotIds(), tc.removed) || len(res.Warnings) != tc.warnings {
				t.Errorf("output = %v, kept %v, warnings %q; want removed %v", res.Output, res.Kept, res.Warnings, tc.removed)
			}
		})
	}
}

// TestTagPartlyDone: restic tag goes on past a snapshot it does not find or
// cannot change, and exits with 0. A job that changed or found some of its
// snapshots succeeds with a warning for each of the others; one that found
// none fails NOT_FOUND, one that could change none fails EXECUTION_FAILED.
func TestTagPartlyDone(t *testing.T) {
	t.Parallel()
	spec := remoteSpec(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
			Repository: remoteRepo(), SnapshotIds: []string{testSnapID1, testSnapID2}, AddTags: []string{"keep"},
		}}
	})
	none := `{"message_type":"summary","changed_snapshots":0}`
	ignored := func(id string) string { return `Ignoring "` + id + `": no matching ID found for prefix "` + id + `"` }
	failed := `unable to modify the tags for snapshot ID "` + testSnapID2 + `", ignoring: save snapshot: ` + testSecret + ` refused`
	tests := []struct {
		name           string
		stdout, stderr []string
		code           syncrv1.JobErrorCode // 0: succeeds
		warnings       []string
	}{
		{"one already tagged, one missing", []string{none}, []string{ignored(testSnapID2)}, 0,
			[]string{"snapshot " + testSnapID2 + " was not found and was ignored"}},
		{"both missing", []string{none}, []string{ignored(testSnapID1), ignored(testSnapID2)}, syncrv1.JobErrorCode_JOB_ERROR_CODE_NOT_FOUND, nil},
		{"one changed, one not changed", fixture(t, "tag.out"), []string{failed}, 0,
			[]string{"restic could not change the tags of snapshot " + testSnapID2[:8] + ": save snapshot: " + scrub.Placeholder + " refused"}},
		{"none changed", []string{none}, []string{failed}, syncrv1.JobErrorCode_JOB_ERROR_CODE_EXECUTION_FAILED, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := newTestEnv(t)
			te.sup.exited(0)
			te.sup.stdout, te.sup.stderr = tc.stdout, tc.stderr
			res, _, err := te.run(spec)
			if tc.code != 0 {
				mustFail(t, err, tc.code)
				if strings.Contains(err.Error(), testSecret) {
					t.Errorf("error = %q", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(res.Warnings, tc.warnings) {
				t.Errorf("warnings = %q, want %q", res.Warnings, tc.warnings)
			}
		})
	}

	// Only forget_snapshots and tag read "Ignoring": a retention that
	// skips a snapshot it cannot load gets no "not found" warning.
	te := newTestEnv(t)
	te.sup.exited(0).stdout = fixture(t, "forget.out")
	te.sup.stderr = []string{ignored(testSnapID2)}
	res, _, err := te.run(remoteSpec(func(s *syncrv1.JobSpec) {
		s.Operation = &syncrv1.JobSpec_ResticForget{ResticForget: &syncrv1.ResticForget{
			Repository: remoteRepo(), Policy: &syncrv1.ResticRetentionPolicy{KeepLast: 1},
		}}
	}))
	if err != nil || len(res.Warnings) != 0 {
		t.Errorf("retention: %v, warnings %q", err, res.Warnings)
	}
}
