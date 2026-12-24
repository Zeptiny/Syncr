# ADR 0028: Failures that look like success

- Status: accepted (unreleased until v2.6.0)
- Date: 2026-12-24

## Context

Three kinds of jobs could lose data, or leave it out, and still end
`succeeded`:

- **A one-way sync from an empty source.** `rclone sync` makes the
  destination identical to the source, so a source without files deletes
  every file in the destination, exits 0 and warns about nothing. A drive
  that is not mounted leaves an empty mount point, which looks the same.
- **A backup of empty worker folders.** restic saves them without an error.
  Once retention runs, `--keep-last=3` and three such snapshots remove every
  real one.
- **A backup that could not read some files.** restic saves an incomplete
  snapshot and exits with 3. The job succeeds with warnings (the snapshot
  exists and is worth keeping), which only the job's own page showed. The
  default notification events did not cover it.

Two-way sync (ADR 0018) and backups of a remote (ADR 0020) already refuse
an empty side or source.

What the pinned rclone 1.76.1 does with `--max-delete=N` on a sync (tried
with 10 extra files and a limit of 3):

- It copies first, then deletes (`--delete-after`, the default), up to N
  files. Each further file is an error line with the message `Got fatal
  error on delete: --max-delete threshold reached` and the file as its
  `object`.
- Then `Cancelling sync due to fatal error: failed to delete 7 files`, no
  retry, and **exit code 7**, which it uses for other fatal errors too. A
  dry run does the same.
- The limit is a number of files. There is no percentage for a sync, unlike
  for bisync.
- It counts a deletion **before** it tries it, and does not reset the count
  when it repeats the run. Three files that cannot be deleted meet a limit
  of five at the second try, with nothing deleted.

And two differences between `rclone sync` and the `rclone lsf` that looks at
its sides first: `sync` repeats a failed run (`--retries`, 3 by default) and
`lsf` does not, and `sync` takes a single file as its source, whatever the
filters say (it copies the file and deletes nothing), while `lsf` refuses one
when there are filters (`can't limit to single files when using filters: `).

## Decision

**A sync looks at its source first.** Unless `allow_empty_source` is set,
the worker lists the source (`rclone lsf -R --files-only` with the job's
filters file) and stops rclone at the first file. Without one it lists the
destination the same way. Files there: the job fails with `SOURCE_EMPTY`
before anything is changed. None, or no such folder: there is nothing to
lose, and the sync runs. A listing that fails with a general or temporary
error (exit codes 1 and 5) is tried as often as the sync would be, with the
job's low-level retries. After that the job fails, since rclone might find
the side empty a moment later. A source that is a file counts as one that
holds a file. Copies and moves delete nothing in the destination and are not
checked.

**A delete limit is optional.** `max_delete` becomes `--max-delete`. The
worker recognizes the limit by the exact message of the log line, never by
its text anywhere in a line (file names), and fails with `SAFETY_ABORT`,
naming how many files the sync wanted to delete. Once a deletion failed
(`Couldn't delete: ...`), rclone's count means nothing, so the job fails with
`EXECUTION_FAILED` and that reason instead. A worker that does not know
the field would delete without a limit, so a definition with one needs the
link feature `rclone.max_delete`. `allow_empty_source` needs none: an older
worker never refuses an empty source.

**A backup looks at its folders first.** Unless `allow_empty` is set, the
worker walks the claimed paths before restic starts
(`localfs.Policy.HoldsFile`), each up to the first entry that is not a
folder. When none holds one, the job fails with `SOURCE_EMPTY`; a path that
does not exist holds none (when all of them are missing, restic refuses by
itself). When only some do not, the backup runs and a warning names them: a
folder for uploads may well be empty next to one that never is. What the worker cannot look
into counts as holding files. The user's exclude patterns are restic's to
apply, so a snapshot that ends up without files gets a warning instead.

**Warnings are an event.** A job that succeeded with warnings raises
`warning`, then `succeeded` (`domain.EventsForJob`), and each contact is
notified once, of the first of them it chose. Contacts that chose only
`succeeded` keep getting exactly that. `warning` is in the default events of
a new link. Migration 00019 adds it wherever `failed` was chosen: nobody
could choose it before, and who wants to hear of failures wants to hear of a
backup that leaves files out every night. The job list, the schedule list
and the dashboard mark such jobs.

## Alternatives

- **A percentage for the delete limit,** as for two-way sync. It needs the
  number of files in the destination, so a full listing before every sync,
  or a dry run. The empty-source check covers the worst case for the price
  of one short listing.
- **A default delete limit.** Any number is wrong for someone, and a sync
  that stops half-way every night is a new kind of silent failure.
- **Failing a backup that could not read everything.** The snapshot exists,
  and on many machines a few files are always locked. A failed job would
  also hide the ones that saved nothing.
- **Letting restic find empty folders** with `--dry-run`. It reads every
  changed file for that.

## Consequences

- An existing sync or backup whose source is empty on purpose fails after
  the worker's upgrade until the option is turned on.
- A sync runs one or two more short listings. On a source with many folders
  and no files, the listing is as long as the sync's own.
- The check and the sync list the source at different moments. A drive that
  is unmounted in between is not caught; the delete limit helps there.
- A sync that meets its limit has deleted as many files as the limit allows.
- Re-check the messages above on an rclone bump
  (`TestIntegrationSyncGuards`, `TestIntegrationSyncRetriesItsCheck`).
