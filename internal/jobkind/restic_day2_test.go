package jobkind_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
	"github.com/Zeptiny/Syncr/internal/link"
)

const (
	fullSnap1 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	fullSnap2 = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

func unlockDef(removeAll bool) *syncrv1.JobDefinition {
	return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlockDefinition{
		RepositoryId: testRepoID,
		RemoveAll:    removeAll,
	}}}
}

func repairIndexDef(readAll bool) *syncrv1.JobDefinition {
	return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndexDefinition{
		RepositoryId: testRepoID,
		ReadAllPacks: readAll,
	}}}
}

func forgetSnapshotsDef(mutate ...func(*syncrv1.ResticForgetSnapshotsDefinition)) *syncrv1.JobDefinition {
	d := &syncrv1.ResticForgetSnapshotsDefinition{
		RepositoryId: testRepoID,
		SnapshotIds:  []string{fullSnap1},
	}
	for _, m := range mutate {
		m(d)
	}
	return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticForgetSnapshots{ResticForgetSnapshots: d}}
}

func tagDef(mutate ...func(*syncrv1.ResticTagDefinition)) *syncrv1.JobDefinition {
	d := &syncrv1.ResticTagDefinition{
		RepositoryId: testRepoID,
		SnapshotIds:  []string{fullSnap1},
		AddTags:      []string{"important"},
	}
	for _, m := range mutate {
		m(d)
	}
	return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticTag{ResticTag: d}}
}

func TestValidFullSnapshotID(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]bool{
		fullSnap1:                     true,
		fullSnap2:                     true,
		"1a2b3c4d":                    false,
		strings.Repeat("a", 63):       false,
		strings.Repeat("a", 65):       false,
		strings.ToUpper(fullSnap1):    false,
		"g" + strings.Repeat("a", 63): false,
		"":                            false,
	} {
		if got := jobkind.ValidFullSnapshotID(s); got != want {
			t.Errorf("ValidFullSnapshotID(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestResticDay2Properties(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	key := "restic-repo:" + testRepoID

	tests := []struct {
		kind        string
		label       string
		scheduleWhy string
		features    []string
		def         *syncrv1.JobDefinition
		keys        []string
	}{
		{
			kind: "restic_unlock", label: "Unlock", scheduleWhy: "unlocks are run on demand",
			features: []string{link.FeatureResticV2, link.FeatureResticDay2}, def: unlockDef(false), keys: []string{key},
		},
		{
			kind: "restic_repair_index", label: "Repair index", scheduleWhy: "index repairs are run on demand",
			features: []string{link.FeatureResticV2, link.FeatureResticDay2}, def: repairIndexDef(false), keys: []string{key},
		},
		{
			kind: "restic_forget_snapshots", label: "Forget snapshots", scheduleWhy: "forgetting specific snapshots is run on demand",
			features: []string{link.FeatureResticV2, link.FeatureResticDay2}, def: forgetSnapshotsDef(), keys: []string{key},
		},
		{
			kind: "restic_tag", label: "Tag snapshots", scheduleWhy: "tagging snapshots is run on demand",
			features: []string{link.FeatureResticV2, link.FeatureResticDay2}, def: tagDef(), keys: []string{key},
		},
	}
	for _, tt := range tests {
		if got := r.Label(tt.kind); got != tt.label {
			t.Errorf("Label(%s) = %q, want %q", tt.kind, got, tt.label)
		}
		if ok, why := r.Schedulable(tt.kind); ok || why != tt.scheduleWhy {
			t.Errorf("Schedulable(%s) = (%v, %q), want (false, %q)", tt.kind, ok, why, tt.scheduleWhy)
		}
		if ok, why := r.UserStartable(tt.kind); !ok || why != "" {
			t.Errorf("UserStartable(%s) = (%v, %q), want (true, \"\")", tt.kind, ok, why)
		}
		if got := r.RequiredFeatures(tt.kind); !slices.Equal(got, tt.features) {
			t.Errorf("RequiredFeatures(%s) = %v, want %v", tt.kind, got, tt.features)
		}
		gotKind, refs, err := r.Check(tt.def)
		if err != nil || gotKind != tt.kind {
			t.Errorf("Check(%s) = (%q, %v)", tt.kind, gotKind, err)
			continue
		}
		if !slices.Equal(refs.ConcurrencyKeys, tt.keys) {
			t.Errorf("ConcurrencyKeys(%s) = %v, want %v", tt.kind, refs.ConcurrencyKeys, tt.keys)
		}
	}
}

func TestResticDay2CheckAndRefs(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	id := repoID(t)

	tests := []struct {
		name      string
		def       *syncrv1.JobDefinition
		wantKind  string
		wantTerms []string
	}{
		{
			name: "unlock", def: unlockDef(true), wantKind: "restic_unlock",
			wantTerms: []string{"unlock"},
		},
		{
			name: "repair index", def: repairIndexDef(true), wantKind: "restic_repair_index",
			wantTerms: []string{"repair index"},
		},
		{
			name: "forget snapshots", def: forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) {
				d.SnapshotIds = []string{fullSnap1, fullSnap2}
			}), wantKind: "restic_forget_snapshots",
			wantTerms: []string{"forget snapshots", fullSnap1, fullSnap2},
		},
		{
			name: "tag snapshots", def: tagDef(func(d *syncrv1.ResticTagDefinition) {
				d.RemoveTags = []string{"stale"}
			}), wantKind: "restic_tag",
			wantTerms: []string{"tag", fullSnap1, "important", "stale"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			kind, refs, err := r.Check(tt.def)
			if err != nil {
				t.Fatalf("Check = %v", err)
			}
			if kind != tt.wantKind {
				t.Errorf("kind = %q, want %q", kind, tt.wantKind)
			}
			if refs.RepositoryID != id {
				t.Errorf("refs.RepositoryID = %v, want %v", refs.RepositoryID, id)
			}
			if !slices.Equal(refs.SearchTerms, tt.wantTerms) {
				t.Errorf("SearchTerms = %q, want %q", refs.SearchTerms, tt.wantTerms)
			}
		})
	}
}

