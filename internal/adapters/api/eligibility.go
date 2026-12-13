package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/remotes"
	"github.com/Zeptiny/Syncr/internal/app/workers"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
	"github.com/Zeptiny/Syncr/internal/link"
)

// workerCaps converts a stored worker's latest Hello into the capability
// view checked by jobkind.WorkerRequirements. Early API checks are
// non-strict: a worker that has never sent a Hello passes feature/hook
// checks, and the dispatcher checks its current process before sending.
func workerCaps(w workers.Worker) jobkind.WorkerCaps {
	rs := w.Info.RemoteSources
	return jobkind.WorkerCaps{
		Reported: workerInfoToProto(w.Info) != nil,
		OS:       w.Info.OS,
		JobKinds: w.Info.JobKinds,
		Features: w.Info.Features,
		Hooks:    w.Info.HookNames(),
		RemoteSources: &syncrv1.RemoteSourceSupport{
			Mirror: rs.Mirror, Mount: rs.Mount, MirrorReason: rs.MirrorReason, MountReason: rs.MountReason,
		},
	}
}

// backendTypesFromInfos collects every rclone backend type used by the
// remotes in infos (including union members and wrapped remotes).
func backendTypesFromInfos(infos map[domain.RemoteID]remotes.Info) []string {
	var out []string
	for _, info := range infos {
		for _, t := range info.AllBackendTypes() {
			if t != "" && !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	return out
}

// checkWorkerEligibility checks def (and its remote backend types and
// effective time limit) against worker id's latest reported capabilities
// using the shared jobkind.WorkerRequirements evaluator. Returns field
// errors targeting workerField (e.g. "worker_id" or "target.worker_id") or
// definition fields (e.g. OS or hooks). A missing or unreported worker
// yields nil; the use case or dispatcher handles it later.
func checkWorkerEligibility(
	ctx context.Context,
	kinds *jobkind.Registry,
	ws WorkerNames,
	id domain.WorkerID,
	def *syncrv1.JobDefinition,
	remoteBackends []string,
	hasTimeLimit bool,
	workerField string,
	opts jobkind.CheckOptions,
) []domain.FieldError {
	if kinds == nil || ws == nil || id.IsZero() {
		return nil
	}
	w, err := ws.Get(ctx, id)
	if err != nil {
		return nil
	}
	req := kinds.Requirements(def, remoteBackends, hasTimeLimit)
	incs := req.CheckAll(workerCaps(w), opts)
	if len(incs) == 0 {
		return nil
	}
	var fields []domain.FieldError
	for _, inc := range incs {
		switch inc.Kind {
		case jobkind.IncompatibleOS:
			fields = append(fields, domain.FieldError{
				Field:   inc.OS.Field,
				Message: inc.OS.FieldMessage() + "; this worker runs " + inc.WorkerOS,
			})
		case jobkind.IncompatibleKindFeature:
			fields = append(fields, domain.FieldError{
				Field:   workerField,
				Message: fmt.Sprintf("worker %q must be upgraded to run %s jobs", w.Name, strings.ToLower(kinds.Label(req.Kind))),
			})
		case jobkind.IncompatibleDefinitionFeature:
			msg := fmt.Sprintf("worker %q must be upgraded to run this %s job", w.Name, strings.ToLower(kinds.Label(req.Kind)))
			if inc.Feature == link.FeatureResticRemoteSource {
				msg = fmt.Sprintf("worker %q must be upgraded to back up a folder of a remote", w.Name)
			}
			fields = append(fields, domain.FieldError{Field: workerField, Message: msg})
		case jobkind.IncompatibleRemoteSourceMethod:
			fields = append(fields, domain.FieldError{
				Field:   workerField,
				Message: fmt.Sprintf("worker %q %s", w.Name, inc.SourceReason),
			})
		case jobkind.IncompatibleTimeLimit:
			fields = append(fields, domain.FieldError{
				Field:   workerField,
				Message: fmt.Sprintf("worker %q must be upgraded to enforce a time limit", w.Name),
			})
		case jobkind.IncompatibleHooksFeature:
			fields = append(fields, domain.FieldError{
				Field:   "definition.hooks",
				Message: fmt.Sprintf("cannot be used on worker %q yet: it must be upgraded to run hooks", w.Name),
			})
		case jobkind.IncompatibleMissingHooks:
			for _, name := range inc.MissingHooks {
				fields = append(fields, domain.FieldError{
					Field:   jobkind.HookField(def, name),
					Message: fmt.Sprintf("worker %q defines no hook named %q: its operator adds hooks in the worker's configuration", w.Name, name),
				})
			}
		case jobkind.IncompatibleRemoteBackend:
			fields = append(fields, domain.FieldError{
				Field:   workerField,
				Message: fmt.Sprintf("worker %q must be upgraded to run jobs on remotes of type %q", w.Name, inc.Backend),
			})
		default:
			// Never accept a worker the evaluator refused, whatever the reason.
			fields = append(fields, domain.FieldError{
				Field:   workerField,
				Message: fmt.Sprintf("worker %q cannot run this job (%s)", w.Name, inc.Kind),
			})
		}
	}
	// Several missing features of a kind read the same: one error each.
	var unique []domain.FieldError
	for _, fe := range fields {
		if !slices.Contains(unique, fe) {
			unique = append(unique, fe)
		}
	}
	return unique
}

// definitionHasTimeLimit reports whether def will run with a positive time
// limit (using limits when wired, else def's own max_runtime).
func definitionHasTimeLimit(limits TimeLimits, def *syncrv1.JobDefinition) bool {
	if limits != nil {
		return limits.TimeLimit(def) > 0
	}
	mr := def.GetMaxRuntime()
	return mr != nil && mr.CheckValid() == nil && mr.AsDuration() > 0
}
