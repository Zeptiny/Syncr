package devseed_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// TestSeedCopies: the Offsite B2 repository holds a copy of each snapshot
// of the NAS documents (the same time, host, paths and tags; no parent),
// and the copy jobs into it say so: the first copied them all, the next
// skipped them all, one met a lock in the source, and each run of the
// daily copy schedule copied the one new snapshot. The canned probe lists
// the same snapshots, and the copies changed the source's change mark in
// nothing.
func TestSeedCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	s := e.seed(t)
	dst, src := s.Repositories["Offsite B2"], s.Repositories["NAS documents"]

	srcList, err := e.store.ListSnapshots(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	dstList, err := e.store.ListSnapshots(ctx, dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(dstList.Snapshots) != len(srcList.Snapshots) || len(dstList.Snapshots) != 13 {
		t.Fatalf("%d snapshots in the copy, %d in the source; want 13 each", len(dstList.Snapshots), len(srcList.Snapshots))
	}
	for i, d := range dstList.Snapshots {
		sn := srcList.Snapshots[i]
		if d.ID == sn.ID || !d.Time.Equal(sn.Time) || d.Hostname != sn.Hostname || !slices.Equal(d.Paths, sn.Paths) || !slices.Equal(d.Tags, sn.Tags) || d.Parent != "" {
			t.Errorf("copy %d = %+v, of %+v", i, d, sn)
		}
	}
	if dstList.Stale {
		t.Error("the copy's snapshot cache is stale")
	}

	page, err := e.deps.Jobs.List(ctx, s.Admin, jobs.ListFilter{RepositoryID: dst, Kinds: []string{"restic_copy"}, Limit: jobs.MaxPageSize})
	if err != nil {
		t.Fatal(err)
	}
	copies := slices.Clone(page.Jobs)
	slices.Reverse(copies) // oldest first
	if len(copies) != 5 {
		t.Fatalf("copies = %d, want 3 by hand and 2 scheduled", len(copies))
	}
	type result struct {
		status          domain.JobStatus
		copied, skipped int32
		scheduled       bool
	}
	want := []result{
		{domain.JobSucceeded, 11, 0, false}, {domain.JobSucceeded, 0, 11, false}, {domain.JobFailed, 0, 0, false},
		{domain.JobSucceeded, 1, 11, true}, {domain.JobSucceeded, 1, 12, true},
	}
	saved := map[string]bool{}
	for i, j := range copies {
		var out syncrv1.JobOutput
		if err := proto.Unmarshal(j.Output, &out); err != nil {
			t.Fatal(err)
		}
		o := out.GetResticCopy()
		got := result{j.Status, o.GetCopiedCount(), o.GetSkippedCount(), !j.ScheduleID.IsZero()}
		if got != want[i] || j.RepositoryID != dst || j.SourceRepositoryID != src || len(o.GetCopied()) != int(o.GetCopiedCount()) {
			t.Errorf("copy %d = %+v (%v), want %+v", i, got, o, want[i])
		}
		for _, c := range o.GetCopied() {
			if !slices.ContainsFunc(dstList.Snapshots, func(sn restic.Snapshot) bool { return strings.HasPrefix(sn.ID, c.GetSnapshotId()) }) ||
				!slices.ContainsFunc(srcList.Snapshots, func(sn restic.Snapshot) bool { return strings.HasPrefix(sn.ID, c.GetSourceSnapshotId()) }) {
				t.Errorf("copy %d saved %v, which the repositories do not hold", i, c)
			}
			saved[c.GetSnapshotId()] = true
		}
		if j.Status == domain.JobFailed && (j.Error.Code != "repository_locked" || !strings.Contains(j.Error.Message, "source repository: exclusive lock held by PID")) {
			t.Errorf("the failed copy = %+v", j.Error)
		}
	}
	if len(saved) != 13 {
		t.Errorf("the copies saved %d snapshots, want each of the 13 once", len(saved))
	}

	// The schedule counts for both repositories; the copies count in the
	// destination's change mark only.
	for id, count := range map[domain.ResticRepoID]int{dst: 1, src: 1} {
		r, err := e.store.GetRepo(ctx, id)
		if err != nil || r.Stats.ScheduleCount != count {
			t.Errorf("repository %s: %d schedules (%v), want %d", id, r.Stats.ScheduleCount, err, count)
		}
	}
	dstRepo, _ := e.store.GetRepo(ctx, dst)
	if dstRepo.Stats.ChangeMark.Jobs != 5 {
		t.Errorf("the copy's change mark = %+v, want its 5 copies", dstRepo.Stats.ChangeMark)
	}
	srcJobs, err := e.deps.Jobs.List(ctx, s.Admin, jobs.ListFilter{RepositoryID: src, Limit: jobs.MaxPageSize})
	if err != nil {
		t.Fatal(err)
	}
	var onSource int64
	for _, j := range srcJobs.Jobs {
		if j.RepositoryID == src && restic.IsChange(j.Kind, j.Status, j.DispatchedAt, j.StartedAt) {
			onSource++
		}
	}
	if srcRepo, _ := e.store.GetRepo(ctx, src); srcRepo.Stats.ChangeMark.Jobs != onSource {
		t.Errorf("the source's change mark = %+v, want its own %d jobs", srcRepo.Stats.ChangeMark, onSource)
	}

	// The canned probe lists the copy's snapshots as the cache does, and
	// creates a repository with the copy's chunker parameters only with
	// the copy's password.
	repo := func(path, password string) *syncrv1.ResticRepository {
		return &syncrv1.ResticRepository{Location: &syncrv1.Location{Remote: "r1", Path: path}, Password: password}
	}
	remotes := []*syncrv1.RemoteDefinition{{Alias: "r1", BackendType: "b2"}}
	res, err := e.deps.Probes.Probe(ctx, s.Workers["nas-01"], &syncrv1.RunProbe{ProbeId: "p1", Spec: &syncrv1.ProbeSpec{Remotes: remotes,
		Op: &syncrv1.ProbeSpec_ResticSnapshots{ResticSnapshots: &syncrv1.ProbeResticSnapshots{Repository: repo("syncr-offsite/restic/offsite", "syncr-demo-restic")}}}})
	if snaps := res.GetSnapshots().GetSnapshots(); err != nil || len(snaps) != 13 || snaps[0].GetId() != dstList.Snapshots[0].ID {
		t.Errorf("snapshots of Offsite B2 = %v, %v", res, err)
	}
	for password, status := range map[string]syncrv1.ProbeStatus{"syncr-demo-restic": syncrv1.ProbeStatus_PROBE_STATUS_OK, "wrong": syncrv1.ProbeStatus_PROBE_STATUS_FAILED} {
		res, err := e.deps.Probes.Probe(ctx, s.Workers["nas-01"], &syncrv1.RunProbe{ProbeId: "p2", Spec: &syncrv1.ProbeSpec{Remotes: remotes,
			Op: &syncrv1.ProbeSpec_ResticInit{ResticInit: &syncrv1.ProbeResticInit{
				Repository: repo("syncr-offsite/restic/new-"+password, "new-password"), FromRepository: repo("syncr-offsite/restic/offsite", password),
			}}}})
		if err != nil || res.GetStatus() != status {
			t.Errorf("init from the copy with password %q = %v, %v", password, res, err)
		}
	}
}