func TestResticDay2CheckRejects(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	hundredAndOneSnaps := make([]string, 101)
	for i := range hundredAndOneSnaps {
		hundredAndOneSnaps[i] = fmt.Sprintf("%064x", i+1)
	}

	tests := []struct {
		name  string
		def   *syncrv1.JobDefinition
		field string
	}{
		{"unlock without repo", &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlockDefinition{}}}, "definition.restic_unlock.repository_id"},
		{"repair index without repo", &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndexDefinition{}}}, "definition.restic_repair_index.repository_id"},
		{"forget snapshots without repo", forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) { d.RepositoryId = "" }), "definition.restic_forget_snapshots.repository_id"},
		{"forget snapshots empty list", forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) { d.SnapshotIds = nil }), "definition.restic_forget_snapshots.snapshot_ids"},
		{"forget snapshots too many", forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) { d.SnapshotIds = hundredAndOneSnaps }), "definition.restic_forget_snapshots.snapshot_ids"},
		{"forget snapshots short id", forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) { d.SnapshotIds = []string{"1a2b3c4d"} }), "definition.restic_forget_snapshots.snapshot_ids[0]"},
		{"forget snapshots uppercase id", forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) { d.SnapshotIds = []string{strings.ToUpper(fullSnap1)} }), "definition.restic_forget_snapshots.snapshot_ids[0]"},
		{"forget snapshots duplicate id", forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) { d.SnapshotIds = []string{fullSnap1, fullSnap1} }), "definition.restic_forget_snapshots.snapshot_ids[1]"},
		{"tag without repo", tagDef(func(d *syncrv1.ResticTagDefinition) { d.RepositoryId = "" }), "definition.restic_tag.repository_id"},
		{"tag empty snapshots", tagDef(func(d *syncrv1.ResticTagDefinition) { d.SnapshotIds = nil }), "definition.restic_tag.snapshot_ids"},
		{"tag too many snapshots", tagDef(func(d *syncrv1.ResticTagDefinition) { d.SnapshotIds = hundredAndOneSnaps }), "definition.restic_tag.snapshot_ids"},
		{"tag bad snapshot id", tagDef(func(d *syncrv1.ResticTagDefinition) { d.SnapshotIds = []string{"12345678"} }), "definition.restic_tag.snapshot_ids[0]"},
		{"tag empty add and remove", tagDef(func(d *syncrv1.ResticTagDefinition) { d.AddTags = nil; d.RemoveTags = nil }), "definition.restic_tag.add_tags"},
		{"tag empty add element", tagDef(func(d *syncrv1.ResticTagDefinition) { d.AddTags = []string{""} }), "definition.restic_tag.add_tags[0]"},
		{"tag reserved remote-source prefix add", tagDef(func(d *syncrv1.ResticTagDefinition) { d.AddTags = []string{link.RemoteSourceTagPrefix + "foo"} }), "definition.restic_tag.add_tags[0]"},
		{"tag reserved remote-source prefix remove", tagDef(func(d *syncrv1.ResticTagDefinition) {
			d.AddTags = nil
			d.RemoveTags = []string{link.RemoteSourceTagPrefix + "foo"}
		}), "definition.restic_tag.remove_tags[0]"},
		{"tag overlap add and remove", tagDef(func(d *syncrv1.ResticTagDefinition) { d.RemoveTags = []string{"important"} }), "definition.restic_tag.remove_tags[0]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := r.Check(tt.def)
			if !isValidation(err, tt.field) {
				t.Errorf("Check = %v, want validation on %s", err, tt.field)
			}
		})
	}
}

