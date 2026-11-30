package dispatch_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/app/workers"
	"github.com/Zeptiny/Syncr/internal/controller/dispatch"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
	"github.com/Zeptiny/Syncr/internal/link"
)

// repoSet resolves several repositories of testOwner.
type repoSet map[domain.ResticRepoID]restic.Resolved

func (s repoSet) Resolve(_ context.Context, owner domain.UserID, id domain.ResticRepoID) (restic.Resolved, error) {
	r, ok := s[id]
	if !ok || r.OwnerID != owner {
		return restic.Resolved{}, restic.ErrUnknownRepository
	}
	return r, nil
}

const testSourcePassword = "source-password-sentinel"

// copyJob is a restic_copy job of testOwner from src into dst.
func copyJob(t *testing.T, src, dst domain.ResticRepoID) jobs.Job {
	t.Helper()
	raw, err := jobkind.Marshal(&syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticCopy{
		ResticCopy: &syncrv1.ResticCopyDefinition{SourceRepositoryId: src.String(), DestinationRepositoryId: dst.String(), Tags: []string{"daily"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return jobs.Job{ID: domain.NewJobID(), OwnerID: testOwner, Kind: "restic_copy", Definition: raw}
}

// TestSpecsResolveBothRepositoriesOfACopy: a copy's spec holds its
// destination as repository and its source as from_repository, each with
// its password, on the one remote they share; either gone fails the build
// (the source's says so), and a worker without restic.copy is outdated.
func TestSpecsResolveBothRepositoriesOfACopy(t *testing.T) {
	t.Parallel()
	dst, src := domain.NewResticRepoID(), domain.NewResticRepoID()
	repos := repoSet{
		dst: {ID: dst, OwnerID: testOwner, RemoteID: testRemote(), Path: "offsite", Password: testRepoPassword, ResticID: strings.Repeat("ab", 32)},
		src: {ID: src, OwnerID: testOwner, RemoteID: testRemote(), Path: "nas", Password: testSourcePassword, ResticID: strings.Repeat("cd", 32)},
	}
	specs, err := dispatch.NewSpecs(newFakeRemotes(), repos, kinds(t))
	if err != nil {
		t.Fatal(err)
	}
	current := workers.Info{Features: link.Features()}
	spec, err := specs.Build(context.Background(), copyJob(t, src, dst), current)
	if err != nil {
		t.Fatal(err)
	}
	c := spec.GetResticCopy()
	if c.GetRepository().GetPassword() != testRepoPassword || c.GetRepository().GetLocation().GetPath() != "bucket/offsite" ||
		c.GetFromRepository().GetPassword() != testSourcePassword || c.GetFromRepository().GetLocation().GetPath() != "bucket/nas" ||
		!slices.Equal(c.GetTags(), []string{"daily"}) || len(spec.GetRemotes()) != 1 {
		t.Errorf("copy spec = %v", spec)
	}

	older := workers.Info{Features: slices.DeleteFunc(link.Features(), func(f string) bool { return f == link.FeatureResticCopy })}
	if _, err := specs.Build(context.Background(), copyJob(t, src, dst), older); !errors.Is(err, dispatch.ErrWorkerOutdated) {
		t.Errorf("a worker without restic.copy: %v", err)
	}
	for name, job := range map[string]jobs.Job{
		"the source is gone":      copyJob(t, domain.NewResticRepoID(), dst),
		"the destination is gone": copyJob(t, src, domain.NewResticRepoID()),
	} {
		_, err := specs.Build(context.Background(), job, current)
		if !errors.Is(err, domain.ErrNotFound) || strings.Contains(err.Error(), "source repository") != (name == "the source is gone") {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && (strings.Contains(err.Error(), testRepoPassword) || strings.Contains(err.Error(), testSourcePassword)) {
			t.Errorf("%s: the error leaks a password: %v", name, err)
		}
	}
}

// TestCopyWithoutItsSourceFails: the dispatcher fails a copy whose source
// was deleted with repository_unavailable, naming the source.
func TestCopyWithoutItsSourceFails(t *testing.T) {
	t.Parallel()
	dst := domain.NewResticRepoID()
	repos := repoSet{dst: {ID: dst, OwnerID: testOwner, RemoteID: testRemote(), Password: testRepoPassword}}
	e := newEnv(t)
	specs, err := dispatch.NewSpecs(e.remotes, repos, kinds(t))
	if err != nil {
		t.Fatal(err)
	}
	if e.disp, err = dispatch.New(dispatch.Deps{Jobs: e.jobs, Workers: e.workers, Specs: specs, Clock: e.clock, Hub: e.hub}, e.cfg); err != nil {
		t.Fatal(err)
	}
	w := e.newProbeWorker(e.enroll("nas"))
	w.report()
	j, err := e.jobs.Create(context.Background(), testActor(), jobs.CreateParams{
		WorkerID: w.id, Kind: "restic_copy", Definition: copyJob(t, domain.NewResticRepoID(), dst).Definition,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := started(w.poll()); len(got) != 0 {
		t.Fatalf("the worker was sent %v", got)
	}
	if got := e.job(j.ID); got.Status != domain.JobFailed || got.Error.Code != jobs.CodeRepositoryUnavailable ||
		got.Error.Message != "the repository the job copies from was deleted or is not available to its owner" {
		t.Errorf("job = %s %q %q", got.Status, got.Error.Code, got.Error.Message)
	}
}
