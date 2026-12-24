package schedules

import (
	"time"

	"github.com/Zeptiny/Syncr/internal/domain"
)

// Schedule runs a job definition on a cron schedule.
type Schedule struct {
	ID      domain.ScheduleID
	OwnerID domain.UserID
	// Name is 1 to 64 characters, unique per owner (case-insensitive).
	Name        string
	Description string
	// GroupID is the owner's group the schedule is listed in; zero for
	// none. Groups only organize the list: nothing that runs reads them.
	GroupID domain.ScheduleGroupID

	// Cron is the normalized cron expression (cronexpr.Normalize) and
	// Timezone its IANA zone.
	Cron     string
	Timezone string

	// Kind, Definition and RemoteIDs are the job each run launches, as
	// jobs.CreateParams takes them: the kind, the encoded secret-free
	// definition (protojson of syncr.v1.JobDefinition, checked by the API
	// with internal/jobkind) and the owner's remotes it refers to, sorted by
	// ID without duplicates.
	Kind       string
	Definition []byte
	RemoteIDs  []domain.RemoteID
	// SearchText is the definition's search terms (jobkind.Refs), one per
	// line, for the launched jobs' search text.
	SearchText string
	// RepositoryID is the restic repository the definition uses
	// (jobkind.Refs); zero for other kinds. It was a live repository of
	// the owner when the schedule was saved and may have been deleted
	// since (runs then fail with ReasonRepositoryUnavailable and pause the
	// schedule).
	RepositoryID domain.ResticRepoID
	// SourceRepositoryID is the restic repository the definition reads
	// snapshots from (jobkind.Refs: a copy's source); zero for other kinds.
	// It was checked like RepositoryID and fails and pauses runs the same
	// way.
	SourceRepositoryID domain.ResticRepoID

	// Target is where the jobs run.
	Target Target
	// Missed is what happens to a run whose worker is offline.
	Missed MissedPolicy
	// Overlap is what happens to a run that is due while one is active.
	Overlap Overlap

	Enabled bool
	// PausedReason is the reason code of an automatic pause (e.g.
	// ReasonWorkerRemoved); "" if the controller did not pause it. Enabling
	// clears it.
	PausedReason string

	// Contacts are the linked contacts and their events, by contact ID.
	Contacts []ContactLink

	// NextRunAt is when the next occurrence is due; zero while disabled or
	// if the expression has no further occurrence. LastFiredAt is when an
	// occurrence last fired; zero if never. They are the scheduler's fire
	// state: compare-and-swapped by Repository.FireSchedule, recomputed by
	// a user edit only when Cron, Timezone or Enabled changes.
	NextRunAt   time.Time
	LastFiredAt time.Time

	CreatedAt time.Time
	UpdatedAt time.Time
	// Version increases with every change of the configuration (not with
	// fires); it is the optimistic concurrency token of
	// Repository.UpdateSchedule. A created schedule has version 1.
	Version int64
}

// Target is where a schedule's jobs run: exactly one of WorkerID and Label
// is set.
type Target struct {
	// WorkerID is one worker. It must exist and not be removed when the
	// schedule is saved; a schedule whose worker is removed is paused.
	WorkerID domain.WorkerID
	// Label selects the least busy online worker with the label that can
	// run the kind (domain.ValidLabel).
	Label string
}

// MissedAction is what happens to a run whose worker is offline when it is
// due. The string values are stable: they are stored.
type MissedAction string

// Missed-run actions.
const (
	// MissedRunLate waits for the worker up to MissedPolicy.MaxDelay.
	MissedRunLate MissedAction = "run_late"
	// MissedSkip marks the run missed after SkipGrace.
	MissedSkip MissedAction = "skip"
)

// Valid reports whether a is a known action.
func (a MissedAction) Valid() bool { return a == MissedRunLate || a == MissedSkip }

// MissedPolicy says how long a due run may wait for its worker.
type MissedPolicy struct {
	Action MissedAction
	// MaxDelay is how long after its scheduled time a run_late run may
	// still start, at most MaxMaxDelay; 0 means until the next occurrence.
	MaxDelay time.Duration
}

