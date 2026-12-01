package scheduler

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/remotes"
	"github.com/Zeptiny/Syncr/internal/app/schedules"
	"github.com/Zeptiny/Syncr/internal/app/workers"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
)

// maxMessage bounds the details stored with a failed run.
const maxMessage = 500

// pass is the state of one launch pass: its time and what it has looked
// up, so many runs cost few queries.
type pass struct {
	now    time.Time
	owners map[domain.UserID]bool
	// busy counts the unfinished jobs per worker, including the ones this
	// pass launched, so runs launched together spread over a label's
	// workers.
	busy   map[domain.WorkerID]int
	labels map[string][]workers.Worker
}

// launchOpen decides every open run, oldest first.
func (s *Scheduler) launchOpen(ctx context.Context) error {
	// A schedule has at most one pending run (and launching ones only
	// briefly), so this is bounded by the number of schedules; listing
	// them all lets no waiting run starve the ones behind it.
	runs, err := s.schedules.OpenRuns(ctx, -1)
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		return nil
	}
	ids := make([]domain.ScheduleID, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.ScheduleID)
	}
	scheds, err := s.schedules.Load(ctx, ids)
	if err != nil {
		return err
	}
	p := &pass{
		now: s.clock.Now(), owners: map[domain.UserID]bool{},
		busy: map[domain.WorkerID]int{}, labels: map[string][]workers.Worker{},
	}
	var errs []error
	for _, r := range runs {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		sc, ok := scheds[r.ScheduleID]
		if !ok {
			continue // deleted meanwhile, with its runs
		}
		if err := s.decide(ctx, p, sc, r); err != nil {
			errs = append(errs, fmt.Errorf("run %s of schedule %s: %w", r.ID, sc.ID, err))
		}
	}
	return errors.Join(errs...)
}

// decide handles one open run (see the package documentation for the
// order of the checks).
func (s *Scheduler) decide(ctx context.Context, p *pass, sc schedules.Schedule, r schedules.Run) error {
	if r.CancelRequested() {
		// The schedule was paused while the run launched.
		return s.abort(ctx, sc, r)
	}
	if r.Status == schedules.RunLaunching {
		// The launch was decided (in time) and its job ID reserved:
		// complete it.
		return s.create(ctx, p, sc, r)
	}
	active := false
	if schedules.WaitsForActive(sc.Overlap) {
		var err error
		if active, err = s.schedules.HasActiveRun(ctx, sc.ID); err != nil {
			return err
		}
	}
	if p.now.After(r.Deadline) {
		reason := schedules.MissedReason(sc.Overlap, active)
		return s.end(ctx, r, schedules.RunMissed, reason, schedules.MissedMessage(sc, reason), false)
	}
	if active {
		return nil // waits for the active run
	}
	ok, err := s.ownerActive(ctx, p, sc.OwnerID)
	if err != nil {
		return err
	}
	if !ok {
		return s.end(ctx, r, schedules.RunFailed, schedules.ReasonOwnerDisabled, "the schedule's owner is disabled", true)
	}
	def, _, _, remoteBackends, err := s.checkWith(ctx, sc)
	var verr *domain.ValidationError
	switch {
	case errors.As(err, &verr), errors.Is(err, domain.ErrInvalidArgument):
		return s.end(ctx, r, schedules.RunFailed, schedules.ReasonInvalidDefinition, clip(err.Error()), true)
	case err != nil:
		return fmt.Errorf("check the definition of schedule %s: %w", sc.ID, err)
	}
	workerID, launch, err := s.target(ctx, p, sc, r, def, remoteBackends)
	if err != nil || !launch {
		return err
	}
	jobID := r.JobID // kept from a launch that went back to pending
	if jobID.IsZero() {
		jobID = s.ids.NewJobID()
	}
	r, err = s.schedules.MarkLaunching(ctx, r, jobID, workerID)
	if errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrNotFound) {
		return nil // another pass or controller took it, or it was deleted
	}
	if err != nil {
		return err
	}
	return s.create(ctx, p, sc, r)
}

// workerCaps converts a worker's stored Hello to the shared eligibility view.
func workerCaps(w workers.Worker) jobkind.WorkerCaps {
	rs := w.Info.RemoteSources
	return jobkind.WorkerCaps{
		Reported: len(w.Info.JobKinds) > 0,
		OS:       w.Info.OS,
		JobKinds: w.Info.JobKinds,
		Features: w.Info.Features,
		Hooks:    w.Info.HookNames(),
		RemoteSources: &syncrv1.RemoteSourceSupport{
			Mirror: rs.Mirror, Mount: rs.Mount, MirrorReason: rs.MirrorReason, MountReason: rs.MountReason,
		},
	}
}

