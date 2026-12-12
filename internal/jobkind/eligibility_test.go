package jobkind_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
	"github.com/Zeptiny/Syncr/internal/link"
)

func allCaps() jobkind.WorkerCaps {
	return jobkind.WorkerCaps{
		Strict:   true,
		Reported: true,
		OS:       "windows",
		JobKinds: []string{"rclone_transfer", "rclone_bisync", "restic_backup", "restic_restore", "restic_copy"},
		Features: link.Features(),
		Hooks:    []string{"stop-app", "start-app"},
		RemoteSources: &syncrv1.RemoteSourceSupport{
			Mirror: true,
			Mount:  true,
		},
	}
}

func withoutFeature(fs []string, drop string) []string {
	return slices.DeleteFunc(slices.Clone(fs), func(f string) bool { return f == drop })
}

func TestWorkerRequirementsCheck(t *testing.T) {
	t.Parallel()
	reg, err := jobkind.NewRegistry(jobkind.Builtin()...)
	if err != nil {
		t.Fatal(err)
	}
	repoID := domain.NewResticRepoID().String()
	remoteID := domain.NewRemoteID().String()

	t.Run("unreported non-strict worker passes feature checks but still checks known OS", func(t *testing.T) {
		vss := &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticBackup{ResticBackup: &syncrv1.ResticBackupDefinition{
			RepositoryId:  repoID,
			Paths:         []string{`C:\data`},
			UseFsSnapshot: true,
		}}}
		req := reg.Requirements(vss, []string{"crypt"}, true)
		if inc := req.Check(jobkind.WorkerCaps{Reported: false, OS: ""}, jobkind.CheckOptions{CheckKind: true}); !inc.OK() {
			t.Errorf("unknown OS unreported = %+v, want OK", inc)
		}
		if inc := req.Check(jobkind.WorkerCaps{Reported: false, OS: "linux"}, jobkind.CheckOptions{CheckKind: true}); inc.Kind != jobkind.IncompatibleOS {
			t.Errorf("linux OS unreported = %+v, want IncompatibleOS", inc)
		}
		if inc := req.Check(jobkind.WorkerCaps{Strict: true, OS: ""}, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleOS {
			t.Errorf("strict unknown OS = %+v, want IncompatibleOS", inc)
		}
	})

	t.Run("every incompatibility kind is detected in canonical order", func(t *testing.T) {
		restoreSubfolder := &syncrv1.JobDefinition{
			Hooks:      &syncrv1.JobHooks{Before: []string{"stop-app"}},
			MaxRuntime: durationpb.New(time.Hour),
			Operation: &syncrv1.JobDefinition_ResticRestore{ResticRestore: &syncrv1.ResticRestoreDefinition{
				RepositoryId: repoID,
				SnapshotId:   "latest",
				Target:       "/restore",
				Subfolder:    "/data",
				Paths:        []string{"/data/a"},
			}},
		}
		req := reg.Requirements(restoreSubfolder, []string{"s3", "crypt"}, true)
		if !slices.Equal(req.RemoteBackends, []string{"crypt"}) {
			t.Fatalf("RemoteBackends = %q, want [crypt]", req.RemoteBackends)
		}

		// Happy path.
		if inc := req.Check(allCaps(), jobkind.CheckOptions{CheckKind: true}); !inc.OK() {
			t.Fatalf("allCaps = %+v, want OK", inc)
		}

		// Missing kind in JobKinds (when CheckKind is enabled).
		c := allCaps()
		c.JobKinds = []string{"rclone_transfer"}
		if inc := req.Check(c, jobkind.CheckOptions{CheckKind: true}); inc.Kind != jobkind.IncompatibleKind {
			t.Errorf("missing kind = %+v, want IncompatibleKind", inc)
		}

		// Missing kind feature.
		c = allCaps()
		c.Features = withoutFeature(c.Features, link.FeatureResticV2)
		if inc := req.Check(c, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleKindFeature || inc.Feature != link.FeatureResticV2 {
			t.Errorf("missing kind feature = %+v", inc)
		}

		// Missing definition feature (restore_subfolder_paths).
		c = allCaps()
		c.Features = withoutFeature(c.Features, link.FeatureResticRestoreSubfolderPaths)
		if inc := req.Check(c, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleDefinitionFeature || inc.Feature != link.FeatureResticRestoreSubfolderPaths {
			t.Errorf("missing def feature = %+v", inc)
		}

		// Missing time limit feature.
		c = allCaps()
		c.Features = withoutFeature(c.Features, link.FeatureJobTimeLimit)
		if inc := req.Check(c, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleTimeLimit {
			t.Errorf("missing time limit feature = %+v", inc)
		}

		// Missing hooks feature.
		c = allCaps()
		c.Features = withoutFeature(c.Features, link.FeatureJobHooks)
		if inc := req.Check(c, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleHooksFeature {
			t.Errorf("missing hooks feature = %+v", inc)
		}

		// Missing hook name.
		c = allCaps()
		c.Hooks = []string{"other"}
		if inc := req.Check(c, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleMissingHooks || !slices.Equal(inc.MissingHooks, []string{"stop-app"}) {
			t.Errorf("missing hook name = %+v", inc)
		}

		// Missing backend feature (crypt).
		c = allCaps()
		c.Features = withoutFeature(c.Features, link.FeatureRcloneCrypt)
		if inc := req.Check(c, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleRemoteBackend || inc.Backend != "crypt" || inc.Feature != link.FeatureRcloneCrypt {
			t.Errorf("missing crypt feature = %+v", inc)
		}
	})

	t.Run("remote source method availability can be skipped for schedules", func(t *testing.T) {
		remoteBackup := &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticBackup{ResticBackup: &syncrv1.ResticBackupDefinition{
			RepositoryId: repoID,
			RemoteSource: &syncrv1.ResticRemoteSourceDefinition{
				RemoteId: remoteID,
				Path:     "photos",
				Method:   syncrv1.ResticRemoteSourceMethod_RESTIC_REMOTE_SOURCE_METHOD_MOUNT,
			},
		}}}
		req := reg.Requirements(remoteBackup, nil, false)
		c := allCaps()
		c.RemoteSources = &syncrv1.RemoteSourceSupport{Mirror: true, Mount: false, MountReason: "/dev/fuse is missing"}

		if inc := req.Check(c, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleRemoteSourceMethod {
			t.Errorf("default Check = %+v, want IncompatibleRemoteSourceMethod", inc)
		}
		if inc := req.Check(c, jobkind.CheckOptions{SkipRemoteSourceMethod: true}); !inc.OK() {
			t.Errorf("SkipRemoteSourceMethod = %+v, want OK", inc)
		}
	})

	t.Run("CheckAll collects multiple incompatibilities", func(t *testing.T) {
		vss := &syncrv1.JobDefinition{
			Hooks: &syncrv1.JobHooks{Before: []string{"stop-app"}},
			Operation: &syncrv1.JobDefinition_ResticBackup{ResticBackup: &syncrv1.ResticBackupDefinition{
				RepositoryId:  repoID,
				Paths:         []string{`C:\data`},
				UseFsSnapshot: true,
			}},
		}
		req := reg.Requirements(vss, []string{"smb", "ftp", "s3"}, true)
		c := jobkind.WorkerCaps{Reported: true, OS: "linux", Features: nil}
		incs := req.CheckAll(c, jobkind.CheckOptions{})

		// Every incompatibility in canonical order: the OS, each feature the
		// kind needs, the time limit, hooks, and each gated backend (s3 is
		// not gated), so the API can report them all at once.
		want := []jobkind.Incompatibility{{Kind: jobkind.IncompatibleOS}}
		for _, f := range reg.RequiredFeatures("restic_backup") {
			want = append(want, jobkind.Incompatibility{Kind: jobkind.IncompatibleKindFeature, Feature: f})
		}
		want = append(want,
			jobkind.Incompatibility{Kind: jobkind.IncompatibleTimeLimit, Feature: link.FeatureJobTimeLimit},
			jobkind.Incompatibility{Kind: jobkind.IncompatibleHooksFeature, Feature: link.FeatureJobHooks},
			jobkind.Incompatibility{Kind: jobkind.IncompatibleRemoteBackend, Backend: "ftp", Feature: link.FeatureRcloneFTP},
			jobkind.Incompatibility{Kind: jobkind.IncompatibleRemoteBackend, Backend: "smb", Feature: link.FeatureRcloneSMB},
		)
		summary := func(incs []jobkind.Incompatibility) []string {
			var out []string
			for _, inc := range incs {
				out = append(out, inc.Kind.String()+" "+inc.Feature+" "+inc.Backend)
			}
			return out
		}
		if got, wantS := summary(incs), summary(want); !slices.Equal(got, wantS) {
			t.Errorf("CheckAll =\n%q\nwant\n%q", got, wantS)
		}
		// Check stops at the first.
		if inc := req.Check(c, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleOS {
			t.Errorf("Check = %+v, want the OS first", inc)
		}
		// With the OS met, Check names the first missing backend only.
		c = jobkind.WorkerCaps{Reported: true, OS: "windows", Features: withoutFeature(withoutFeature(link.Features(), link.FeatureRcloneFTP), link.FeatureRcloneSMB), Hooks: []string{"stop-app"}}
		if inc := req.Check(c, jobkind.CheckOptions{}); inc.Kind != jobkind.IncompatibleRemoteBackend || inc.Backend != "ftp" {
			t.Errorf("Check = %+v, want the ftp backend", inc)
		}
		if incs := req.CheckAll(c, jobkind.CheckOptions{}); len(incs) != 2 {
			t.Errorf("CheckAll = %+v, want ftp and smb", incs)
		}
	})
}

// TestIncompatibilityKindNames: every kind has a name for the messages of
// the callers' fallback (default) branches.
func TestIncompatibilityKindNames(t *testing.T) {
	t.Parallel()
	seen := map[string]jobkind.IncompatibilityKind{}
	for k := jobkind.IncompatibleNone; k <= jobkind.IncompatibleRemoteBackend; k++ {
		name := k.String()
		if strings.HasPrefix(name, "incompatibility ") {
			t.Errorf("kind %d has no name", int(k))
		}
		if prev, dup := seen[name]; dup {
			t.Errorf("kinds %d and %d share the name %q", int(prev), int(k), name)
		}
		seen[name] = k
	}
}
