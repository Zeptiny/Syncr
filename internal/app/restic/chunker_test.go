package restic_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/domain"
)

const chunkerField = "copy_chunker_params_from_repository_id"

// TestCreateWithChunkerParameters: a new repository gets the chunker
// parameters of another repository of the actor: the init probe gets both
// repositories, the other one with its stored password.
func TestCreateWithChunkerParameters(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	src := e.create()
	e.prober.config.ResticID = strings.Repeat("c", 64)
	const newPassword = "new-repository-password"
	in := restic.Input{Name: "Offsite", RemoteID: e.s3, Path: "offsite", Password: newPassword, Mode: restic.ModeInit, CopyChunkerParamsFrom: src.ID}
	created, err := e.svc.Create(ctx, e.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	v := e.prober.verifies[len(e.prober.verifies)-1]
	if !v.init || v.target.Password != newPassword || v.target.From == nil {
		t.Fatalf("Verify = %+v", v)
	}
	if f := *v.target.From; f.RepositoryID != src.ID || f.RemoteID != src.RemoteID || f.Path != src.Path || f.Password != sentinel || f.From != nil {
		t.Errorf("Target.From = %+v", f)
	}
	if created.Repo.Name != "Offsite" {
		t.Errorf("created = %+v", created.Repo)
	}
}

func TestCreateWithChunkerParametersRefusals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	src := e.create()
	e.prober.config.ResticID = strings.Repeat("e", 64)
	onDisk := e.create(func(in *restic.Input) { in.Name, in.RemoteID, in.WorkerID, in.Path = "Disk", e.local, e.worker, "disk" })
	deleting := e.deleting("Deleting")
	tests := []struct {
		name    string
		actor   domain.Actor
		mutate  func(*restic.Input)
		field   string
		message string
	}{
		{"connect", e.alice, func(in *restic.Input) { in.Mode = restic.ModeConnect }, chunkerField, "can only be set when a new repository is initialized"},
		{"another user's", e.bob, func(in *restic.Input) { in.RemoteID = e.bobS3 }, chunkerField, "is not one of your repositories"},
		{"a missing one", e.alice, func(in *restic.Input) { in.CopyChunkerParamsFrom = domain.NewResticRepoID() }, chunkerField, "is not one of your repositories"},
		{"a deleting one", e.alice, func(in *restic.Input) { in.CopyChunkerParamsFrom = deleting.ID }, chunkerField, "its data is being deleted"},
		{"one on a worker's disk, without a worker", e.alice, func(in *restic.Input) { in.CopyChunkerParamsFrom = onDisk.ID }, "worker_id", ""},
	}
	for _, tc := range tests {
		in := restic.Input{Name: "Offsite " + tc.name, RemoteID: e.s3, Path: "offsite/" + strings.ReplaceAll(tc.name, " ", "-"), Password: "new-password", Mode: restic.ModeInit, CopyChunkerParamsFrom: src.ID}
		tc.mutate(&in)
		before := len(e.prober.verifies)
		_, err := e.svc.Create(ctx, tc.actor, in)
		var verr *domain.ValidationError
		if !errors.As(err, &verr) || !slices.ContainsFunc(verr.Fields, func(f domain.FieldError) bool {
			return f.Field == tc.field && (tc.message == "" || f.Message == tc.message)
		}) {
			t.Errorf("%s: %v, want a field error on %s", tc.name, err, tc.field)
		}
		if len(e.prober.verifies) != before {
			t.Errorf("%s: the worker was asked", tc.name)
		}
	}

	// With the worker chosen, one on a worker's disk is fine.
	e.prober.config.ResticID = strings.Repeat("d", 64)
	if _, err := e.svc.Create(ctx, e.alice, restic.Input{
		Name: "From the disk", RemoteID: e.s3, Path: "from-disk", Password: "new-password", Mode: restic.ModeInit, CopyChunkerParamsFrom: onDisk.ID, WorkerID: e.worker,
	}); err != nil {
		t.Errorf("Create(from a disk, with its worker) = %v", err)
	}
}

// TestCreateWithChunkerParametersErrors: what the worker reports names
// neither password; a wrong password, or no repository, is the other
// repository's.
func TestCreateWithChunkerParametersErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	src := e.create()
	const newPassword = "new-repository-password"
	in := restic.Input{Name: "Offsite", RemoteID: e.s3, Path: "offsite", Password: newPassword, Mode: restic.ModeInit, CopyChunkerParamsFrom: src.ID}

	e.prober.verifyErr = errors.Join(domain.ErrFailedPrecondition, &restic.ProbeError{Code: "execution_failed", Message: "Fatal: " + sentinel + " " + newPassword})
	_, err := e.svc.Create(ctx, e.alice, in)
	if err == nil || strings.Contains(err.Error(), sentinel) || strings.Contains(err.Error(), newPassword) || !errors.Is(err, domain.ErrFailedPrecondition) {
		t.Errorf("Create = %v", err)
	}
	for code, message := range map[string]string{
		"wrong_password":       "its stored password does not open it; update the repository's password first",
		"repository_not_found": "no restic repository was found at its location",
	} {
		e.prober.verifyErr = errors.Join(domain.ErrFailedPrecondition, &restic.ProbeError{Code: code, Message: sentinel})
		_, err := e.svc.Create(ctx, e.alice, in)
		var verr *domain.ValidationError
		if !errors.As(err, &verr) || len(verr.Fields) != 1 || verr.Fields[0].Field != chunkerField || verr.Fields[0].Message != message {
			t.Errorf("%s: %v", code, err)
		}
	}
}
