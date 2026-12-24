package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/dashboard"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/app/workers"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/link"
)

// durMicros converts a sum of microseconds; zero stays unset. It never
// goes through time.Duration, whose 292 years a sum may exceed.
func durMicros(us int64) *durationpb.Duration {
	if us == 0 {
		return nil
	}
	// The remainder is below a million microseconds, so the nanoseconds fit.
	return &durationpb.Duration{Seconds: us / 1e6, Nanos: int32(us % 1e6 * 1000)}
}

// micros returns d in whole microseconds (a Duration field of the API's
// messages, which never exceeds what the dashboard sums into it).
func micros(d *durationpb.Duration) int64 {
	return d.GetSeconds()*1e6 + int64(d.GetNanos())/1000
}

// microsToSeconds converts a sum of microseconds to seconds.
func microsToSeconds(us int64) float64 { return float64(us) / 1e6 }

func activityGroupsToProto(gs []dashboard.ActivityGroup) []*syncrv1.ActivityGroup {
	out := make([]*syncrv1.ActivityGroup, len(gs))
	for i, g := range gs {
		out[i] = &syncrv1.ActivityGroup{
			Key:         g.Key,
			Name:        g.Name,
			Succeeded:   g.Succeeded,
			Failed:      g.Failed,
			Interrupted: g.Interrupted,
			Cancelled:   g.Cancelled,
			Bytes:       g.Bytes,
			Files:       g.Files,
			Started:     g.Started,
			Dispatched:  g.Dispatched,
			RunTime:     durMicros(g.RunTimeMicros),
			QueueWait:   durMicros(g.QueueWaitMicros),
		}
	}
	return out
}

// breakdowns groups the range's finished jobs by kind and by worker (named
// from ws, which includes removed workers), and counts the failed and
// interrupted ones by error code.
func breakdowns(rows []jobs.TotalsRow, ws []workers.Worker) (kinds, byWorker []*syncrv1.ActivityGroup, reasons []*syncrv1.FailureReason) {
	names := make(map[domain.WorkerID]string, len(ws))
	for _, w := range ws {
		names[w.ID] = w.Name
	}
	in := make([]dashboard.TotalsRow, len(rows))
	for i, r := range rows {
		in[i] = dashboard.TotalsRow{
			Kind:            r.Kind,
			WorkerID:        r.WorkerID,
			Status:          r.Status,
			ErrorCode:       r.ErrorCode,
			Jobs:            r.Jobs,
			Bytes:           r.Bytes,
			Files:           r.Files,
			Started:         r.Started,
			RunTimeMicros:   r.RunTimeMicros,
			Dispatched:      r.Dispatched,
			QueueWaitMicros: r.QueueWaitMicros,
		}
	}
	norm := func(raw string) string { return link.ErrorCodeName(link.ParseErrorCode(raw)) }
	kGroups, wGroups, rawReasons := dashboard.ComputeBreakdowns(in, names, norm, 0)
	reasons = make([]*syncrv1.FailureReason, len(rawReasons))
	for i, r := range rawReasons {
		reasons[i] = &syncrv1.FailureReason{
			Code:        link.ParseErrorCode(r.Code),
			Failed:      r.Failed,
			Interrupted: r.Interrupted,
			Kinds:       r.Kinds,
		}
	}
	slices.SortFunc(reasons, func(a, b *syncrv1.FailureReason) int {
		return cmp.Or(cmp.Compare(b.Failed+b.Interrupted, a.Failed+a.Interrupted), cmp.Compare(a.Code, b.Code))
	})
	if len(reasons) > dashboard.MaxFailureReasons {
		reasons = reasons[:dashboard.MaxFailureReasons]
	}
	return activityGroupsToProto(kGroups), activityGroupsToProto(wGroups), reasons
}

// scheduleHealth returns the caller's schedules with their newest run and
// last success: those whose newest run did not succeed (and is not still
// going) first, then by name.
func (h *dashboardHandler) scheduleHealth(ctx context.Context, actor domain.Actor) ([]*syncrv1.ScheduleHealth, error) {
	hs, err := h.schedules.Health(ctx, actor)
	if err != nil {
		return nil, err
	}
	type item struct {
		msg     *syncrv1.ScheduleHealth
		problem bool
	}
	items := make([]item, 0, len(hs))
	for _, s := range hs {
		msg := &syncrv1.ScheduleHealth{
			ScheduleId: s.Schedule.ID.String(), ScheduleName: s.Schedule.Name, Kind: s.Schedule.Kind,
			Enabled: s.Schedule.Enabled, PausedReason: s.Schedule.PausedReason,
			LastSuccessAt: ts(s.LastSuccessAt), NextRunAt: ts(s.Schedule.NextRunAt),
		}
		problem := false
		if s.HasRun {
			msg.LatestRun = scheduleRunToProto(s.LatestRun)
			state, ok := lastRunState(s.LatestRun)
			problem = ok && state.IsProblem()
		}
		items = append(items, item{msg, problem})
	}
	slices.SortStableFunc(items, func(a, b item) int {
		switch {
		case a.problem == b.problem:
			return 0
		case a.problem:
			return -1
		default:
			return 1
		}
	})
	out := make([]*syncrv1.ScheduleHealth, len(items))
	for i, it := range items {
		out[i] = it.msg
	}
	return out, nil
}

