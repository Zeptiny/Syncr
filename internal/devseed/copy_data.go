package devseed

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/app/restic"
	"github.com/Zeptiny/Syncr/internal/app/schedules"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/link"
)

// Copies of the NAS documents into the Offsite B2 repository
// (restic_copy), counted back from the seed: the repository was created
// offsiteAge ago, a first copy by hand copied every snapshot there was,
// the same copy again skipped them all, a third one met a lock a restic on
// Ada's laptop held in the NAS documents, and the daily copy schedule
// (created sCopyAge ago, running copyEvery after copyLastAgo before the
// seed) has copied each new snapshot since.
const (
	offsiteAge    = 2*24*time.Hour + 2*time.Hour
	copyFirstAgo  = 2*24*time.Hour + 1*time.Hour
	copyAgainAgo  = 2 * 24 * time.Hour
	copyLockedAgo = 24*time.Hour + 22*time.Hour
	sCopyAge      = 24*time.Hour + 20*time.Hour
	// copyLastAgo is when the schedule last ran, before the seed; it runs
	// every day at that time of day (UTC).
	copyLastAgo = 5 * time.Hour
)

// sOffsiteCopy is the daily copy schedule.
const sOffsiteCopy = "Daily offsite copy"

// offsiteRepo is the repository the NAS documents (docs) are copied into.
func offsiteRepo(docs demoRepo) demoRepo {
	return demoRepo{owner: ownerAdmin, name: repoOffsite, description: "Copies of the NAS documents, off site.",
		remote: rB2, backend: "b2", path: "restic/offsite", age: offsiteAge,
		host: docs.host, paths: docs.paths, tags: docs.tags, processed: docs.processed, fileCount: docs.fileCount,
		tree: docs.tree, refreshedAgo: 20 * time.Minute, copyOf: repoNASDocs}
}

// copiedSnapshotID is the ID of the copy, in the repository at key, of the
// snapshot source.
func copiedSnapshotID(key, source string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "syncr devseed copy %s %s", key, source))
	return hex.EncodeToString(sum[:])
}

// sourceOf returns the demo repository d copies.
func (d demoRepo) sourceOf() (demoRepo, bool) {
	i := slices.IndexFunc(demoRepos(), func(r demoRepo) bool { return r.name == d.copyOf })
	if i < 0 {
		return demoRepo{}, false
	}
	return demoRepos()[i], true
}

// copiedBy returns the snapshots of d's source that a copy at time at
// found to copy: those taken before it, oldest first.
func (d demoRepo) copiedBy(start, at time.Time) []restic.Snapshot {
	src, ok := d.sourceOf()
	if !ok {
		return nil
	}
	var out []restic.Snapshot
	for _, s := range src.snapshots(start) {
		if s.Time.Before(at) {
			out = append(out, s)
		}
	}
	slices.Reverse(out) // snapshots lists the newest first
	return out
}

// copySnapshots are the snapshots of a repository that copies another
// (copyOf), newest first: a copy of each snapshot of the source that the
// last copy (copyLastAgo before the seed) found, under its own ID, without
// a parent (restic copy drops it).
func (d demoRepo) copySnapshots(start time.Time) []restic.Snapshot {
	copied := d.copiedBy(start, start.Add(-copyLastAgo))
	out := make([]restic.Snapshot, 0, len(copied))
	for _, s := range slices.Backward(copied) {
		s.ID, s.Parent = copiedSnapshotID(d.key(), s.ID), ""
		out = append(out, s)
	}
	return out
}

func copyDef(src, dst string) defFunc {
	return func(s *Seed) (*syncrv1.JobDefinition, error) {
		srcID, err := s.repoID(src)
		if err != nil {
			return nil, err
		}
		dstID, err := s.repoID(dst)
		return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticCopy{ResticCopy: &syncrv1.ResticCopyDefinition{
			SourceRepositoryId: srcID, DestinationRepositoryId: dstID,
		}}}, err
	}
}

