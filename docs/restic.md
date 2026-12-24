# Restic backups

Syncr runs [restic](https://restic.net/) on your workers: you keep
**repositories** in Syncr, back folders up into them by hand or on a
schedule, apply retention, check them, browse their snapshots, restore
from them and copy them into a second repository. The worker runs the pinned restic (0.20.0) and reaches the
storage through rclone, with the remotes you already store in Syncr.

Design records: [repositories](adr/0011-restic-repositories.md),
[worker probes](adr/0012-worker-probes.md),
[concurrency keys](adr/0013-concurrency-keys.md),
[browser operations](adr/0019-browser-operations.md),
[backing up a remote](adr/0020-backing-up-a-remote.md),
[repository maintenance](adr/0025-restic-maintenance.md),
[copying snapshots](adr/0026-restic-copy.md).

## Repositories

A repository is a path on one of your remotes plus a password. Add one
under **Repositories, Add repository**:

- **Create a new one** runs `restic init` at that path. The password needs
  at least 8 characters.
- **Connect to an existing one** reads the repository that is already
  there. It needs that repository's password.

Either way a worker does it before anything is stored, so a repository in
the list is one Syncr has seen. What the worker finds is shown next to the
field it concerns: a wrong password, no repository at the path, or a
repository that already exists where you asked for a new one.

- **The password is write-only.** It is encrypted at rest with
  `secrets.key`, never shown again, and sent only to the worker that runs a
  job or lists snapshots. **Keep it somewhere safe yourself:** without it
  the backups cannot be read, by Syncr or anyone else.
- **Repositories belong to their owner,** like remotes: other users and
  administrators do not see them.
- **The location does not change.** To move a repository, connect it again
  at its new place. The name, the description and the stored password can
  be changed; a new password must open the repository.
- A repository on a **local folder of a worker** exists on that worker
  only: choose the worker when you create it, and run its jobs there.
- Any remote type can hold a repository except a union and an
  [encrypted remote](encrypted-remotes.md#limits): restic encrypts the
  repository already. Put it on the remote the encrypted remote stores its
  data in instead.
- A remote that holds a repository cannot be deleted. Delete or forget the
  repository first.
- Repositories on one remote cannot be nested: a new repository's folder
  may not lie inside another repository's folder, or hold one. A
  repository at the remote's root is the only one on that remote.

## Jobs

Under **Jobs, Run a job** (or a repository's buttons), and under
**Schedules**:

| Job | What it does |
|---|---|
| **Backup** | Saves folders of the worker (inside its `local_roots`) as a snapshot. Options: exclude patterns, tags, a host name, skip cache folders, stay on one file system, skip files above a size, dry run. Or saves a folder of one of your remotes ([below](#back-up-a-folder-of-a-remote)). |
| **Retention** | `restic forget` with a policy: keep the last N, or N hourly, daily, weekly, monthly, yearly snapshots, snapshots with certain tags, or everything within a period such as `1y6m`. With **prune**, the data no snapshot needs any more is removed too. When no snapshot matches (a new repository, a tag nothing has yet), the job succeeds and removes nothing. |
| **Prune** | Removes unneeded data without changing which snapshots exist. |
| **Check** | Verifies the repository's structure, and reads back a share of the data (0 to 100 %). |
| **Copy snapshots** | Copies the snapshots of the repository into another of yours (`restic copy`), skipping those the other holds a copy of already: a second copy off site ([below](#copy-snapshots-to-a-second-repository)). Options: only snapshots with certain tags, of a host or of certain paths. |
| **Restore** | Writes a snapshot, one of its folders or selected items into a folder of the worker. Started by hand only. |

The repository's page and its snapshots start four more, by hand only:
**Unlock** and **Repair index** ([repository maintenance](#repository-maintenance)),
**Forget snapshots** and **Tag snapshots**
([forget or tag a snapshot](#forget-or-tag-a-snapshot)). They are not
under **Run a job** and cannot be scheduled.

**Jobs on one repository run one at a time,** oldest first, whichever
worker they are on; a copy counts on both of its repositories. A job that waits shows *Waiting for repository* and
links to the job ahead of it. A job stuck on an offline worker holds up the
ones behind it until it times out (15 minutes) or you cancel it; a job that
hangs while running holds the repository until you cancel it.

A backup's job page shows the snapshot it wrote, how many files were new,
changed and unmodified, and how much data was added. Notifications carry
the same details.

### Empty folders on a worker

A backup fails with *The source folder is empty* (`source_empty`) when none
of its folders holds a file, at any depth. The mount point of a drive that
is not mounted looks the same as an emptied folder: restic would save it
without an error, and a few such snapshots push the real ones out of
retention. The worker looks before it starts restic, so no snapshot is
made.

- **When only some of the folders are empty,** the backup runs, and the job
  has a warning that names them.
- **When your exclude patterns leave out every file,** the backup makes a
  snapshot without files, and the job has a warning that says so.
- **If a folder may be empty,** turn on **Back up empty folders** in the
  backup's options.
- **A path that does not exist** holds no file either: a drive that is
  unplugged can take its folder along. A backup of an empty folder and a
  missing one fails too.
- A folder the worker cannot read does not count as empty: restic reports
  it.

Workers older than 2.6 do not check. Backups of a remote have a
[check of their own](#empty-folders).

A job that **succeeded with warnings** did not do all of its work, or has
something to look at: a backup that could not read some files is one. The
job and schedule lists mark it, and contacts are notified with the
[`warning` event](notifications.md).

### Databases and running applications: hooks

restic reads files as they are. A database that writes while it is backed
up, or an application whose files belong together, needs something to run
first: a dump, or a stop. Every job above, restores included, can run
**hooks** of its worker before and after its operation, for example
`dump-db` before a backup and `start-app` at its end. The worker's
operator defines them in the worker's configuration; the job's form offers
them by name. If a hook before the backup fails, no snapshot is written and
the job fails. See [hooks](hooks.md).

**A folder to back up that is itself a link** (a symbolic link, or a
junction on Windows) is backed up as the folder it leads to, which must be
inside the worker's `local_roots` too. restic alone would save the link and
none of the files. The snapshot then has the folder's own path: when
`/home/ada/Photos` leads to `/mnt/disk/photos`, that is
`/mnt/disk/photos`, so:

- Exclude patterns with a full path, and the path filter of a
  [copy](#which-snapshots-are-copied), must name `/mnt/disk/photos`.
- Retention groups snapshots by host and paths. When the link leads to
  another folder later, the new snapshots are a group of their own: "keep
  the last 7" then keeps 7 of each group, and the old group stays until
  you forget its snapshots.
- **Restore to original location** writes to `/mnt/disk/photos`.

Links inside a folder that is backed up are saved as links; what they lead
to is not.

### Windows: volume snapshots (VSS)

**Use a volume snapshot** backs up open and locked files (`restic
--use-fs-snapshot`). It needs the worker to run as a system service: a
worker installed in user mode (a scheduled task) cannot create volume
snapshots, and the job fails with restic's error. The option is refused for
workers that are not on Windows: when you choose the worker, when a
schedule on a label picks one of the label's workers (only Windows workers
qualify), and when the job is sent to its worker.

A Windows snapshot records `C:\Users\ada\Documents` as the tree path
`/C/Users/ada/Documents`; the snapshot browser shows the tree form.

## Back up a folder of a remote

A backup can read a folder of one of your **remotes** instead of folders
of the worker: your Nextcloud photos, a bucket, an SFTP share. Under
**What to back up**, choose **A folder on a remote**, then the **Remote**
and the **Folder** (empty: the remote's root). In the
[file browser](browsing.md) of a remote, **New job, Back up this folder…**
opens the same form with the folder filled in.

An [encrypted remote](encrypted-remotes.md) works like any other: the
worker decrypts its files as it mirrors or mounts them, so the snapshot
holds the files as they are (encrypted by restic). Before anything else,
the worker checks the remote's password by reading one of its files: when
the remote holds a file with data, a wrong password fails
`execution_failed`, so the mirror is untouched and no snapshot is made. A folder of it that is missing fails `not_found`, also on
S3 and B2.

restic reads only local folders, so the worker brings the remote's folder
to it first, in one of two ways (**How the worker reads it**):

| | Mirror (default) | Mount |
|---|---|---|
| Disk on the worker | As large as the folder (after the filters) | None |
| Works on | Every worker | Linux with FUSE 3, Windows with WinFsp ([below](#what-a-worker-needs-for-the-mount)) |
| Each run after the first | rclone downloads what changed; restic reads what changed | restic reads what changed, through the mount |
| Remotes on which rclone cannot set modification times: WebDAV with the vendor Other or SharePoint, some FTP servers | **Misses a change that keeps a file's size** ([below](#ftp-and-webdav-sources)) | Sees a change when the server lists a new time |
| Servers that list other times on every run | rclone may download files again that did not change | Every file looks changed: everything is read again on every run |
| An interrupted run | The partial mirror is kept and reused | Nothing is left (stale mounts are swept) |

- **Mirror** runs `rclone sync` of the folder into the worker's data
  directory (`<data_dir>/sources/mirror/<key>/data`), then backs up that
  copy. The copy is kept for the next run, so only what changed is
  downloaded again. **Delete the mirror after each run** frees the disk
  instead: every run then downloads the whole folder, but restic still
  reads only the files that changed (it compares sizes and modification
  times, not inode numbers). A mirror that no backup used for 30 days is
  deleted (`remote_sources.mirror_retention` in the
  [worker's configuration](worker-config.md#remote-sources)). If the sync
  fails, no snapshot is made and the mirror keeps what it had; rclone
  deletes nothing after an error, so a mirror may hold too much but never
  too little.
- **Mount** runs `rclone mount --read-only` at
  `<data_dir>/sources/mount/<key>` for the length of the job, backs up the
  mounted folder and unmounts it, also when the job fails, is cancelled or
  reaches its time limit. A mount left behind by a killed worker is
  unmounted at the next start or before the next run. A mount uses no
  disk, but every file restic reads is downloaded while it reads it.
  **If rclone ends while restic reads the mount** (it crashed, was killed
  or lost its connection), every read fails from then on, so the job
  **fails** (`execution_failed`) with rclone's last error messages, even
  when restic saved a snapshot: that snapshot is incomplete, and the
  message names it. Otherwise restic's own read errors make the job
  succeed with warnings and an incomplete snapshot, as for a backup of
  folders.
- **Advanced:** parallel downloads and fast listing (mirror only) and a
  bandwidth limit (both), as in a copy job.

The worker must be able to use the method. The Workers page shows it per
worker under **Remote backups** ("Mirror ✓ · Mount ✗ – /dev/fuse is
missing"), and the form disables a method or a worker that cannot, with
the reason. A worker older than 2.2 shows as outdated: it cannot run these
backups (`worker_outdated`).

### FTP and WebDAV sources

rclone compares files by size only on a remote where it cannot set
modification times:

- a [WebDAV](remotes.md#webdav) remote with the vendor **Other** (the
  default) or one of the SharePoint ones, whatever the server can do;
- an [FTP](remotes.md#ftp--ftps) server without MFMT (rclone's own
  `rclone serve ftp` is one);
- an encrypted remote or a union that stores its data on one of these.

A file changed on the server without changing its size is then never copied
into the mirror: every later snapshot keeps its old content, and the job
still succeeds. The mount method shows restic the times the server lists,
so it sees such a change when the listed time changes (on FTP, to the
second with MLSD or MDTM, to the minute or the day with a plain listing).

What to do: choose the vendor **Nextcloud** or **ownCloud** when the server
is one, turn on **Set times with MDTM** on vsftpd, use SFTP if the server
offers it, use the mount method, or delete the mirror after each run.

### Skipping files

A backup of a remote leaves files out with **rclone filter rules**, the
same rows as a copy job's filters, for example exclude `.thumbnails/**`
and `*.tmp` ([rclone's filter syntax](https://rclone.org/filtering/)). rclone applies them in both methods, so a
mirror does not download what is skipped, and a mount does not show it.
restic's exclude patterns, **Stay on one file system** and volume
snapshots are not available here. Changing the filters deletes from the
mirror what the new filters leave out.

### Snapshots of a remote

- **The folder's contents are at the snapshot's root.** A backup of the
  folder `Photos` that holds `2026/` and `README.txt` gives a snapshot
  whose top level is `2026` and `README.txt`.
- **The tag `syncr-remote:<remote id>`** is added to every such snapshot.
  The UI shows **From *remote name*** instead of the snapshot's paths and
  a badge instead of the tag, and the snapshot list's filter finds the
  remote's name. The tag counts toward restic's limit, so a backup of a
  remote takes up to 31 tags of your own. The folder inside the remote is
  not recorded in restic; the job and schedule pages show it.
- **The host** is the worker's host name, as for any backup, unless you
  set one.
- **restic itself shows the internal folder** as the snapshot's path, in
  the restic command line and in **Group by host and paths**: the mirror's
  copy (for example `/var/lib/syncr/sources/mirror/3f…/data`) or the mount
  folder (`/var/lib/syncr/sources/mount/3f…`).

### One worker per backup of a remote

restic finds the previous snapshot to compare with by host and path, and
the path of a backup of a remote is the worker's mirror or mount folder.
So **a backup of a remote belongs on one worker**: a schedule of it must
target a worker, not a label. A run on another worker (by hand), or with
the other method, has another host or path:

- it reads every file again (the mirror is downloaded in full there, or
  the mount reads everything), and
- retention counts its snapshots as a group of their own.

To move a backup of a remote to another worker, change the schedule's
worker and expect one full read; the old worker's mirror is deleted
after 30 days unused.

**Two backups of the same folder on one worker share one mirror.** The
mirror is named after the remote and the folder, not the backup, so a
second backup of `Photos` on the same worker (for example into an off-site
repository as well) syncs the same copy, one run at a time. Give them the
same filters: with different ones, each run deletes from the mirror what
its filters leave out and downloads again what the other run's filters
skipped, so both download more on every run. **Delete the mirror after
each run** on one of them deletes the shared copy too.

### Retention

The tag lets a retention job pick these snapshots out: a **Retention**
job with **Only snapshots tagged** `syncr-remote:<remote id>` applies its
policy to the backups of that remote only. The remote's ID is the last
part of its page's address (`/remotes/<remote id>`). Without a tag,
retention groups by host and paths as usual, which keeps one group per
remote folder, method and worker.

### Empty folders

**A folder without a file fails the backup** with *The source folder is
empty* (`source_empty`), before anything is downloaded or deleted from
the mirror and before anything is mounted. A folder that was emptied by
mistake, or a wrong path, would otherwise make empty snapshots that push
the real ones out of retention.

- **The check looks for one file, at any depth, that the filters keep**
  (`rclone lsf -R --files-only` with the backup's filters). Folders do not
  count: a folder whose files were all deleted but whose sub-folders
  remain, as a mass deletion or a sync client often leaves it, is empty.
  So is a folder whose files the filters all leave out.
- The listing stops at the first file it finds, so a large folder costs
  about one listing. It uses fast listing only when the backup asks for it
  (fast listing reads the whole tree before it shows anything).
- A folder that does not exist fails with *not found* instead. On S3 and
  compatibles, a folder that does not exist in an existing bucket lists as
  empty, so it is reported as empty rather than missing; a missing bucket
  is *not found*.
- **Back up an empty folder** (Advanced) lets the run go on: the mirror
  follows the folder, and restic backs up what is there. restic makes no
  snapshot of a folder with nothing at all in it, so such a run
  **succeeds without a snapshot** and says so (*No snapshot: the remote
  folder was empty*, and a warning).

### Dry run

A dry run of a backup of a remote **brings the mirror up to date for
real** (it is the worker's own copy; the repository is not touched), then
runs restic with `--dry-run`. A mount is mounted and unmounted as usual.

### Restoring

**Restore to original location** is not offered for a snapshot of a
remote: its paths are the worker's mirror or mount folder, not the remote.
Restore it, or a part of it, **to a folder of a worker** (whole snapshot,
a folder or selected items, as above): the folder's contents land in the
target as they were in the remote's folder. To put them back on the
remote, run a **Copy** job from that folder to the remote. Restoring
straight to a remote is planned.

### What a backup of a remote refuses

- A **Local directory** remote: it is a folder of a worker, so back up that
  folder instead.
- A folder that **is, holds or is inside the repository** on the same
  remote: a backup cannot read its own repository. A folder of an
  [encrypted remote](encrypted-remotes.md) counts as the folder its data is
  stored in. (A repository reached through another remote, a union or an
  alias of the same storage is not detected.)
- Folders of a worker together with a remote folder, or several remote
  folders in one backup.

### The worker's own folders

The worker keeps some folders and files for itself: its **data directory**
(with `<data_dir>/sources`, which holds mirrors of other users' remotes and
live mounts, and the state of two-way syncs), its **tools directory**, its
**config file** (which holds its secret) and its **TLS files**. No job,
folder listing or folder size may use them or anything inside them
(`path_not_allowed`), even when `local_roots` covers them. A job on a
folder that **holds** one, such as `/` or the data directory's parent,
works, but never reads, writes or deletes anything in it:

- **A backup** of such a folder leaves it out. The data directory holds a
  marker file (`.syncr-data`, and `.syncr-sources` in `sources`) and the
  backup passes `--exclude-if-present` with it, so the snapshot keeps the
  folder and its marker and nothing else of it. Anything else (a tools
  directory or a config file outside the data directory) is left out with
  an `--exclude` of its path. On Windows, where other spellings of a name
  open the same file, a backup of a folder that holds one of those is
  refused: back up the folders beside it.
- **A copy, sync or move** whose source or destination holds one gets an
  exclude rule for its path relative to that side, anchored and placed
  before your own filters, for example `- /lib/syncr/**` for `/var` (and
  `- /syncr/worker.yaml` for `/etc`). rclone applies a transfer's filters
  on both sides, so it neither copies it out nor writes, replaces or
  deletes anything there, whatever the source holds at that path. On
  Windows the rule matches the names in any case and by their short (8.3)
  names.
- **A restore** into a target that holds one leaves out what would land
  there (an `--exclude` of that path, relative to what is restored).
  restic cannot combine excludes with selected items, so a restore of
  selected items goes on only when none of them would land in or over it,
  and is refused otherwise (`path_not_allowed`), as is one with include
  patterns. On Windows, where other spellings of a name open the same
  folder, every restore into a target that holds one is refused: restore
  into a folder beside it.
- **A two-way sync** side that holds one is refused.
- **A union remote** with a local folder that holds one is refused: its
  paths cannot be kept out with rules.

### What a worker needs for the mount

| Install | Needs |
|---|---|
| Linux, system service (root) | The `fuse3` package; FUSE in the kernel (usual). |
| Linux, user service | `fuse3`, and a drop-in that sets `NoNewPrivileges=no` ([setup](setup-linux.md#backing-up-remotes-with-the-mount-method)). |
| Docker | The image has `fuse3`; the container needs `/dev/fuse`, `SYS_ADMIN` and no AppArmor profile ([deployment](deployment.md#mounting-remotes-in-a-container)). |
| LXC | The host must pass `/dev/fuse` through (often not possible: use the mirror). |
| Windows (service or user task) | [WinFsp](setup-windows.md#backing-up-remotes-with-the-mount-method). |

At startup the worker checks this (and mounts an empty folder once, as a
trial) and reports the result. When it cannot mount, the reason is on the
Workers page, for example "/dev/fuse is missing", "fusermount3 is not
setuid root…", "WinFsp is not installed" or the trial's error; a mount
sent to it anyway fails with `tool_unavailable`. Install what is missing
and restart the worker. A trial whose rclone does not exit once stopped
(seen with WinFsp) does not hold up the worker's start: after about 20
seconds the worker reports that the folder may still be mounted. Restart
the worker; if that rclone process is still there, restart the machine. `remote_sources.mount: off` turns the mount off
for a worker.

## Snapshots and restore

A repository's page lists its snapshots. Listing needs a worker and takes a
moment, so Syncr keeps the last list: it is marked out of date after a
backup, retention, prune, forget, tag, index repair or data deletion job on
the repository ran, or a copy into it, including one that failed or was
cancelled part-way (it may have changed the snapshots), and **Refresh**
lists again. The newest
5000 snapshots are kept.

The list can be narrowed:

- **Filter** by ID, host, tag or path, and pick a **Host** or a **Tag**.
- **Group by host and paths** shows one group per backup set, as
  `restic snapshots --group-by host,paths` does.
- **Compare with the previous snapshot** (the icon on each row) compares a
  snapshot with the one before it in the same group ([below](#compare-two-snapshots)).
- **Search** finds files in every snapshot ([below](#search-and-file-versions)).
- **Select** snapshots (the boxes in front of them) to edit their tags or
  forget them ([below](#forget-or-tag-a-snapshot)), or to copy them into
  another repository ([copies](#copy-snapshots-to-a-second-repository));
  each row's menu does the same for one.

### Browsing a snapshot

Open a snapshot to browse its folders, with the same table, keyboard,
selection and tray as the [file browser](browsing.md). In addition:

- **The snapshot switcher** in the header steps to the **Older** or
  **Newer** snapshot of the same host and paths, or picks any snapshot
  from its menu, and keeps the open folder. A folder the other snapshot
  does not have says so and offers its nearest parent.
- **Listed by** chooses the worker that reads the repository (a repository
  on a worker's disk needs its own worker).
- **Calculate sizes** measures the open folder of the snapshot
  ([folder sizes](browsing.md#folder-sizes)).
- **Compare with…** compares this snapshot with another, for the open
  folder.
- Each row's menu has **Restore…** (that item), **Restore to original
  location…**, **Show versions** (files and links only) and **Copy path**.
- The menu in the header (**⋯**) edits the snapshot's tags or forgets it.

### Restore

From the snapshot browser:

- **Restore whole snapshot** writes everything below the target folder,
  with the original paths (`/srv/photos/a.jpg` restored to `/srv/restore`
  becomes `/srv/restore/srv/photos/a.jpg`).
- **Restore this folder** writes the folder's content directly into the
  target.
- **Restore selected** writes the selected files and folders, with their
  original paths below the target.
- **Restore to original location** (a row's menu, or the tray) writes the
  selected items back where they were. It is not offered for a
  [snapshot of a remote](#restoring), nor for a snapshot the repository's
  list does not have (the page lists the snapshots again once).

**Exclude** patterns leave files out of a restore of a whole snapshot or
of a folder. They cannot be used with selected items (restic takes either
the items or the excludes): restore the folder that holds them instead.

The target is a folder of the worker, inside its `local_roots`. The sheet
proposes the worker and target you used last for this repository (kept in
your browser), as long as that worker is online.

**A restore recreates the snapshot's symbolic links,** wherever they
lead. rclone writes through a link to a folder that it finds where it
writes, so a later copy, sync, move or two-way sync into a folder holding
a link to a folder outside the worker's `local_roots` is refused
([local folders](worker-config.md#local-folders)). While a restore runs,
no other job of that worker may use its target or a folder that overlaps
it: such a job fails with `temporary` (run it again later), and a restore
fails the same way while another job uses an overlapping folder.

**Existing files are kept by default.** Choose what happens when a file
already exists:

| Choice | Effect |
|---|---|
| Keep existing files (default) | Never replaces a file. |
| Replace changed files | Replaces a file whose content differs. |
| Replace older files | Replaces a file that is older than the one in the snapshot. |
| Replace all | Always writes the snapshot's file. |

**Restore to original location** proposes the worker whose host name is
the snapshot's host and, as the target, the items' common folder as it is
on that machine: for `/srv/photos/2026` and `/srv/photos/a.jpg` it is
`/srv/photos`, and a Windows snapshot's `/C/Users/ada/Documents` becomes
`C:\Users\ada\Documents`. Existing files are kept unless you choose
otherwise. With no such worker online you choose one; a target outside the
chosen worker's `local_roots` is refused. The job restores that folder of
the snapshot (`restic restore <snapshot>:/srv/photos`) with only the
selected items (`--include`), so they land at their own paths and nothing
else is written. This needs a worker of 2.1 or later (the
`restic.restore_subfolder_paths` feature): the restore sheet proposes only
such a worker and shows older ones as outdated, and a job sent to an older
worker through the API fails with `worker_outdated`.

### Search and file versions

**Search** (on the repository's page or in the snapshot browser) runs
`restic find` over **all snapshots** (the default) or one, through a
worker:

- **Ignore case** is on by default.
- A pattern without `/` matches a file or folder of that name anywhere in
  the path: `*.pdf`, `albums.json`.
- A pattern with `/` matches the end of the path (`2026/albums.json`
  matches `/srv/photos/2026/albums.json`), or from the top when it starts
  with `/` (`/srv/photos/*.jpg`).
- `*` matches any part of a name, `?` one character and `**` any number of
  folders. To match `*`, `?` or `[` themselves, write `[*]`, `[?]` or
  `[[]`.
- A matching folder also brings everything inside it: `docs` lists the
  folder and its whole content.
- A pattern is at most 256 bytes. (The API takes up to ten at once.)

Results are grouped by path, newest first: how many snapshots hold it,
and its size and time in the newest. A path opens into its **versions**:
the distinct copies (by size and modification time), each with the
snapshots that hold it, a link to its folder in one of them, and
**Restore…**.

**Show versions** in the snapshot browser's row menu shows the same for
one file, in a side sheet: every snapshot that has that exact path,
grouped by version. Folders have no versions: compare snapshots instead.

The search is in the page's address, so it can be bookmarked or shared.
Opening such an address, or reloading the page, fills in the form and
waits for **Search**: a search reads every snapshot, so a link never
starts one on a worker by itself. From the app (the form, the snapshot
browser) it runs at once.

A search stops at 1,000 matches (the result says so, and how many
snapshots it searched), and like folder sizes it stops at
`probe.scan_timeout` with what it found so far. Narrow the pattern, or
search one snapshot, to see more.

### Compare two snapshots

**Compare** runs `restic diff` between two snapshots, for the whole tree
or one folder. The page shows the totals first (files added, removed and
changed, bytes added and removed), then the changes, which you can filter
by kind (**Added**, **Removed**, **Changed**, **Type changed**) and by
text. Each path opens its folder in the snapshot that has it.

- Added and removed folders are listed (with a trailing `/`), and so is
  everything in them. A folder whose content changed is not listed
  itself; the files that changed are.
- A file whose content is unchanged is not listed, even when only its
  modification time or permissions changed: Syncr runs `restic diff`
  without `--metadata`, which would mark every folder above a change.
- Type changes are, for example, a link that became a file.
- At most 2,000 changes are listed; the totals still cover all of them.
  A comparison that reaches `probe.scan_timeout` stops with the changes
  found so far and no totals, and says so.
- Like a search, a comparison opened from an address (a shared link, a
  reload) waits for **Compare**; from the snapshot list or **Compare
  with…** in the snapshot browser it runs at once.

### Forget or tag a snapshot

**Forget snapshot…** in a snapshot's row menu, or in the snapshot
browser's menu, removes that snapshot from the repository
(`restic forget <id>`), whatever your retention policies say. To forget
several, select them in the list and choose **Forget N snapshots…** (at
most 100 in one job). The dialog lists them and asks for the worker that
runs restic:

- **Prune afterwards** (`--prune`) then deletes the data no snapshot uses
  any more. Without it the forget is quick but frees no space: the data
  stays until the next prune (a **Prune** job, **Maintenance, Prune…** on
  the repository's page, or a retention job with prune). A prune is slow on
  a large repository and has it to itself: backups and other jobs on it
  wait until it ends.
- **Dry run** changes nothing: the job's page lists the snapshots it would
  remove.
- **A forgotten snapshot cannot be brought back.** Its files can no longer
  be restored from it, even before a prune deletes its data.

![Three snapshots selected in the list, and the dialog that forgets them](screenshots/maintenance/04-forget-selection.png)

A chosen snapshot that is gone when the job runs (an earlier job forgot it,
or gave it a new ID, [below](#snapshot-tags)) is skipped with a warning.
When none of them is left, the job fails with `not_found`. A tag job does
the same, and a snapshot whose tags restic could not change (it could not
write the new snapshot or remove the old one) is a warning too; when it
could change none, the job fails. A chosen snapshot that is there but
[cannot be read](#a-snapshot-that-cannot-be-read) fails the job; a tag job
then still lists the snapshots it changed before.

When the prune after a forget stops before it changed anything (for
example with [Index repair needed](#repair-the-index)), the job fails, but
the snapshots are forgotten already: the job's page still lists them. The
same goes for a forget or a retention that could remove only some of its
snapshots (the storage refused the others): the job fails, its message
gives the first reason, and its page lists those that are gone.

**Edit tags…**, in the same places, adds and removes tags on the chosen
snapshots ([below](#snapshot-tags)).

### Snapshot tags

Tags are labels on snapshots. A backup sets them (its **Tags** option), and
retention reads them: **Always keep snapshots tagged** keeps every snapshot
that has one of those tags, whatever the other rules say, and **Only
snapshots tagged** applies the policy to those snapshots alone. So with a
retention that always keeps `keep`, tagging a snapshot `keep` holds on
to it, and removing the tag lets the policy forget it again.

**Edit tags…** shows the chosen snapshots' tags under **Tags now** (for
several, on how many of them each is). Press a tag to remove it from every
chosen snapshot that has it, and press it again to keep it. **Add tags**
takes new ones: press Enter or type a comma after each (a tag cannot
contain a comma). The line above the buttons says how many snapshots
change; a snapshot that already has the result is left alone.

**restic gives every changed snapshot a new ID.** It writes the snapshot
again with its new tags and deletes the old one; its time, host, paths and
files stay the same. So:

- The job's page lists each old ID with its new one, which opens the
  snapshot browser.
- A page still open at the old ID (the snapshot browser, a comparison, a
  search, a bookmark) finds no snapshot any more. Open the snapshot again
  from the list.
- A job queued before the tag ran keeps the old ID: a restore of it fails
  with `not_found`, and a forget or another tag skips it with a warning.
  Syncr does not change such jobs; only the tag job's page knows both IDs.
- The snapshot list is out of date after the job, and shows the new IDs
  once it is listed again.

**`syncr-remote:` tags** mark the [snapshots of a remote](#snapshots-of-a-remote).
The dialog shows them with a lock, and a tag job can neither add nor remove
one, so the snapshot keeps naming its remote and a retention for **Only
snapshots tagged** `syncr-remote:<remote id>` keeps finding it. Your own
tags on such a snapshot change as usual.

## Browsing and testing

- **Browse** opens the folders of a worker (inside its `local_roots`) or
  of a remote as a page, where you can select, copy, move, measure and
  start jobs ([browsing files](browsing.md)). Any signed-in user may
  browse any online worker's allowed folders. In forms, **Browse** opens
  the same folders in a dialog to pick a path.
- **Test remote** on a remote's form lists the remote through a worker and
  reports what it found: the first entries, the space used where the
  backend can tell, or the error. It also tests values you have not saved
  yet.

These are *probes*: short, read-only operations a worker answers within the
request. They are limited to 20 at once per user and then two a second, and
to `probe.timeout` (30 s) for listings and tests, `probe.restic_timeout`
(60 s) for restic's listings, and `probe.scan_timeout` (45 s) for folder
sizes, searches and comparisons, which end early with what they found, and
for [repository sizes](#repository-size), which do not.
Raise `probe.restic_timeout` (at most 90 s) if listing the snapshots of a
large repository on a slow remote times out. A remote on a worker's local
folder can only be browsed through that worker.

Probes and the restic jobs need a current worker. A worker that is too old
shows as **Outdated** on its page; jobs sent to it fail with
`worker_outdated`. Upgrade it with the command on its page
(`syncr-worker upgrade`, see [upgrading](upgrade.md)).

## Repository maintenance

The repository's page has a **Maintenance** menu: **Remove stale locks…**,
**Repair index…** and **Prune…** (the prune job's form). The first two are
jobs like any other on the repository: they wait for the jobs ahead of
them, show in the job list and can be cancelled. They are started by hand
only, and need a current worker: the dialogs show an older one as
outdated, and a job sent to it is refused. The same page shows the
repository's size ([below](#repository-size)).

![A repository's page with its Maintenance menu open: Remove stale locks, Repair index and Prune](screenshots/maintenance/02-maintenance-menu.png)

### Locks

restic keeps a lock file in the repository while it works on it. Backups
and restores can share the repository; prune, retention, check, tag and
index repair need it to themselves. A running restic refreshes its lock
every 5 minutes and removes it when it ends. A run that is killed (the
worker stopped, its machine went down) leaves its lock behind, and the jobs
that need the repository after it fail with *Repository locked*
(`repository_locked`) until the lock is gone.

**Syncr removes stale locks itself.** When restic cannot lock the
repository, the worker runs `restic unlock` with the job's settings. That
removes only the locks restic calls **stale**: not refreshed for 30
minutes, or made on the same machine by a restic process that is no longer
running. If it removed one, the worker runs restic again, once, and the job
gets a warning: *removed 1 stale lock left by an earlier restic run, then
ran restic again*. A backup of a remote runs restic again on the same
mirror or mount. Data deletion and unlock jobs do not do this: a deletion
removes stale locks before it starts, with the same care (below).

On its own machine, restic checks whether the process that made a lock
still runs, and it cannot check another user's process: it takes such a
lock for stale even while that restic works. `restic unlock` removes
every lock it calls stale, not only the one the job met, so **the worker
reads every lock of the repository first**, and leaves them all in place
when another user made one of them on its machine less than 30 minutes
ago. It also leaves them in place when it cannot tell: when it cannot list
or read the locks, when there are more than 10, or when it does not know
its own host name. The job then fails instead (below). restic cannot see
into another PID namespace either: a restic in a container that has the
same host name as the worker (or as another container) looks gone to it.
Give each worker, and each container that runs restic on the same
repository, a host name of its own.

**When a job still fails** with `repository_locked`, the worker kept the
lock it met, and the message says whose it is:

```text
restic prune: repository is locked by another operation (exit code 11): lock held by PID 48213 on ada-laptop (user ada), created 2026-11-17 06:41:51 (3m12s ago), storage ID 5b0f2c1e; it is not stale, so the worker left it in place
```

- **PID, host and user** name the restic that made the lock. A host that
  is none of your workers is restic outside Syncr: a laptop that backs up
  to the repository directly, a script.
- **exclusive lock**, when it says so, is a run that had the repository to
  itself, such as a prune.
- **created** is the lock file's time, in the time zone of the machine
  that made the lock, followed by how long before the job that was.
- **storage ID** is the start of the lock file's name, in the repository's
  `locks` folder.
- *it is not stale, so the worker left it in place* means the worker
  looked and kept it.
- *so the worker left the locks in place* is the case above. The message
  says which lock, or why the worker could not check them, for example
  *lock 9e41d07a was made on this worker's machine by user ada less than
  30 minutes ago, and the worker cannot check that user's restic process,
  so the worker left the locks in place*. That lock can be another one
  than the lock the job met.
- If removing stale locks failed, the message says why.

So the lock is from a run that is still going, or from one that ended
less than 30 minutes ago on another machine, or by another user on the
worker's machine. Wait for the run to end and run the job again; a lock of
a run that was killed there is stale 30 minutes after it was last
refreshed, and the next job removes it.

**Remove stale locks…** (the **Maintenance** menu, or the button on a job
that failed with `repository_locked`) runs `restic unlock` as a job, on
the worker you choose. It removes the locks restic calls stale, those of
another user's restic on the worker's machine included: make sure no one
else runs restic there first. A lock of a process that is gone is found
stale at once only on the machine that made it, so choose that worker: the dialog proposes the worker of the
failed job, or else the one whose host name is the newest snapshot's host.
The job's page shows how many locks restic removed and how many remain
after it.

**Remove all locks** (`restic unlock --remove-all`, an option of the same
dialog) also removes the locks that are not stale. **Use it only when you
know that nothing else uses the repository.** Such a lock may belong to a
run that is still going: a job on a worker that lost its connection, or
restic outside Syncr. Removing it lets another run change the repository
under it, which can damage the repository (a prune deletes data that a
backup is still writing). Check the host and the time in the message
first. Syncr never removes such a lock itself.

### Repair the index

restic's index records which pack file of the repository holds each piece
of data, and how large each pack file is. When a prune (a **Prune** job, or
retention with prune) finds a pack file whose size differs from what the
index says, it stops before it deletes or rewrites anything, and the job
fails with *Index repair needed* (`index_repair_needed`):

```text
restic prune: command failed (exit code 1): Fatal: pack size does not match calculated size from index (pack 766d7134: calculated size 16781429 does not match real size 16781437); restic says to repair the index (restic repair index), then prune again
```

The prune changed nothing; a retention job with prune (or a forget of
chosen snapshots with **Prune afterwards**) has already forgotten its
snapshots by then, and its page lists them, so only the prune is missing.
To fix it:

1. **Repair index…** (the job's page, or the **Maintenance** menu) runs
   `restic repair index`, which rebuilds the index from the pack files.
   It has the repository to itself: other jobs on it wait.
2. Prune again.
3. If a pack file was damaged, the repair leaves it out of the index, and
   the data in it is missing. The next prune may then fail with *index is
   not complete*, and a **Check** shows what is missing. Backups of files
   that still exist save their data again. Removing the damaged files from
   older snapshots (`restic repair snapshots`, see restic's
   [troubleshooting guide](https://restic.readthedocs.io/en/stable/077_troubleshooting.html))
   needs restic itself.

**Read all packs** (`--read-all-packs`) rebuilds the index from the
content of every pack file instead of from the index files that are still
there: it downloads the whole repository, which can take hours and cost
download fees on cloud storage. Without it, restic reads only the pack
files the index does not know or lists with another size.

A **Check** whose result says that restic suggests repairing the index
offers **Repair index…** too.

### A snapshot that cannot be read

When the file of one snapshot is damaged, restic stops at it: listing the
snapshots, backups, retention, prunes, copies and searches of the
repository all fail, with a message like `failed to load snapshot
616cc5ca: … invalid data returned`. (Before restic 0.20, listings,
retention, copies and searches left the snapshot out and went on, while
backups and prunes failed as well.)

The other snapshots are intact. The snapshot list keeps showing what it
read last, with the error, and you can browse and restore them from
there. Snapshots removed since then are still in that list, but restoring
one of those fails. A job that forgets chosen snapshots and prunes
afterwards removes them before the prune meets the damaged file: the job
fails, and its page lists what it removed.

To repair the repository, remove the damaged file with restic
itself, outside Syncr, then refresh the list:

```sh
restic repair snapshots --forget <full snapshot ID>
```

restic's message names the first 8 digits; `restic list snapshots` prints
the full IDs.

### Repository size

The repository's page shows **Data in snapshots**: what all its snapshots
take in the repository, deduplicated and compressed, as
`restic stats --mode=raw-data` reports it. Under it are the size before
compression, what compression saves, the number of blobs and when it was
measured (a repository of restic's format version 1 has no compression,
and no size before it). The repository list shows it as *stored*, under
the size of the latest backup.

- **Measure** (the button on the card) asks a worker that Syncr chooses;
  the arrow next to it lets you choose one. A repository on a worker's
  disk is measured by that worker.
- It is never measured on its own. It is marked **out of date** after a
  job on the repository that may have changed it (a backup, retention,
  prune, forget, tag, index repair, data deletion or a copy into it,
  however it ended; not an unlock, nor a copy from it): measure again.
- Measuring reads the repository's whole index and the folder tree of
  every snapshot, through the worker's cache. Like
  [folder sizes](browsing.md#folder-sizes), it is bounded by
  `probe.scan_timeout` (45 s, at most 90 s) and a worker runs one at a
  time. Unlike them it has no partial answer: when it does not finish in
  time, it fails. The first measurement on a worker that has not used the
  repository is the slowest: measure through the worker that runs its
  backups, or raise `probe.scan_timeout`.

**It is not the space the repository takes on the backend.** It leaves out
the data that no snapshot uses any more and that waits for a prune,
restic's index and snapshot files, and the pack files' own overhead.
Between prunes the backend holds more; right after a prune the two are
close. To see the space on the backend, open the repository's folder in
the remote's [file browser](browsing.md) and **Calculate sizes**. The
dashboard's repository growth is something else again: what backups wrote.

## Copy snapshots to a second repository

Backups kept on one storage are lost with it: a disk that fails, a NAS that
burns, an account that is closed. The 3-2-1 rule asks for three copies of
your data, on two kinds of storage, one of them off site. A **Copy
snapshots** job puts the snapshots of one of your repositories into
another (`restic copy`), for example from the NAS's repository into one on
B2. Each run copies the snapshots the destination has no copy of yet, so a
schedule keeps the second repository up to date, and either one can be
restored from.

### Set up a copy

1. **The destination is a repository of its own,** with its own password,
   on other storage: add it under **Repositories, Add repository** like any
   other ([above](#repositories)). One you have already works too, and may
   hold backups of its own beside the copies.
2. **Copy chunker parameters from** (when you create a new one) gives it
   the chunker parameters of another repository (`restic init
   --copy-chunker-params`): choose the source. It matters only when the
   destination also receives backups of its own: their data then
   deduplicates with the copied data, which it otherwise stores a second
   time. Copies from one source deduplicate with each other either way.
   It cannot be changed later.
3. **The copy:** **Jobs, Run a job, Copy snapshots**, with the repository
   to copy **From** and the one to copy **To**. On a repository's page,
   **Copy, Copy snapshots to…** fills that repository in as the source, and
   **Copy snapshots from…** as the destination. To repeat it, make it a
   schedule (**Schedules, New schedule**, or **Copy snapshots** under a
   repository's schedules), after the source's backups
   ([below](#the-first-copy)).

![The job form of a copy: the kind Copy snapshots, the worker nas-01, and the copy from NAS documents to Offsite B2](screenshots/copy/01-copy-editor.png)

Both repositories' pages list the copy's jobs and schedules, as *Copy to
Offsite B2* on the source and *Copy from NAS documents* on the
destination, and the schedule list shows *NAS documents → Offsite B2*. The
two must be different restic repositories: one repository connected twice
(through two remotes) cannot be copied into itself.

### Which worker copies

The two repositories have keys of their own, so restic cannot copy their
files as they are: the worker **downloads what it copies from the source
and uploads it to the destination**, decrypting it and encrypting it again
on the way. Everything a copy moves goes through the worker:

- **Choose a worker near the source,** for example the NAS's own worker
  for a copy from the NAS to B2: it reads the NAS over the local network,
  and only the upload goes out. **Copy to…** on chosen snapshots proposes
  the worker whose host name is the snapshots' host.
- **A copy from cloud storage is a download** from it, which most
  providers bill as egress: the first copy downloads the whole repository.
- **Only what the destination lacks is copied:** restic skips the data the
  destination holds already, so later copies move what the new snapshots
  added.
- A repository on a worker's disk is reached by that worker only, so a
  copy from or into it runs there.
- It needs a current worker: the form shows an older one as outdated, and
  a job sent to it is refused.

### The first copy

**A copy holds both of its repositories until it ends.** restic itself
would let a backup into the source run beside it (a copy locks neither
repository exclusively), but Syncr runs one job at a time on each
repository, and a copy counts on both: every other job on the source or
the destination waits for it, backups included.

**The first copy moves everything.** It can take hours, or days for a
large repository on a slow line, and the source's backups wait for it
meanwhile and run late. Start it by hand when that does not matter, before
you schedule the copy. Later copies move only what is new and are short.

**Schedule the copy after the source's backups,** for example an hour
after them. A copy that is due while a backup into the source still runs
waits for it, then copies what it saved. A schedule cannot start when
another one's job ends.

While it runs, a copy shows its elapsed time only: restic reports its
progress per snapshot (the pack files of each), with no total over the
snapshots it copies.

### Which snapshots are copied

Without filters, every snapshot of the source. **Which snapshots** narrows
it, as a retention job's options do:

- **Only snapshots tagged**: the snapshots with any of these tags.
- **Only snapshots of host**.
- **Only snapshots of the paths**: the snapshots that include every one
  of these paths, as the snapshot list shows them.

restic applies the same filters to the destination when it looks for the
copies made before. A copy keeps its snapshot's tags, host and paths, so
it finds them.

To copy chosen snapshots once, select them in the source's snapshot list
and choose **Copy to…** (also in a row's menu): the form copies exactly
those, at most 100, without filters. A schedule cannot name snapshots. A
chosen snapshot that is gone when the job runs is skipped with a warning,
and counts neither as copied nor as skipped; when none of them is left,
the job fails with `not_found`.

**restic skips a snapshot that the destination holds a copy of:** a
snapshot copied from it (a copy records the original's ID) with the same
time, files, host, user, paths, excludes and tags. So:

- **A snapshot whose tags changed after it was copied** (**Edit tags…**,
  in either repository) is copied again, as one more snapshot of the
  destination.
- **A copy that the destination's retention forgot is copied again**
  ([below](#retention-on-both-sides)).
- The copies keep their snapshots' time, host, paths and tags, under IDs
  of their own. A copy of a [snapshot of a remote](#snapshots-of-a-remote)
  keeps its `syncr-remote:` tag, so the destination shows it as **From
  *remote*** too, and its retention can pick it by that tag.

### Retention on both sides

A copy forgets nothing: give each repository a **Retention** job of its
own. The copies keep their host and paths, so a policy groups them as it
does in the source.

**Keep at least as much in the destination as in the source.** A snapshot
that the destination's retention forgets is still in the source, so the
next copy copies it again, and the retention after it forgets it again:
every round downloads and uploads it once more. Give the destination the
source's policy or a longer one (an off-site copy often keeps more monthly
and yearly snapshots), or copy only what it keeps, with a tag the source's
snapshots carry for that.

A prune of one repository does not touch the other: each frees its space
with a prune of its own.

### What a copy shows

The job's page has a **Copy result**: how many snapshots were copied, how
many were skipped (the destination held a copy already), and each copy as
its snapshot in the source and its new ID in the destination, both opening
in the snapshot browser. Notifications carry the two counts.

![The result of a copy: 11 snapshots copied and none skipped, each snapshot of NAS documents with the ID of its copy in Offsite B2](screenshots/copy/03-copy-result.png)

- **A copy that fails after it saved snapshots keeps them.** restic saves
  a snapshot in the destination once its data is there, so they are
  complete, and the job's page lists them (also after **Cancel** or a
  time limit). The next run copies the rest. Such a copy shows no
  **Skipped** count: restic decides each skip only when it reaches the
  snapshot, so the worker cannot tell which ones it got to.
- **A copy that restic finished succeeds**, with its counts, even when
  **Cancel**, the time limit or a worker shutdown comes while the worker
  reads the snapshot lists after it: what restic copied is in the
  destination.
- **The counts come from the snapshot lists** of both repositories, which
  the worker reads before the copy and, for the destination, again after
  it; never from what restic copy prints, which shows the snapshots'
  paths and host names as they are (a snapshot made outside Syncr could
  use them to print lines that look like restic's). Reading the lists
  adds a little time to every copy, more for repositories with many
  snapshots on a remote. When a list cannot be read, or restic could not
  read a snapshot in it, a copy that succeeded has no **Copy result**,
  and a warning says why; one that failed or was stopped keeps nothing.
  After **Cancel**, the time limit or a shutdown, the worker reads the
  destination's list for a few seconds at most (it must report the job
  before the worker stops), and a copy whose list it could not read in
  that time shows no counts either.
- **The destination's snapshot list and size are out of date** after a
  copy, however it ended (**Refresh**, **Measure**); the source's are not.
- **A copy is not a backup:** the destination's page never shows a copy
  as its last backup, and the dashboard's repository growth (what backups
  wrote) leaves copies out.

### Locks during a copy

restic locks the source, then the destination, neither exclusively. So a
copy fails with *Repository locked* (`repository_locked`) only when
another restic has one of them to itself, such as a prune or a check:
Syncr's own jobs on either repository wait for their turn, so that is
restic outside Syncr or a run on a worker that was lost. The worker finds
which of the two holds the lock and names it first:

```text
restic copy: repository is locked by another operation (exit code 11): source repository: exclusive lock held by PID 48290 on ada-laptop (user ada), created 2026-11-28 06:41:51 (1m4s ago), storage ID 9d3e7a10; it is not stale, so the worker left it in place
```

*source or destination repository* means that it could not tell (the
lock was gone when it looked, or its locks could not be listed). Stale
locks are removed as for any job ([locks](#locks)), in the repository that
holds the lock only, or in both when the worker could not tell. Either
way the worker reads every lock of each repository it would unlock first,
and leaves them all in place when another user made one on its machine
less than 30 minutes ago. The failed job's page offers **Remove stale
locks from *repository*…** for that one (for each of the two when the
worker could not tell).

When a password does not open its repository, restic does not say which
of the two it was, so the message names both: update the stored password
of the repository whose password was changed.

### Deleting a repository that is copied

- **Also delete the backup data**, of either repository, pauses the
  copy schedules from it and into it and refuses new copies; the deletion
  waits for the copies already queued. The copies in the destination are
  snapshots of their own: deleting the source's data does not touch them,
  and they restore with the destination's password.
- **Forget only**, of either: its copy schedules pause themselves at their
  next run, and a copy queued before fails with `repository_unavailable`.

## Deleting a repository

**Delete** on a repository offers two things.

**Forget only** (the default) removes the repository from Syncr and wipes
its stored password. Nothing in the backend is touched: the backups stay
where they are, and the repository can be connected again with its
password. Its schedules stay: each pauses itself at its next run, saying
that the repository is gone, until you delete or change it.

**Also delete the backup data** removes the repository's files from the
backend. It cannot be undone. You must tick the option and type the
repository's name. Then:

1. The repository is marked *Deleting data*. Its schedules are paused
   (copies from it and into it too), and new jobs, schedule changes and
   refreshes on it are refused.
2. A **Delete data** job is queued on a worker. It waits for the jobs
   already queued or running on the repository.
3. The job opens the repository with its password and checks that it is
   the repository Syncr knows (restic's repository ID) and that no other
   restic client holds a lock. Stale locks do not count, but a lock the
   worker cannot judge does ([locks](#locks)): remove it on the machine
   that made it, or with **Remove stale locks…**, then delete again. If any
   of that fails, nothing is deleted.
4. It deletes only restic's own files: the files named like restic's in
   `locks`, `snapshots`, `index`, `data` and `keys`, and `config` last,
   and removes those folders once they are empty. Other files in the same
   folder, or inside restic's folders, are kept; the job names the ones
   inside restic's folders in a warning. The folder itself is removed only
   if it is then empty and is not the remote's root.
5. When the job succeeds, the repository disappears from Syncr and its
   password is wiped.

You can cancel the job from the repository's page while it waits or runs.

**If the job fails or is cancelled,** the repository becomes active again
and says why; its schedules stay paused. Some files may already be gone,
so the backups may no longer be readable. **Try again** finishes the
deletion (the key and the config are deleted last, so the repository can
still be verified), and **Forget only** removes it from Syncr as it is.

**If the worker finds no repository at the location,** nothing is
deleted and the deletion fails: "no restic repository was found at the
location on this worker". The data is elsewhere: for a folder of a
worker, choose the worker whose disk holds it; for a remote, check the
remote's settings (endpoint, bucket). Or forget the repository without
deleting its data. Finding nothing counts as done only when an earlier
attempt already deleted files on the same worker (then that attempt
stopped after deleting the rest). Data deletion is refused while another
repository lies inside the repository's folder.

Things to know about backends:

- A **versioned bucket** (S3 with versioning, B2 with a lifecycle that
  keeps versions) keeps older versions of the deleted files until its own
  rules remove them. Syncr asks Backblaze B2 for a hard delete and Google
  Drive to skip the trash.
- Some **WebDAV** servers move deleted files to a trash.
- Deleting a large repository can take hours. The job shows its progress
  and can be cancelled.

## Limits and known gaps

- The same physical repository registered by two users, through two
  remotes, is two repositories to Syncr: their jobs are not serialized
  against each other, and restic's own locks decide.
- Listing can fail while a prune runs on the repository ("the repository
  changed during the listing"). Try again.
- On S3 and compatibles a folder that does not exist lists as empty, so a
  mistyped path is reported as "no restic repository at this location"
  rather than as a missing folder.
- With more than one controller, a probe answered to another controller
  than the one that sent it times out for the caller.
- The dashboard's "bytes" total counts what backups read, not what they
  added, so nightly backups dominate it.
- **Data in snapshots** is not the space a repository takes on its backend
  ([repository size](#repository-size)), and measuring it has no partial
  answer: a repository whose index takes longer than `probe.scan_timeout`
  to read on every worker cannot be measured.
- Syncr runs `restic repair index` but not `restic repair snapshots` or
  `restic repair packs`: after an index repair that dropped damaged data,
  run those with restic itself.
- A tag gives a snapshot a new ID, and nothing in Syncr follows it: jobs
  queued with the old ID and open pages lose the snapshot
  ([snapshot tags](#snapshot-tags)).
- **A copy shows no progress**, only its elapsed time, and holds both of
  its repositories while it runs: a first copy of a large repository
  delays the source's backups ([the first copy](#the-first-copy)).
- A schedule cannot start when another one's job ends (a copy after the
  backup it copies): schedule the copy later, and the repository's queue
  keeps them in order.
- Syncr does not compare the retention of a copy's two repositories: a
  destination that keeps less gets the snapshots it forgot again with
  every copy ([retention on both sides](#retention-on-both-sides)).
- A backup of a remote cannot be restored straight back to the remote, and
  schedules of one cannot target a label. On Windows a mirror keeps
  rclone's encoding of names Windows cannot hold (fullwidth look-alikes of
  `*`, `?`, `:` and the like), and so does the snapshot.
