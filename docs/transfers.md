# Transfers

A transfer copies, syncs or moves files between two places: a folder of a
worker, or a folder of a [remote](remotes.md). rclone does the work on the
worker you choose. Start one under **Jobs, Run a job**, put it on a
[schedule](schedules.md), or start it from a selection in the
[file browser](browsing.md).

## Modes

| Mode | What it does |
|---|---|
| **Copy** | Copies new and changed files. Deletes nothing. |
| **Sync** | Makes the destination identical to the source: files that are only in the destination are deleted. |
| **Move** | Copies, then deletes the copied files from the source. |

To keep two folders in step in both directions, use a
[two-way sync](bisync.md). To keep old versions of your files, use a
[restic backup](restic.md): a sync repeats every mistake made in the
source.

**Dry run** reports what a job would do without changing anything. Try it
before the first sync into a folder that holds files.

## Safety checks of a sync

A sync deletes in the destination whatever the source does not have. When
something is wrong with the source, that can be everything. Two checks stand
in the way.

**An empty source.** Before a sync changes anything, the worker looks for a
file in the source, at any depth and with the job's filters applied. If there
is none while the destination has files, the job fails with *The source
folder is empty* and nothing is deleted. The mount point of a drive that is
not mounted looks exactly like an emptied folder, and so does a mistyped
path in a bucket.

- Only folders in the source count as empty, and so does a source whose
  every file the filters leave out.
- Files the filters protect in the destination do not count, because the
  sync would not delete them.
- A source that is a single file is never empty: the sync copies the file
  and deletes nothing.
- If the source cannot be listed, the worker tries again as often as the job
  retries (3 times by default), then the job fails and nothing is changed.
- If the source really may be empty, turn on **Allow an empty source**. The
  sync then empties the destination too.

**The delete limit.** Set **Delete limit** to the most files a run may
delete in the destination. A sync that wants to delete more fails with
*Safety check stopped the sync*, and the job says how many files it wanted
to delete.

- rclone copies first and deletes afterwards. By the time the limit stops
  it, the new and changed files are copied and as many files as the limit
  allows are deleted. A dry run with the limit changes nothing and reports
  the same number.
- There is no limit unless you set one. A good value is a little more than
  the folder normally loses between two runs.
- If the files should go, raise the limit, or run the job once without it.
- rclone counts every attempt to delete a file. When the destination refuses
  the deletions, the job fails with that reason instead: a higher limit does
  not help then.

Both need a worker of version 2.6 or later. An older one never looks for an
empty source; a job with a delete limit is refused for it, with a message
that asks you to upgrade the worker.

A backup of a worker's folders has the
[same check](restic.md#empty-folders-on-a-worker) for empty folders, and a
two-way sync has [its own checks](bisync.md#deletions-and-the-safety-checks).
