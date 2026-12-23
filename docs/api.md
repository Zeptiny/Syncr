# Scripting the API

Everything the UI does goes through the Connect API
([`proto/syncr/v1/`](../proto/syncr/v1/)). For scripts, create a personal API
token under **Settings, API tokens** (it acts as you, with your role) and
send it as a bearer token:

```sh
export SYNCR_TOKEN='syncr_pat_...'   # shown once when you create it
curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{}' http://127.0.0.1:8080/syncr.v1.WorkerAdminService/ListWorkers
# {"workers":[{"id":"01a1a7c0-...", "name":"nas", "mode":"WORKER_MODE_ACTIVE", "status":"WORKER_STATUS_ONLINE", ...}]}

curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"workerId":"<worker id>","definition":{"rcloneTransfer":{"mode":"RCLONE_TRANSFER_MODE_COPY",
       "source":{"path":"/srv/data/photos"},"destination":{"remoteId":"<remote id>","path":"photos"}}}}' \
  http://127.0.0.1:8080/syncr.v1.JobService/RunJob
# {"job":{"id":"01a1a7c0-...", "status":"JOB_STATUS_QUEUED", ...}}
```

The same token scrapes the controller's Prometheus metrics at
`GET /metrics` ([metrics](metrics.md)).

A definition may name hooks of the worker to run around the job
(`"hooks":{"before":["dump-db"],"after":["start-app"]}` next to the
operation; the lists are `before`, `onSuccess`, `onFailure` and `after`).
A worker's hooks are in `ListWorkers` under `info.hooks`, and how they went
in a job's `hookRuns` ([hooks](hooks.md)).

A [two-way sync](bisync.md) is the kind `rcloneBisync`, with two locations
and typed options (`RcloneBisyncOptions` in
[`link.proto`](../proto/syncr/v1/link.proto)):

```sh
curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"workerId":"<worker id>","definition":{"rcloneBisync":{
       "path1":{"path":"/home/ada/Shared"},"path2":{"remoteId":"<remote id>","path":"shared"},
       "options":{"maxDeletePercent":30,"filters":[{"action":"FILTER_ACTION_EXCLUDE","pattern":"*.tmp"}]}}}}' \
  http://127.0.0.1:8080/syncr.v1.JobService/RunJob
```

- `resync` and `force` (next to `path1` and `path2`) are **one-shot**: set
  them in `RunJob` for a single run (what the UI's **Resync now** and
  **Run once anyway** do). Schedules refuse them, with field errors on
  `definition.rclone_bisync.resync` and `.force`.
- A schedule of this kind must target a worker: `target.workerLabel` is
  refused with a field error on `target.worker_label`.
- The worker may fail it with three codes of its own in `error.code`:
  `JOB_ERROR_CODE_RESYNC_REQUIRED` (29: only a run with `resync` helps,
  after changed filters, an empty worker folder on the pair's first run, or
  a critical error that left no earlier state), `JOB_ERROR_CODE_SAFETY_ABORT`
  (30, what `force` overrides) and `JOB_ERROR_CODE_SIDE_UNAVAILABLE` (31).
  Other critical errors, after which the next run goes on from the pair's
  last good state, are `JOB_ERROR_CODE_EXECUTION_FAILED` with the cause to
  fix. A worker without the `rclone.bisync` feature (older than 2.1.0)
  fails it with `JOB_ERROR_CODE_WORKER_OUTDATED`.
- A successful run's `output.rcloneBisync` says whether it was a resync and
  why (`resyncReason`), and counts the conflicts (`conflicts`, with the
  first 20 in `conflictPaths`).

