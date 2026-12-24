# ADR 0025: Restic repository maintenance

- Status: accepted (unreleased until v2.5.0)
- Date: 2026-11-22

## Context

Syncr ran restic's backup, retention, prune, check and restore (ADR 0011),
but nothing for the day after: a repository that a killed run left locked,
an index that a prune finds damaged, a snapshot to drop or to keep, how
much a repository holds. Each meant restic on a command line, with the
repository's password, which Syncr keeps write-only. ADR 0019 left
forgetting single snapshots and editing tags for later.

What Syncr already had, and what shaped the design:

- **Every restic job holds its repository's concurrency key** (ADR 0013),
  so Syncr never runs two jobs of one repository at once. restic's own
  locks remain the safety net for what the key does not cover: a job given
  up on a worker that was lost or removed while its restic may still run,
  and restic clients outside Syncr (a laptop that backs up to the same
  repository, a second Syncr).
- **Every user may run jobs on every worker** (ADR 0006); a definition
  carries IDs, and the password is resolved into the spec at dispatch
  (ADR 0011).
- **The snapshot list is cached with a change mark** (ADR 0011), and the
  heavy probes answer within `probe.scan_timeout` (ADR 0019).
- **`syncr-remote:<remote id>` tags** name the remote a snapshot was backed
  up from (ADR 0020); the UI and retention rely on them.

And what the pinned restic does (checked with 0.19.1, and again with
0.20.0):

- A command that needs a lock and meets a conflicting one exits with
  **code 11**, and only then: `cmd/restic/main.go` gives 11 only to an
  `alreadyLockedError`, which `repository.newLock` returns from its check for
  other locks, before it writes its own lock file or right after, when it
  removes that file again. `newLock` runs when a command opens the
  repository: restic has read its config and key by then, and written
  nothing. A command that exited with 11 changed nothing.