// repositoryGrowth returns the caller's live repositories (by name) with
// what their successful backups that finished in the range added, bucketed
// like the activity. It reads at most dashboardBackups backup jobs, newest
// first, created from a day before the range (a backup may run long).
func (h *dashboardHandler) repositoryGrowth(ctx context.Context, actor domain.Actor, rng dashboard.TimeRange, buckets []jobs.ActivityBucket) ([]*syncrv1.RepositoryGrowth, error) {
	if h.restic == nil {
		return []*syncrv1.RepositoryGrowth{}, nil
	}
	repos, err := h.restic.List(ctx, actor, restic.ListFilter{})
	if err != nil {
		return nil, err
	}
	summaries := make([]dashboard.RepoSummary, 0, len(repos))
	live := make(map[domain.ResticRepoID]struct{}, len(repos))
	for _, r := range repos {
		if r.Deleted() {
			continue
		}
		live[r.ID] = struct{}{}
		summaries = append(summaries, dashboard.RepoSummary{
			ID:               r.ID,
			Name:             r.Name,
			SnapshotCount:    int64(r.Stats.SnapshotCount),
			LatestSnapshotAt: r.Stats.LatestSnapshotAt,
		})
	}
	if len(summaries) == 0 {
		return []*syncrv1.RepositoryGrowth{}, nil
	}

	var (
		before    domain.JobID
		truncated bool
		records   []dashboard.BackupRecord
	)
	for read := 0; ; {
		if read >= dashboardBackups {
			truncated = true
			break
		}
		page, err := h.jobs.List(ctx, actor, jobs.ListFilter{
			Kinds: []string{restic.KindBackup}, Statuses: []domain.JobStatus{domain.JobSucceeded},
			CreatedAfter: rng.From.Add(-24 * time.Hour), Before: before, Limit: min(dashboardBackupPage, dashboardBackups-read),
		})
		if err != nil {
			return nil, err
		}
		read += len(page.Jobs)
		for _, j := range page.Jobs {
			if _, ok := live[j.RepositoryID]; !ok || j.FinishedAt.Before(rng.From) || !j.FinishedAt.Before(rng.Until) {
				continue
			}
			b, err := backupOutput(j)
			if err != nil {
				h.errs.log.WarnContext(ctx, "dashboard: cannot read a backup's output", "job_id", j.ID.String(), "error", err.Error())
				continue
			}
			records = append(records, dashboard.BackupRecord{
				RepositoryID:         j.RepositoryID,
				FinishedAt:           j.FinishedAt,
				DataAddedPackedBytes: b.GetDataAddedPackedBytes(),
				DataAddedBytes:       b.GetDataAddedBytes(),
				TotalBytesProcessed:  b.GetTotalBytesProcessed(),
			})
		}
		if page.Next.IsZero() {
			break
		}
		before = page.Next
	}

	starts := make([]time.Time, len(buckets))
	for i, b := range buckets {
		starts[i] = b.Start
	}
	computed := dashboard.ComputeRepoGrowth(summaries, records, rng, starts, truncated)
	out := make([]*syncrv1.RepositoryGrowth, len(computed))
	for i, g := range computed {
		out[i] = &syncrv1.RepositoryGrowth{
			RepositoryId:     g.RepositoryID.String(),
			Name:             g.Name,
			SnapshotCount:    int32(min(g.SnapshotCount, 1<<31-1)), //nolint:gosec // clamped
			LatestSnapshotAt: ts(g.LatestSnapshotAt),
			Backups:          g.Backups,
			AddedBytes:       g.AddedBytes,
			Added:            g.Added,
			FirstSourceBytes: g.FirstSourceBytes,
			LastSourceBytes:  g.LastSourceBytes,
			Truncated:        g.Truncated,
		}
	}
	return out, nil
}

// backupOutput decodes the restic backup output of j.
func backupOutput(j jobs.Job) (*syncrv1.ResticBackupOutput, error) {
	var out syncrv1.JobOutput
	if err := proto.Unmarshal(j.Output, &out); err != nil {
		return nil, fmt.Errorf("decode output: %w", err)
	}
	return out.GetResticBackup(), nil
}
