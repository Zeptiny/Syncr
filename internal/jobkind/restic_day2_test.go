package jobkind_test

import (
	"errors"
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

	// srcRepoIDStr is the source repository of copyDef (testRepoID is its
	// destination), with srcResticID as its restic ID.
	srcRepoIDStr = "0195f0a4-3b7c-7d1e-9f00-00000000bbbb"
	srcResticID  = "f0e1d2c3b4a5968778695a4b3c2d1e0ff0e1d2c3b4a5968778695a4b3c2d1e0f"
)

func srcRepoID(t *testing.T) domain.ResticRepoID {
	t.Helper()
	id, err := domain.ParseResticRepoID(srcRepoIDStr)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// copyDef copies from srcRepoIDStr into testRepoID.
func copyDef(mutate ...func(*syncrv1.ResticCopyDefinition)) *syncrv1.JobDefinition {
	d := &syncrv1.ResticCopyDefinition{SourceRepositoryId: srcRepoIDStr, DestinationRepositoryId: testRepoID}
	for _, m := range mutate {
		m(d)
	}
	return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticCopy{ResticCopy: d}}
}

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
	tests = append(tests, struct {
		kind        string
		label       string
		scheduleWhy string
		features    []string
		def         *syncrv1.JobDefinition
		keys        []string
	}{
		kind: "restic_copy", label: "Copy snapshots",
		features: []string{link.FeatureResticV2, link.FeatureResticCopy}, def: copyDef(),
		keys: []string{key, "restic-repo:" + srcRepoIDStr},
	})
	for _, tt := range tests {
		if got := r.Label(tt.kind); got != tt.label {
			t.Errorf("Label(%s) = %q, want %q", tt.kind, got, tt.label)
		}
		if ok, why := r.Schedulable(tt.kind); ok != (tt.scheduleWhy == "") || why != tt.scheduleWhy {
			t.Errorf("Schedulable(%s) = (%v, %q), want why %q", tt.kind, ok, why, tt.scheduleWhy)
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
			if refs.RepositoryID != id || !refs.SourceRepositoryID.IsZero() {
				t.Errorf("refs repositories = %v, %v; want %v, none", refs.RepositoryID, refs.SourceRepositoryID, id)
			}
			if !slices.Equal(refs.SearchTerms, tt.wantTerms) {
				t.Errorf("SearchTerms = %q, want %q", refs.SearchTerms, tt.wantTerms)
			}
		})
	}
}

// TestResticCopyCheck: a copy refers to its destination (RepositoryID) and
// its source (SourceRepositoryID), and its search terms are the snapshot
// IDs or the filters.
func TestResticCopyCheck(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	kind, refs, err := r.Check(copyDef(func(d *syncrv1.ResticCopyDefinition) {
		d.Tags = []string{"daily"}
		d.Host = "nas-01"
		d.Paths = []string{"/srv/photos", `C:\Users\ada`}
	}))
	if err != nil || kind != "restic_copy" {
		t.Fatalf("Check = %q, %v", kind, err)
	}
	if refs.RepositoryID != repoID(t) || refs.SourceRepositoryID != srcRepoID(t) {
		t.Errorf("refs repositories = %v, %v; want the destination and the source", refs.RepositoryID, refs.SourceRepositoryID)
	}
	if !slices.Equal(refs.RepositoryIDs(), []domain.ResticRepoID{repoID(t), srcRepoID(t)}) {
		t.Errorf("RepositoryIDs = %v", refs.RepositoryIDs())
	}
	if want := []string{"copy", "daily", "nas-01", "/srv/photos", `C:\Users\ada`}; !slices.Equal(refs.SearchTerms, want) {
		t.Errorf("SearchTerms = %q, want %q", refs.SearchTerms, want)
	}
	_, refs, err = r.Check(copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = []string{fullSnap1, fullSnap2} }))
	if want := []string{"copy", fullSnap1, fullSnap2}; err != nil || !slices.Equal(refs.SearchTerms, want) {
		t.Errorf("Check(snapshot IDs): SearchTerms = %q, %v; want %q", refs.SearchTerms, err, want)
	}
	if len(refs.RemoteIDs) != 0 {
		t.Errorf("RemoteIDs = %v, want none (the jobs service adds the repositories' remotes)", refs.RemoteIDs)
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
		{"copy without definition", &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticCopy{}}, "definition.restic_copy"},
		{"copy without source", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SourceRepositoryId = "" }), "definition.restic_copy.source_repository_id"},
		{"copy bad source", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SourceRepositoryId = "nope" }), "definition.restic_copy.source_repository_id"},
		{"copy without destination", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.DestinationRepositoryId = "" }), "definition.restic_copy.destination_repository_id"},
		{"copy into its source", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SourceRepositoryId = testRepoID }), "definition.restic_copy.destination_repository_id"},
		{"copy short snapshot id", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = []string{"12345678"} }), "definition.restic_copy.snapshot_ids[0]"},
		{"copy duplicate snapshot id", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = []string{fullSnap1, fullSnap1} }), "definition.restic_copy.snapshot_ids[1]"},
		{"copy too many snapshots", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = hundredAndOneSnaps }), "definition.restic_copy.snapshot_ids"},
		{"copy empty tag", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.Tags = []string{""} }), "definition.restic_copy.tags[0]"},
		{"copy tag with a comma", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.Tags = []string{"a,b"} }), "definition.restic_copy.tags[0]"},
		{"copy host with a line break", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.Host = "nas\n01" }), "definition.restic_copy.host"},
		{"copy empty path", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.Paths = []string{""} }), "definition.restic_copy.paths[0]"},
		{"copy path with a line break", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.Paths = []string{"/srv", "/a\nb"} }), "definition.restic_copy.paths[1]"},
		{"copy path not UTF-8", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.Paths = []string{"/srv/\xff"} }), "definition.restic_copy.paths[0]"},
		{"copy too many paths", copyDef(func(d *syncrv1.ResticCopyDefinition) { d.Paths = slices.Repeat([]string{"/a"}, 101) }), "definition.restic_copy.paths"},
		// restic would look for the named snapshots' copies only among the
		// destination's snapshots the filters select.
		{"copy snapshots with a tag filter", copyDef(func(d *syncrv1.ResticCopyDefinition) {
			d.SnapshotIds, d.Tags = []string{fullSnap1}, []string{"daily"}
		}), "definition.restic_copy.tags"},
		{"copy snapshots with a host filter", copyDef(func(d *syncrv1.ResticCopyDefinition) {
			d.SnapshotIds, d.Host = []string{fullSnap1}, "nas-01"
		}), "definition.restic_copy.host"},
		{"copy snapshots with a path filter", copyDef(func(d *syncrv1.ResticCopyDefinition) {
			d.SnapshotIds, d.Paths = []string{fullSnap1}, []string{"/srv"}
		}), "definition.restic_copy.paths"},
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

