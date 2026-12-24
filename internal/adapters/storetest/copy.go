package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/app/schedules"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// This file is the part of the contract suite about the second repository
// of a job or schedule: the source of a restic_copy
// (jobs.Job.SourceRepositoryID, schedules.Schedule.SourceRepositoryID).

// copyJob returns job n of worker w, a copy from src into dst.
func copyJob(t *testing.T, n int, w domain.WorkerID, owner domain.UserID, dst, src domain.ResticRepoID) jobs.Job {
	j := repoJob(t, n, w, owner, dst, restic.KindCopy)
	j.SourceRepositoryID = src
	return j
}

func testCopySourceRepository(t *testing.T, s Store) {
	alice := userID(t, 1)
	remote := requireRepos(t, s, alice)
	requireSchedules(t, s, alice)
	ctx := context.Background()
	w := newWorker(t, 1)
	mustCreateWorker(t, s, w)
	dst := newRepo(t, 1, alice, "Offsite", remote, "offsite")
	src := newRepo(t, 2, alice, "Local", remote, "local")
	other := newRepo(t, 3, alice, "Other", remote, "other")
	for _, r := range []restic.Repo{dst, src, other} {
		mustCreateRepo(t, s, r)
	}

	cp := copyJob(t, 1, w.ID, alice, dst.ID, src.ID)
	onSrc := repoJob(t, 2, w.ID, alice, src.ID, restic.KindBackup)
	onOther := repoJob(t, 3, w.ID, alice, other.ID, restic.KindBackup)
	for _, j := range []jobs.Job{cp, onSrc, onOther} {
		mustCreateJob(t, s, j)
	}
	wantErr(t, "CreateJob(unknown source)", createJobErr(s, copyJob(t, 4, w.ID, alice, dst.ID, repoID(t, 99))), domain.ErrNotFound)

	got, err := s.GetJob(ctx, cp.ID)
	if err != nil || got.RepositoryID != dst.ID || got.SourceRepositoryID != src.ID {
		t.Errorf("GetJob repositories = %s, %s, %v", got.RepositoryID, got.SourceRepositoryID, err)
	}
	if got, _ := s.GetJob(ctx, onSrc.ID); !got.SourceRepositoryID.IsZero() {
		t.Errorf("a backup has the source %s", got.SourceRepositoryID)
	}
	// An update never changes it.
	got.SourceRepositoryID, got.Status = other.ID, domain.JobDispatched
	if stored, err := s.UpdateJob(ctx, got); err != nil || stored.SourceRepositoryID != src.ID {
		t.Errorf("after UpdateJob the source is %s, %v", stored.SourceRepositoryID, err)
	}
	// A repository's jobs include the copies from it.
	for _, tt := range []struct {
		name string
		f    jobs.ListFilter
		want []domain.JobID
	}{
		{"the destination", jobs.ListFilter{RepositoryID: dst.ID}, []domain.JobID{cp.ID}},
		{"the source", jobs.ListFilter{RepositoryID: src.ID}, []domain.JobID{onSrc.ID, cp.ID}},
		{"the source, copies only", jobs.ListFilter{RepositoryID: src.ID, Kinds: []string{restic.KindCopy}}, []domain.JobID{cp.ID}},
		{"another", jobs.ListFilter{RepositoryID: other.ID}, []domain.JobID{onOther.ID}},
	} {
		tt.f.Limit = 10
		list, err := s.ListJobs(ctx, tt.f)
		if err != nil || !slices.Equal(jobIDs(list), tt.want) {
			t.Errorf("ListJobs(%s) = %v, %v; want %v", tt.name, jobIDs(list), err, tt.want)
		}
	}

	sc := newSchedule(t, 1, alice, "Nightly copy", w.ID)
	sc.Kind, sc.RepositoryID, sc.SourceRepositoryID = restic.KindCopy, dst.ID, src.ID
	mustCreateSchedule(t, s, sc)
	plain := newSchedule(t, 2, alice, "On the source", w.ID)
	plain.RepositoryID = src.ID
	mustCreateSchedule(t, s, plain)
	bad := newSchedule(t, 3, alice, "Unknown", w.ID)
	bad.RepositoryID, bad.SourceRepositoryID = dst.ID, repoID(t, 99)
	wantErr(t, "CreateSchedule(unknown source)", s.CreateSchedule(ctx, bad), domain.ErrNotFound)
	if got := mustGetSchedule(t, s, sc.ID); got.RepositoryID != dst.ID || got.SourceRepositoryID != src.ID {
		t.Errorf("GetSchedule repositories = %s, %s", got.RepositoryID, got.SourceRepositoryID)
	}
	for _, tt := range []struct {
		f    schedules.ListFilter
		want []domain.ScheduleID
	}{
		{schedules.ListFilter{RepositoryID: dst.ID}, []domain.ScheduleID{sc.ID}},
		{schedules.ListFilter{RepositoryID: src.ID}, []domain.ScheduleID{sc.ID, plain.ID}},
		{schedules.ListFilter{RepositoryID: other.ID}, []domain.ScheduleID{}},
	} {
		list, err := s.ListSchedules(ctx, tt.f)
		if err != nil || !slices.Equal(scheduleIDs(list), tt.want) {
			t.Errorf("ListSchedules(%+v) = %v, %v; want %v", tt.f, scheduleIDs(list), err, tt.want)
		}
	}
	// An update may change or drop the source.
	upd := mustGetSchedule(t, s, sc.ID)
	upd.SourceRepositoryID = other.ID
	stored, err := s.UpdateSchedule(ctx, upd, false)
	if err != nil || stored.SourceRepositoryID != other.ID {
		t.Fatalf("UpdateSchedule(another source) = %s, %v", stored.SourceRepositoryID, err)
	}
	stored.SourceRepositoryID = domain.ResticRepoID{}
	if stored, err := s.UpdateSchedule(ctx, stored, false); err != nil || !stored.SourceRepositoryID.IsZero() {
		t.Errorf("UpdateSchedule(no source) = %s, %v", stored.SourceRepositoryID, err)
	}
}

