package devseed_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
)

// TestSeedResticMaintenance: the NAS documents repository has a job of each
// restic maintenance kind and the failures they answer: a prune refused by
// a lock of a restic outside Syncr (its holder in the message), the unlock
// that removed it, a prune that needs the index repaired, the repair, a
// prune that removed a stale lock first, a forget of one snapshot and a tag
// with its old and new ID.
func TestSeedResticMaintenance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	s := e.seed(t)
	repoID := s.Repositories["NAS documents"]

	page, err := e.deps.Jobs.List(ctx, s.Admin, jobs.ListFilter{RepositoryID: repoID, Limit: jobs.MaxPageSize})
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string][]jobs.Job{}
	for _, j := range page.Jobs {
		byKind[j.Kind] = append(byKind[j.Kind], j)
	}
	output := func(j jobs.Job) *syncrv1.JobOutput {
		t.Helper()
		var out syncrv1.JobOutput
		if err := proto.Unmarshal(j.Output, &out); err != nil {
			t.Fatalf("job %s output: %v", j.ID, err)
		}
		return &out
	}

	var locked, indexRepair, staleLock int
	for _, j := range byKind["restic_prune"] {
		switch {
		case j.Status == domain.JobFailed && j.Error.Code == "repository_locked":
			locked++
			if !strings.Contains(j.Error.Message, "lock held by PID 48213 on ada-laptop (user ada), created ") ||
				!strings.Contains(j.Error.Message, "storage ID 5b0f2c1e; it is not stale, so the worker left it in place") || j.ExitCode != 11 {
				t.Errorf("the locked prune = %+v", j.Error)
			}
		case j.Status == domain.JobFailed && j.Error.Code == "index_repair_needed":
			indexRepair++
			if !strings.Contains(j.Error.Message, "pack size does not match calculated size from index") {
				t.Errorf("the prune that needs the index repaired = %+v", j.Error)
			}
		case j.Status == domain.JobSucceeded && len(j.Warnings) == 1 && strings.HasPrefix(j.Warnings[0], "removed 1 stale lock"):
			staleLock++
		}
	}
	if locked != 1 || indexRepair != 1 || staleLock != 1 {
		t.Errorf("prunes: %d locked, %d needing an index repair, %d after a stale lock; want one each", locked, indexRepair, staleLock)
	}

	for kind, check := range map[string]func(j jobs.Job) bool{
		"restic_unlock": func(j jobs.Job) bool {
			o := output(j).GetResticUnlock()
			return o.GetRemovedLocks() == 1 && o.GetRemainingLocks() == 0
		},
		"restic_repair_index": func(j jobs.Job) bool { return output(j).GetResticRepairIndex() != nil },
		"restic_forget_snapshots": func(j jobs.Job) bool {
			return len(output(j).GetResticForgetSnapshots().GetRemovedSnapshotIds()) == 1
		},
		"restic_tag": func(j jobs.Job) bool {
			o := output(j).GetResticTag()
			return o.GetChangedSnapshots() == 1 && len(o.GetChanges()) == 1 &&
				o.GetChanges()[0].GetOldSnapshotId() != o.GetChanges()[0].GetNewSnapshotId() &&
				jobkind.ValidFullSnapshotID(o.GetChanges()[0].GetNewSnapshotId())
		},
	} {
		js := byKind[kind]
		if len(js) != 1 || js[0].Status != domain.JobSucceeded || js[0].WorkerID != s.Workers["nas-01"] || len(js[0].ConcurrencyKeys) != 1 || !check(js[0]) {
			t.Errorf("%s jobs = %+v", kind, js)
			continue
		}
		def, err := jobkind.Unmarshal(js[0].Definition)
		if err != nil {
			t.Fatal(err)
		}
		if ds := e.deps.Kinds.Summarize(kind, def, js[0].Output); len(ds) == 0 {
			t.Errorf("%s has no summary", kind)
		}
	}
	// The cache of the repository's snapshots was refreshed after them, and
	// follows them: the forgotten snapshot is gone, the retagged one is
	// listed under its new ID only, with the new tag.
	list, err := e.store.ListSnapshots(ctx, repoID)
	if err != nil || list.Stale {
		t.Fatalf("NAS documents' snapshot cache is stale (%v)", err)
	}
	tags := map[string][]string{}
	for _, sn := range list.Snapshots {
		tags[sn.ID] = sn.Tags
	}
	if len(byKind["restic_forget_snapshots"]) == 1 && len(byKind["restic_tag"]) == 1 {
		forgotten := output(byKind["restic_forget_snapshots"][0]).GetResticForgetSnapshots().GetRemovedSnapshotIds()
		change := output(byKind["restic_tag"][0]).GetResticTag().GetChanges()
		if _, ok := tags[forgotten[0]]; ok {
			t.Errorf("the forgotten snapshot %s is still listed", forgotten[0])
		}
		if _, ok := tags[change[0].GetOldSnapshotId()]; ok {
			t.Errorf("the retagged snapshot is still listed under its old ID %s", change[0].GetOldSnapshotId())
		}
		if got, ok := tags[change[0].GetNewSnapshotId()]; !ok || !slices.Equal(got, []string{"docs", "keep"}) {
			t.Errorf("the retagged snapshot %s has the tags %v (listed: %t), want docs and keep", change[0].GetNewSnapshotId(), got, ok)
		}
	}
}

// TestSeedRepositorySizes: NAS documents was measured after the last job
// that changed it, Photos vault before a later backup (out of date), and
// Office laptop never; the figures are what the canned probe answers.
func TestSeedRepositorySizes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	s := e.seed(t)
	for name, want := range map[string]string{"NAS documents": "current", "Photos vault": "out of date", "Office laptop": "never"} {
		r, err := e.store.GetRepo(ctx, s.Repositories[name])
		if err != nil {
			t.Fatal(err)
		}
		st := r.Stats
		if want == "never" {
			if st.RawSizeBytes != nil || !st.StatsRefreshedAt.IsZero() || !st.StatsStale() {
				t.Errorf("%s was measured: %+v", name, st)
			}
			continue
		}
		if st.RawSizeBytes == nil || st.UncompressedSizeBytes == nil || st.BlobCount == nil ||
			*st.RawSizeBytes <= 0 || *st.UncompressedSizeBytes <= *st.RawSizeBytes || *st.BlobCount <= 0 ||
			st.StatsRefreshedAt.IsZero() || st.StatsRefreshedAt.After(time.Now()) {
			t.Errorf("%s's size = %+v", name, st)
		}
		if st.StatsStale() != (want == "out of date") {
			t.Errorf("%s's size is stale: %t, want %s", name, st.StatsStale(), want)
		}
	}
}
