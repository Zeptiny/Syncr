package api

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"connectrpc.com/connect"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/gen/go/syncr/v1/syncrv1connect"
	"github.com/Zeptiny/Syncr/internal/app/dashboard"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/workers"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
)

// Sizes of the dashboard's lists.
const (
	dashboardUpcoming       = 8
	dashboardRecentFailures = 5
	dashboardRecentMissed   = 5
	// dashboardBackups bounds the backup jobs read for the repositories'
	// growth (newest first), in pages of dashboardBackupPage.
	dashboardBackups    = 2000
	dashboardBackupPage = 500
)

// dashboardHandler implements syncr.v1.DashboardService, translating between
// wire messages and the aggregation logic in internal/app/dashboard.
type dashboardHandler struct {
	syncrv1connect.UnimplementedDashboardServiceHandler

	jobs      JobService
	activity  DashboardJobs
	workers   WorkerService
	schedules ScheduleService
	// remotes names the remotes of the recent failures; nil leaves them
	// without names.
	remotes RemoteNames
	// kinds and repos title the recent failures and name their restic
	// repositories, as JobService does; nil leaves both out.
	kinds *jobkind.Registry
	repos RepositoryNames
	// restic lists the caller's repositories for their growth; nil leaves
	// GetDashboardResponse.repositories empty.
	restic ResticService
	// version is the controller's version, for Worker.outdated.
	version string
	errs    errorMapper
	// now is the clock of the range; nil means time.Now.
	now func() time.Time
}

var _ syncrv1connect.DashboardServiceHandler = (*dashboardHandler)(nil)

func (h *dashboardHandler) fail(ctx context.Context, err error) error {
	return h.errs.toConnect(ctx, syncrv1connect.DashboardServiceGetDashboardProcedure, "dashboard", err)
}

func (h *dashboardHandler) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func dashboardRangeFromProto(r syncrv1.DashboardRange) dashboard.Range {
	switch r {
	case syncrv1.DashboardRange_DASHBOARD_RANGE_WEEK:
		return dashboard.RangeWeek
	case syncrv1.DashboardRange_DASHBOARD_RANGE_MONTH:
		return dashboard.RangeMonth
	default:
		return dashboard.RangeDay
	}
}

func toDashboardBuckets(in []jobs.ActivityBucket) []dashboard.Bucket {
	out := make([]dashboard.Bucket, len(in))
	for i, b := range in {
		out[i] = dashboard.Bucket{
			Start:           b.Start,
			Succeeded:       b.Succeeded,
			Failed:          b.Failed,
			Interrupted:     b.Interrupted,
			Cancelled:       b.Cancelled,
			Bytes:           b.Bytes,
			Files:           b.Files,
			Started:         b.Started,
			RunTimeMicros:   b.RunTimeMicros,
			Dispatched:      b.Dispatched,
			QueueWaitMicros: b.QueueWaitMicros,
		}
	}
	return out
}