// target picks the run's worker: launch is false while the run waits, or
// when it was ended here (no such worker, or none that can run it). A
// worker is launched on only while it is Reachable (seen within
// workers.LaunchWithin), not merely online: one that went quiet makes the
// run wait, and the missed-run policy decides if it never comes back.
//
// What the workers reported (job kinds, features, operating system, the
// hooks they define, remote source support) is their latest Hello, maybe of
// a previous process: a hint good enough to choose among them. The
// dispatcher checks the chosen worker's current process again before it
// sends the job.
func (s *Scheduler) target(ctx context.Context, p *pass, sc schedules.Schedule, r schedules.Run, def *syncrv1.JobDefinition, remoteBackends []string) (domain.WorkerID, bool, error) {
	mr := def.GetMaxRuntime()
	hasTimeLimit := mr != nil && mr.CheckValid() == nil && mr.AsDuration() > 0
	req := s.kinds.Requirements(def, remoteBackends, hasTimeLimit)
	opts := jobkind.CheckOptions{CheckKind: true}

	if id := sc.Target.WorkerID; !id.IsZero() {
		w, err := s.workers.Get(ctx, id)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			return domain.WorkerID{}, false, s.end(ctx, r, schedules.RunFailed, schedules.ReasonWorkerRemoved,
				"the schedule's worker was removed; choose another worker and resume the schedule", true)
		case err != nil:
			return domain.WorkerID{}, false, err
		case req.OS.OS != "" && w.Info.OS != "" && !req.OS.Allows(w.Info.OS):
			// Every run would fail on it: the job must change.
			return domain.WorkerID{}, false, s.end(ctx, r, schedules.RunFailed, schedules.ReasonInvalidDefinition,
				clip(fmt.Sprintf("%s; the schedule's worker %q runs %s. Choose another worker or change the job, then resume the schedule",
					req.OS.Explain(), w.Name, w.Info.OS)), true)
		case !s.workers.Reachable(w):
			return w.ID, false, nil
		}
		if inc := req.Check(workerCaps(w), opts); !inc.OK() {
			reason, msg := workerIncompatibleReason(w, sc.Kind, inc)
			return domain.WorkerID{}, false, s.end(ctx, r, schedules.RunFailed, reason, clip(msg), true)
		}
		return w.ID, true, nil
	}

	label := sc.Target.Label
	ws, ok := p.labels[label]
	if !ok {
		var err error
		if ws, err = s.workers.List(ctx, workers.ListFilter{Label: label}); err != nil {
			return domain.WorkerID{}, false, err
		}
		p.labels[label] = ws
	}
	var cands []candidate
	known, wrongOS, noHooks, badBackend, badTimeLimit := 0, 0, 0, 0, 0
	var badBackendName string
	for _, w := range ws {
		if w.Removed() {
			continue
		}
		caps := workerCaps(w)
		if inc := req.Check(caps, opts); !inc.OK() {
			switch inc.Kind {
			case jobkind.IncompatibleOS:
				wrongOS++
			case jobkind.IncompatibleHooksFeature, jobkind.IncompatibleMissingHooks:
				noHooks++
			case jobkind.IncompatibleRemoteBackend:
				badBackend++
				if badBackendName == "" {
					badBackendName = inc.Backend
				}
			case jobkind.IncompatibleTimeLimit:
				badTimeLimit++
			}
			continue
		}
		known++
		if caps.Reported && s.workers.Reachable(w) {
			busy, err := s.busy(ctx, p, w.ID)
			if err != nil {
				return domain.WorkerID{}, false, err
			}
			cands = append(cands, candidate{ID: w.ID, Name: w.Name, Busy: busy})
		}
	}
	if known == 0 {
		msg := fmt.Sprintf("no worker has the label %q", label)
		switch {
		case wrongOS > 0:
			msg = fmt.Sprintf("no worker with the label %q can run this job: %s", label, req.OS.Explain())
		case noHooks > 0:
			msg = fmt.Sprintf("no worker with the label %q can run this job: none defines the %s it names (a worker's operator adds hooks in its configuration)",
				label, hooksNamed(req.Hooks))
		case badBackend > 0:
			msg = fmt.Sprintf("no worker with the label %q can run jobs on remotes of type %q", label, badBackendName)
		case badTimeLimit > 0:
			msg = fmt.Sprintf("no worker with the label %q can enforce a time limit", label)
		case len(ws) > 0:
			msg = fmt.Sprintf("no worker with the label %q runs %s jobs", label, sc.Kind)
		}
		return domain.WorkerID{}, false, s.end(ctx, r, schedules.RunFailed, schedules.ReasonNoWorkerWithLabel, clip(msg), false)
	}
	c, ok := pick(cands)
	return c.ID, ok, nil
}