// testCopyChangeMarkAndScheduleCount: a copy changes the snapshots of its
// destination only, so it counts in the destination's change mark and not
// in the source's; a copy schedule counts for both repositories.
func testCopyChangeMarkAndScheduleCount(t *testing.T, s Store) {
	alice := userID(t, 1)
	remote := requireRepos(t, s, alice)
	requireSchedules(t, s, alice)
	ctx := context.Background()
	w := newWorker(t, 1)
	mustCreateWorker(t, s, w)
	dst := newRepo(t, 1, alice, "Offsite", remote, "offsite")
	src := newRepo(t, 2, alice, "Local", remote, "local")
	mustCreateRepo(t, s, dst)
	mustCreateRepo(t, s, src)

	at := t0()
	ended := func(j jobs.Job, st domain.JobStatus, finished time.Time) jobs.Job {
		j.Status, j.FinishedAt, j.DispatchedAt, j.StartedAt = st, finished, at, at
		return j
	}
	for _, j := range []jobs.Job{
		ended(copyJob(t, 1, w.ID, alice, dst.ID, src.ID), domain.JobSucceeded, at.Add(time.Hour)),
		// A failed copy may have saved snapshots too.
		ended(copyJob(t, 2, w.ID, alice, dst.ID, src.ID), domain.JobFailed, at.Add(2*time.Hour)),
		ended(repoJob(t, 3, w.ID, alice, src.ID, restic.KindBackup), domain.JobSucceeded, at.Add(30*time.Minute)),
	} {
		mustCreateJob(t, s, j)
	}
	for n, tt := range []struct {
		name     string
		dst, src domain.ResticRepoID
	}{{"Nightly copy", dst.ID, src.ID}, {"Weekly copy", dst.ID, src.ID}} {
		sc := newSchedule(t, n+1, alice, tt.name, w.ID)
		sc.Kind, sc.RepositoryID, sc.SourceRepositoryID = restic.KindCopy, tt.dst, tt.src
		mustCreateSchedule(t, s, sc)
	}
	backups := newSchedule(t, 3, alice, "Backups", w.ID)
	backups.RepositoryID = src.ID
	mustCreateSchedule(t, s, backups)

	for _, tt := range []struct {
		repo      restic.Repo
		mark      restic.ChangeMark
		schedules int
		// lastCopy is the newest copy into the repository.
		lastCopy restic.JobRef
	}{
		{dst, restic.ChangeMark{Jobs: 2, LastFinishedAt: at.Add(2 * time.Hour)}, 2,
			restic.JobRef{ID: jobID(t, 2), Status: domain.JobFailed, CreatedAt: at, FinishedAt: at.Add(2 * time.Hour)}},
		// Copies from a repository are not copies into it.
		{src, restic.ChangeMark{Jobs: 1, LastFinishedAt: at.Add(30 * time.Minute)}, 3, restic.JobRef{}},
	} {
		got := mustGetRepo(t, s, tt.repo.ID).Stats
		if !got.ChangeMark.Equal(tt.mark) || got.ScheduleCount != tt.schedules {
			t.Errorf("%s: change mark %+v, %d schedules; want %+v, %d", tt.repo.Name, got.ChangeMark, got.ScheduleCount, tt.mark, tt.schedules)
		}
		if got.LastCopy != tt.lastCopy {
			t.Errorf("%s: last copy = %+v, want %+v", tt.repo.Name, got.LastCopy, tt.lastCopy)
		}
		if sl, err := s.ListSnapshots(ctx, tt.repo.ID); err != nil || !sl.CurrentMark.Equal(tt.mark) {
			t.Errorf("%s: ListSnapshots current mark %+v, %v", tt.repo.Name, sl.CurrentMark, err)
		}
		if list, err := s.ListRepos(ctx, restic.ListFilter{OwnerID: alice}); err != nil {
			t.Fatal(err)
		} else if i := slices.IndexFunc(list, func(r restic.Repo) bool { return r.ID == tt.repo.ID }); i < 0 ||
			!list[i].Stats.ChangeMark.Equal(tt.mark) || list[i].Stats.ScheduleCount != tt.schedules || list[i].Stats.LastCopy != tt.lastCopy {
			t.Errorf("%s: ListRepos stats = %+v", tt.repo.Name, list)
		}
	}
}

