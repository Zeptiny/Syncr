package scheduler_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/remotes"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/app/schedules"
	"github.com/Zeptiny/Syncr/internal/app/workers"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/link"
)

// fixedLimits is a scheduler.TimeLimits that gives every job the same
// limit, as jobs.default_max_runtime does for jobs that set none.
type fixedLimits time.Duration

func (l fixedLimits) TimeLimit(*syncrv1.JobDefinition) time.Duration { return time.Duration(l) }

// featuresWithout returns every link feature but drop.
func featuresWithout(drop string) []string {
	return slices.DeleteFunc(link.Features(), func(f string) bool { return f == drop })
}

// TestRemoteSourceMethodLeftToDispatcher: a worker that reports it cannot
// use a backup of a remote's method is not refused by the scheduler (the
// API saves such a schedule: the worker may be set up before the job
// reaches it). The run launches, the dispatcher fails the job with
// tool_unavailable if the worker still cannot, and the schedule keeps
// running.
func TestRemoteSourceMethodLeftToDispatcher(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	w := e.addWorker(worker{
		name: "nas", online: true, kinds: []string{"restic_backup"}, features: link.Features(),
		remoteSources: workers.RemoteSources{Mirror: true, Mount: false, MountReason: "/dev/fuse is missing"},
	})
	source := e.addRemote("Photos")
	archive := e.addRemote("Archive")
	repo := restic.Repo{
		ID: domain.NewResticRepoID(), OwnerID: e.alice.UserID, Name: "Photos vault", RemoteID: archive, Path: "photos",
		PasswordEnc: []byte("enc"), ResticID: strings.Repeat("ab", 32), FormatVersion: 2, CreatedAt: t0, UpdatedAt: t0, Version: 1,
	}
	if err := e.store.CreateRepo(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	e.repos.set(repo.ID, archive, nil)

	in := e.input("photos-mount", schedules.Target{WorkerID: w})
	in.Kind = "restic_backup"
	in.Definition = fmt.Appendf(nil,
		`{"restic_backup":{"repository_id":%q,"remote_source":{"remote_id":%q,"path":"photos","method":"RESTIC_REMOTE_SOURCE_METHOD_MOUNT"}}}`,
		repo.ID, source)
	in.RepositoryID = repo.ID
	in.RemoteIDs = []domain.RemoteID{source}
	sc := e.create(in)

	e.clock.Set(t0.Add(time.Hour))
	e.tick(e.newScheduler(nil, nil))

	if r := e.onlyRun(sc.ID); r.Status != schedules.RunLaunched {
		t.Errorf("run = %+v, want launched (the dispatcher judges the method)", r)
	}
	if js := e.jobsOf(sc.ID); len(js) != 1 || js[0].WorkerID != w {
		t.Errorf("jobs = %+v, want one on the worker", js)
	}
	if got := e.schedule(sc.ID); !got.Enabled {
		t.Errorf("schedule = %+v, want still enabled", got)
	}
}

// TestDefaultTimeLimitNeedsEnforcingWorker: a job without a max_runtime
// still has a time limit when the controller sets jobs.default_max_runtime
// (TimeLimits), so a label's worker that cannot enforce one is skipped and
// a pinned one fails the run (worker_outdated), as the dispatcher would
// refuse the job.
func TestDefaultTimeLimitNeedsEnforcingWorker(t *testing.T) {
	t.Parallel()

	t.Run("label", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.limits = fixedLimits(2 * time.Hour)
		// "a-old" sorts first and is idle: without the default limit it
		// would be picked.
		e.addWorker(worker{name: "a-old", online: true, labels: []string{"nas"}, features: featuresWithout(link.FeatureJobTimeLimit)})
		upgraded := e.addWorker(worker{name: "b-new", online: true, labels: []string{"nas"}, features: link.Features()})
		sc := e.create(e.input("copy", schedules.Target{Label: "nas"}))

		e.clock.Set(t0.Add(time.Hour))
		e.tick(e.newScheduler(nil, nil))

		if js := e.jobsOf(sc.ID); len(js) != 1 || js[0].WorkerID != upgraded {
			t.Fatalf("jobs = %+v, want one on %s", js, upgraded)
		}
	})

	t.Run("label without an enforcing worker", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.limits = fixedLimits(2 * time.Hour)
		e.addWorker(worker{name: "old", online: true, labels: []string{"nas"}, features: featuresWithout(link.FeatureJobTimeLimit)})
		sc := e.create(e.input("copy", schedules.Target{Label: "nas"}))

		e.clock.Set(t0.Add(time.Hour))
		e.tick(e.newScheduler(nil, nil))

		r := e.onlyRun(sc.ID)
		if r.Status != schedules.RunFailed || r.Reason != schedules.ReasonNoWorkerWithLabel || !strings.Contains(r.Message, "time limit") {
			t.Errorf("run = %+v, want failed: no worker can enforce a time limit", r)
		}
	})

	t.Run("pinned", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.limits = fixedLimits(2 * time.Hour)
		w := e.addWorker(worker{name: "old", online: true, features: featuresWithout(link.FeatureJobTimeLimit)})
		sc := e.create(e.input("copy", schedules.Target{WorkerID: w}))

		e.clock.Set(t0.Add(time.Hour))
		e.tick(e.newScheduler(nil, nil))

		r := e.onlyRun(sc.ID)
		if r.Status != schedules.RunFailed || r.Reason != schedules.ReasonWorkerOutdated ||
			!strings.Contains(r.Message, "jobs.default_max_runtime") {
			t.Errorf("run = %+v, want failed (worker_outdated, naming the default limit)", r)
		}
		if js := e.jobsOf(sc.ID); len(js) != 0 {
			t.Errorf("jobs = %+v, want none", js)
		}
	})

	t.Run("no limit", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.limits = fixedLimits(0)
		w := e.addWorker(worker{name: "old", online: true, features: featuresWithout(link.FeatureJobTimeLimit)})
		sc := e.create(e.input("copy", schedules.Target{WorkerID: w}))

		e.clock.Set(t0.Add(time.Hour))
		e.tick(e.newScheduler(nil, nil))

		if js := e.jobsOf(sc.ID); len(js) != 1 {
			t.Errorf("jobs = %+v, want one: the job has no time limit", js)
		}
	})
}

