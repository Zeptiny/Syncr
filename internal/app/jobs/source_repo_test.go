package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Zeptiny/Syncr/internal/adapters/idgen"
	"github.com/Zeptiny/Syncr/internal/adapters/memstore"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// storeRepos is the jobs.RepositoryChecker of these tests, with the rule
// of restic.Service.UsableRepository over the store's repositories.
type storeRepos struct{ store *memstore.Store }

func (f storeRepos) UsableRepository(ctx context.Context, owner domain.UserID, id domain.ResticRepoID, jobID domain.JobID) (string, domain.RemoteID, error) {
	r, err := f.store.GetRepoRow(ctx, id)
	if err != nil || r.OwnerID != owner || r.Deleted() {
		return "", domain.RemoteID{}, fmt.Errorf("repository %s: %w", id, domain.ErrNotFound)
	}
	if r.Deleting && (jobID.IsZero() || jobID != r.DeletionJobID) {
		return "", domain.RemoteID{}, fmt.Errorf("repository %s: %w", id, domain.ErrFailedPrecondition)
	}
	return r.Name, r.RemoteID, nil
}

// addRepo stores a repository of owner on remote.
func (e *env) addRepo(t *testing.T, owner domain.Actor, name string, remote domain.RemoteID) domain.ResticRepoID {
	t.Helper()
	id := domain.NewResticRepoID()
	r := restic.Repo{
		ID: id, OwnerID: owner.UserID, Name: name, RemoteID: remote, Path: strings.ToLower(name),
		PasswordEnc: []byte("x"), ResticID: strings.Repeat(strings.ReplaceAll(id.String(), "-", ""), 2), Version: 1,
	}
	if err := e.store.CreateRepo(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestCreateWithASourceRepository: a copy's source is checked like its
// repository; both remotes join the job's remotes, both names its search
// text, and the source is stored with the job. A source that is deleting
// is refused even with the deletion's job ID, which lets only the
// deletion itself use its repository.
func TestCreateWithASourceRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	svc, err := jobs.New(jobs.Deps{
		Jobs: e.store, Samples: e.store, Clock: e.clock, IDs: &idgen.Sequential{},
		Broker: e.rec, Notifier: e.rec, Waker: e.rec, Remotes: e.remotes, Repositories: storeRepos{e.store},
	}, jobs.Config{})
	if err != nil {
		t.Fatal(err)
	}
	b2, nas := e.addRemote(t, e.owner, "B2"), e.addRemote(t, e.owner, "NAS")
	dst, src := e.addRepo(t, e.owner, "Offsite", b2), e.addRepo(t, e.owner, "Local", nas)
	params := func(dst, src domain.ResticRepoID) jobs.CreateParams {
		return jobs.CreateParams{WorkerID: e.worker, Kind: "restic_copy", Definition: []byte(testDefinition), RepositoryID: dst, SourceRepositoryID: src}
	}

	j, err := svc.Create(ctx, e.owner, params(dst, src))
	if err != nil {
		t.Fatal(err)
	}
	if j.RepositoryID != dst || j.SourceRepositoryID != src || !slices.Contains(j.RemoteIDs, b2) || !slices.Contains(j.RemoteIDs, nas) ||
		!strings.Contains(j.SearchText, "offsite") || !strings.Contains(j.SearchText, "local") {
		t.Errorf("job = %+v", j)
	}
	if got, err := svc.Get(ctx, e.owner, j.ID); err != nil || got.SourceRepositoryID != src {
		t.Errorf("stored source = %v, %v", got.SourceRepositoryID, err)
	}
	// The repository filter finds a copy by either repository.
	for _, id := range []domain.ResticRepoID{dst, src} {
		if page, err := svc.List(ctx, e.owner, jobs.ListFilter{RepositoryID: id}); err != nil || len(page.Jobs) != 1 || page.Jobs[0].ID != j.ID {
			t.Errorf("List(repository %s) = %v, %v", id, page.Jobs, err)
		}
	}

	other := e.addUser(t, domain.RoleUser)
	foreign := e.addRepo(t, other, "Theirs", e.addRemote(t, other, "Theirs"))
	if _, err := svc.Create(ctx, e.owner, params(dst, foreign)); !errors.Is(err, jobs.ErrUnknownRepository) {
		t.Errorf("Create(another user's source) = %v", err)
	}
	// An admin is refused another user's repository too.
	admin := e.addUser(t, domain.RoleAdmin)
	if _, err := svc.Create(ctx, admin, params(foreign, src)); !errors.Is(err, jobs.ErrUnknownRepository) {
		t.Errorf("Create(admin, another user's repositories) = %v", err)
	}

	deletion := domain.NewJobID()
	if _, err := e.store.MarkDeleting(ctx, src, deletion, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, e.owner, params(dst, src)); !errors.Is(err, jobs.ErrRepositoryDeleting) {
		t.Errorf("Create(deleting source) = %v", err)
	}
	p := params(dst, src)
	p.ID = deletion
	if _, err := svc.Create(ctx, e.owner, p); !errors.Is(err, jobs.ErrRepositoryDeleting) {
		t.Errorf("Create(deleting source, the deletion's job ID) = %v", err)
	}
}