// TestResticCopySchedulable: a copy can be scheduled, without snapshot IDs,
// which are for a single run.
func TestResticCopySchedulable(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	if ok, why := r.Schedulable("restic_copy"); !ok {
		t.Errorf("Schedulable(restic_copy) = false, %q", why)
	}
	if err := r.CheckSchedulable(copyDef(func(d *syncrv1.ResticCopyDefinition) { d.Tags = []string{"daily"} })); err != nil {
		t.Errorf("CheckSchedulable(filters) = %v", err)
	}
	err := r.CheckSchedulable(copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = []string{fullSnap1} }))
	if !isValidation(err, "definition.restic_copy.snapshot_ids") {
		t.Errorf("CheckSchedulable(snapshot IDs) = %v, want the one-shot field", err)
	}
	if ok, why := r.LabelTargetAllowed(copyDef()); !ok {
		t.Errorf("LabelTargetAllowed = false, %q", why)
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

// TestResticCopyBuild: a copy's spec holds both repositories, on remotes
// with distinct aliases (a remote they share is defined once), and is
// refused for two records of one restic repository.
func TestResticCopyBuild(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	S3 := s3Remote(rid(1), "bucket")
	SFTP := sftpRemote(rid(2), "/srv/offsite")
	dst, src := repoID(t), srcRepoID(t)
	repos := func(srcRemote domain.RemoteID, srcRestic string) map[domain.ResticRepoID]jobkind.Repository {
		return map[domain.ResticRepoID]jobkind.Repository{
			dst: {ID: dst, RemoteID: S3.ID, Path: "restic/photos", Password: "dst-secret", ResticID: testResticID},
			src: {ID: src, RemoteID: srcRemote, Path: "nas", Password: "src-secret", ResticID: srcRestic},
		}
	}
	def := copyDef(func(d *syncrv1.ResticCopyDefinition) {
		d.Tags = []string{"nightly"}
		d.Host = "nas-01"
		d.Paths = []string{"/srv/photos"}
	})

	got, err := r.Build(def, jobkind.Resolved{Remotes: remoteMap(S3, SFTP), Repositories: repos(SFTP.ID, srcResticID)})
	if err != nil {
		t.Fatal(err)
	}
	want := &syncrv1.JobSpec{
		Remotes: []*syncrv1.RemoteDefinition{rdef("r1", S3), rdef("r2", SFTP)},
		Operation: &syncrv1.JobSpec_ResticCopy{ResticCopy: &syncrv1.ResticCopy{
			Repository:     &syncrv1.ResticRepository{Location: sloc("r1", "bucket/restic/photos"), Password: "dst-secret"},
			FromRepository: &syncrv1.ResticRepository{Location: sloc("r2", "/srv/offsite/nas"), Password: "src-secret"},
			Tags:           []string{"nightly"},
			Host:           "nas-01",
			Paths:          []string{"/srv/photos"},
		}},
	}
	if !proto.Equal(got, want) {
		t.Errorf("Build =\n%v\nwant\n%v", got, want)
	}

	// Chosen snapshots, without filters.
	got, err = r.Build(copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = []string{fullSnap1} }),
		jobkind.Resolved{Remotes: remoteMap(S3, SFTP), Repositories: repos(SFTP.ID, srcResticID)})
	if op := got.GetResticCopy(); err != nil || !slices.Equal(op.GetSnapshotIds(), []string{fullSnap1}) ||
		len(op.GetTags()) != 0 || op.GetHost() != "" || len(op.GetPaths()) != 0 {
		t.Errorf("Build(snapshot IDs) = %v, %v", got, err)
	}

	// Both on one remote: one definition.
	got, err = r.Build(copyDef(), jobkind.Resolved{Remotes: remoteMap(S3), Repositories: repos(S3.ID, srcResticID)})
	if err != nil {
		t.Fatal(err)
	}
	if defs := got.GetRemotes(); len(defs) != 1 || got.GetResticCopy().GetFromRepository().GetLocation().GetRemote() != "r1" {
		t.Errorf("Build(one remote) = %v", got)
	}

	if _, err := r.Build(copyDef(), jobkind.Resolved{Remotes: remoteMap(S3, SFTP), Repositories: repos(SFTP.ID, testResticID)}); !isValidation(err, "definition.restic_copy.destination_repository_id") {
		t.Errorf("Build(the same restic repository) = %v", err)
	}
	missing := repos(SFTP.ID, srcResticID)
	delete(missing, src)
	if _, err := r.Build(copyDef(), jobkind.Resolved{Remotes: remoteMap(S3, SFTP), Repositories: missing}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("Build(unresolved source) = %v, want ErrNotFound", err)
	}
	if _, err := r.Build(copyDef(), jobkind.Resolved{Remotes: remoteMap(S3), Repositories: repos(SFTP.ID, srcResticID)}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("Build(unresolved source remote) = %v, want ErrNotFound", err)
	} else if strings.Contains(err.Error(), "secret") {
		t.Errorf("Build error names a password: %v", err)
	}
}