// Overlap is what happens when a run is due while another run of the
// schedule is active (launching, or its job queued, dispatched or running).
// The string values are stable: they are stored.
type Overlap string

// Overlap policies.
const (
	// OverlapSkip records the new run as missed (reason overlap).
	OverlapSkip Overlap = "skip"
	// OverlapQueue launches the new run when the active one has finished.
	OverlapQueue Overlap = "queue"
	// OverlapAllow launches the new run alongside the active one.
	OverlapAllow Overlap = "allow"
)

// Valid reports whether o is a known policy.
func (o Overlap) Valid() bool { return o == OverlapSkip || o == OverlapQueue || o == OverlapAllow }

// ContactLink links one of the owner's contacts to a schedule.
type ContactLink struct {
	ContactID domain.ContactID
	// Events are the events to notify, normalized, a non-empty subset of
	// domain.ScheduleEvents.
	Events domain.EventSet
}

// RunStatus is where a run is. The string values are stable: they are
// stored.
type RunStatus string

// Run statuses.
const (
	// RunPending waits for its worker or for an active run to finish.
	RunPending RunStatus = "pending"
	// RunLaunching has reserved its job ID; the job is being created.
	RunLaunching RunStatus = "launching"
	// RunLaunched created its job. Terminal.
	RunLaunched RunStatus = "launched"
	// RunMissed could not start in time. Terminal.
	RunMissed RunStatus = "missed"
	// RunFailed could not start at all. Terminal.
	RunFailed RunStatus = "failed"
	// RunCancelled was open when the schedule was paused (a launching run
	// after the scheduler cancelled its job). Terminal.
	RunCancelled RunStatus = "cancelled"
)

// Valid reports whether s is a known status.
func (s RunStatus) Valid() bool {
	switch s {
	case RunPending, RunLaunching, RunLaunched, RunMissed, RunFailed, RunCancelled:
		return true
	}
	return false
}

// Open reports whether s is pending or launching. A schedule has at most
// one pending run (and any number of launching ones).
func (s RunStatus) Open() bool { return s == RunPending || s == RunLaunching }

// Run triggers.
const (
	// TriggerCron: an occurrence of the cron expression.
	TriggerCron = "cron"
	// TriggerManual: RunNow.
	TriggerManual = "manual"
)

// Reason codes of runs that did not launch (Run.Reason), and of automatic
// pauses (Schedule.PausedReason).
const (
	ReasonWorkerOffline         = "worker_offline"
	ReasonOverlap               = "overlap"
	ReasonControllerUnavailable = "controller_unavailable"
	ReasonRemoteUnavailable     = "remote_unavailable"
	ReasonInvalidDefinition     = "invalid_definition"
	// ReasonRepositoryUnavailable: the definition's restic repository was
	// deleted or is not the owner's any more. It pauses the schedule.
	ReasonRepositoryUnavailable = "repository_unavailable"
	// ReasonRepositoryDeleting: the repository's data is being deleted.
	// The deletion pauses the repository's schedules and cancels their
	// open runs with it (restic Repository.MarkDeleting); a launch that
	// hits it anyway fails with it and pauses the schedule.
	ReasonRepositoryDeleting = "repository_deleting"
	ReasonWorkerRemoved      = "worker_removed"
	// ReasonWorkerOutdated: the schedule's worker reported that it does
	// not run the job's kind, or lacks a link feature the kind needs (an
	// older version). It pauses the schedule.
	ReasonWorkerOutdated    = "worker_outdated"
	ReasonNoWorkerWithLabel = "no_worker_with_label"
	ReasonOwnerDisabled     = "owner_disabled"
	ReasonDisabled          = "disabled"
)

