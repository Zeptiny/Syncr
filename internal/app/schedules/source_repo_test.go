package schedules_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Zeptiny/Syncr/internal/adapters/idgen"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/app/schedules"
	"github.com/Zeptiny/Syncr/internal/domain"
)

// repoSet is a RepositoryChecker with several usable repositories by ID
// (their owner and remote), and the ones whose data is being deleted.
type repoSet struct {
	repos    map[domain.ResticRepoID]restic.Repo
	deleting map[domain.ResticRepoID]bool
}

func (f *repoSet) UsableRepository(_ context.Context, owner domain.UserID, id domain.ResticRepoID, _ domain.JobID) (string, domain.RemoteID, error) {
	r, ok := f.repos[id]
	switch {
	case !ok || r.OwnerID != owner:
		return "", domain.RemoteID{}, domain.ErrNotFound
	case f.deleting[id]:
		return "", domain.RemoteID{}, fmt.Errorf("repository %s: %w", id, domain.ErrFailedPrecondition)
	}
	return r.Name, r.RemoteID, nil
}

// TestCreateACopySchedule: a copy schedule's source is checked like its
// repository, its remote counts among the schedule's remotes, and the
// repository filter finds the schedule by either repository.
func TestCreateACopySchedule(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	b2, nas := e.addRemote(e.alice, "b2"), e.addRemote(e.alice, "nas")
	set := &repoSet{repos: map[domain.ResticRepoID]restic.Repo{}, deleting: map[domain.ResticRepoID]bool{}}
	add := func(owner domain.UserID, name string, remote domain.RemoteID) domain.ResticRepoID {
		t.Helper()
		id := domain.NewResticRepoID()
		r := restic.Repo{
			ID: id, OwnerID: owner, Name: name, RemoteID: remote, Path: strings.ToLower(name),
			PasswordEnc: []byte("x"), ResticID: strings.Repeat(strings.ReplaceAll(id.String(), "-", ""), 2), FormatVersion: 2,
			CreatedAt: t0, UpdatedAt: t0, Version: 1,
		}
		if err := e.store.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
		set.repos[id] = r
		return id
	}
	dst, src := add(e.alice.UserID, "Offsite", b2), add(e.alice.UserID, "Local", nas)
	svc, err := schedules.New(schedules.Deps{
		Repo: e.store, Remotes: e.remotes, Contacts: e.contacts, Workers: storeWorkers{e.store}, Repositories: set,
		Waker: e.waker, Clock: e.clock, IDs: &idgen.Sequential{},
	}, schedules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	in := e.input("Nightly copy")
	in.Kind, in.RepositoryID, in.SourceRepositoryID = "restic_copy", dst, src
	sc, err := svc.Create(ctx, e.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if sc.RepositoryID != dst || sc.SourceRepositoryID != src || !slices.Equal(sc.RemoteIDs, sortedRemotes(b2, nas)) {
		t.Errorf("schedule = %+v", sc)
	}
	if got, err := svc.Get(ctx, e.alice, sc.ID); err != nil || got.SourceRepositoryID != src {
		t.Errorf("stored source = %v, %v", got.SourceRepositoryID, err)
	}
	for _, id := range []domain.ResticRepoID{dst, src} {
		if got, err := svc.List(ctx, e.alice, schedules.ListFilter{RepositoryID: id}); err != nil || len(got) != 1 || got[0].ID != sc.ID {
			t.Errorf("List(repository %s) = %v, %v", id, got, err)
		}
	}
	// An update may drop the source (the definition changed).
	in.Name, in.SourceRepositoryID = "Nightly backup", domain.ResticRepoID{}
	upd, err := svc.Update(ctx, e.alice, sc.ID, sc.Version, in)
	if err != nil || !upd.SourceRepositoryID.IsZero() || !slices.Equal(upd.RemoteIDs, []domain.RemoteID{b2}) {
		t.Errorf("Update(no source) = %+v, %v", upd, err)
	}

	in.Name = "Refused"
	in.SourceRepositoryID = add(e.bob.UserID, "Theirs", e.addRemote(e.bob, "theirs"))
	if _, err := svc.Create(ctx, e.alice, in); !errors.Is(err, schedules.ErrUnknownRepository) {
		t.Errorf("another user's source: %v", err)
	}
	in.SourceRepositoryID = src
	set.deleting[src] = true
	if _, err := svc.Create(ctx, e.alice, in); !errors.Is(err, schedules.ErrRepositoryDeleting) {
		t.Errorf("a deleting source: %v", err)
	}
}

func sortedRemotes(ids ...domain.RemoteID) []domain.RemoteID {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b domain.RemoteID) int { return strings.Compare(a.String(), b.String()) })
	return out
}