// TestResticDay2Unschedulable: schedules refuse the day-2 kinds as a whole
// (Schedulable), so none of them needs one-shot fields too.
func TestResticDay2Unschedulable(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	for _, def := range []*syncrv1.JobDefinition{unlockDef(false), repairIndexDef(false), forgetSnapshotsDef(), tagDef()} {
		kind := jobkind.KindOf(def)
		if ok, why := r.Schedulable(kind); ok || why == "" {
			t.Errorf("Schedulable(%s) = %v, %q; want it refused with a reason", kind, ok, why)
		}
		if err := r.CheckSchedulable(def); err != nil {
			t.Errorf("CheckSchedulable(%s) = %v, want no one-shot fields", kind, err)
		}
	}
}

func TestResticDay2Build(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	S3 := s3Remote(rid(1), "bucket")
	onS3 := &syncrv1.ResticRepository{Location: sloc("r1", "bucket/restic/photos"), Password: "repo-secret"}
	s3Defs := []*syncrv1.RemoteDefinition{rdef("r1", S3)}

	tests := []struct {
		name string
		def  *syncrv1.JobDefinition
		in   jobkind.Resolved
		want *syncrv1.JobSpec
	}{
		{
			name: "unlock", def: unlockDef(true), in: resolved(t, S3, "restic/photos"),
			want: &syncrv1.JobSpec{Remotes: s3Defs, Operation: &syncrv1.JobSpec_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlock{
				Repository: onS3, RemoveAll: true,
			}}},
		},
		{
			name: "repair index", def: repairIndexDef(true), in: resolved(t, S3, "restic/photos"),
			want: &syncrv1.JobSpec{Remotes: s3Defs, Operation: &syncrv1.JobSpec_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndex{
				Repository: onS3, ReadAllPacks: true,
			}}},
		},
		{
			name: "forget snapshots", def: forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) {
				d.Prune, d.DryRun = true, true
			}), in: resolved(t, S3, "restic/photos"),
			want: &syncrv1.JobSpec{Remotes: s3Defs, Operation: &syncrv1.JobSpec_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshots{
				Repository: onS3, SnapshotIds: []string{fullSnap1}, Prune: true, DryRun: true,
			}}},
		},
		{
			name: "tag", def: tagDef(func(d *syncrv1.ResticTagDefinition) {
				d.RemoveTags = []string{"old"}
			}), in: resolved(t, S3, "restic/photos"),
			want: &syncrv1.JobSpec{Remotes: s3Defs, Operation: &syncrv1.JobSpec_ResticTag{ResticTag: &syncrv1.ResticTag{
				Repository: onS3, SnapshotIds: []string{fullSnap1}, AddTags: []string{"important"}, RemoveTags: []string{"old"},
			}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := r.Build(tt.def, tt.in)
			if err != nil {
				t.Fatalf("Build = %v", err)
			}
			if !proto.Equal(got, tt.want) {
				t.Errorf("Build =\n%v\nwant\n%v", got, tt.want)
			}
		})
	}
}

