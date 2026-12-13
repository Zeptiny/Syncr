package jobkind

import (
	"fmt"
	"slices"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/link"
)

// WorkerCaps describes what a worker reported about itself (from
// workers.Info), used by WorkerRequirements.Check to decide whether the
// worker can run a job definition.
type WorkerCaps struct {
	// Strict enforces every requirement unconditionally, including an empty
	// OS when the definition requires a specific OS (used by the dispatcher
	// against the worker's current Hello). When false (early checks in the
	// API and scheduler), an empty OS passes and feature/kind/hook/source/
	// backend checks run only when Reported is true.
	Strict bool
	// Reported is true when the worker has reported a Hello (in the API,
	// workerInfoToProto != nil; in the scheduler, len(JobKinds) > 0). Ignored
	// when Strict is true (always treated as reported).
	Reported bool
	// OS is the worker's GOOS (Hello.os or enrollment OS).
	OS string
	// JobKinds are the job kinds the worker reported in Hello.job_kinds.
	JobKinds []string
	// Features are the link features the worker reported in Hello.features.
	Features []string
	// Hooks are the hook names the worker reported in Hello.hooks.
	Hooks []string
	// RemoteSources is the worker's Hello.remote_sources; nil if unreported.
	RemoteSources *syncrv1.RemoteSourceSupport
}

// hasFeature reports whether caps includes feature f.
func (c WorkerCaps) hasFeature(f string) bool {
	return slices.Contains(c.Features, f)
}

// WorkerRequirements is the single, unified set of capabilities a checked
// job definition (together with its known remote backend types and whether
// it has an effective time limit) requires of the worker that runs it.
//
// The API (RunJob and schedules), the scheduler's worker picker, and the
// dispatcher's spec builder all evaluate workers against this struct so
// compatibility rules cannot drift across call sites.
type WorkerRequirements struct {
	// Kind is the definition's job kind name (KindOf(def)).
	Kind string
	// OS is the operating system requirement (OSBound); zero when any OS works.
	OS OSRequirement
	// KindFeatures are link features required by the kind (Requirer).
	KindFeatures []string
	// DefinitionFeatures are extra link features required by this specific
	// definition (DefinitionRequirer, e.g. restic.remote_source,
	// restic.restore_subfolder_paths).
	DefinitionFeatures []string
	// HasRemoteSource is true for a backup of a remote; RemoteSourceMethod
	// is its configured method (mirror or mount).
	HasRemoteSource    bool
	RemoteSourceMethod syncrv1.ResticRemoteSourceMethod
	// HasTimeLimit is true when the job will run with a positive time limit.
	HasTimeLimit bool
	// Hooks are the distinct hook names referenced by the definition, in
	// phase order.
	Hooks []string
	// RemoteBackends are the sorted unique rclone backend types used by the
	// job's remotes that require a link feature (BackendFeature(b) != "").
	RemoteBackends []string
}

// Requirements derives the full WorkerRequirements of a checked definition
// def, given any known rclone backend types used by its remotes
// (remoteBackends, which may include types without a feature requirement)
// and whether the job carries an effective time limit (hasTimeLimit).
func (r *Registry) Requirements(def *syncrv1.JobDefinition, remoteBackends []string, hasTimeLimit bool) WorkerRequirements {
	kind := KindOf(def)
	method, hasSrc := RemoteSourceMethod(def)
	var gatedBackends []string
	for _, b := range remoteBackends {
		if BackendFeature(b) != "" && !slices.Contains(gatedBackends, b) {
			gatedBackends = append(gatedBackends, b)
		}
	}
	slices.Sort(gatedBackends)
	return WorkerRequirements{
		Kind:               kind,
		OS:                 r.RequiredOS(def),
		KindFeatures:       r.RequiredFeatures(kind),
		DefinitionFeatures: r.DefinitionFeatures(def),
		HasRemoteSource:    hasSrc,
		RemoteSourceMethod: method,
		HasTimeLimit:       hasTimeLimit,
		Hooks:              HookNames(def),
		RemoteBackends:     gatedBackends,
	}
}

