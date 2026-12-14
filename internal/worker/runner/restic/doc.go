// Package restic implements the worker runners for the restic job kinds:
// restic_init, restic_backup, restic_forget, restic_prune, restic_check,
// restic_restore, restic_snapshots, restic_delete_data, restic_unlock,
// restic_repair_index, restic_forget_snapshots, restic_tag and restic_copy,
// and the Prober that answers the restic probe operations (snapshot listings,
// browsing a snapshot, creating a repository, reading its config and raw
// statistics, measuring a snapshot's folder, searching and comparing
// snapshots) with the same engine.
//
// Every job runs one child process of the pinned restic binary through the
// supervisor in internal/worker/proc (see docs/adr/0003). The runners map the
// typed JobSpec operations to a strict allowlist of restic flags, so no
// free-form flag reaches the tool, and turn restic's --json output into
// cumulative runner.Progress snapshots and a syncrv1.JobOutput.
//
// # Repositories
//
// A repository on a remote alias is opened as "rclone:<alias>:<path>". restic
// launches rclone itself ("-o rclone.program=<rclone>", quoted for restic's
// CSV and shell-like parsing by rcloneOptions), so the environment
// that defines the remotes (RCLONE_CONFIG_<ALIAS>_*, produced by RemoteEnv)
// is part of restic's environment; rclone runs with "--config=" so no
// rclone.conf of the worker's user is ever read. An empty remote is a local
// repository whose path must pass PathPolicy, like backup sources and restore
// targets.
//
// # Backups of a folder of a remote
//
// A restic_backup with remote_source (remote_source.go) backs up a folder
// of one of the job's remotes instead of local paths. It is checked first
// (INVALID_SPEC: the source key's format, the alias, the method, the
// refused combinations; TOOL_UNAVAILABLE: a method this worker cannot
// use), before anything touches the data directory. Then: "rclone lsf -R
// --files-only" of the folder with the filters, stopped at the first file
// (NOT_FOUND, SOURCE_EMPTY when there is none, or the transfer
// classification of rclone's exit); with the mirror method, "rclone sync"
// into <data_dir>/sources/mirror/<key>/data under the mirror's lock
// (internal/worker/sourcestate), with --create-empty-src-dirs,
// --delete-excluded and the filters as --filter-from; with the mount
// method, "rclone mount --read-only" at <data_dir>/sources/mount/<key>
// (internal/worker/mount), unmounted on every path out, and a mount whose
// rclone ended before the unmount fails the job (EXECUTION_FAILED) whatever
// restic made of it; then "restic backup --ignore-inode -- ." with the copy
// or the mount as its working directory. Progress carries the phase ("mirror", then "backup"), whose
// counters start from zero; ResticBackupOutput.remote_source says how the
// folder was read. rclone's flags, log and exit codes are read as the
// rclone runner reads them (internal/worker/runner/rclonetool).
//
// A backup of paths is unchanged, except that a path that holds the
// worker's folder of sources gets --exclude-if-present with that folder's
// marker file, so restic never reads other users' mirrors or walks into a
// mount point.
//
// # Restores
//
// A restore names what to restore as literal snapshot tree paths ("/srv/x",
// or "/C/Users/x" for a snapshot made on Windows), never as patterns: the
// runner escapes them into --include patterns (includePattern), or passes a
// single folder as "<snapshot>:<folder>" so its contents land directly in
// the target. Existing files are handled as the spec's overwrite behavior
// says; the controller always sets it. A target that holds the worker's
// folder of sources (such as "/") gets an --exclude of the snapshot paths
// that would land there; a restore of selected items that would land in it,
// one with include patterns, and any such restore on Windows are refused
// with PATH_NOT_ALLOWED (restoreKeepsOutOfSources).
//
// # Deleting a repository's data
//
// restic_delete_data (delete.go) removes restic's own files at a
// repository's location and nothing else there. It first verifies that the
// location still holds the expected repository ("cat config" with the
// stored password, compared with the expected ID) and that no other client
// holds a lock; then it deletes, with the pinned rclone, the files named
// like restic's in locks/, snapshots/, index/, data/ and keys/ (64 hex
// digits; in data/ inside sub-folders named by 2 hex digits, selected with
// rclone filter rules), the config last, and removes the folders it
// emptied. Anything else in those folders, another repository stored there
// included, stays and is named in a warning. A run that stopped part-way
// can be repeated when the spec says so (resume): with the keys gone only
// the config is left to delete, and with nothing left it succeeds at once
// (already_gone). A first run that finds nothing fails instead: the
// repository is elsewhere. The folder itself is removed only when asked
// to, when it is empty and when it is not the remote's root.
//
// # Secrets
//
// The repository password is passed in RESTIC_PASSWORD, never as an argument;
// the second repository of a copy (its source) or of an init that copies
// another repository's chunker parameters in RESTIC_FROM_PASSWORD, which no
// other command gets.
// An environment variable is preferred over RESTIC_PASSWORD_FILE because the
// worker keeps no secret on disk (docs/adr/0003): the variable is visible
// only to the child's own user (/proc/<pid>/environ is mode 0400), whereas a
// password file would have to be written, and reliably wiped, on every job.
// restic hands its environment to the rclone it starts, which is the same
// trust domain. Every error message is scrubbed of the repository password
// and of the remotes' secret options before it leaves the package, in the
// forms tools print them (see internal/worker/runner/scrub) and, for
// obscure_keys, in the obscured form the child was given.
//
// # Outcomes
//
// Exit codes are mapped in ExitError and jobErrorCode: 10, 11 and 12 become
// the wire codes REPOSITORY_NOT_FOUND, REPOSITORY_LOCKED and WRONG_PASSWORD
// (and the Err* sentinels), everything else EXECUTION_FAILED. A backup that
// exits with 3 ("some source data could not be read") still created a
// snapshot: the runner returns that snapshot's output with a nil error,
// ExitCode 3, a non-zero Stats.Errors and Result.Warnings ("N items could not
// be read; the snapshot is incomplete" plus the first reasons restic gave,
// scrubbed and bounded by runner.LimitWarnings). The job status stays
// SUCCEEDED. A restic that exits 0 while a process it started (rclone) holds
// the output pipes open past the supervisor's grace period
// (exec.ErrWaitDelay) is judged by its own output, like any other exit 0.
//
// Per-repository serialization is the controller's job. A job whose restic
// cannot lock the repository (exit 11) runs a plain "restic unlock" with
// the job's environment, and runs restic once more, with a warning, when
// that removed a stale lock (stalelock.go). It reads every lock of the
// repository first (restic --no-lock list locks, cat lock), and does not
// unlock when another user made one of them on the worker's own host less
// than 30 minutes before, whose process restic cannot check, or when it
// cannot tell (unverifiable). Otherwise, or when the second run cannot
// lock it either, it fails with ErrRepositoryLocked and a message that
// names the lock's holder in one line (lockHolder). A prune (prune, or
// forget with --prune) that stops at a pack whose size differs from its
// index entry, where restic names "restic repair index" as the fix, fails
// with INDEX_REPAIR_NEEDED (packSizeMismatch). A forget whose prune stops
// in its plan's checks keeps the forget's output on the failed job
// (runner.Result.Kept, session.prunePlanFailed).
//
// A copy (restic copy --from-repo) takes a read lock in its source and an
// append lock in its destination; restic's message of exit 11 does not say
// which repository it could not lock, so the worker looks the lock's
// storage ID up in each repository's lock list, names that repository in
// the message and unlocks only it (both when it finds the lock in
// neither). restic copy prints no JSON, and its text gives the snapshots'
// paths, hosts and user names as they are, so a line break in one can
// print a line that looks like any other: the copy runner (copy.go) never
// reads that text for what the copy did. It lists the source's selection
// and the destination before the copy and the destination after it
// ("restic --no-lock snapshots --json", with the copy's own filters or
// snapshot IDs) and applies restic's rule to the listings (copyTally): a
// source snapshot is skipped when the destination held a similar snapshot
// filed under its persistent ID, and copied when the destination gained
// one. restic copy's own reports of the named snapshots it did not find
// decide NOT_FOUND and leave those snapshots out of the counts. When a
// listing fails, or restic reports that it left a snapshot out of one, a
// copy that succeeded reports no counts and a warning instead. Its only
// progress is a text status line per snapshot ("[0:01] 50.00%  1 / 2
// packs copied"), which counts pack files and restarts for each snapshot,
// so a copy reports its elapsed time only. A copy that fails or is stopped
// after restic saved snapshots keeps those the destination gained as its
// output (runner.Result.Kept), with no skipped count; a listing after the
// job's context ended runs only until StoppedCopyLimit after that.
//
// Allowed dependencies: the standard library, internal/link (the remote
// sources' phases and key format), internal/worker packages and the
// generated protobuf code. It must not import the rclone runner; what both
// need of rclone is in internal/worker/runner/rclonetool.
package restic