// Run is one run of a schedule: one occurrence (or several merged ones)
// waiting for, or having launched, its job.
type Run struct {
	ID         domain.ScheduleRunID
	ScheduleID domain.ScheduleID
	// Trigger is TriggerCron or TriggerManual.
	Trigger string
	// ScheduledFor is the occurrence that opened the run (for a manual run,
	// when it was requested); Deadline the latest time it may still start.
	ScheduledFor time.Time
	Deadline     time.Time
	// Coalesced counts later occurrences merged into the run (and
	// occurrences that passed while the controller was down).
	Coalesced int

	Status RunStatus
	// Reason is a reason code (Reason* constants) for missed, failed and
	// cancelled runs; Message its details for display. On a launching run
	// it is a cancel request (CancelRequested).
	Reason  string
	Message string

	// WorkerID and JobID are set from launching on: the job ID is reserved
	// before the job is created, so a retried launch creates it once.
	WorkerID domain.WorkerID
	JobID    domain.JobID
	// JobStatus is the status of the run's job, read from the jobs (empty
	// while there is none), and JobWarnings how many warnings it has.
	// Repositories fill them in; they are never written.
	JobStatus   domain.JobStatus
	JobWarnings int

	CreatedAt time.Time
	UpdatedAt time.Time
}

// CancelRequested reports whether the run is launching and its schedule
// was paused meanwhile (Reason ReasonDisabled): its job may already exist,
// so the scheduler cancels the job, if any, and then the run. Such a run
// may only move to cancelled (Repository.UpdateRun).
func (r Run) CancelRequested() bool { return r.Status == RunLaunching && r.Reason != "" }

// Limits and policy constants.
const (
	// MaxNameLen bounds a schedule name, in characters.
	MaxNameLen = 64
	// MaxDescriptionLen bounds a description, in characters.
	MaxDescriptionLen = 1000
	// MaxMaxDelay bounds MissedPolicy.MaxDelay.
	MaxMaxDelay = 7 * 24 * time.Hour
	// SkipGrace is the deadline of a skip-policy run after its scheduled
	// time.
	SkipGrace = 5 * time.Minute
	// ManualUntilNext is how long a run of a run_late schedule with "until
	// next" (MaxDelay 0) may wait when the expression has no next
	// occurrence (a manual run's deadline counts from the request).
	ManualUntilNext = 24 * time.Hour
	// MaxCoalesce bounds the occurrences counted for one fire
	// (cronexpr.Expr.Latest).
	MaxCoalesce = 1000
	// MaxContacts bounds the contacts linked to a schedule.
	MaxContacts = 20
	// MaxGroupNameLen bounds a group name, in characters.
	MaxGroupNameLen = 64
	// MaxMove bounds the schedules one MoveSchedules call moves.
	MaxMove = 500
)

