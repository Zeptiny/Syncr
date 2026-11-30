# ADR 0026: Copying snapshots between restic repositories

- Status: accepted (unreleased until v2.5.0)
- Date: 2026-11-30

## Context

A repository on one storage is lost with it. The 3-2-1 rule (three copies,
on two kinds of storage, one of them off site) asks for a second
repository, and Syncr could fill one only by running every backup twice:
twice the reading on the worker (a backup of a remote mirrors or mounts it
twice, ADR 0020), and two sets of snapshots that differ in their times and
content.

What Syncr already had, and what shaped the design:

- **Every restic job holds its repository's concurrency key** (ADR 0013),
  first in first out; restic's own locks remain the safety net for what
  the key does not cover (a lost worker's restic, restic outside Syncr).
- **A definition carries repository IDs,** and the password is resolved
  into the spec at dispatch (ADR 0011). A job and a schedule referred to
  one repository (`repository_id`), which the repository's pages, its
  schedule count and its deletion read.
- **The snapshot cache and the repository size are stale** when the
  repository's change mark differs (ADR 0011, ADR 0025).
- **The job that meets a stale lock removes it** and runs restic again,
  once (ADR 0025).
- **Every user may run jobs on every worker** (ADR 0006).

And what the pinned restic 0.19.1 does:

- `restic copy --from-repo` copies snapshots from the source into the
  repository of `--repo`, with the source's password in
  `RESTIC_FROM_PASSWORD`. It takes a read lock on the source, then an
  append lock on the destination: neither is exclusive, so a backup into
  either may run beside it; a prune, a check or an index repair may not.
  A conflicting lock in either exits with 11, and its message describes
  the lock, not the repository. A wrong password of either exits with 12,
  in the same words.
- **Each repository has its own keys,** so restic copies blob by blob: it
  reads every blob that the destination's index lacks from the source's
  pack files (decrypting it) and saves it in the destination (encrypting
  it again). Blob IDs are hashes of the plaintext, so copied data
  deduplicates within the destination. Where files are cut into chunks
  depends on the chunker polynomial, which `restic init` draws for each
  repository: a backup straight into the destination cuts the same files
  elsewhere, and its data does not deduplicate with the copied data,
  unless the destination was created with `init --from-repo
  --copy-chunker-params`. The parameters cannot be changed after init.
- **It skips a source snapshot that the destination holds a copy of:** a
  snapshot whose original ID (a copy records it) is the source snapshot's,
  with the same time, tree, host, user, paths, excludes and tags. It lists
  the destination's snapshots with the same `--tag`, `--host` and `--path`
  filters as the source's. `restic tag` keeps a snapshot's original ID but
  changes its tags (ADR 0025), so a snapshot retagged on either side is no
  longer skipped.
- **It has no JSON output.** It prints `snapshot <new> saved, copied from
  source snapshot <source>` and, with `--verbose`, `skipping source
  snapshot <source>, was already copied to snapshot <copy>`, with IDs
  shortened to 8 hex digits, and a "packs copied" progress bar per
  snapshot, with no total over the snapshots. A named snapshot it does not
  find is `Ignoring "<id>"` on standard error. It saves the snapshots of a
  batch once their data is in the destination, so a snapshot it said it
  saved is complete even when it fails afterwards.

## Decision

### A job kind, `restic_copy`

`restic_copy` (`internal/jobkind/restic_day2.go`) copies from
`source_repository_id` into `destination_repository_id`, two of the
owner's repositories, with the optional filters `tags`, `host` and
`paths`, or up to 100 full `snapshot_ids`:

- **restic copy, not a copy of the repository's files.** An rclone sync of
  the repository's folder gives a mirror: the same keys and password, and
  whatever goes wrong in the first repository (a mistaken forget, a
  damaged pack, files deleted by ransomware, a prune half done) arrives in
  the second at its next run. restic copy reads what it copies through
  restic's checks, writes a repository of its own, under its own password,
  with a retention of its own.
- **A job, not a backup twice or a probe.** It moves data for hours, so it
  gets what a backup gets: a page, the job list, notifications, a time
  limit, **Cancel**, hooks and schedules.
- **Schedulable,** to keep the second repository current; `snapshot_ids`
  are one-shot (`jobkind.OneShot`), like the maintenance kinds' IDs. Chosen
  snapshots come without filters (the kind and the worker refuse both):
  restic copies named snapshots whatever the filters say, but would look
  for their copies only among the destination's snapshots that match
  them, and copy some again.
- **Two records of one restic repository** (the same restic ID, connected
  twice) are refused when the spec is built: restic would copy a
  repository into itself.
- It needs a new link feature, **`restic.copy`**, besides `restic.v2`, and
  RunJob refuses a worker whose stored Hello lacks it (ADR 0025).
- **A second reference, `Refs.SourceRepositoryID`:** jobs and schedules
  store `source_repository_id` beside `repository_id`, which is the
  destination, the repository the copy changes (migration 00016). The
  job filter by repository, a repository's schedule count and its deletion
  match either column, so both repositories' pages list the copies; the
  source's remote counts among the job's remotes and its name in the
  search text. `jobkind.LocateRepositories` builds one spec with both
  repositories on remotes whose aliases do not clash, a remote the two
  share defined once.

### Both repositories' keys

A copy holds the concurrency keys of both repositories. restic would let
it run beside backups into either, but:

- **One rule for every restic job:** a job holds the key of each
  repository it locks. Syncr's jobs then never meet each other's locks, so
  an exit 11 still means a lock of restic outside Syncr or of a lost
  worker, and the stale-lock retry of ADR 0025 stays sound. A copy never
  runs beside a prune or a forget of its source (which could delete what
  it reads), a check of either, or the deletion of either's data.
- **The cost:** every job of both repositories waits for a copy. Later
  copies are short, but the first moves the whole repository, for hours or
  days, and the source's backups run late meanwhile. The editor and the
  docs say so, and to start the first copy by hand. A shared mode for keys
  (readers beside readers) would change the dispatcher's first in, first
  out rule (ADR 0013) for every kind, and was left out.

### The worker carries the traffic

Re-encryption means that everything a copy moves is downloaded from the
source and uploaded to the destination by the worker: egress from a cloud
source, and a home line's upload. Syncr does not know where storage is,
so the user chooses the worker: the editor says to choose one near the
source, and **Copy to…** on chosen snapshots proposes the online worker
whose host name is theirs (it made them, so it is near the source).
Schedules may target a label: a copy keeps no state on the worker.

### Output read from text

The worker runs `restic --verbose copy` and reads two whole lines of its
standard output, `copySaved` and `copySkipped`, counting each pair of a
source snapshot and its copy once: an exact repeat counts once, and two
source snapshots that share a short ID count twice. restic prints paths, hosts and user names only in a
snapshot's description, another line, but as they are: a line break in
one (a snapshot made outside Syncr) can start a line that looks like
those two. Such a line changes only the counts and pairs of that copy,
from the owner's own source; no line of copy's standard output is read as
a JSON message, so none can stand for restic's exit error. `ResticCopyOutput` holds the first 1,000 pairs of a source
snapshot and its copy, by their short IDs (restic prints no others, and
the snapshot browser accepts them), and both counts. Named snapshots that restic did not find are
warnings; none found at all is NOT_FOUND. A copy that fails after it saved
snapshots keeps its output (`runner.Result.Kept`), as a forget does whose
prune stopped (ADR 0025). The recorded outputs are
`runner/restic/testdata/copy.out`, `copy_skipped.out` and
`copy_missing.err`.

Progress is the elapsed time only: a bar per snapshot, without a total,
would show a copy of 50 snapshots as done 50 times.

### The skip rule and the retention trap

Syncr keeps restic's rule and adds nothing to it. Its consequences are
explained rather than worked around:

- A snapshot retagged on either side is copied again.
- **A destination that keeps less than the source gets back what its
  retention forgot,** at every copy, downloaded and uploaded again, and
  forgotten again at its next retention. Syncr does not compare the two
  sides' policies: a repository may have several retention schedules, one
  run by hand, or one outside Syncr. The editor and the docs say to keep
  at least as much in the destination, or to filter.

### Chunker parameters at init only

Creating a repository (`RepositoryCreateMode.INIT`) takes
`copy_chunker_params_from_repository_id`: another live repository of the
owner, not being deleted. The `restic_init` probe carries it as
`ProbeResticInit.from_repository` and runs `restic init --from-repo
--copy-chunker-params`. It needs `restic.copy`: an older worker would
ignore the field and create a repository with parameters of its own, which
nothing could fix later. Connecting is not offered it: restic cannot change
the parameters of an existing repository. A wrong password at that init can
only be the other repository's (the new one has no key yet), so it is a
field error on that field, and a repository on a worker's disk needs that
worker chosen.

### Two passwords

`RESTIC_FROM_PASSWORD` is set only for a command with a second
repository, a copy or an init from another, and the worker's environment
never passes it through (`proc`). Both passwords are scrubbed from output
and errors, here and on the controller. A wrong password (exit 12) says
that it is the source's or the destination's: restic does not tell.

### Stale locks in two repositories

restic's exit 11 of a copy does not say which repository holds the lock.
The worker lists the locks of each (`restic --no-lock list locks`, the
source first, as restic locks it first), finds the lock's storage ID,
starts the message with `source repository:` or `destination repository:`
(`source or destination repository:` when neither lists it), and removes
stale locks from that repository only, or from both when it cannot tell.
The rest of ADR 0025 holds, for each repository it would unlock: every
lock of it is read first, and the worker leaves the locks of both in
place when another user made one of them on its host less than 30
minutes before, or when it cannot tell (the reason names the source or
the destination); one retry. So unlocking both is as safe as unlocking
one. The UI reads the prefix and offers **Remove stale locks from
*name*…** for that repository, or for each.

### Deletion, schedules and the change mark

- **Deleting the data of either** pauses the schedules of copies from it
  and into it (`ReasonRepositoryDeleting`), and new copies are refused: a
  deleting repository is never a source, and a destination only of its own
  deletion job. Copies already queued run first, under the keys. Forgetting
  either fails a queued copy with REPOSITORY_UNAVAILABLE at dispatch and
  pauses its schedules at their next run, as for any repository.
- **The change mark of the destination only.** `restic_copy` is in
  `restic.MutatingKinds`, which count on the job's `RepositoryID`: the
  destination's snapshot cache and size are stale after a copy, however it
  ended (a failed copy may have saved snapshots). The source is only read,
  so its cache stays fresh.
- **A copy is not a backup:** `RepoStats.LastBackup` and the dashboard's
  repository growth (ADR 0022) read backups only, so a copy destination
  shows no last backup and no growth.

## Consequences

- A second repository is one schedule away, with retention, checks and
  restores of its own, and copies of backups of a remote keep their
  `syncr-remote:` tag, so the destination shows them as such.
- A first copy can hold both repositories for days; the source's backups
  wait.
- Every byte copied crosses the worker twice; the worker is the user's
  choice.
- A destination that keeps less than its source pays for the difference at
  every copy, and nothing in Syncr warns but the editor and the docs.
- The output depends on two lines of restic's text. A restic upgrade must
  check `cmd_copy.go`'s messages, its locks and its skip rule
  (`similarSnapshots`) again and record `copy.out`, `copy_skipped.out`,
  `copy_missing.err` and `list_locks.out` again.
- Workers without `restic.copy` cannot copy or create a repository with
  another's chunker parameters; RunJob and the forms say so.
- Migration 00016 adds the nullable `source_repository_id` to jobs and
  schedules, with partial indexes. Its down script deletes the copy jobs
  and schedules, which cannot be represented without it.

## Left out

- **Progress** beyond the elapsed time (above).
- **Running a copy when a backup ends** (schedule chaining). It is a
  scheduler feature with questions of its own (cycles, a paused or deleted
  schedule before it, run now, overlap, missed runs) and needs its own ADR.
  Until then a copy scheduled after the backups waits for them under the
  source's key.
- **A shared key** for jobs that only read a repository (above).
- **Copies between users,** or into a repository Syncr does not know: both
  repositories are the owner's.

## Alternatives considered

- **rclone sync of the repository's folder.** Fast and simple, but a
  mirror, not a second backup (above), and both repositories share their
  password.
- **Backing up twice,** into two repositories. Twice the reading of the
  sources, snapshots that differ, and no copy of the snapshots already
  made.
- **Holding the destination's key only.** Backups into the source would
  run beside a copy, but a prune or a forget of the source could too, and
  exit 11 would also come from Syncr's own jobs.
- **Remembering in Syncr what was copied,** to skip it whatever its tags,
  or to stop the retention trap. restic already records a copy's original
  in the destination, and Syncr's record would go wrong as soon as
  something changes either repository outside it.