A [backup of a folder of a remote](restic.md#back-up-a-folder-of-a-remote)
is a `resticBackup` with `remoteSource` instead of `paths`
(`ResticRemoteSourceDefinition` in
[`api.proto`](../proto/syncr/v1/api.proto)):

```sh
curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"workerId":"<worker id>","definition":{"resticBackup":{"repositoryId":"<repository id>",
       "remoteSource":{"remoteId":"<remote id>","path":"Photos","method":"RESTIC_REMOTE_SOURCE_METHOD_MIRROR",
       "filters":[{"action":"FILTER_ACTION_EXCLUDE","pattern":".thumbnails/**"}]}}}}' \
  http://127.0.0.1:8080/syncr.v1.JobService/RunJob
```

- `method` is `RESTIC_REMOTE_SOURCE_METHOD_MIRROR` or `…_MOUNT`.
  `discardMirror`, `transfers` and `fastList` are for the mirror only;
  `allowEmpty` lets an empty folder pass. `excludes`, `oneFileSystem` and
  `useFsSnapshot` are refused with a remote source, and at most 31 tags of
  your own (Syncr adds `syncr-remote:<remote id>`).
- What a worker can do is in `ListWorkers` under `info.remoteSources`
  (`mirror`, `mount`, `mirrorReason`, `mountReason`; unset for a worker
  that never reported it). `RunJob` refuses a worker that cannot use the
  method, on `worker_id`; a job that reaches such a worker anyway fails
  with `JOB_ERROR_CODE_TOOL_UNAVAILABLE` and its reason. A worker without
  the `restic.remote_source` feature (older than 2.2.0) fails it with
  `JOB_ERROR_CODE_WORKER_OUTDATED`.
- A schedule of it must target a worker: `target.workerLabel` is refused
  with a field error on `target.worker_label`.
- A folder without a file that the filters keep, at any depth, fails with
  `JOB_ERROR_CODE_SOURCE_EMPTY` (32) unless `allowEmpty` is set; with it, a
  folder with nothing in it ends the job successfully with an empty
  `snapshotId` and a warning (restic makes no empty snapshot).
- With the mount method, a mount whose rclone ends during the backup fails
  the job with `JOB_ERROR_CODE_EXECUTION_FAILED`, even when restic saved
  an (incomplete) snapshot.
- Live progress (`WatchJob`) carries `phase`: `mirror` (rclone's
  counters) then `backup` (restic's, from zero again). Stored samples
  (`ListJobSamples`) have no phase. A successful run's
  `output.resticBackup.remoteSource` holds the mirror's counters.

The [file browser](browsing.md)'s scans are calls of their own. All of
them go through a worker and answer within the request:

| Call | What it does |
|---|---|
| `ProbeService/MeasureWorkerFolder` | folder sizes of a worker's folder (`workerId`, `path`) |
| `ProbeService/MeasureRemoteFolder` | folder sizes of a folder of one of your remotes (`remoteId`, `path`, optional `workerId`) |
| `ProbeService/GetRemoteUsage` | a remote's usage, as `rclone about` reports it |
| `ResticService/MeasureSnapshotFolder` | folder sizes of a snapshot's folder |
| `ResticService/FindInRepository` | `restic find` over all snapshots or some (`patterns`, `ignoreCase`, `snapshotIds`) |
| `ResticService/CompareSnapshots` | `restic diff` of two snapshots, optionally of one folder (`fromSnapshotId`, `toSnapshotId`, `path`) |

```sh
curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"repositoryId":"<repository id>","patterns":["*.pdf"],"ignoreCase":true}' \
  http://127.0.0.1:8080/syncr.v1.ResticService/FindInRepository
# {"matches":[{"snapshotId":"5f1c...","entry":{"name":"lease.pdf","path":"/srv/docs/lease.pdf",...}}],
#  "complete":true,"snapshotsSearched":12,"worker":{...}}
```

- The five scans accept POST only (opening a URL cannot start one), are
  bounded by `probe.scan_timeout` and run one at a time per worker: a
  second one gets `unavailable` ("already measuring or searching"); a
  worker whose probe slots are all taken answers `unavailable` ("busy
  with other requests"). The web UI keeps a search or comparison in its
  page's address, but opening such an address (a link, a reload) only
  fills in the form: the scan runs when you press **Search** or
  **Compare**, or when you come from a page of the app that started it.
- **A partial answer is a success.** `complete: false` means the scan
  stopped at its time limit (every number is a lower bound; a comparison
  then has no `stats`). `truncated: true` means a limit was reached:
  1,000 matches, 2,000 changes (the `stats` still cover every change), or
  more child folders than listed (`childrenTruncated`). A measurement's
  `unreadable` counts entries the worker could not read.
- Measurements list the child folders largest first. Search matches come
  newest snapshot first, with full snapshot IDs. Change paths are full
  snapshot paths; folders end in `/`.
- A remote on a worker's disk needs `workerId`; `GetRemoteUsage` then
  answers `usage.unsupported`, like a backend that cannot tell.

An [encrypted remote](encrypted-remotes.md) is a remote of type `crypt`
whose folder is a typed reference to another of your remotes, `wrapped`,
not an option:

```sh
curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"input":{"name":"Vault","backendType":"crypt","wrapped":{"remoteId":"<remote id>","path":"vault"},
       "secrets":{"password":"<password>","password2":"<salt>"}}}' \
  http://127.0.0.1:8080/syncr.v1.RemoteService/CreateRemote
```

- `ListBackends` describes it: the field `remote` has the kind
  `FIELD_KIND_WRAPPED` (it marks where `wrapped` goes in a form), fields
  with `fixed` cannot change after creation, and the capabilities
  `wrapper` and `noChecksum` are set. `UpdateRemote` refuses another value
  of a fixed option, any value of a fixed secret (even the stored one) and
  clearing one, with field errors on `options.<name>`, `secrets.<name>` and
  `clear_secrets[i]`.
- A remote lists the encrypted remotes stored in it in `wrappedBy`
  (unions in `usedByUnions`); `DeleteRemote` fails with
  `FAILED_PRECONDITION` while it has any.
- `RunJob` and schedules refuse checksum comparison on a side whose type
  has `noChecksum` (`definition.rclone_transfer.options.checksum`,
  `definition.rclone_bisync.options.compare[i]`). A worker without the
  `rclone.crypt` feature (older than 2.3.0) fails a job on an encrypted
  remote with `JOB_ERROR_CODE_WORKER_OUTDATED`.

The types `smb`, `ftp`, `azureblob` and `gcs` ([remotes](remotes.md)) are
ordinary descriptor types: `ListBackends` describes their fields, and `smb`
and `ftp` have the capability `noChecksum`. A union remote keeps no
checksums when one of its members' types has `noChecksum`; the remote
itself carries no capabilities, so read its `members` and their
`backendType`. Workers report each of these types as a feature
(`rclone.backend.smb`, `rclone.backend.ftp`, `rclone.backend.azureblob`,
`rclone.backend.gcs`, from 2.3.0); a job on one, also through a union
member or an encrypted remote, sent to a worker without it fails with
`JOB_ERROR_CODE_WORKER_OUTDATED`.

The type `drive` (Google Drive) works the same way with the feature
`rclone.backend.drive`, and its descriptor has `signIn`: the account
provider (`google`), the secret fields a sign-in fills (`client_id`,
`client_secret`, `token`), the field that picks the access (`scope`) and
whether this controller has an OAuth client configured (`available`). To
connect one from a script, call `StartRemoteSignIn` with the backend type
and the scope and open its `authorizationUrl` in a browser. When the
browser reaches the redirect URL, the controller finishes the sign-in
itself and the browser ends on `/oauth/done#state=…&grant=…`: the `grant`
in that fragment is the `oauthGrant`. When it cannot reach it, pass the
address the browser ends on (the redirect URL with `state` and `code`) to
`CompleteRemoteSignIn`, which returns the `oauthGrant`. Either way,
`CreateRemote` or `UpdateRemote` takes it in `RemoteInput.oauthGrant`
instead of the three secrets. A grant is valid
for 30 minutes, once, and only for the user who started the sign-in.
Setting the three secrets directly (a client of your own and a token
from `rclone authorize drive`) works too.

Copy and move from the browser are ordinary `RunJob` calls with an
`rcloneTransfer` definition whose `filters` select the items; restoring
selected items back to their place is a `resticRestore` with both
`subfolder` and `paths` (each path inside the subfolder), which needs a
worker with the `restic.restore_subfolder_paths` feature (2.1 or later;
older workers fail it with `JOB_ERROR_CODE_WORKER_OUTDATED`).

A location is a path on one of your remotes (`remoteId`, path relative to its
root) or, without `remoteId`, an absolute path on the worker inside its
`local_roots`. `JobService.WatchJob` streams status changes and live
progress (a Connect server stream; use a Connect or gRPC client rather than
plain `curl`). Calls with the browser's session cookie need the
`X-Syncr-CSRF: 1` header; bearer calls do not. API tokens cannot create or
delete tokens or change the password, and an admin's token cannot create
users or reset passwords: each of these needs a signed-in session.

## Schedule groups

[Groups](schedules.md#groups) are in `ScheduleService`, private to their
owner like schedules. A schedule's `groupId` (in `ScheduleInput` and
`Schedule`) is one of your groups, or empty for none; `MoveSchedules`
moves up to 500 schedules at once, all of them or none, without the
`version` an edit needs (each moved schedule's version changes):

```sh
curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"Photos"}' http://127.0.0.1:8080/syncr.v1.ScheduleService/CreateScheduleGroup
# {"group":{"id":"019a...","name":"Photos",...}}

curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"scheduleIds":["<schedule id>","<schedule id>"],"groupId":"<group id>"}' \
  http://127.0.0.1:8080/syncr.v1.ScheduleService/MoveSchedules
```

An empty `groupId` moves the schedules out of their group.
`DeleteScheduleGroup` keeps the group's schedules, in no group.

`UpdateSchedule` replaces the whole `ScheduleInput`, `groupId` included,
so a script written before groups existed, which sends no `groupId`,
takes the schedule out of its group. Send back the `groupId` that
`GetSchedule` returns, with the schedule's other settings.

## Restic maintenance and copies

[Repository maintenance](restic.md#repository-maintenance) and
[copies](restic.md#copy-snapshots-to-a-second-repository) are job kinds
for `RunJob`, and a repository's size is a call of `ResticService`. They
need workers of 2.5.0 or later, which report the link features
`restic.day2` (the maintenance jobs and repository sizes) and
`restic.copy` (copies and copied chunker parameters) in `ListWorkers`
under `info.features`.

For every kind, `RunJob` refuses a worker whose latest report lacks a
feature the kind needs, with a field error on `worker_id`
(`worker "nas" must be upgraded to run unlock jobs`). A worker that has
not reported yet passes, and a job that reaches an older worker anyway
fails with `JOB_ERROR_CODE_WORKER_OUTDATED`.

### Maintenance jobs

| Kind (definition key) | Fields | What it runs |
|---|---|---|
| `restic_unlock` (`resticUnlock`) | `repositoryId`, `removeAll` | `restic unlock`, which removes the locks restic calls stale; with `removeAll`, every lock ([locks](restic.md#locks)) |
| `restic_repair_index` (`resticRepairIndex`) | `repositoryId`, `readAllPacks` | `restic repair index`, from every pack file with `readAllPacks` ([repair the index](restic.md#repair-the-index)) |
| `restic_forget_snapshots` (`resticForgetSnapshots`) | `repositoryId`, `snapshotIds`, `prune`, `dryRun` | `restic forget` of the snapshots named, whatever the retention policies say ([forget or tag a snapshot](restic.md#forget-or-tag-a-snapshot)) |
| `restic_tag` (`resticTag`) | `repositoryId`, `snapshotIds`, `addTags`, `removeTags` | `restic tag` with `--add` and `--remove` on the snapshots named ([snapshot tags](restic.md#snapshot-tags)) |

```sh
curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"workerId":"<worker id>","definition":{"resticForgetSnapshots":{"repositoryId":"<repository id>",
       "snapshotIds":["<full snapshot id>","<full snapshot id>"],"prune":true}}}' \
  http://127.0.0.1:8080/syncr.v1.JobService/RunJob
```

- They run by hand only: schedules refuse them, with a field error on the
  kind (`definition.restic_unlock`, `definition.restic_tag`, …).
- `snapshotIds` are 1 to 100 full IDs (64 lowercase hex digits, each
  once), as `ListSnapshots` returns them; short IDs are refused. A
  snapshot that is gone when the job runs is skipped with a warning
  (`warnings`); when none is left, the job fails with
  `JOB_ERROR_CODE_NOT_FOUND`. One that restic cannot read fails the job; a
  tag job then keeps the changes it made before as its `output`.
- A tag job names at least one tag to add or remove, at most 32 of each
  and never the same one in both lists; it cannot replace a snapshot's
  tags as a whole. Tags that start with `syncr-remote:` are refused, on
  `definition.restic_tag.add_tags[i]` and `.remove_tags[i]`: Syncr manages
  them ([snapshots of a remote](restic.md#snapshots-of-a-remote)).
- restic gives every snapshot that a tag job changes a new ID.
  `output.resticTag` counts them (`changedSnapshots`) and pairs each
  `oldSnapshotId` with its `newSnapshotId` in `changes`. Nothing else
  follows the new IDs: a job queued with an old one does not find its
  snapshot.
- The other outputs: `output.resticUnlock` has `removedLocks` and
  `remainingLocks`, `output.resticRepairIndex` has `readAllPacks`, and
  `output.resticForgetSnapshots` has `removedSnapshotIds` (with `dryRun`,
  the snapshots it would remove).
- A prune (`resticPrune`), or a forget with prune (`resticForget` or
  `resticForgetSnapshots`), that stops at a pack file whose size differs
  from the index's fails with `JOB_ERROR_CODE_INDEX_REPAIR_NEEDED` (33),
  before it deleted anything. Run `resticRepairIndex`, then prune again. A
  forget's snapshots are gone by then: its `output` lists them although
  the job failed.
- A job that finds its repository locked removes stale locks itself and,
  if it removed one, runs once more with a warning (unlock and data
  deletion jobs do not); `removeAll` is never automatic. A job that still
  fails with `JOB_ERROR_CODE_REPOSITORY_LOCKED` names the lock's holder in
  `error.message` ([locks](restic.md#locks)).

### Copies

A copy is the kind `restic_copy` (`resticCopy`, `ResticCopyDefinition` in
[`api.proto`](../proto/syncr/v1/api.proto)). It copies snapshots from
`sourceRepositoryId` into `destinationRepositoryId`, two different
repositories of yours. Here a new repository gets the source's chunker
parameters, then the snapshots of one host are copied into it:

```sh
curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"input":{"name":"Offsite B2","remoteId":"<remote id>","path":"restic/documents","password":"<password>",
       "mode":"REPOSITORY_CREATE_MODE_INIT","copyChunkerParamsFromRepositoryId":"<source repository id>"}}' \
  http://127.0.0.1:8080/syncr.v1.ResticService/CreateRepository
# {"repository":{"id":"019b...","name":"Offsite B2",...},"worker":{...}}

curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"workerId":"<worker id>","definition":{"resticCopy":{"sourceRepositoryId":"<source repository id>",
       "destinationRepositoryId":"<destination repository id>","host":"nas-01"}}}' \
  http://127.0.0.1:8080/syncr.v1.JobService/RunJob
# {"job":{"id":"019b...","kind":"restic_copy","status":"JOB_STATUS_QUEUED",
#  "repository":{"id":"019b...","name":"Offsite B2"},"sourceRepository":{"id":"0199...","name":"NAS documents"},...}}
```

- **Which snapshots:** without filters, every snapshot of the source.
  `tags` (any of them, at most 32), `host` and `paths` (the snapshots that
  include every one, at most 100, as the snapshots list them) narrow it.
  Or `snapshotIds`, up to 100 full IDs, for one run: never with the
  filters (field errors on `definition.restic_copy.tags`, `.host` and
  `.paths`), and schedules refuse them
  (`definition.restic_copy.snapshot_ids`). Otherwise a copy can be
  scheduled. Each run copies what the destination has no copy of yet
  ([which snapshots are copied](restic.md#which-snapshots-are-copied)).
- **Two repositories:** a copy job's or schedule's `repository` is the
  destination and `sourceRepository` the source (unset for other kinds).
  The `repositoryId` filter of `ListJobs` and `ListSchedules`, and a
  repository's `stats.scheduleCount`, match either side. A copy holds
  both repositories: other jobs on either wait for it
  ([the first copy](restic.md#the-first-copy)). While either one's data is
  being deleted, `RunJob` refuses a copy with `failed_precondition`, and
  its copy schedules are paused.
- **The result:** `output.resticCopy` has `copiedCount`, `skippedCount`
  (snapshots the destination held a copy of already) and `copied`, which
  pairs each copy's `sourceSnapshotId` with its `snapshotId` in the
  destination (the first 1,000). A copy that fails or is cancelled after
  it saved snapshots keeps them, and its `output` lists them. Live
  progress is the elapsed time only. Only the destination's snapshot list
  and size go out of date (`snapshotsStale`, `statsStale`), and its
  `stats.lastBackup` is never a copy.
- **Errors:** with `JOB_ERROR_CODE_REPOSITORY_LOCKED`, the message says
  which repository holds the lock (`source repository:`,
  `destination repository:`, or `source or destination repository:` when
  the worker could not tell;
  [locks during a copy](restic.md#locks-during-a-copy)).
  `JOB_ERROR_CODE_WRONG_PASSWORD` can be either repository's: restic does
  not say which.
- **Chunker parameters:** `copyChunkerParamsFromRepositoryId` is for
  `REPOSITORY_CREATE_MODE_INIT` only: another of your repositories, whose
  data is not being deleted. They cannot be changed later
  ([set up a copy](restic.md#set-up-a-copy)). It needs a worker with
  `restic.copy`: the controller picks one, and an older worker you choose
  fails the call with `failed_precondition`. A field error on
  `copy_chunker_params_from_repository_id` refuses it with
  `REPOSITORY_CREATE_MODE_CONNECT`, for a repository that is not yours or
  whose data is being deleted, and when that repository's stored password
  does not open it. When that repository is on a worker's disk,
  `workerId` is required.

### Repository size

`ResticService/RefreshRepositoryStats` (`repositoryId`, optional
`workerId`) measures a repository through a worker
(`restic stats --mode=raw-data`) and stores the figures with it. It
answers with the repository and the worker:

```sh
curl -sS -H "Authorization: Bearer $SYNCR_TOKEN" -H 'Content-Type: application/json' \
  -d '{"repositoryId":"<repository id>"}' \
  http://127.0.0.1:8080/syncr.v1.ResticService/RefreshRepositoryStats
# {"repository":{"id":"0199...","name":"NAS documents",...,"stats":{...,"rawSizeBytes":"41231686041",
#  "uncompressedSizeBytes":"58934067200","blobCount":"812734","statsRefreshedAt":"2026-12-13T09:12:44Z"}},
#  "worker":{...}}
```

`GetRepository` and `ListRepositories` return the stored figures in each
repository's `stats`:

| Field | What it is |
|---|---|
| `rawSizeBytes` | what the snapshots take in the repository, deduplicated and compressed (**Data in snapshots** in the UI); unset until the first measurement |
| `uncompressedSizeBytes` | the same data before compression; `0` for a repository of format version 1 (`formatVersion`), which has no compression |
| `blobCount` | the number of blobs |
| `statsRefreshedAt` | when the stored measurement was asked for |
| `statsStale` | it was never measured, or a job that may have changed the repository ended since |

- The three counts are 64-bit numbers, which Connect's JSON writes as
  strings.
- It is a heavy scan like the file browser's in the table above: POST
  only, bounded by `probe.scan_timeout`, and one at a time per worker with
  them (`unavailable`, "already measuring or searching"). Unlike them it
  has no partial answer: when restic does not finish in time, it fails
  with `unavailable` and nothing is stored. The first measurement through
  a worker that has not used the repository is the slowest: choose the
  worker that runs its backups.
- Nothing measures it on its own. `statsStale` turns true when a job that
  may have changed the repository ends, however it ended: a backup,
  retention, prune, forget, tag, index repair, data deletion or a copy
  into it (not an unlock, nor a copy from it).
- A measurement asked for later wins: an earlier one that ends last is
  dropped, and its call answers with the stored figures.
- It is not the space the repository takes on the backend
  ([repository size](restic.md#repository-size)):
  `ProbeService/MeasureRemoteFolder` on the repository's `remoteId` and
  `path` measures that.
- It needs a worker with `restic.day2`: the controller picks one, and an
  older worker you choose fails the call with `failed_precondition`.