// workerIncompatibleReason formats a pinned worker's incompatibility as a
// schedule run failure reason and actionable message.
func workerIncompatibleReason(w workers.Worker, kind string, inc jobkind.Incompatibility) (reason, msg string) {
	ver := cmp.Or(w.Info.Version, "unknown")
	switch inc.Kind {
	case jobkind.IncompatibleOS:
		return schedules.ReasonInvalidDefinition, fmt.Sprintf("%s; the schedule's worker %q runs %s. Choose another worker or change the job, then resume the schedule",
			inc.OS.Explain(), w.Name, inc.WorkerOS)
	case jobkind.IncompatibleHooksFeature:
		return schedules.ReasonWorkerOutdated, fmt.Sprintf("the schedule's worker %q (version %s) cannot run hooks. Upgrade it, or remove the hooks from the job, then resume the schedule",
			w.Name, ver)
	case jobkind.IncompatibleMissingHooks:
		return schedules.ReasonInvalidDefinition, fmt.Sprintf("the schedule's worker %q defines no %s. Add what is missing to the worker's configuration (hooks) and restart it, or change the job, then resume the schedule",
			w.Name, hooksNamed(inc.MissingHooks))
	case jobkind.IncompatibleRemoteSourceMethod:
		return schedules.ReasonInvalidDefinition, fmt.Sprintf("the schedule's worker %q %s. Configure the worker or change the job, then resume the schedule",
			w.Name, inc.SourceReason)
	case jobkind.IncompatibleTimeLimit:
		return schedules.ReasonWorkerOutdated, fmt.Sprintf("the schedule's worker %q (version %s) cannot enforce a time limit. Upgrade it, or remove the time limit from the job, then resume the schedule",
			w.Name, ver)
	case jobkind.IncompatibleRemoteBackend:
		return schedules.ReasonWorkerOutdated, fmt.Sprintf("the schedule's worker %q (version %s) cannot run jobs on remotes of type %q. Upgrade it or choose another worker, then resume the schedule",
			w.Name, ver, inc.Backend)
	case jobkind.IncompatibleDefinitionFeature:
		return schedules.ReasonWorkerOutdated, fmt.Sprintf("the schedule's worker %q (version %s) cannot run this %s job (lacks feature %q). Upgrade it or choose another worker, then resume the schedule",
			w.Name, ver, kind, inc.Feature)
	default:
		return schedules.ReasonWorkerOutdated, fmt.Sprintf("the schedule's worker %q (version %s) cannot run %s jobs. Upgrade it or choose another worker, then resume the schedule",
			w.Name, ver, kind)
	}
}

// hooksNamed names hooks for people: `hook "a"` or `hooks "a", "b"`. Hook
// names need no escaping (jobkind checked them).
func hooksNamed(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = `"` + n + `"`
	}
	if len(quoted) == 1 {
		return "hook " + quoted[0]
	}
	return "hooks " + strings.Join(quoted, ", ")
}