func TestResticDay2DescribeAndSummarize(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	names := jobkind.Names{Repositories: map[domain.ResticRepoID]string{repoID(t): "Photos vault"}}

	describeTests := []struct {
		def  *syncrv1.JobDefinition
		want string
	}{
		{unlockDef(false), "Unlock Photos vault"},
		{unlockDef(true), "Unlock Photos vault (remove all locks)"},
		{repairIndexDef(false), "Repair index of Photos vault"},
		{repairIndexDef(true), "Repair index of Photos vault (read all packs)"},
		{forgetSnapshotsDef(), "Forget snapshot 01234567 from Photos vault"},
		{forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) {
			d.SnapshotIds = []string{fullSnap1, fullSnap2}
			d.Prune, d.DryRun = true, true
		}), "Forget 2 snapshots from Photos vault, then prune (dry run)"},
		{tagDef(), "Tag snapshot 01234567 in Photos vault"},
		{tagDef(func(d *syncrv1.ResticTagDefinition) {
			d.SnapshotIds = []string{fullSnap1, fullSnap2}
		}), "Tag 2 snapshots in Photos vault"},
	}
	for _, tt := range describeTests {
		if got := r.Describe(tt.def, names); got != tt.want {
			t.Errorf("Describe = %q, want %q", got, tt.want)
		}
	}

	summarizeTests := []struct {
		name string
		kind string
		def  *syncrv1.JobDefinition
		out  *syncrv1.JobOutput
		want []jobkind.Detail
	}{
		{
			name: "unlock",
			kind: "restic_unlock",
			def:  unlockDef(false),
			out:  &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlockOutput{RemovedLocks: 2, RemainingLocks: 1}}},
			want: []jobkind.Detail{{"Removed", "2 locks"}, {"Remaining", "1 lock"}},
		},
		{
			name: "repair index read all",
			kind: "restic_repair_index",
			def:  repairIndexDef(true),
			out:  &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndexOutput{ReadAllPacks: true}}},
			want: []jobkind.Detail{{"Mode", "Read all packs"}},
		},
		{
			name: "forget snapshots dry run",
			kind: "restic_forget_snapshots",
			def:  forgetSnapshotsDef(func(d *syncrv1.ResticForgetSnapshotsDefinition) { d.DryRun = true }),
			out:  &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetOutput{RemovedSnapshotIds: []string{fullSnap1}, KeptCount: 5}}},
			want: []jobkind.Detail{{"Would remove", "1 snapshot"}, {"Kept", "5 snapshots"}},
		},
		{
			name: "tag single new snapshot",
			kind: "restic_tag",
			def:  tagDef(),
			out: &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticTag{ResticTag: &syncrv1.ResticTagOutput{
				ChangedSnapshots: 1, Changes: []*syncrv1.ResticTagChange{{OldSnapshotId: fullSnap1, NewSnapshotId: fullSnap2}},
			}}},
			want: []jobkind.Detail{{"Changed", "1 snapshot"}, {"New ID", "01234567 → fedcba98"}},
		},
		{
			name: "tag several snapshots",
			kind: "restic_tag",
			def:  tagDef(),
			out: &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticTag{ResticTag: &syncrv1.ResticTagOutput{
				ChangedSnapshots: 2, Changes: []*syncrv1.ResticTagChange{
					{OldSnapshotId: fullSnap1, NewSnapshotId: fullSnap2}, {OldSnapshotId: fullSnap2, NewSnapshotId: fullSnap1},
				},
			}}},
			want: []jobkind.Detail{{"Changed", "2 snapshots"}, {"New IDs", "2 snapshots"}},
		},
		{
			name: "tag that changed nothing",
			kind: "restic_tag",
			def:  tagDef(),
			out:  &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticTag{ResticTag: &syncrv1.ResticTagOutput{}}},
			want: []jobkind.Detail{{"Changed", "0 snapshots"}},
		},
	}
	for _, tt := range summarizeTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var raw []byte
			if tt.out != nil {
				var err error
				if raw, err = proto.Marshal(tt.out); err != nil {
					t.Fatal(err)
				}
			}
			got := r.Summarize(tt.kind, tt.def, raw)
			if !slices.Equal(got, tt.want) {
				t.Errorf("Summarize = %+v, want %+v", got, tt.want)
			}
		})
	}
}
