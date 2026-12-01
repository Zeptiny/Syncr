package dashboard_test

import (
	"slices"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/app/dashboard"
	"github.com/Zeptiny/Syncr/internal/domain"
)

func TestParseTimezoneAndRangeFor(t *testing.T) {
	t.Parallel()
	if loc, err := dashboard.ParseTimezone(""); err != nil || loc != time.UTC {
		t.Fatalf("empty tz = (%v, %v)", loc, err)
	}
	if _, err := dashboard.ParseTimezone("Local"); err == nil {
		t.Errorf("Local should be rejected")
	}
	if _, err := dashboard.ParseTimezone("/etc/passwd"); err == nil {
		t.Errorf("path-like tz should be rejected")
	}
	now := time.Date(2026, 11, 20, 15, 37, 12, 0, time.UTC)
	day := dashboard.RangeFor(dashboard.RangeDay, now, time.UTC)
	if day.Unit != dashboard.BucketHour || !day.From.Equal(time.Date(2026, 11, 19, 16, 0, 0, 0, time.UTC)) || !day.Until.Equal(now) {
		t.Errorf("day range = %+v", day)
	}
	week := dashboard.RangeFor(dashboard.RangeWeek, now, time.UTC)
	if week.Unit != dashboard.BucketDay || !week.From.Equal(time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("week range = %+v", week)
	}
}

func TestComputeTotalsAndBreakdowns(t *testing.T) {
	t.Parallel()
	totals := dashboard.ComputeTotals([]dashboard.Bucket{
		{Succeeded: 3, Failed: 1, Cancelled: 2, Bytes: 100, Files: 5, Started: 4, RunTimeMicros: 500, Dispatched: 4, QueueWaitMicros: 100},
	}, map[domain.JobStatus]int64{domain.JobRunning: 2, domain.JobQueued: 1, domain.JobDispatched: 3}, 4)
	if totals.Running != 2 || totals.Queued != 4 || totals.MissedRuns != 4 || totals.SuccessRate != 0.75 {
		t.Errorf("totals = %+v", totals)
	}

	w1, w2 := domain.NewWorkerID(), domain.NewWorkerID()
	rows := []dashboard.TotalsRow{
		{Kind: "rclone_transfer", WorkerID: w1, Status: domain.JobSucceeded, Jobs: 5, Bytes: 1000},
		{Kind: "restic_backup", WorkerID: w2, Status: domain.JobFailed, ErrorCode: "execution_failed", Jobs: 2},
		{Kind: "rclone_transfer", WorkerID: w1, Status: domain.JobInterrupted, ErrorCode: "execution_failed", Jobs: 1},
	}
	kinds, workers, reasons := dashboard.ComputeBreakdowns(rows, map[domain.WorkerID]string{w1: "nas-1"}, nil, dashboard.MaxFailureReasons)
	if len(kinds) != 2 || kinds[0].Key != "rclone_transfer" || kinds[0].TotalJobs() != 6 {
		t.Errorf("kinds = %+v", kinds)
	}
	if len(workers) != 2 || workers[0].Name != "nas-1" || workers[1].Name != w2.String() {
		t.Errorf("workers = %+v", workers)
	}
	if len(reasons) != 1 || reasons[0].Failed != 2 || reasons[0].Interrupted != 1 || !slices.Equal(reasons[0].Kinds, []string{"restic_backup", "rclone_transfer"}) {
		t.Errorf("reasons = %+v", reasons)
	}
}

func TestComputeRepoGrowthAndTargetWorker(t *testing.T) {
	t.Parallel()
	r1 := domain.NewResticRepoID()
	t0 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	rng := dashboard.TimeRange{From: t0, Until: t0.Add(2 * time.Hour), Unit: dashboard.BucketHour}
	starts := []time.Time{t0, t0.Add(time.Hour)}
	growth := dashboard.ComputeRepoGrowth(
		[]dashboard.RepoSummary{{ID: r1, Name: "Vault", SnapshotCount: 4}},
		[]dashboard.BackupRecord{
			{RepositoryID: r1, FinishedAt: t0.Add(90 * time.Minute), DataAddedPackedBytes: 200, TotalBytesProcessed: 5000},
			{RepositoryID: r1, FinishedAt: t0.Add(15 * time.Minute), DataAddedBytes: 100, TotalBytesProcessed: 4000},
		},
		rng, starts, false,
	)
	if len(growth) != 1 || growth[0].AddedBytes != 300 || !slices.Equal(growth[0].Added, []int64{100, 200}) ||
		growth[0].FirstSourceBytes != 4000 || growth[0].LastSourceBytes != 5000 {
		t.Errorf("growth = %+v", growth)
	}

	off, on := domain.NewWorkerID(), domain.NewWorkerID()
	picked, ok := dashboard.PickTargetWorker(domain.WorkerID{}, "cloud", []dashboard.WorkerCandidate{
		{ID: off, Name: "a", Labels: []string{"cloud"}, Status: domain.WorkerOffline},
		{ID: on, Name: "b", Labels: []string{"cloud"}, Status: domain.WorkerOnline},
	})
	if !ok || picked.ID != on {
		t.Errorf("picked = (%+v, %v), want online worker %s", picked, ok, on)
	}
}
