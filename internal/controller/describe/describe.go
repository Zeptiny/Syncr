// Package describe formats stored jobs for notifications using the job-kind
// registry and the owner's remote and restic repository names.
package describe

import (
	"context"
	"fmt"

	"github.com/Zeptiny/Syncr/internal/app/notifications"
	"github.com/Zeptiny/Syncr/internal/app/remotes"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/jobkind"
	"github.com/Zeptiny/Syncr/internal/notify"
)

// RemoteNames resolves display names of remotes (deleted ones included).
type RemoteNames interface {
	Names(ctx context.Context, ids []domain.RemoteID) (map[domain.RemoteID]remotes.Ref, error)
}

// RepositoryNames resolves display names of restic repositories (deleted ones included).
type RepositoryNames interface {
	Names(ctx context.Context, ids []domain.ResticRepoID) (map[domain.ResticRepoID]restic.Ref, error)
}

// JobDescriber implements notifications.JobDescriber: it decodes a job's
// stored definition, names the remotes and restic repositories it refers to
// (deleted ones included, scoped to the job's owner), and formats its text,
// kind label and result details with the job-kind registry.
type JobDescriber struct {
	kinds   *jobkind.Registry
	remotes RemoteNames
	repos   RepositoryNames
}

var _ notifications.JobDescriber = (*JobDescriber)(nil)

// New returns a JobDescriber. repos may be nil (no repository is named then).
func New(kinds *jobkind.Registry, remotes RemoteNames, repos RepositoryNames) *JobDescriber {
	return &JobDescriber{kinds: kinds, remotes: remotes, repos: repos}
}

// DescribeJob implements notifications.JobDescriber. A definition that
// cannot be decoded, or is not of kind, gets no description; a definition
// the current rules reject is described without names.
func (d *JobDescriber) DescribeJob(ctx context.Context, owner domain.UserID, kind string, definition, output []byte) (notifications.JobDescription, error) {
	def, err := jobkind.Unmarshal(definition)
	if err != nil || jobkind.KindOf(def) != kind {
		// Not an error to retry: the definition will not decode later.
		return notifications.JobDescription{}, nil
	}
	names := jobkind.Names{Remotes: map[domain.RemoteID]string{}, Repositories: map[domain.ResticRepoID]string{}}
	if _, refs, err := d.kinds.Check(def); err == nil {
		if len(refs.RemoteIDs) > 0 && d.remotes != nil {
			rs, err := d.remotes.Names(ctx, refs.RemoteIDs)
			if err != nil {
				return notifications.JobDescription{}, fmt.Errorf("describe a %s job: %w", kind, err)
			}
			for id, r := range rs {
				if r.OwnerID == owner {
					names.Remotes[id] = r.Name
				}
			}
		}
		if ids := refs.RepositoryIDs(); len(ids) > 0 && d.repos != nil {
			rs, err := d.repos.Names(ctx, ids)
			if err != nil {
				return notifications.JobDescription{}, fmt.Errorf("describe a %s job: %w", kind, err)
			}
			for id, r := range rs {
				if r.OwnerID == owner {
					names.Repositories[id] = r.Name
				}
			}
		}
	}
	desc := notifications.JobDescription{Text: d.kinds.Describe(def, names), KindLabel: d.kinds.Label(kind)}
	for _, detail := range d.kinds.Summarize(kind, def, output) {
		desc.Details = append(desc.Details, notify.Fact{Label: detail.Label, Value: detail.Value})
	}
	return desc, nil
}