// create creates a launching run's job with the reserved ID and closes the
// run. The definition is checked with what its remotes are (checkWith).
func (s *Scheduler) create(ctx context.Context, p *pass, sc schedules.Schedule, r schedules.Run) error {
	_, kind, refs, _, err := s.checkWith(ctx, sc)
	var verr *domain.ValidationError
	switch {
	case errors.As(err, &verr), errors.Is(err, domain.ErrInvalidArgument):
		return s.end(ctx, r, schedules.RunFailed, schedules.ReasonInvalidDefinition, clip(err.Error()), true)
	case err != nil:
		// Retried on the next pass (the remotes could not be read).
		return fmt.Errorf("check the definition of schedule %s: %w", sc.ID, err)
	}
	_, err = s.jobs.Create(ctx, domain.Actor{UserID: sc.OwnerID, Role: domain.RoleUser}, jobs.CreateParams{
		ID: r.JobID, ScheduleID: sc.ID, WorkerID: r.WorkerID, Kind: kind, Definition: sc.Definition,
		RemoteIDs: refs.RemoteIDs, SearchTerms: refs.SearchTerms,
		RepositoryID: refs.RepositoryID, SourceRepositoryID: refs.SourceRepositoryID, ConcurrencyKeys: refs.ConcurrencyKeys,
	})
	switch {
	case err == nil:
		if n, ok := p.busy[r.WorkerID]; ok {
			p.busy[r.WorkerID] = n + 1 // a later lookup reads the stored job
		}
	case errors.Is(err, domain.ErrAlreadyExists):
		// An earlier attempt created it.
	case errors.Is(err, jobs.ErrRepositoryDeleting):
		// The backstop of the pause that starting the deletion does.
		return s.end(ctx, r, schedules.RunFailed, schedules.ReasonRepositoryDeleting,
			"the repository's data is being deleted; the schedule cannot run on it", true)
	case errors.Is(err, jobs.ErrUnknownRepository):
		return s.end(ctx, r, schedules.RunFailed, schedules.ReasonRepositoryUnavailable,
			"a repository of the job was deleted or is not the owner's; edit the schedule and resume it", true)
	case errors.Is(err, jobs.ErrUnknownRemote):
		return s.end(ctx, r, schedules.RunFailed, schedules.ReasonRemoteUnavailable,
			"a remote of the job was deleted or is not the owner's; edit the schedule and resume it", true)
	case errors.Is(err, jobs.ErrUnknownWorker):
		// The worker went away since the decision: decide again, unless a
		// later occurrence opened a pending run meanwhile, which takes over.
		_, err := s.schedules.EndRun(ctx, r, schedules.RunPending, "", "", false)
		if errors.Is(err, domain.ErrAlreadyExists) {
			return s.end(ctx, r, schedules.RunFailed, schedules.ReasonWorkerRemoved,
				"the run's worker was removed while it launched; a later run of the schedule is pending", false)
		}
		if err == nil || errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		return err
	case errors.Is(err, domain.ErrInvalidArgument), errors.Is(err, domain.ErrInvalidID):
		return s.end(ctx, r, schedules.RunFailed, schedules.ReasonInvalidDefinition, clip(err.Error()), true)
	default:
		// Retried with the same job ID on the next pass.
		return fmt.Errorf("create job %s: %w", r.JobID, err)
	}
	_, err = s.schedules.MarkLaunched(ctx, r)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrConflict), errors.Is(err, domain.ErrNotFound):
		// Another pass or controller moved the run, or its schedule was
		// paused (or deleted) while the job was created.
		return s.settle(ctx, sc, r)
	default:
		return err
	}
}

// settle handles a launch whose job exists (or may) but whose run could
// not be marked launched: a job runs only for a launched run. A run with a
// cancel request is aborted; a run that ended otherwise (or was deleted
// with its schedule) gets its job cancelled; a run still open without a
// cancel request is left for the next pass, and a launched one (another
// controller) is done.
func (s *Scheduler) settle(ctx context.Context, sc schedules.Schedule, r schedules.Run) error {
	cur, err := s.schedules.GetRun(ctx, r.ID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return s.cancelJob(ctx, sc, r.JobID)
	case err != nil:
		return err
	case cur.Status == schedules.RunLaunched:
		return nil
	case cur.CancelRequested():
		return s.abort(ctx, sc, cur)
	case cur.Status.Open():
		return nil
	default:
		return s.cancelJob(ctx, sc, r.JobID)
	}
}

// abort ends a launching run whose schedule was paused while it launched:
// it cancels the run's job if it was created, then the run. Both steps are
// idempotent, so a crash between them is completed on the next pass.
func (s *Scheduler) abort(ctx context.Context, sc schedules.Schedule, r schedules.Run) error {
	if err := s.cancelJob(ctx, sc, r.JobID); err != nil {
		return err
	}
	return s.end(ctx, r, schedules.RunCancelled, schedules.ReasonDisabled, "", false)
}

// cancelJob cancels a scheduled job as its owner; a job that was never
// created is fine.
func (s *Scheduler) cancelJob(ctx context.Context, sc schedules.Schedule, id domain.JobID) error {
	j, err := s.jobs.Cancel(ctx, domain.Actor{UserID: sc.OwnerID, Role: domain.RoleUser}, id)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("cancel job %s: %w", id, err)
	}
	s.log.InfoContext(ctx, "scheduled job cancelled: its run did not launch", "schedule_id", sc.ID.String(),
		"job_id", id.String(), "status", string(j.Status))
	return nil
}