// BackendTypesFromDefs extracts the backend type IDs of defs (a built
// JobSpec's remotes), in order, for passing to Requirements or
// CheckRemoteBackends.
func BackendTypesFromDefs(defs []*syncrv1.RemoteDefinition) []string {
	if len(defs) == 0 {
		return nil
	}
	out := make([]string, 0, len(defs))
	for _, d := range defs {
		if t := d.GetBackendType(); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// IncompatibilityKind classifies why a worker cannot run a job.
type IncompatibilityKind int

// Incompatibility kinds in canonical evaluation order.
const (
	IncompatibleNone IncompatibilityKind = iota
	// IncompatibleOS means the worker runs another OS than the definition needs.
	IncompatibleOS
	// IncompatibleKind means the worker did not list the job kind in JobKinds.
	IncompatibleKind
	// IncompatibleKindFeature means the worker lacks a link feature required
	// by the job kind.
	IncompatibleKindFeature
	// IncompatibleDefinitionFeature means the worker lacks a link feature
	// required by this specific definition.
	IncompatibleDefinitionFeature
	// IncompatibleRemoteSourceMethod means the worker cannot use the remote
	// backup method (mirror/mount) reported in Hello.remote_sources.
	IncompatibleRemoteSourceMethod
	// IncompatibleTimeLimit means the job has a time limit and the worker
	// lacks link.FeatureJobTimeLimit.
	IncompatibleTimeLimit
	// IncompatibleHooksFeature means the job names hooks and the worker
	// lacks link.FeatureJobHooks.
	IncompatibleHooksFeature
	// IncompatibleMissingHooks means the worker supports hooks but does not
	// define one or more hooks named by the job.
	IncompatibleMissingHooks
	// IncompatibleRemoteBackend means a remote used by the job requires a
	// backend link feature the worker lacks.
	IncompatibleRemoteBackend
)

// String names k for messages and logs.
func (k IncompatibilityKind) String() string {
	switch k {
	case IncompatibleNone:
		return "compatible"
	case IncompatibleOS:
		return "operating system"
	case IncompatibleKind:
		return "job kind not reported"
	case IncompatibleKindFeature:
		return "job kind feature missing"
	case IncompatibleDefinitionFeature:
		return "definition feature missing"
	case IncompatibleRemoteSourceMethod:
		return "remote source method unavailable"
	case IncompatibleTimeLimit:
		return "time limit unsupported"
	case IncompatibleHooksFeature:
		return "hooks unsupported"
	case IncompatibleMissingHooks:
		return "hooks not defined"
	case IncompatibleRemoteBackend:
		return "remote backend unsupported"
	}
	return fmt.Sprintf("incompatibility %d", int(k))
}

// Incompatibility describes one unmet worker requirement.
type Incompatibility struct {
	Kind         IncompatibilityKind
	OS           OSRequirement
	WorkerOS     string
	Feature      string
	Backend      string
	SourceReason string
	MissingHooks []string
}

// OK reports whether there is no incompatibility.
func (i Incompatibility) OK() bool { return i.Kind == IncompatibleNone }

// CheckOptions tunes Check and CheckAll for caller-specific policy.
type CheckOptions struct {
	// CheckKind also requires caps.JobKinds to contain req.Kind (used by the
	// scheduler; the API and dispatcher check link features instead).
	CheckKind bool
	// SkipRemoteSourceMethod skips RemoteSourceMethod availability (used when
	// saving a schedule, where a worker's FUSE/mirror setup may be added
	// later before the schedule runs).
	SkipRemoteSourceMethod bool
}

// Check returns the first incompatibility between req and caps in canonical
// order, or the zero Incompatibility (OK() == true) if caps satisfies req.
func (req WorkerRequirements) Check(caps WorkerCaps, opts CheckOptions) Incompatibility {
	if all := req.check(caps, opts, true); len(all) > 0 {
		return all[0]
	}
	return Incompatibility{}
}

// CheckAll returns every incompatibility between req and caps in canonical
// order (nil when compatible), one per missing feature, backend or hook
// set. Used by API input validation to report multiple field errors at
// once.
func (req WorkerRequirements) CheckAll(caps WorkerCaps, opts CheckOptions) []Incompatibility {
	return req.check(caps, opts, false)
}

// CheckRemoteBackends checks only the backend feature requirements for
// backendTypes against caps (always strictly when caps.Strict or
// caps.Reported). Useful after resolving repository/remote specs when
// additional remotes (such as a restic repository's backend) are discovered.
func CheckRemoteBackends(caps WorkerCaps, backendTypes []string) Incompatibility {
	if !caps.Strict && !caps.Reported {
		return Incompatibility{}
	}
	for _, b := range backendTypes {
		if f := BackendFeature(b); f != "" && !caps.hasFeature(f) {
			return Incompatibility{
				Kind:    IncompatibleRemoteBackend,
				Backend: b,
				Feature: f,
			}
		}
	}
	return Incompatibility{}
}

func (req WorkerRequirements) check(caps WorkerCaps, opts CheckOptions, firstOnly bool) []Incompatibility {
	var out []Incompatibility
	add := func(inc Incompatibility) bool {
		out = append(out, inc)
		return firstOnly
	}

	// 1. Operating system: checked first because upgrading cannot change it.
	if req.OS.OS != "" {
		if (caps.Strict || caps.OS != "") && !req.OS.Allows(caps.OS) {
			if add(Incompatibility{Kind: IncompatibleOS, OS: req.OS, WorkerOS: caps.OS}) {
				return out
			}
		}
	}

	// Without a Hello report (and outside strict dispatch checks), features,
	// kinds, hooks, remote sources and backend support are unknown yet.
	if !caps.Strict && !caps.Reported {
		return out
	}

	// 2. Job kind listing (scheduler).
	if opts.CheckKind && req.Kind != "" && !slices.Contains(caps.JobKinds, req.Kind) {
		if add(Incompatibility{Kind: IncompatibleKind}) {
			return out
		}
	}

	// 3. Kind-level link features.
	for _, f := range req.KindFeatures {
		if !caps.hasFeature(f) {
			if add(Incompatibility{Kind: IncompatibleKindFeature, Feature: f}) {
				return out
			}
		}
	}

	// 4. Definition-level link features.
	missingRemoteSourceFeature := false
	for _, f := range req.DefinitionFeatures {
		if !caps.hasFeature(f) {
			if f == link.FeatureResticRemoteSource {
				missingRemoteSourceFeature = true
			}
			if add(Incompatibility{Kind: IncompatibleDefinitionFeature, Feature: f}) {
				return out
			}
		}
	}

	// 5. Remote source method availability (only meaningful if the worker has
	// the remote source feature; otherwise step 4 already reported outdated).
	if !opts.SkipRemoteSourceMethod && req.HasRemoteSource && !missingRemoteSourceFeature {
		if why := RemoteSourceUnavailable(req.RemoteSourceMethod, caps.RemoteSources); why != "" {
			if add(Incompatibility{Kind: IncompatibleRemoteSourceMethod, SourceReason: why}) {
				return out
			}
		}
	}

	// 6. Time limit enforcement feature.
	if req.HasTimeLimit && !caps.hasFeature(link.FeatureJobTimeLimit) {
		if add(Incompatibility{Kind: IncompatibleTimeLimit, Feature: link.FeatureJobTimeLimit}) {
			return out
		}
	}

	// 7. Hooks feature and hook names.
	if len(req.Hooks) > 0 {
		if !caps.hasFeature(link.FeatureJobHooks) {
			if add(Incompatibility{Kind: IncompatibleHooksFeature, Feature: link.FeatureJobHooks}) {
				return out
			}
		} else {
			var missing []string
			for _, name := range req.Hooks {
				if !slices.Contains(caps.Hooks, name) {
					missing = append(missing, name)
				}
			}
			if len(missing) > 0 {
				if add(Incompatibility{Kind: IncompatibleMissingHooks, MissingHooks: missing}) {
					return out
				}
			}
		}
	}

	// 8. Backend-specific link features (crypt, smb, ftp, azureblob, gcs).
	for _, b := range req.RemoteBackends {
		if f := BackendFeature(b); f != "" && !caps.hasFeature(f) {
			if add(Incompatibility{Kind: IncompatibleRemoteBackend, Backend: b, Feature: f}) {
				return out
			}
		}
	}

	return out
}
