// Package dashboard holds the pure read-side aggregation, bucketing,
// breakdown and health-classification logic shared by the controller's
// DashboardService and Prometheus /metrics endpoint.
//
// Keeping this logic in internal/app/dashboard keeps internal/adapters/api
// a thin wire-translation layer while preserving strict depguard isolation
// (stdlib + internal/domain only).
package dashboard

import (
	"cmp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Zeptiny/Syncr/internal/domain"
)

// Default list bounds for dashboard sections.
const (
	MaxFailureReasons = 8
	MaxTimezoneLen    = 64
)

// Range is a dashboard aggregation window.
type Range int

const (
	// RangeDay covers the current local hour and the 23 before it.
	RangeDay Range = iota
	// RangeWeek covers the current local day and the 6 before it.
	RangeWeek
	// RangeMonth covers the current local day and the 29 before it.
	RangeMonth
)

// BucketUnit is the size of an activity bucket ("hour" or "day").
type BucketUnit string

// Bucket sizes accepted by JobActivity queries.
const (
	BucketHour BucketUnit = "hour"
	BucketDay  BucketUnit = "day"
)

// TimeRange is a resolved dashboard window [From, Until) in UTC and its bucket unit.
type TimeRange struct {
	From, Until time.Time
	Unit        BucketUnit
}