// testCopyMarkDeletingPausesCopies: deleting a repository's data pauses
// the schedules of copies from it and into it, and cancels their open
// runs.
func testCopyMarkDeletingPausesCopies(t *testing.T, s Store) {
	alice := userID(t, 1)
	remote := requireRepos(t, s, alice)
	requireSchedules(t, s, alice)
	ctx := context.Background()
	w := newWorker(t, 1)
	mustCreateWorker(t, s, w)
	dst := newRepo(t, 1, alice, "Offsite", remote, "offsite")
	src := newRepo(t, 2, alice, "Local", remote, "local")
	other := newRepo(t, 3, alice, "Other", remote, "other")
	for _, r := range []restic.Repo{dst, src, other} {
		mustCreateRepo(t, s, r)
	}
	sched := func(n int, dst, src domain.ResticRepoID) schedules.Schedule {
		sc := newSchedule(t, n, alice, fmt.Sprintf("Copy %d", n), w.ID)
		sc.Kind, sc.RepositoryID, sc.SourceRepositoryID = restic.KindCopy, dst, src
		mustCreateSchedule(t, s, sc)
		return sc
	}
	fromSrc, intoSrc, unrelated := sched(1, dst.ID, src.ID), sched(2, src.ID, other.ID), sched(3, dst.ID, other.ID)
	runs := map[domain.ScheduleID]schedules.Run{}
	for i, sc := range []schedules.Schedule{fromSrc, intoSrc, unrelated} {
		runs[sc.ID] = mustAddRun(t, s, newRun(t, i+1, sc.ID, schedules.RunPending))
	}

	at := t0().Add(time.Hour)
	if _, err := s.MarkDeleting(ctx, src.ID, jobID(t, 10), at); err != nil {
		t.Fatal(err)
	}
	for _, sc := range []schedules.Schedule{fromSrc, intoSrc} {
		got := mustGetSchedule(t, s, sc.ID)
		if got.Enabled || !got.NextRunAt.IsZero() || got.PausedReason != schedules.ReasonRepositoryDeleting || got.Version != sc.Version+1 {
			t.Errorf("schedule %s = %+v, want it paused", sc.Name, got)
		}
		if r := mustGetRun(t, s, runs[sc.ID].ID); r.Status != schedules.RunCancelled || r.Reason != schedules.ReasonRepositoryDeleting {
			t.Errorf("the open run of %s = %+v, want it cancelled", sc.Name, r)
		}
	}
	if got := mustGetSchedule(t, s, unrelated.ID); !got.Enabled || got.PausedReason != "" || got.Version != unrelated.Version {
		t.Errorf("an unrelated copy = %+v, want it untouched", got)
	}
	if r := mustGetRun(t, s, runs[unrelated.ID].ID); r.Status != schedules.RunPending {
		t.Errorf("the open run of an unrelated copy = %+v", r)
	}
}
