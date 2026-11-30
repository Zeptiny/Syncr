package devseed

import (
	"fmt"
	"time"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/app/jobs"
	"github.com/Zeptiny/Syncr/internal/domain"
	"github.com/Zeptiny/Syncr/internal/link"
)

// The restic maintenance kinds (restic_unlock, restic_repair_index,
// restic_forget_snapshots, restic_tag) and what makes them needed, on the
// NAS documents repository, run by hand on nas-01 (demoMaintenanceJobs).

// lockHolderPID is the restic outside Syncr whose lock stopped a prune:
// Ada's laptop backed up the repository directly.
const lockHolderPID = 48213

func pruneDef(repo string) defFunc {
	return func(s *Seed) (*syncrv1.JobDefinition, error) {
		id, err := s.repoID(repo)
		return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticPrune{ResticPrune: &syncrv1.ResticPruneDefinition{
			RepositoryId: id,
		}}}, err
	}
}

func unlockDef(repo string, removeAll bool) defFunc {
	return func(s *Seed) (*syncrv1.JobDefinition, error) {
		id, err := s.repoID(repo)
		return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlockDefinition{
			RepositoryId: id, RemoveAll: removeAll,
		}}}, err
	}
}

func repairIndexDef(repo string) defFunc {
	return func(s *Seed) (*syncrv1.JobDefinition, error) {
		id, err := s.repoID(repo)
		return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndexDefinition{
			RepositoryId: id,
		}}}, err
	}
}

func forgetSnapshotsDef(repo string, ids ...string) defFunc {
	return func(s *Seed) (*syncrv1.JobDefinition, error) {
		id, err := s.repoID(repo)
		return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetSnapshotsDefinition{
			RepositoryId: id, SnapshotIds: ids,
		}}}, err
	}
}

func tagDef(repo string, ids, add, remove []string) defFunc {
	return func(s *Seed) (*syncrv1.JobDefinition, error) {
		id, err := s.repoID(repo)
		return &syncrv1.JobDefinition{Operation: &syncrv1.JobDefinition_ResticTag{ResticTag: &syncrv1.ResticTagDefinition{
			RepositoryId: id, SnapshotIds: ids, AddTags: add, RemoveTags: remove,
		}}}, err
	}
}

// Ages of the maintenance jobs.
const (
	lockedPruneAgo  = 5*24*time.Hour + 3*time.Hour
	unlockAgo       = 5*24*time.Hour + 2*time.Hour
	brokenPruneAgo  = 4*24*time.Hour + 20*time.Hour
	repairIndexAgo  = 4*24*time.Hour + 19*time.Hour
	stalePruneAgo   = 4*24*time.Hour + 18*time.Hour
	forgetOneAgo    = 3*24*time.Hour + 5*time.Hour
	tagSnapshotsAgo = 2*24*time.Hour + 4*time.Hour
)

// lockedMessage is the worker's message of the prune that met the lock of
// lockHolderPID: restic created it 3m12s before the job, on another host,
// so it is not stale.
func lockedMessage(seed time.Time) string {
	created := seed.Add(-lockedPruneAgo - 3*time.Minute - 12*time.Second).UTC().Format(time.DateTime)
	return fmt.Sprintf("restic prune: repository is locked by another operation (exit code 11): "+
		"lock held by PID %d on ada-laptop (user ada), created %s (3m12s ago), storage ID 5b0f2c1e; "+
		"it is not stale, so the worker left it in place", lockHolderPID, created)
}

// brokenPackMessage is the worker's message of the prune that stopped at a
// pack whose size differs from the index.
const brokenPackMessage = "restic prune: command failed (exit code 1): Fatal: pack size does not match calculated size from index " +
	"(pack 766d7134: calculated size 16781429 does not match real size 16781437); " +
	"restic says to repair the index (restic repair index), then prune again"

// demoMaintenanceJobs are the maintenance jobs on the NAS documents
// repository, oldest first: a prune that failed with repository_locked
// because a restic outside Syncr (on Ada's laptop) held a lock, the unlock
// with remove all that removed it (a lock another host refreshed within
// 30 minutes is not stale), a prune that stopped with index_repair_needed,
// the index repair, the prune again (it removed a stale lock first, with a
// warning), a forget of one snapshot and a tag that rewrote one (old and
// new ID). The repository's snapshots match them (demoRepo.forgotten and
// retagged).
func demoMaintenanceJobs(seed time.Time) []demoJob {
	s := time.Second
	docs := demoRepos()[1]
	forgotten, tagged := snapshotID(docs.key(), docs.forgotten[0]), snapshotID(docs.key(), docs.retagged[0])
	return []demoJob{
		{owner: ownerAdmin, worker: "nas-01", def: pruneDef(repoNASDocs),
			status: domain.JobFailed, created: lockedPruneAgo, queue: 2 * s, run: 3 * s, samples: 1, exitCode: 11,
			err: jobs.JobError{Code: link.ErrorCodeName(syncrv1.JobErrorCode_JOB_ERROR_CODE_REPOSITORY_LOCKED), Message: lockedMessage(seed)}},
		{owner: ownerAdmin, worker: "nas-01", def: unlockDef(repoNASDocs, true),
			status: domain.JobSucceeded, created: unlockAgo, queue: 2 * s, run: 4 * s, samples: 1,
			output: &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticUnlock{ResticUnlock: &syncrv1.ResticUnlockOutput{RemovedLocks: 1}}}},
		{owner: ownerAdmin, worker: "nas-01", def: pruneDef(repoNASDocs),
			status: domain.JobFailed, created: brokenPruneAgo, queue: 2 * s, run: 41 * s, samples: 4, exitCode: 1,
			err: jobs.JobError{Code: link.ErrorCodeName(syncrv1.JobErrorCode_JOB_ERROR_CODE_INDEX_REPAIR_NEEDED), Message: brokenPackMessage}},
		{owner: ownerAdmin, worker: "nas-01", def: repairIndexDef(repoNASDocs),
			status: domain.JobSucceeded, created: repairIndexAgo, queue: 2 * s, run: 2*time.Minute + 12*s, samples: 6,
			output: &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticRepairIndex{ResticRepairIndex: &syncrv1.ResticRepairIndexOutput{}}}},
		{owner: ownerAdmin, worker: "nas-01", def: pruneDef(repoNASDocs),
			status: domain.JobSucceeded, created: stalePruneAgo, queue: 2 * s, run: 3*time.Minute + 5*s, samples: 8,
			warnings: []string{"removed 1 stale lock left by an earlier restic run, then ran restic again"}},
		{owner: ownerAdmin, worker: "nas-01", def: forgetSnapshotsDef(repoNASDocs, forgotten),
			status: domain.JobSucceeded, created: forgetOneAgo, queue: 2 * s, run: 6 * s, samples: 1,
			output: &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticForgetSnapshots{ResticForgetSnapshots: &syncrv1.ResticForgetOutput{
				RemovedSnapshotIds: []string{forgotten},
			}}}},
		{owner: ownerAdmin, worker: "nas-01", def: tagDef(repoNASDocs, []string{tagged}, docs.retagTags, nil),
			status: domain.JobSucceeded, created: tagSnapshotsAgo, queue: 2 * s, run: 5 * s, samples: 1,
			output: &syncrv1.JobOutput{Output: &syncrv1.JobOutput_ResticTag{ResticTag: &syncrv1.ResticTagOutput{
				ChangedSnapshots: 1, Changes: []*syncrv1.ResticTagChange{{OldSnapshotId: tagged, NewSnapshotId: retaggedID(docs.key(), docs.retagged[0])}},
			}}}},
	}
}