func TestResticDay2DescribeAndSummarize(t *testing.T) {
	t.Parallel()
	r := builtin(t)
	names := jobkind.Names{Repositories: map[domain.ResticRepoID]string{repoID(t): "Photos vault", srcRepoID(t): "NAS"}}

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
		{copyDef(), "Copy snapshots from NAS to Photos vault"},
		{copyDef(func(d *syncrv1.ResticCopyDefinition) { d.SnapshotIds = []string{fullSnap2} }), "Copy snapshot fedcba98 from NAS to Photos vault"},
		{copyDef(func(d *syncrv1.ResticCopyDefinition) {
			d.SnapshotIds = []string{fullSnap1, fullSnap2}
			d.SourceRepositoryId = "0195f0a4-3b7c-7d1e-9f00-00000000cccc"
		}), "Copy 2 snapshots from Unknown repository to Photos vault"},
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
		{
			name: "copy of one snapshot",
			kind: "restic_copy",
			def:  copyDef(),
			out: &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticCopy{ResticCopy: &syncrv1.ResticCopyOutput{
				Copied: []*syncrv1.ResticCopiedSnapshot{{SourceSnapshotId: "721cdc09", SnapshotId: "bebc8295"}}, CopiedCount: 1, SkippedCount: 3,
			}}},
			want: []jobkind.Detail{{"Copied", "1 snapshot"}, {"Skipped", "3 snapshots"}, {"Snapshot", "721cdc09 → bebc8295"}},
		},
		{
			name: "copy that skipped everything",
			kind: "restic_copy",
			def:  copyDef(),
			out:  &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticCopy{ResticCopy: &syncrv1.ResticCopyOutput{SkippedCount: 2}}},
			want: []jobkind.Detail{{"Copied", "0 snapshots"}, {"Skipped", "2 snapshots"}},
		},
		{
			// A failed copy's kept output never counts skips: none is shown.
			name: "copy that kept what it saved",
			kind: "restic_copy",
			def:  copyDef(),
			out: &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticCopy{ResticCopy: &syncrv1.ResticCopyOutput{
				Copied: []*syncrv1.ResticCopiedSnapshot{{SourceSnapshotId: "721cdc09", SnapshotId: "bebc8295"}, {SourceSnapshotId: "5d2f0b1c", SnapshotId: "9a8e7f60"}}, CopiedCount: 2,
			}}},
			want: []jobkind.Detail{{"Copied", "2 snapshots"}},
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
