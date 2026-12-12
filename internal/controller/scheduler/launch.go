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
	// checked holds each schedule's definition checked with what its
	// remotes are (checkWith), so a pass reads a schedule's remotes at most
	// once, for the worker pick and the job's creation together.
	checked map[domain.ScheduleID]checkedDef
}

// checkedDef is the result of checkWith for one schedule.
type checkedDef struct {
	kind string
	refs jobkind.Refs
	// backends are the backend types of the remotes (union members and
	// wrapped remotes included).
	backends []string
	err      error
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
	// The definition alone first: what its remotes are is read only once a
	// worker may run it (target), so a run waiting for an offline worker
	// costs no reads.
	def, _, _, err := s.check(sc)
	if err != nil {
		return s.end(ctx, r, schedules.RunFailed, schedules.ReasonInvalidDefinition, clip(err.Error()), true)
	}
	workerID, launch, err := s.target(ctx, p, sc, r, def)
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
// hooks they define, the backend features they have) is their latest
// Hello, maybe of a previous process: a hint good enough to choose among
// them. The dispatcher checks the chosen worker's current process again
// before it sends the job.
//
// Whether a worker can use a backup of a remote's method (it can mount, it
// keeps mirrors) is not checked here: it depends on the worker's machine,
// which may be set up before the job reaches it, and the API saves such a
// schedule for that reason. The dispatcher fails a job it cannot run with
// tool_unavailable and the worker's reason; the schedule keeps running.
func (s *Scheduler) target(ctx context.Context, p *pass, sc schedules.Schedule, r schedules.Run, def *syncrv1.JobDefinition) (domain.WorkerID, bool, error) {
	opts := jobkind.CheckOptions{CheckKind: true, SkipRemoteSourceMethod: true}

	if id := sc.Target.WorkerID; !id.IsZero() {
		w, err := s.workers.Get(ctx, id)
		osReq := s.kinds.RequiredOS(def)
		switch {
		case errors.Is(err, domain.ErrNotFound):
			return domain.WorkerID{}, false, s.end(ctx, r, schedules.RunFailed, schedules.ReasonWorkerRemoved,
				"the schedule's worker was removed; choose another worker and resume the schedule", true)
		case err != nil:
			return domain.WorkerID{}, false, err
		case osReq.OS != "" && w.Info.OS != "" && !osReq.Allows(w.Info.OS):
			// Every run would fail on it: the job must change.
			return domain.WorkerID{}, false, s.end(ctx, r, schedules.RunFailed, schedules.ReasonInvalidDefinition,
				clip(fmt.Sprintf("%s; the schedule's worker %q runs %s. Choose another worker or change the job, then resume the schedule",
					osReq.Explain(), w.Name, w.Info.OS)), true)
		case !s.workers.Reachable(w):
			return w.ID, false, nil
		}
		req, ok, err := s.requirements(ctx, p, sc, r, def)
		if !ok {
			return domain.WorkerID{}, false, err
		}
		if inc := req.Check(workerCaps(w), opts); !inc.OK() {
			reason, msg := workerIncompatibleReason(w, sc.Kind, inc)
			return domain.WorkerID{}, false, s.end(ctx, r, schedules.RunFailed, reason, clip(msg), true)
		}
		return w.ID, true, nil
	}

	req, ok, err := s.requirements(ctx, p, sc, r, def)
	if !ok {
		return domain.WorkerID{}, false, err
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

// requirements returns what def needs of a worker, with what the
// schedule's remotes are (backend types an older worker refuses) and its
// effective time limit. ok is false when the run was ended here (the job
// kinds refuse the definition with its remotes: invalid_definition) or err
// is set (the remotes could not be read: retried on the next pass).
func (s *Scheduler) requirements(ctx context.Context, p *pass, sc schedules.Schedule, r schedules.Run, def *syncrv1.JobDefinition) (jobkind.WorkerRequirements, bool, error) {
	c := s.checkWithPass(ctx, p, sc)
	switch {
	case invalidDefinition(c.err):
		return jobkind.WorkerRequirements{}, false, s.end(ctx, r, schedules.RunFailed, schedules.ReasonInvalidDefinition, clip(c.err.Error()), true)
	case c.err != nil:
		return jobkind.WorkerRequirements{}, false, fmt.Errorf("check the definition of schedule %s: %w", sc.ID, c.err)
	}
	return s.kinds.Requirements(def, c.backends, s.timeLimit(def) > 0), true, nil
}

// timeLimit is the time limit def's job will run with (Deps.TimeLimits:
// its max_runtime, else jobs.default_max_runtime), or its own max_runtime
// without TimeLimits; zero for none.
func (s *Scheduler) timeLimit(def *syncrv1.JobDefinition) time.Duration {
	if s.limits != nil {
		return s.limits.TimeLimit(def)
	}
	if mr := def.GetMaxRuntime(); mr != nil && mr.CheckValid() == nil {
		return max(mr.AsDuration(), 0)
	}
	return 0
}

// invalidDefinition reports whether err refuses the definition itself, not
// a failure to read what it refers to.
func invalidDefinition(err error) bool {
	var verr *domain.ValidationError
	return errors.As(err, &verr) || errors.Is(err, domain.ErrInvalidArgument)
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
	case jobkind.IncompatibleTimeLimit:
		return schedules.ReasonWorkerOutdated, fmt.Sprintf("the schedule's worker %q (version %s) cannot enforce the job's time limit (its own, or jobs.default_max_runtime). Upgrade it or choose another worker, then resume the schedule",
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
// run. The definition is checked with what its remotes are (checkWith,
// read once per pass: the worker pick may have read them already).
func (s *Scheduler) create(ctx context.Context, p *pass, sc schedules.Schedule, r schedules.Run) error {
	c := s.checkWithPass(ctx, p, sc)
	kind, refs, err := c.kind, c.refs, c.err
	switch {
	case invalidDefinition(err):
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
// backend types a worker needs for the job: those of its remotes and of the
// remotes that hold its restic repositories (repositoryBackends). A remote
// that is not the owner's any more leaves the definition as check returns
// it: creating the job reports it (remote_unavailable). Errors of the
// definition match domain.ErrInvalidArgument; others (reading the remotes
// or repositories) are worth a retry.
func (s *Scheduler) checkWith(ctx context.Context, sc schedules.Schedule) (*syncrv1.JobDefinition, string, jobkind.Refs, []string, error) {
	def, kind, refs, err := s.check(sc)
	if err != nil || s.remotes == nil {
		return def, kind, refs, nil, err
	}
	backendTypes, err := s.repositoryBackends(ctx, sc.OwnerID, refs)
	if err != nil {
		return nil, "", jobkind.Refs{}, nil, err
	}
	infos, err := s.remotes.Infos(ctx, sc.OwnerID, refs.RemoteIDs)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return def, kind, refs, backendTypes, nil
	case err != nil:
		return nil, "", jobkind.Refs{}, nil, fmt.Errorf("read the remotes: %w", err)
	}
	backendTypes = addBackendTypes(backendTypes, infos)
	kind, refs, err = s.kinds.CheckWith(def, kindInfos(infos))
	return def, kind, refs, backendTypes, err
}

// repositoryBackends returns the backend types of the remotes that hold
// refs' restic repositories (both of a copy): a restic definition names its
// repositories, not their remotes. A repository that is not a live one of
// owner, or is being deleted, and a remote that is gone are left to the
// job's creation, which reports them.
func (s *Scheduler) repositoryBackends(ctx context.Context, owner domain.UserID, refs jobkind.Refs) ([]string, error) {
	ids := refs.RepositoryIDs()
	if s.repos == nil || len(ids) == 0 {
		return nil, nil
	}
	var remoteIDs []domain.RemoteID
	for _, id := range ids {
		_, remoteID, err := s.repos.UsableRepository(ctx, owner, id, domain.JobID{})
		switch {
		case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrFailedPrecondition):
			continue
		case err != nil:
			return nil, fmt.Errorf("read repository %s: %w", id, err)
		}
		if !remoteID.IsZero() && !slices.Contains(remoteIDs, remoteID) {
			remoteIDs = append(remoteIDs, remoteID)
		}
	}
	if len(remoteIDs) == 0 {
		return nil, nil
	}
	infos, err := s.remotes.Infos(ctx, owner, remoteIDs)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the repositories' remotes: %w", err)
	}
	return addBackendTypes(nil, infos), nil
}

// addBackendTypes adds the backend types of infos (union members and
// wrapped remotes included) to types, once each.
func addBackendTypes(types []string, infos map[domain.RemoteID]remotes.Info) []string {
	for _, info := range infos {
		for _, t := range info.AllBackendTypes() {
			if t != "" && !slices.Contains(types, t) {
				types = append(types, t)
			}
		}
	}
	return types
}

// checkWithPass is checkWith, at most once per schedule and pass.
func (s *Scheduler) checkWithPass(ctx context.Context, p *pass, sc schedules.Schedule) checkedDef {
	if c, ok := p.checked[sc.ID]; ok {
		return c
	}
	var c checkedDef
	_, c.kind, c.refs, c.backends, c.err = s.checkWith(ctx, sc)
	if p.checked == nil {
		p.checked = map[domain.ScheduleID]checkedDef{}
	}
	p.checked[sc.ID] = c
	return c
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
