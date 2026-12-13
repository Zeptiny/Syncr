package api

import (
	"context"
	"errors"

	"connectrpc.com/connect"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
)

// remoteSourceField is the field path of a backup's remote source in a
// definition; CheckRemoteSource's fields are below it.
const remoteSourceField = "definition.restic_backup.remote_source"

// checkRemoteSource checks a backup of a remote (a checked definition with
// its Refs) against its repository with sc: nil for any other definition,
// or without sc (the dispatcher's spec builder refuses the same folders).
// The fields of a *domain.ValidationError are full definition paths, e.g.
// "definition.restic_backup.remote_source.path"; other errors are
// CheckRemoteSource's (see remoteSourceError).
func checkRemoteSource(ctx context.Context, sc RemoteSourceChecker, owner domain.UserID, def *syncrv1.JobDefinition, refs jobkind.Refs) error {
	remote, path, ok := jobkind.RemoteSourceOf(def)
	if !ok || sc == nil || refs.RepositoryID.IsZero() {
		return nil
	}
	err := sc.CheckRemoteSource(ctx, owner, refs.RepositoryID, remote, path)
	var verr *domain.ValidationError
	if errors.As(err, &verr) {
		var v domain.Validation
		v.AddAll(remoteSourceField, verr.Fields)
		return v.Err()
	}
	return err
}

// remoteSourceError maps an error of checkRemoteSource: a source remote or
// a repository that is not the caller's is NotFound ("remote not found",
// "repository not found", as RunJob says for the job's other references);
// anything else goes to fail.
func remoteSourceError(err error, fail func(error) error) error {
	switch {
	case errors.Is(err, restic.ErrUnknownSourceRemote):
		return connect.NewError(connect.CodeNotFound, errors.New("remote not found"))
	case errors.Is(err, restic.ErrUnknownRepository):
		return connect.NewError(connect.CodeNotFound, errors.New("repository not found"))
	}
	return fail(err)
}