// copyOutput is what a copy at time at reported: the snapshots taken
// after the copy at since (zero: none before) that it saved, and the
// earlier ones it skipped.
func copyOutput(start, since, at time.Time) *syncrv1.JobOutput {
	d := offsiteRepo(demoRepos()[1])
	var before []restic.Snapshot
	if !since.IsZero() {
		before = d.copiedBy(start, since)
	}
	out := &syncrv1.ResticCopyOutput{SkippedCount: int32(len(before))} //nolint:gosec // a few demo snapshots
	for _, s := range d.copiedBy(start, at)[len(before):] {
		out.Copied = append(out.Copied, &syncrv1.ResticCopiedSnapshot{
			SourceSnapshotId: s.ID[:8], SnapshotId: copiedSnapshotID(d.key(), s.ID)[:8],
		})
	}
	out.CopiedCount = int32(len(out.Copied)) //nolint:gosec // a few demo snapshots
	return &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticCopy{ResticCopy: out}}
}

// copyLockedMessage is the worker's message of the copy that met the
// exclusive lock of a prune on Ada's laptop in its source.
func copyLockedMessage(seed time.Time) string {
	created := seed.Add(-copyLockedAgo - 64*time.Second).UTC().Format(time.DateTime)
	return fmt.Sprintf("restic copy: repository is locked by another operation (exit code 11): source repository: "+
		"exclusive lock held by PID %d on ada-laptop (user ada), created %s (1m4s ago), storage ID 9d3e7a10; "+
		"it is not stale, so the worker left it in place", lockHolderPID+77, created)
}

// demoCopyJobs are the copies run by hand into the Offsite B2 repository,
// oldest first: the first copy of everything, the same copy again (all
// skipped) and one that failed with repository_locked on its source.
func demoCopyJobs(seed time.Time) []demoJob {
	s := time.Second
	first, again := seed.Add(-copyFirstAgo), seed.Add(-copyAgainAgo)
	return []demoJob{
		{owner: ownerAdmin, worker: "nas-01", def: copyDef(repoNASDocs, repoOffsite),
			status: domain.JobSucceeded, created: copyFirstAgo, queue: 2 * s, run: 4*time.Minute + 18*s, samples: 8,
			output: copyOutput(seed, time.Time{}, first)},
		{owner: ownerAdmin, worker: "nas-01", def: copyDef(repoNASDocs, repoOffsite),
			status: domain.JobSucceeded, created: copyAgainAgo, queue: 2 * s, run: 9 * s, samples: 1,
			output: copyOutput(seed, first, again)},
		{owner: ownerAdmin, worker: "nas-01", def: copyDef(repoNASDocs, repoOffsite),
			status: domain.JobFailed, created: copyLockedAgo, queue: 2 * s, run: 3 * s, samples: 1, exitCode: 11,
			err: jobs.JobError{Code: link.ErrorCodeName(syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED), Message: copyLockedMessage(seed)}},
	}
}

// demoCopySchedules is the daily copy of the NAS documents into the
// Offsite B2 repository, on nas-01: each run copies the snapshot taken
// since the one before (the first, those since the copies by hand) and
// skips the others.
func demoCopySchedules(seed time.Time) []demoSchedule {
	last := seed.Add(-copyLastAgo).UTC()
	first := seed.Add(-copyFirstAgo)
	return []demoSchedule{{
		owner: ownerAdmin, name: sOffsiteCopy, description: "Copy the new snapshots of the NAS documents to B2 every day.",
		cron: fmt.Sprintf("%d %d * * *", last.Minute(), last.Hour()), timezone: "UTC", worker: "nas-01",
		missed: schedules.MissedPolicy{Action: schedules.MissedRunLate, MaxDelay: 6 * time.Hour}, overlap: schedules.OverlapSkip,
		job: demoJob{owner: ownerAdmin, def: copyDef(repoNASDocs, repoOffsite)},
		age: sCopyAge,
		outcome: func(n int, at time.Time) runOutcome {
			since := at.Add(-24 * time.Hour)
			if since.Before(first) {
				since = first
			}
			return runOutcome{action: launch, status: domain.JobSucceeded, run: time.Duration(varied(n, 40, 200)) * time.Second,
				output: copyOutput(seed, since, at)}
		},
	}}
}