// check decodes and checks the schedule's stored definition with its job
// kind.
func (s *Scheduler) check(sc schedules.Schedule) (*syncrv1.JobDefinition, string, jobkind.Refs, error) {
	def, err := jobkind.Unmarshal(sc.Definition)
	if err != nil {
		return nil, "", jobkind.Refs{}, err
	}
	kind, refs, err := s.kinds.Check(def)
	return def, kind, refs, err
}

// checkWith is check with what the schedule's remotes are
// (Remotes.Infos, jobkind's Registry.CheckWith): its refusals (a checksum
// comparison with a remote that keeps none, two-way sync sides nested
// through an encrypted remote), the concurrency keys through them, and the
// remote backend types for worker eligibility checks. A remote that is not
// the owner's any more leaves the definition as check returns it: creating
// the job reports it (remote_unavailable). Errors of the definition match
// domain.ErrInvalidArgument; others (reading the remotes) are worth a retry.
func (s *Scheduler) checkWith(ctx context.Context, sc schedules.Schedule) (*syncrv1.JobDefinition, string, jobkind.Refs, []string, error) {
	def, kind, refs, err := s.check(sc)
	if err != nil || s.remotes == nil {
		return def, kind, refs, nil, err
	}
	infos, err := s.remotes.Infos(ctx, sc.OwnerID, refs.RemoteIDs)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return def, kind, refs, nil, nil
	case err != nil:
		return nil, "", jobkind.Refs{}, nil, fmt.Errorf("read the remotes: %w", err)
	}
	var backendTypes []string
	for _, info := range infos {
		for _, t := range info.AllBackendTypes() {
			if t != "" && !slices.Contains(backendTypes, t) {
				backendTypes = append(backendTypes, t)
			}
		}
	}
	kind, refs, err = s.kinds.CheckWith(def, kindInfos(infos))
	return def, kind, refs, backendTypes, err
}

// kindInfos converts the remotes service's infos for jobkind.
func kindInfos(in map[domain.RemoteID]remotes.Info) map[domain.RemoteID]jobkind.RemoteInfo {
	out := make(map[domain.RemoteID]jobkind.RemoteInfo, len(in))
	for id, info := range in {
		out[id] = jobkind.NewRemoteInfo(info.Wrapped.RemoteID, info.Wrapped.Path, info.Capabilities)
	}
	return out
}

// end moves an open run to status; a lost race (another pass or
// controller moved it, or the schedule was deleted) is not an error.
func (s *Scheduler) end(ctx context.Context, r schedules.Run, status schedules.RunStatus, reason, msg string, pause bool) error {
	_, err := s.schedules.EndRun(ctx, r, status, reason, msg, pause)
	if err == nil || errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrNotFound) {
		if err == nil && pause {
			s.log.WarnContext(ctx, "schedule paused", "schedule_id", r.ScheduleID.String(), "run_id", r.ID.String(), "reason", reason)
		}
		return nil
	}
	return err
}

// ownerActive reports whether a schedule's owner may run jobs (cached per
// pass). A missing owner is not active.
func (s *Scheduler) ownerActive(ctx context.Context, p *pass, id domain.UserID) (bool, error) {
	if ok, seen := p.owners[id]; seen {
		return ok, nil
	}
	ok, err := s.owners.Active(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		ok, err = false, nil
	}
	if err != nil {
		return false, err
	}
	p.owners[id] = ok
	return ok, nil
}

// busy returns the number of a worker's unfinished jobs (cached per pass).
func (s *Scheduler) busy(ctx context.Context, p *pass, id domain.WorkerID) (int, error) {
	if n, ok := p.busy[id]; ok {
		return n, nil
	}
	js, err := s.jobs.Unfinished(ctx, id)
	if err != nil {
		return 0, err
	}
	p.busy[id] = len(js)
	return len(js), nil
}

// candidate is a reachable worker with the label that runs the kind.
type candidate struct {
	ID   domain.WorkerID
	Name string
	// Busy is its number of unfinished jobs.
	Busy int
}

// pick returns the least busy candidate, then the first by name
// (case-insensitive), then by ID; ok is false if there is none.
func pick(cands []candidate) (candidate, bool) {
	if len(cands) == 0 {
		return candidate{}, false
	}
	return slices.MinFunc(cands, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.Busy, b.Busy), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			cmp.Compare(a.ID.String(), b.ID.String()))
	}), true
}

// clip bounds a stored message.
func clip(s string) string {
	if len(s) <= maxMessage {
		return s
	}
	cut := maxMessage
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