// Group is a named group of one user's schedules, for organizing the list
// (ADR 0024). A schedule is in at most one group; nothing that runs
// schedules reads groups.
type Group struct {
	ID      domain.ScheduleGroupID
	OwnerID domain.UserID
	// Name is 1 to MaxGroupNameLen characters, unique per owner
	// (case-insensitive).
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Input is the configuration of a schedule to create or update, as the API
// passes it: the definition already checked and encoded (jobkind.Check,
// jobkind.Marshal), so this package stays free of protobuf.
type Input struct {
	Name        string
	Description string
	// GroupID must be zero or one of the actor's groups.
	GroupID  domain.ScheduleGroupID
	Cron     string
	Timezone string
	Target   Target
	Missed   MissedPolicy
	// Overlap "" means OverlapSkip.
	Overlap Overlap
	Enabled bool

	Kind       string
	Definition []byte
	// RemoteIDs and SearchTerms are the definition's references
	// (jobkind.Refs); the remotes must be live remotes of the actor.
	RemoteIDs   []domain.RemoteID
	SearchTerms []string
	// RepositoryID is the definition's restic repository (jobkind.Refs);
	// zero for none. It must be a live repository of the actor whose data
	// is not being deleted.
	RepositoryID domain.ResticRepoID
	// SourceRepositoryID is the definition's source repository
	// (jobkind.Refs: a copy's); zero for none. It must be usable like
	// RepositoryID, and its remote counts among the schedule's remotes
	// too.
	SourceRepositoryID domain.ResticRepoID

	// Contacts must be the actor's contacts, each once.
	Contacts []ContactLink
}

// ListFilter selects schedules. Zero fields do not filter.
type ListFilter struct {
	// OwnerID keeps only this user's schedules (the service always sets it
	// to the actor).
	OwnerID domain.UserID
	// RemoteID keeps only schedules whose RemoteIDs contain it.
	RemoteID domain.RemoteID
	// ContactID keeps only schedules linked to this contact.
	ContactID domain.ContactID
	// RepositoryID keeps only schedules whose RepositoryID or
	// SourceRepositoryID is it (copies from it too).
	RepositoryID domain.ResticRepoID
}

// RunFilter selects runs. Zero fields do not filter.
type RunFilter struct {
	ScheduleID domain.ScheduleID
	// OwnerID keeps only runs of this user's schedules.
	OwnerID  domain.UserID
	Statuses []RunStatus
	// ScheduledFrom (inclusive) and ScheduledUntil (exclusive) bound
	// ScheduledFor.
	ScheduledFrom  time.Time
	ScheduledUntil time.Time
	// Before is a keyset cursor: only runs with ID < Before.
	Before domain.ScheduleRunID
	// Limit is the number of runs to return; negative means no limit
	// (repositories), 0 means DefaultPageSize (the service).
	Limit int
}

// Page sizes of run lists.
const (
	DefaultPageSize = 50
	MaxPageSize     = 500
)

// RunPage is one page of a schedule's runs, newest first.
type RunPage struct {
	Runs []Run
	// Next is the cursor (RunFilter.Before) of the next page; zero on the
	// last page.
	Next domain.ScheduleRunID
}

// Ref names a schedule for display (e.g. a job's schedule).
type Ref struct {
	ID   domain.ScheduleID
	Name string
}

// Upcoming is the next occurrence of an enabled schedule (dashboard).
type Upcoming struct {
	ScheduleID domain.ScheduleID
	Name       string
	At         time.Time
	Target     Target
}

// Preview is the result of checking a cron expression (PreviewSchedule).
type Preview struct {
	// NextRuns are the next occurrences, oldest first.
	NextRuns []time.Time
	// Normalized is the expression as stored.
	Normalized string
}

// Fire is one fire of a due schedule (Repository.FireSchedule): the
// compare-and-swap of its NextRunAt and the run that holds the
// occurrence(s).
type Fire struct {
	ID domain.ScheduleID
	// ExpectedNext is the NextRunAt the scheduler read; NewNext replaces it
	// (zero: no further occurrence).
	ExpectedNext time.Time
	NewNext      time.Time
	// Run is the run to insert; its CreatedAt is the fire time (it becomes
	// LastFiredAt). A terminal run (missed, reason overlap) is always
	// inserted.
	Run Run
	// Merge merges the fire into the schedule's pending run, if it has one
	// and its Deadline is after Run.CreatedAt, instead of inserting Run;
	// the pending run keeps its deadline.
	Merge bool
	// MissedReason and MissedMessage end a pending run whose Deadline is
	// not after Run.CreatedAt: every fire supersedes it (it is missed) before
	// Run is merged or inserted.
	MissedReason, MissedMessage string
	// Earlier, if set, is a missed run inserted with the fire: earlier
	// occurrences whose deadline passed before they could fire
	// (FirePlan.LateFor).
	Earlier *Run
}

// Toggle is the change of Repository.SetScheduleEnabled.
type Toggle struct {
	Enabled bool
	// NextRunAt is the next occurrence when enabling (zero if none); it is
	// ignored (cleared) when disabling.
	NextRunAt time.Time
	// PausedReason is recorded when disabling ("" for a pause by the
	// user); enabling clears it.
	PausedReason string
	// At is the time of the change (UpdatedAt of the schedule and of a
	// cancelled run).
	At time.Time
}

// RunUpdate is a compare-and-swap of a run's status (Repository.UpdateRun).
type RunUpdate struct {
	ID domain.ScheduleRunID
	// From is the status the caller read; To the new one.
	From, To RunStatus
	Reason   string
	Message  string
	// WorkerID and JobID are written when not zero (launching sets them);
	// zero keeps the stored values.
	WorkerID domain.WorkerID
	JobID    domain.JobID
	// At is the new UpdatedAt.
	At time.Time
	// PauseSchedule also disables the run's schedule in the same
	// transaction (auto-pause): Enabled false, NextRunAt zero, PausedReason
	// Reason, Version + 1.
	PauseSchedule bool
}
