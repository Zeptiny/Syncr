package restic

import (
	"context"
	"errors"
	"fmt"

	"github.com/Zeptiny/Syncr/internal/domain"
)

// Signal is a non-blocking wake-up channel shared by jobs.Notifier (which
// wakes the restic service when a restic_delete_data job ends) and
// restic.Service.Run. Constructing it before both services keeps controller
// wiring strictly acyclic, like scheduler.Signal.
type Signal struct {
	ch chan struct{}
}

// NewSignal returns a Signal.
func NewSignal() *Signal { return &Signal{ch: make(chan struct{}, 1)} }

// Wake asks the restic deletion loop for a pass soon. It never blocks.
func (s *Signal) Wake() {
	if s == nil {
		return
	}
	select {
	case s.ch <- struct{}{}:
	default:
	}
}

// C returns the channel that receives wake notifications.
func (s *Signal) C() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.ch
}

// Lookup provides the store-backed repository read and credential-resolution
// operations that jobs, dispatch, and notifications need without depending on
// the probe runner or data deleter. Embedding it in Service keeps controller
// construction strictly acyclic (no runtime lazy proxy).
type Lookup struct {
	repo   Repository
	cipher Cipher
}

// NewLookup returns a Lookup over repo and cipher.
func NewLookup(repo Repository, cipher Cipher) (*Lookup, error) {
	if repo == nil || cipher == nil {
		return nil, errors.New("restic: lookup: missing dependency")
	}
	return &Lookup{repo: repo, cipher: cipher}, nil
}

// UsableRepository checks that id is a live repository of owner that is not
// being deleted (except by its own deletion job jobID) and returns its name
// and remote ID.
func (l *Lookup) UsableRepository(ctx context.Context, owner domain.UserID, id domain.ResticRepoID, jobID domain.JobID) (name string, remoteID domain.RemoteID, err error) {
	r, err := ownedBy(ctx, l.repo.GetRepoRow, owner, id)
	if err != nil {
		return "", domain.RemoteID{}, fmt.Errorf("check repository: %w", err)
	}
	if r.Deleting && (jobID.IsZero() || jobID != r.DeletionJobID) {
		return "", domain.RemoteID{}, fmt.Errorf("check repository %s: %w", id, ErrRepositoryDeleting)
	}
	return r.Name, r.RemoteID, nil
}

// Names returns display references of ids, of any owner and deleted ones
// included; missing ones are omitted. It is for listings of objects that
// refer to repositories (jobs, schedules), never for using them.
func (l *Lookup) Names(ctx context.Context, ids []domain.ResticRepoID) (map[domain.ResticRepoID]Ref, error) {
	out := make(map[domain.ResticRepoID]Ref, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rs, err := l.repo.GetRepos(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("repository names: %w", err)
	}
	for _, r := range rs {
		out[r.ID] = Ref{ID: r.ID, OwnerID: r.OwnerID, Name: r.Name, RemoteID: r.RemoteID, Deleted: r.Deleted()}
	}
	return out, nil
}

// Resolve returns the live repository id of owner with its decrypted
// password, for a job or probe spec: ErrUnknownRepository (which matches
// ErrNotFound) otherwise. A repository whose data is being deleted
// resolves too: its older jobs and its deletion job still run. A stored
// password that cannot be decrypted (a lost or rotated-out secrets key)
// is ErrFailedPrecondition: retrying cannot help. The result holds the
// password: never log or store it.
func (l *Lookup) Resolve(ctx context.Context, owner domain.UserID, id domain.ResticRepoID) (Resolved, error) {
	r, err := ownedBy(ctx, l.repo.GetRepoRow, owner, id)
	if err != nil {
		return Resolved{}, fmt.Errorf("resolve repository: %w", err)
	}
	password, err := l.open(r)
	if err != nil {
		return Resolved{}, fmt.Errorf("resolve repository %s: %w", id, err)
	}
	return Resolved{ID: r.ID, OwnerID: r.OwnerID, Name: r.Name, RemoteID: r.RemoteID, Path: r.Path, Password: password, ResticID: r.ResticID}, nil
}

// open decrypts r's password. The cause of a failure names no secret.
func (l *Lookup) open(r Repo) (string, error) {
	if len(r.PasswordEnc) == 0 {
		return "", fmt.Errorf("%w: the repository has no stored password", domain.ErrFailedPrecondition)
	}
	plain, err := l.cipher.Decrypt(r.PasswordEnc, PasswordAD(r.ID))
	if err != nil {
		return "", fmt.Errorf("%w: the repository's password cannot be read: %w", domain.ErrFailedPrecondition, err)
	}
	return string(plain), nil
}