// TestRemotesReadOncePerLaunch: a run waiting for its offline worker
// reads no remotes, and a launch reads them once for the worker pick and
// the job's creation together.
func TestRemotesReadOncePerLaunch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	w := e.addWorker(worker{name: "nas", features: link.Features()})
	src := e.addRemote("Photos")
	in := e.input("photos", schedules.Target{WorkerID: w})
	in.Definition = []byte(remoteDefinition(src))
	in.RemoteIDs = []domain.RemoteID{src}
	sc := e.create(in)
	s := e.newScheduler(nil, nil)

	e.clock.Set(t0.Add(time.Hour))
	e.tick(s)
	e.tick(s)
	if r := e.onlyRun(sc.ID); r.Status != schedules.RunPending {
		t.Fatalf("run = %+v, want pending (worker offline)", r)
	}
	if n := e.remotes.calls(); n != 0 {
		t.Errorf("Infos calls while waiting = %d, want 0", n)
	}

	e.online(w)
	e.tick(s)
	if js := e.jobsOf(sc.ID); len(js) != 1 {
		t.Fatalf("jobs = %+v, want one", js)
	}
	if n := e.remotes.calls(); n != 1 {
		t.Errorf("Infos calls for one launch = %d, want 1", n)
	}
}

// TestRepositoryBackendNeedsWorkerFeature: a restic definition names its
// repository, not its remote, yet the worker needs that remote's backend:
// a label's worker without FTP is skipped for a repository on an FTP
// remote, and a pinned one fails the run (worker_outdated), as the
// dispatcher would refuse the job.
func TestRepositoryBackendNeedsWorkerFeature(t *testing.T) {
	t.Parallel()
	ftpEnv := func(t *testing.T) (*env, domain.ResticRepoID) {
		e, repo := resticEnv(t)
		e.remotes.setInfo(e.repos.remote[repo], remotes.Info{Type: "ftp"})
		return e, repo
	}
	resticKinds := []string{"rclone_transfer", "restic_backup"}

	t.Run("label", func(t *testing.T) {
		t.Parallel()
		e, repo := ftpEnv(t)
		e.addWorker(worker{name: "a-old", online: true, labels: []string{"nas"}, kinds: resticKinds, features: featuresWithout(link.FeatureRcloneFTP)})
		upgraded := e.addWorker(worker{name: "b-new", online: true, labels: []string{"nas"}, kinds: resticKinds, features: link.Features()})
		sc := e.create(e.backupInput("docs", schedules.Target{Label: "nas"}, repo))

		e.clock.Set(t0.Add(time.Hour))
		e.tick(e.newScheduler(nil, nil))

		if js := e.jobsOf(sc.ID); len(js) != 1 || js[0].WorkerID != upgraded {
			t.Fatalf("jobs = %+v, want one on %s", js, upgraded)
		}
	})

	t.Run("pinned", func(t *testing.T) {
		t.Parallel()
		e, repo := ftpEnv(t)
		w := e.addWorker(worker{name: "old", online: true, kinds: resticKinds, features: featuresWithout(link.FeatureRcloneFTP)})
		sc := e.create(e.backupInput("docs", schedules.Target{WorkerID: w}, repo))

		e.clock.Set(t0.Add(time.Hour))
		e.tick(e.newScheduler(nil, nil))

		r := e.onlyRun(sc.ID)
		if r.Status != schedules.RunFailed || r.Reason != schedules.ReasonWorkerOutdated || !strings.Contains(r.Message, `"ftp"`) {
			t.Errorf("run = %+v, want failed (worker_outdated, naming ftp)", r)
		}
		if js := e.jobsOf(sc.ID); len(js) != 0 {
			t.Errorf("jobs = %+v, want none", js)
		}
	})
}