// ParseTimezone loads an IANA timezone name; empty or "UTC" returns time.UTC.
// Returns a *domain.ValidationError on "timezone" when invalid.
func ParseTimezone(name string) (*time.Location, error) {
	if name == "" || name == "UTC" {
		return time.UTC, nil
	}
	if len(name) > MaxTimezoneLen || name == "Local" || strings.ContainsAny(name, `\`) || strings.HasPrefix(name, "/") {
		return nil, &domain.ValidationError{Fields: []domain.FieldError{{Field: "timezone", Message: "is not a known IANA time zone"}}}
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, &domain.ValidationError{Fields: []domain.FieldError{{Field: "timezone", Message: "is not a known IANA time zone"}}}
	}
	return loc, nil
}

// RangeFor returns the window of r ending at now in loc: RangeDay is the
// current hour and the 23 before it; RangeWeek and RangeMonth are the
// current local day and the 6 or 29 before it.
func RangeFor(r Range, now time.Time, loc *time.Location) TimeRange {
	lt := now.In(loc)
	switch r {
	case RangeWeek, RangeMonth:
		days := 7
		if r == RangeMonth {
			days = 30
		}
		y, m, d := lt.Date()
		return TimeRange{From: time.Date(y, m, d-(days-1), 0, 0, 0, 0, loc).UTC(), Until: now.UTC(), Unit: BucketDay}
	default:
		hour := lt.Add(-(time.Duration(lt.Minute())*time.Minute + time.Duration(lt.Second())*time.Second + time.Duration(lt.Nanosecond())))
		return TimeRange{From: hour.Add(-23 * time.Hour).UTC(), Until: now.UTC(), Unit: BucketHour}
	}
}

// Bucket is one activity bucket's aggregated counters.
type Bucket struct {
	Start           time.Time
	Succeeded       int64
	Failed          int64
	Interrupted     int64
	Cancelled       int64
	Bytes           int64
	Files           int64
	Started         int64
	RunTimeMicros   int64
	Dispatched      int64
	QueueWaitMicros int64
}

// Totals is the summary across all buckets plus current unfinished jobs and
// missed schedule runs.
type Totals struct {
	Succeeded       int64
	Failed          int64
	Interrupted     int64
	Cancelled       int64
	Running         int64
	Queued          int64
	MissedRuns      int64
	Bytes           int64
	Files           int64
	Started         int64
	RunTimeMicros   int64
	Dispatched      int64
	QueueWaitMicros int64
	SuccessRate     float64
}

// ComputeTotals sums buckets and combines unfinished job counts and missed runs.
func ComputeTotals(buckets []Bucket, unfinished map[domain.JobStatus]int64, missed int64) Totals {
	t := Totals{
		Running:    unfinished[domain.JobRunning],
		Queued:     unfinished[domain.JobQueued] + unfinished[domain.JobDispatched],
		MissedRuns: missed,
	}
	for _, b := range buckets {
		t.Succeeded += b.Succeeded
		t.Failed += b.Failed
		t.Interrupted += b.Interrupted
		t.Cancelled += b.Cancelled
		t.Bytes += b.Bytes
		t.Files += b.Files
		t.Started += b.Started
		t.Dispatched += b.Dispatched
		t.RunTimeMicros += b.RunTimeMicros
		t.QueueWaitMicros += b.QueueWaitMicros
	}
	if done := t.Succeeded + t.Failed + t.Interrupted; done > 0 {
		t.SuccessRate = float64(t.Succeeded) / float64(done)
	}
	return t
}

// TotalsRow is one grouped finished-job row fed into ComputeBreakdowns.
type TotalsRow struct {
	Kind            string
	WorkerID        domain.WorkerID
	Status          domain.JobStatus
	ErrorCode       string
	Jobs            int64
	Bytes           int64
	Files           int64
	Started         int64
	RunTimeMicros   int64
	Dispatched      int64
	QueueWaitMicros int64
}

// ActivityGroup aggregates finished-job counters for one job kind or worker.
type ActivityGroup struct {
	Key             string
	Name            string
	Succeeded       int64
	Failed          int64
	Interrupted     int64
	Cancelled       int64
	Bytes           int64
	Files           int64
	Started         int64
	RunTimeMicros   int64
	Dispatched      int64
	QueueWaitMicros int64
}

// TotalJobs returns the total finished jobs in g.
func (g ActivityGroup) TotalJobs() int64 {
	return g.Succeeded + g.Failed + g.Interrupted + g.Cancelled
}

// FailureReason aggregates failed and interrupted jobs by normalized error code.
type FailureReason struct {
	Code        string
	Failed      int64
	Interrupted int64
	Kinds       []string
}

func addToGroup(g *ActivityGroup, r TotalsRow) {
	switch r.Status {
	case domain.JobSucceeded:
		g.Succeeded += r.Jobs
	case domain.JobFailed:
		g.Failed += r.Jobs
	case domain.JobInterrupted:
		g.Interrupted += r.Jobs
	case domain.JobCancelled:
		g.Cancelled += r.Jobs
	}
	g.Bytes += r.Bytes
	g.Files += r.Files
	g.Started += r.Started
	g.Dispatched += r.Dispatched
	g.RunTimeMicros += r.RunTimeMicros
	g.QueueWaitMicros += r.QueueWaitMicros
}

func sortedGroups(m map[string]*ActivityGroup) []ActivityGroup {
	out := make([]ActivityGroup, 0, len(m))
	for _, g := range m {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b ActivityGroup) int {
		return cmp.Or(cmp.Compare(b.TotalJobs(), a.TotalJobs()), strings.Compare(a.Name, b.Name), strings.Compare(a.Key, b.Key))
	})
	return out
}

// ComputeBreakdowns groups finished-job rows by kind and by worker (using
// workerNames, falling back to worker UUID), and aggregates failed and
// interrupted rows by normalized error code (using normalizeCode if non-nil).
// At most maxReasons failure reasons are returned (<= 0 means no cap).
func ComputeBreakdowns(
	rows []TotalsRow,
	workerNames map[domain.WorkerID]string,
	normalizeCode func(string) string,
	maxReasons int,
) (byKind, byWorker []ActivityGroup, reasons []FailureReason) {
	kindGroups := map[string]*ActivityGroup{}
	workerGroups := map[string]*ActivityGroup{}
	type reasonAcc struct {
		r     FailureReason
		kinds map[string]int64
	}
	byCode := map[string]*reasonAcc{}

	for _, row := range rows {
		k := kindGroups[row.Kind]
		if k == nil {
			k = &ActivityGroup{Key: row.Kind}
			kindGroups[row.Kind] = k
		}
		addToGroup(k, row)

		id := row.WorkerID.String()
		w := workerGroups[id]
		if w == nil {
			w = &ActivityGroup{Key: id, Name: cmp.Or(workerNames[row.WorkerID], id)}
			workerGroups[id] = w
		}
		addToGroup(w, row)

		if row.Status != domain.JobFailed && row.Status != domain.JobInterrupted {
			continue
		}
		code := row.ErrorCode
		if normalizeCode != nil {
			code = normalizeCode(code)
		}
		c := byCode[code]
		if c == nil {
			c = &reasonAcc{r: FailureReason{Code: code}, kinds: map[string]int64{}}
			byCode[code] = c
		}
		if row.Status == domain.JobFailed {
			c.r.Failed += row.Jobs
		} else {
			c.r.Interrupted += row.Jobs
		}
		c.kinds[row.Kind] += row.Jobs
	}

	reasons = make([]FailureReason, 0, len(byCode))
	for _, c := range byCode {
		ks := make([]string, 0, len(c.kinds))
		for k := range c.kinds {
			ks = append(ks, k)
		}
		slices.SortFunc(ks, func(a, b string) int { return cmp.Or(cmp.Compare(c.kinds[b], c.kinds[a]), strings.Compare(a, b)) })
		c.r.Kinds = ks
		reasons = append(reasons, c.r)
	}
	slices.SortFunc(reasons, func(a, b FailureReason) int {
		return cmp.Or(cmp.Compare(b.Failed+b.Interrupted, a.Failed+a.Interrupted), strings.Compare(a.Code, b.Code))
	})
	if maxReasons > 0 && len(reasons) > maxReasons {
		reasons = reasons[:maxReasons]
	}
	return sortedGroups(kindGroups), sortedGroups(workerGroups), reasons
}

// RunState is the normalized health state of a schedule's latest run, shared
// by DashboardService (problem ordering) and Prometheus syncr_schedule_last_run_status.
type RunState string

// Normalized latest-run states for schedules.
const (
	RunStateActive      RunState = "active"
	RunStateSucceeded   RunState = "succeeded"
	RunStateFailed      RunState = "failed"
	RunStateInterrupted RunState = "interrupted"
	RunStateCancelled   RunState = "cancelled"
	RunStateMissed      RunState = "missed"
	RunStateNotStarted  RunState = "not_started"
)

// AllRunStates returns all RunState values in canonical OpenMetrics order.
func AllRunStates() []RunState {
	return []RunState{
		RunStateActive, RunStateSucceeded, RunStateFailed,
		RunStateInterrupted, RunStateCancelled, RunStateMissed, RunStateNotStarted,
	}
}

// IsProblem reports whether a schedule's latest run state should sort into
// the problem section at the top of schedule health.
func (s RunState) IsProblem() bool {
	return s != "" && s != RunStateSucceeded && s != RunStateActive
}

// WorkerCandidate is a live worker for health counting and upcoming-run targeting.
type WorkerCandidate struct {
	ID     domain.WorkerID
	Name   string
	Labels []string
	Status domain.WorkerStatus
}

// WorkerCounts summarizes live workers by status.
type WorkerCounts struct {
	Online  int32
	Offline int32
	Pending int32
}

// CountWorkers tallies workers by status.
func CountWorkers(ws []WorkerCandidate) WorkerCounts {
	var c WorkerCounts
	for _, w := range ws {
		switch w.Status {
		case domain.WorkerOnline:
			c.Online++
		case domain.WorkerOffline:
			c.Offline++
		default:
			c.Pending++
		}
	}
	return c
}

// PickTargetWorker finds the displayed worker for an upcoming schedule run:
// the pinned worker by ID, or for a label target the first online worker with
// that label (falling back to the first worker with that label).
func PickTargetWorker(workerID domain.WorkerID, label string, ws []WorkerCandidate) (WorkerCandidate, bool) {
	var found *WorkerCandidate
	for i := range ws {
		w := &ws[i]
		switch {
		case !workerID.IsZero():
			if w.ID == workerID {
				return *w, true
			}
		case label != "" && slices.Contains(w.Labels, label):
			if w.Status == domain.WorkerOnline {
				return *w, true
			}
			if found == nil {
				found = w
			}
		}
	}
	if found == nil {
		return WorkerCandidate{}, false
	}
	return *found, true
}

// RepoSummary is one live repository's metadata for growth calculation.
type RepoSummary struct {
	ID               domain.ResticRepoID
	Name             string
	SnapshotCount    int64
	LatestSnapshotAt time.Time
}

// BackupRecord is one decoded successful backup job for growth bucketing.
type BackupRecord struct {
	RepositoryID         domain.ResticRepoID
	FinishedAt           time.Time
	DataAddedPackedBytes int64
	DataAddedBytes       int64
	TotalBytesProcessed  int64
}

// RepoGrowth is one repository's growth series over the dashboard window.
type RepoGrowth struct {
	RepositoryID     domain.ResticRepoID
	Name             string
	SnapshotCount    int64
	LatestSnapshotAt time.Time
	Backups          int64
	AddedBytes       int64
	Added            []int64
	FirstSourceBytes int64
	LastSourceBytes  int64
	Truncated        bool
}

// ComputeRepoGrowth buckets backups into the activity bucket starts over
// [rng.From, rng.Until) for each repository, sorted case-insensitively by name.
func ComputeRepoGrowth(repos []RepoSummary, backups []BackupRecord, rng TimeRange, bucketStarts []time.Time, truncated bool) []RepoGrowth {
	byID := make(map[domain.ResticRepoID]*RepoGrowth, len(repos))
	out := make([]*RepoGrowth, 0, len(repos))
	for _, r := range repos {
		g := &RepoGrowth{
			RepositoryID:     r.ID,
			Name:             r.Name,
			SnapshotCount:    r.SnapshotCount,
			LatestSnapshotAt: r.LatestSnapshotAt,
			Added:            make([]int64, len(bucketStarts)),
			Truncated:        truncated,
		}
		byID[r.ID] = g
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b *RepoGrowth) int {
		return cmp.Or(
			strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			strings.Compare(a.RepositoryID.String(), b.RepositoryID.String()),
		)
	})

	lastAt := map[domain.ResticRepoID]time.Time{}
	firstAt := map[domain.ResticRepoID]time.Time{}
	for _, b := range backups {
		g := byID[b.RepositoryID]
		if g == nil || b.FinishedAt.Before(rng.From) || !b.FinishedAt.Before(rng.Until) {
			continue
		}
		added := b.DataAddedPackedBytes
		if added == 0 {
			added = b.DataAddedBytes
		}
		g.Backups++
		g.AddedBytes += added
		if i := bucketIndex(bucketStarts, b.FinishedAt); i >= 0 {
			g.Added[i] += added
		}
		if t := lastAt[b.RepositoryID]; t.IsZero() || b.FinishedAt.After(t) {
			lastAt[b.RepositoryID], g.LastSourceBytes = b.FinishedAt, b.TotalBytesProcessed
		}
		if t := firstAt[b.RepositoryID]; t.IsZero() || b.FinishedAt.Before(t) {
			firstAt[b.RepositoryID], g.FirstSourceBytes = b.FinishedAt, b.TotalBytesProcessed
		}
	}

	res := make([]RepoGrowth, len(out))
	for i, g := range out {
		res[i] = *g
	}
	return res
}

// bucketIndex returns the index of the bucket holding t (the last bucket
// starting at or before t), or -1 if t precedes the first bucket.
func bucketIndex(starts []time.Time, t time.Time) int {
	return sort.Search(len(starts), func(i int) bool { return starts[i].After(t) }) - 1
}