- `restic unlock` removes the **stale** locks: not refreshed for 30 minutes
  (a running restic refreshes its lock every 5), or created on the same
  host (same host name) by a process restic cannot reach (`stale` and
  `processExists` of its lock). That check sends the PID `SIGHUP` on Unix and
  opens the process on Windows, so a live process of another user (unless
  restic runs as root), or one in another PID namespace under the same
  host name (a container that shares the host's name), looks gone too.
  It prints `successfully removed N locks`, and nothing when it removed
  none. `--remove-all` removes every lock, and prints the same line.
- `restic --no-lock list locks` prints the IDs of the lock files, and
  `restic --no-lock cat lock <id>` prints one lock as JSON: its time
  (made or last refreshed), whether it is exclusive, its host name, user
  name, PID, UID and GID.
- The exit_error of code 11 describes the lock that was met: exclusive or
  not, PID, host and user, its creation time as the lock file records it
  (in the time zone of the machine that made it) and its age, its storage
  ID. It describes one lock only: restic reads the locks in parallel and
  reports the first conflict it finds, so which one is not fixed.
- A prune (and `forget --prune`) whose plan finds a pack file with another
  size than the index gives prints `pack <id>: calculated size X does not
  match real size Y` and `Run 'restic repair index'`, and fails with
  `Fatal: pack size does not match calculated size from index` before it
  deletes or repacks anything (`repository.PlanPrune`, which also stops
  with `Fatal: index is not complete` and `Fatal: packs from index
  missing in repo`). `forget --prune` gets there only after it removed
  every snapshot it names. `restic repair index` rebuilds the index from
  the index files it can read and the pack files they lack or list with
  another size, or from every pack with `--read-all-packs`.
- `restic tag` saves each changed snapshot with its new tags **under a
  new ID** and deletes the old one; `--json` reports a `changed` line with
  both IDs per snapshot, then a summary.
- `restic stats --mode=raw-data` adds up the blobs the snapshots
  reference as they are stored (deduplicated and compressed), with their
  uncompressed size (repository format version 2 only) and count. It
  reads the whole index and the tree of every snapshot (from the cache
  when there is one) and prints nothing until it is done.

## Decision

### Four job kinds, started by hand

`restic_unlock` (plain, or `remove_all`), `restic_repair_index`
(`read_all_packs` optional), `restic_forget_snapshots` (1 to 100 full
snapshot IDs, `dry_run` and `prune` optional) and `restic_tag` (the same
IDs, `add_tags` and `remove_tags`) are job kinds
(`internal/jobkind/restic_day2.go`):

- **Jobs, not probes or API calls.** They change the repository or can
  take long, so they get what a prune gets: a job page with their output,
  the job list, notifications, a time limit and **Cancel**. Probes are
  read-only (ADR 0012).
- **They hold the repository's key,** so each runs alone among Syncr's
  jobs on the repository, oldest first: a forget or a tag never runs
  beside a prune, and an unlock never removes the lock of a Syncr job of
  that repository that is still running.
- **Unschedulable** (`jobkind.Unschedulable`). Each answers a situation
  (a lock, a damaged index) or names snapshots that exist now. A scheduled
  unlock would hide whatever keeps leaving locks behind, and a list of IDs
  means nothing next week. Stale locks are removed by the jobs that meet
  them (below).
- **Full IDs only,** at most 100 (a Windows command line holds them): a
  short ID can become ambiguous as snapshots are added. The UI sends the
  IDs of the cached list. A named snapshot that is gone is skipped with a
  warning; when none is left, the job fails NOT_FOUND. The worker sees to
  that itself (`gone.go`): it lists the snapshot files first (`restic list
  snapshots`, which reads none of them) and names only those that are
  there. restic 0.19 skipped the others on its own; since 0.20.0 it ends
  with exit code 1 at the first snapshot it cannot load, and a tag has
  changed the ones before it by then. A snapshot that is there but cannot
  be read fails the job: the repository is damaged. A failed tag keeps the
  changes it made as its output, or their new IDs would be lost.
- **`syncr-remote:` tags can never be added or removed:** the kind's
  check, and the worker's planner again, refuse them.
- They need a new link feature, **`restic.day2`** (besides `restic.v2`),
  which also covers the `restic_stats` probe. **RunJob now refuses a
  worker known to lack a kind's features**, for every kind, with a field
  error on `worker_id`
  (`worker "nas-01" must be upgraded to run unlock jobs`), from the worker's stored Hello like the OS check of
  `use_fs_snapshot`. A worker that has not reported yet passes, and the
  dispatcher's WORKER_OUTDATED stays the final check of the process that
  gets the job.

### Stale locks are removed by the job that meets them

When a locking restic command of a job exits with 11 (not one run with
`--no-lock`), the worker runs a plain `restic unlock` on the same
repository with the job's remotes, secrets and scratch directory
(`internal/worker/runner/restic/stalelock.go`). Only if that removed at
least one lock does it run the command again, **once**, and the job gets a
warning that says so. Otherwise, or when the second run exits with 11 too,
the job fails REPOSITORY_LOCKED as before. Exit code 11 means nothing was
changed, so the second run is the same command, not a resumption. A backup
of a remote runs restic again on its mirror or mount; it does not sync the
mirror again. Unlock jobs do not do this, and neither does
`restic_delete_data`, which deletes nothing while another client holds a
lock (ADR 0011): it always runs a plain unlock before it deletes, after
the check of every lock below, and stops while a lock is left.

Plain unlock leaves the locks of live restic processes on other hosts
(they are refreshed, so never 30 minutes old) and those of the worker's
own user on its host, so the worker may run it on its own, with one
exception: **when another user made a lock on the worker's own host less
than 30 minutes before, the worker leaves every lock in place**
(`unverifiable`). restic cannot signal or open another user's process,
takes it for gone and would remove the live lock.

The exit_error names one lock, and unlock removes every lock restic calls
stale, so **the worker checks every lock of the repository** before it
unlocks: it lists them (`restic --no-lock list locks`) and reads each
(`restic --no-lock cat lock`). Its own host and user are what
`os.Hostname` and `user.Current` give, as for restic, and a lock time in
the future counts as recent. When it cannot tell, it leaves the locks in
place too: a listing or a read that fails, a lock it cannot parse, more
than 10 locks (a bound on the restic runs before the unlock), or no host
name of its own. Either way the job fails with REPOSITORY_LOCKED, and its
message says which lock or what kept the worker from checking. A lock
another user's restic takes between the check and the unlock is not seen:
the window is one restic command.

What the worker cannot see is a restic in another PID namespace under the
same host name (containers that share the host's name): its live lock
looks stale like a dead one, so workers and other restic clients of one
repository must not share a host name across PID namespaces; the user docs
say so.

**`--remove-all` stays a person's decision**, behind a warning, because
the cases it is for are the ones a worker cannot judge:

- **A worker gone silent while its restic still runs.** The controller
  gave its job up (WORKER_LOST, or the worker was removed, ADR 0013), but
  the lock is live: refreshed, on another host, never stale.
- **restic clients outside Syncr,** which Syncr knows nothing about.

Removing such a lock lets, for example, a prune delete data that a backup
is still writing.

### The lock's holder in the message

REPOSITORY_LOCKED's message is restic's description of the lock in one
line (`lockHolder`): "exclusive lock held by PID 4242 on nas-01 (user
root), created 2026-11-22 00:45:07 (2m5s ago), storage ID db1319a1", and
"; it is not stale, so the worker left it in place" when the unlock found
nothing to remove. When the worker left the locks in place without an
unlock, or the unlock failed, the clause says why instead (a failed job
reports no warnings), e.g. "; lock 9e41d07a was made on this worker's
machine by user ada less than 30 minutes ago, and the worker cannot
check that user's restic process, so the worker left the locks in
place". The time stays as restic printed it, in the time zone of the
machine that made the lock (restic prints the time its lock file
records); the controller does not know that zone. A description in
another form is kept as restic wrote it. The UI explains the code and
offers **Remove stale locks…** on the failed job's worker: a lock of a
process that is gone is stale at once only on the host that made it.

### INDEX_REPAIR_NEEDED

A new error code for a prune or a forget with prune whose exit_error is
exactly `Fatal: pack size does not match calculated size from index` and
whose output has `Run 'restic repair index'` as a line of its own. Only
that: never a match anywhere in a line (file names), and no other index
error, which stays EXECUTION_FAILED in restic's words. The message adds the
pack restic named and says to repair the index, then prune again. The UI
offers **Repair index…** there and on a check whose output suggests it
(`suggest_repair_index`).

A forget with prune that stops in the prune's plan (this error, or the
plan's other two, an incomplete index and missing pack files) has already
removed every snapshot it names: restic reaches the prune only then. Its
job fails, but keeps the forget's output and warnings
(`runner.Result.Kept`, `JobResult.output`), so its page lists what was
removed, as a job whose operation succeeded keeps its output when a hook
fails afterwards (ADR 0017). Other prune failures keep nothing: restic's
output does not show whether the forget was done.

A forget that could not remove every snapshot (exit code 3) fails too, and
keeps those it removed: restic tries each one and names every snapshot it
could not remove (`unable to remove snapshot/<id> from the repository`), so
the others are gone. Its prune does not run then.

### A tag rewrites IDs, and nothing follows them

A tag job's output pairs each old ID with its new one
(`ResticTagOutput.changes`), and its page links the new IDs. Nothing else
is rewritten: queued jobs, bookmarks and open pages keep the old ID, so a
queued restore of it fails NOT_FOUND and a queued forget or tag skips it.
Job definitions never change after they are created; their concurrency
keys, pages and notifications read them as the user asked. Following IDs
would also need a pair restic does not keep anywhere but in that one
output. The tag counts in the change mark, so the snapshot list is stale
and its next listing has the new IDs.

### Repository size: raw data through a heavy probe

`RefreshRepositoryStats` runs `restic --no-lock stats --mode=raw-data`
on a worker (the `restic_stats` probe) and stores the size, the
uncompressed size and the blob count on the repository, with the time and
the **change mark** read before the worker was asked (migration 00015).
The figures are stale when the repository's mark differs, the snapshot
cache's rule with no clocks compared. Every kind that may change what the
snapshots reference counts (`restic.MutatingKinds`: backup, retention,
forget, tag, prune, index repair, data deletion); an unlock, which removes
lock files only, does not.

- **A heavy probe** (ADR 0019): one at a time per worker, bounded by
  `probe.scan_timeout`. restic prints nothing before it is done, so there
  is **no partial answer**: at the soft deadline the worker stops it and
  answers TIMEOUT, which the controller words as a cold cache, to try on
  the worker that runs the repository's backups. A figure the user clicks
  for belongs in the request, like folder sizes.
- **Its label says what it is:** "Data in snapshots", deduplicated and
  compressed. It leaves out data waiting for a prune, index and snapshot
  files and pack overhead, so the backend holds more between prunes; the
  card and the docs say so. The dashboard's repository growth stays what
  backups wrote (ADR 0022).
- **Not the backend's listing.** The space the repository's files take
  could be measured by listing its folder (`measure_remote`), but that
  counts what a prune will delete and says nothing about the snapshots. It
  may come later as a second figure; the file browser's **Calculate sizes**
  on the folder shows it already.
- **An older measurement never replaces a newer one.** Two requests can
  overlap, and the one asked for first can answer last. The store keeps
  the stored measurement when it was asked for later and stored while
  this one ran (`stats_refreshed_at` after this one was asked and no
  later than the controller's time read once the store holds the
  repository's row lock); an older one is dropped, and its request
  returns the stored figures. A stored time after that is from a
  controller clock that has moved back since, and is replaced, as for
  the snapshot list (ADR 0011).
- **Measured on request only.** A refresh after every backup would read
  the whole index and every snapshot's tree on a worker every night, for a
  figure people look at now and then.
- **The uncompressed size is unknown for a repository of format version
  1** (no compression): restic reports none, and the UI shows none rather
  than 0 B.

## Consequences

- A lock left by a killed run no longer fails the next job; the job says
  that it removed one.
- A lock of a live run still fails jobs with REPOSITORY_LOCKED. The message
  names the holder, and removing that lock is a person's decision. So
  does a lock another user made on the worker's host less than 30 minutes
  before, live or not, even when the job met another lock, and a
  repository whose locks the worker cannot read; **Remove stale locks…**
  removes another user's lock (restic takes it for stale), so the dialog
  warns.
- A failed forget with prune whose prune stopped in its plan keeps the
  forget's output; any other failed job still reports none.
- The retry relies on exit code 11 meaning that nothing changed. A restic
  upgrade must check `cmd/restic/main.go` and `repository.newLock` again and
  record the outputs in `internal/worker/runner/restic/testdata` again
  (`lock_*.err`, `unlock.out`, `list_locks.out`, `cat_lock.out`,
  `*prune_size_mismatch*`, `repair_index.out`, `stats_raw*.out`,
  `tag.out`), and check when a lock is stale and `repository.PlanPrune`'s
  errors.
- Workers without `restic.day2` cannot run the four kinds or measure a
  repository; RunJob says so on the worker field, and the dialogs show
  them as outdated.
- A tagged snapshot's old ID is gone everywhere at once: open pages,
  bookmarks and queued jobs that name it lose it.
- The size is as fresh as the last measurement, and a repository whose
  index and trees cannot be read within `probe.scan_timeout` (at most
  90 s) on any worker cannot be measured.
- Syncr has no `repair snapshots` or `repair packs`: after an index
  repair that dropped damaged data, the rest needs restic itself.
- Migration 00015 adds nullable columns for the figures and their time,
  and the mark; its down script drops them.

## Alternatives considered

- **`restic --retry-lock`.** It waits for a lock to go away, but a stale
  lock never does: every job would wait out the duration and then fail.
- **Removing every lock after a while** (or `--remove-all` on a second
  failure). A live lock of a lost worker or of restic outside Syncr looks
  the same as a forgotten one; only a person knows.
- **Unlock as a probe or an API call.** It deletes files in the repository
  and must wait for the repository's other jobs; probes are read-only and
  ignore the key.
- **Following the new IDs** in queued jobs and the snapshot cache. It edits
  definitions after the fact, and the cache is refreshed anyway.
- **The size as a job,** without the scan limit: a figure would then sit in
  the job history and wait behind backups for its turn on the key.