// GetDashboard returns the caller's dashboard. Job statistics, unfinished
// jobs and recent failures cover every user's jobs for an admin with
// all_users; schedules are always the caller's own; workers are shared.
func (h *dashboardHandler) GetDashboard(ctx context.Context, req *connect.Request[syncrv1.GetDashboardRequest]) (*connect.Response[syncrv1.GetDashboardResponse], error) {
	actor, _ := ActorFrom(ctx)
	loc, err := dashboard.ParseTimezone(req.Msg.GetTimezone())
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	allUsers := req.Msg.GetAllUsers() && actor.IsAdmin()
	rng := dashboard.RangeFor(dashboardRangeFromProto(req.Msg.GetRange()), h.clock(), loc)

	buckets, err := h.activity.Activity(ctx, actor, jobs.ActivityFilter{
		From: rng.From, Until: rng.Until, Unit: jobs.BucketUnit(rng.Unit), Location: loc, AllUsers: allUsers,
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	unfinished, err := h.activity.CountUnfinished(ctx, actor, allUsers)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	missed, err := h.schedules.CountMissed(ctx, actor, rng.From, rng.Until)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	dashBuckets := toDashboardBuckets(buckets)
	resp := &syncrv1.GetDashboardResponse{
		From:       ts(rng.From),
		Until:      ts(rng.Until),
		BucketUnit: string(rng.Unit),
		Totals:     totalsToProto(dashboard.ComputeTotals(dashBuckets, unfinished, missed)),
		Activity:   make([]*syncrv1.ActivityBucket, 0, len(buckets)),
	}
	for _, b := range buckets {
		resp.Activity = append(resp.Activity, &syncrv1.ActivityBucket{
			Start: ts(b.Start), Succeeded: b.Succeeded, Failed: b.Failed, Interrupted: b.Interrupted,
			Cancelled: b.Cancelled, Bytes: b.Bytes, Files: b.Files,
			RunTime: durMicros(b.RunTimeMicros), Started: b.Started, QueueWait: durMicros(b.QueueWaitMicros), Dispatched: b.Dispatched,
		})
	}

	all, err := h.workers.List(ctx, workers.ListFilter{IncludeRemoved: true})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	ws := slices.DeleteFunc(slices.Clone(all), workers.Worker.Removed)
	cands := h.workerCandidates(ws)
	resp.Workers = h.workerHealth(ws, cands)
	totals, err := h.activity.Totals(ctx, actor, jobs.TotalsFilter{From: rng.From, Until: rng.Until, AllUsers: allUsers})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	resp.Kinds, resp.WorkerActivity, resp.FailureReasons = breakdowns(totals, all)
	if resp.Schedules, err = h.scheduleHealth(ctx, actor); err != nil {
		return nil, h.fail(ctx, err)
	}
	if resp.Repositories, err = h.repositoryGrowth(ctx, actor, rng, buckets); err != nil {
		return nil, h.fail(ctx, err)
	}
	if resp.Upcoming, err = h.upcoming(ctx, actor, cands); err != nil {
		return nil, h.fail(ctx, err)
	}
	if resp.RecentFailures, err = h.recentFailures(ctx, actor, allUsers); err != nil {
		return nil, h.fail(ctx, err)
	}
	runs, err := h.schedules.RecentProblems(ctx, actor, dashboardRecentMissed)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	resp.RecentMissed = make([]*syncrv1.ScheduleRun, 0, len(runs))
	for _, r := range runs {
		resp.RecentMissed = append(resp.RecentMissed, scheduleRunToProto(r))
	}
	return connect.NewResponse(resp), nil
}

func totalsToProto(t dashboard.Totals) *syncrv1.JobTotals {
	return &syncrv1.JobTotals{
		Succeeded:   t.Succeeded,
		Failed:      t.Failed,
		Interrupted: t.Interrupted,
		Cancelled:   t.Cancelled,
		Running:     t.Running,
		Queued:      t.Queued,
		MissedRuns:  t.MissedRuns,
		Bytes:       t.Bytes,
		Files:       t.Files,
		Started:     t.Started,
		Dispatched:  t.Dispatched,
		RunTime:     durMicros(t.RunTimeMicros),
		QueueWait:   durMicros(t.QueueWaitMicros),
		SuccessRate: t.SuccessRate,
	}
}

func (h *dashboardHandler) workerCandidates(ws []workers.Worker) []dashboard.WorkerCandidate {
	out := make([]dashboard.WorkerCandidate, len(ws))
	for i, w := range ws {
		out[i] = dashboard.WorkerCandidate{
			ID: w.ID, Name: w.Name, Labels: w.Labels, Status: h.workers.Status(w),
		}
	}
	return out
}

// workerHealth counts the workers by status; ws is sorted by name.
func (h *dashboardHandler) workerHealth(ws []workers.Worker, cands []dashboard.WorkerCandidate) *syncrv1.WorkerHealth {
	counts := dashboard.CountWorkers(cands)
	out := &syncrv1.WorkerHealth{
		Online:  counts.Online,
		Offline: counts.Offline,
		Pending: counts.Pending,
		Workers: make([]*syncrv1.Worker, 0, len(ws)),
	}
	for i, w := range ws {
		out.Workers = append(out.Workers, workerToProto(w, cands[i].Status, h.version))
	}
	return out
}

// upcoming returns the caller's next runs with their target worker.
func (h *dashboardHandler) upcoming(ctx context.Context, actor domain.Actor, cands []dashboard.WorkerCandidate) ([]*syncrv1.UpcomingRun, error) {
	ups, err := h.schedules.Upcoming(ctx, actor, dashboardUpcoming)
	if err != nil {
		return nil, err
	}
	out := make([]*syncrv1.UpcomingRun, 0, len(ups))
	for _, u := range ups {
		msg := &syncrv1.UpcomingRun{
			ScheduleId:   u.ScheduleID.String(),
			ScheduleName: u.Name,
			At:           ts(u.At),
			Target:       scheduleTargetToProto(u.Target),
		}
		if w, ok := dashboard.PickTargetWorker(u.Target.WorkerID, u.Target.Label, cands); ok {
			msg.WorkerName = w.Name
			msg.WorkerStatus = workerStatusToProto(w.Status)
		}
		out = append(out, msg)
	}
	return out, nil
}

// recentFailures returns the latest failed or interrupted jobs, with their
// remote and schedule references.
func (h *dashboardHandler) recentFailures(ctx context.Context, actor domain.Actor, allUsers bool) ([]*syncrv1.Job, error) {
	page, err := h.jobs.List(ctx, actor, jobs.ListFilter{
		Statuses: []domain.JobStatus{domain.JobFailed, domain.JobInterrupted},
		AllUsers: allUsers,
		Limit:    dashboardRecentFailures,
	})
	if err != nil {
		return nil, err
	}
	conv := &jobHandler{jobs: h.jobs, kinds: h.kinds, remotes: h.remotes, schedules: h.schedules, repos: h.repos, errs: h.errs, log: cmp.Or(h.errs.log, slog.New(slog.DiscardHandler))}
	return conv.protoJobs(ctx, page.Jobs)
}
