# Worker configuration

`syncr-worker run` reads an optional YAML file (`--config path` or
`SYNCR_CONFIG`), applies `SYNCR_*` environment overrides, then validates.
Unknown keys are rejected and all invalid settings are reported together.
Paths must be absolute on the machine the worker runs on.

You normally do not write this file by hand: `syncr-worker setup` creates it
(see [setup-linux.md](setup-linux.md) and [setup-windows.md](setup-windows.md)).

```yaml
# worker.yaml
log:
  level: info                # SYNCR_LOG_LEVEL: debug, info, warn, error
  format: text               # SYNCR_LOG_FORMAT: text or json

# Where scratch space, the restic cache, managed tools, the state of
# two-way syncs (<data_dir>/bisync) and the mirrors and mounts of backups
# of a remote (<data_dir>/sources) live. Jobs may not use it, even inside
# local_roots (see "Local folders" below).
# Default: /var/lib/syncr (Linux, root), ~/.local/share/syncr (Linux, user),
# %ProgramData%\Syncr (Windows service), %LocalAppData%\Syncr (Windows user).
data_dir: /var/lib/syncr     # SYNCR_DATA_DIR

# Directories jobs may read and write locally: backup sources, restore
# targets, local repositories, local transfer endpoints and two-way sync
# folders. Symlinks (and
# Windows junctions) are resolved before the check, and a folder a job
# writes into must hold no link to a folder outside these (see "Local
# folders" below). An empty list denies all local access; the worker logs a
# warning at startup. In the environment the list is comma-separated.
local_roots:                 # SYNCR_LOCAL_ROOTS
  - /srv/data
  - /home/alice/documents
  # Windows: use single quotes so backslashes are literal
  # - 'D:\Shares\Projects'

tools:
  # Explicit binaries, tried first. They must report the pinned version.
  rclone_path: ""            # SYNCR_RCLONE_PATH
  restic_path: ""            # SYNCR_RESTIC_PATH
  # Managed tools directory; default <data_dir>/tools. It must be this
  # worker's own: setup and upgrades delete the tool versions in it that
  # the worker no longer pins.
  dir: ""                    # SYNCR_TOOLS_DIR
  # Let the worker download missing pinned tools at startup
  # (checksum-verified). Off by default.
  download: false            # SYNCR_TOOLS_DOWNLOAD

# How many jobs run at once (1-64). Further jobs wait in a local queue and
# start in the order the controller sent them.
max_concurrent_jobs: 2       # SYNCR_MAX_CONCURRENT_JOBS

# Minimum time between two progress reports of one job (100ms-1m). The last
# sample of a job is always reported before its result.
progress_interval: 1s        # SYNCR_PROGRESS_INTERVAL

# Backups of a folder of a remote (see "Remote sources" below).
remote_sources:
  mirror: true               # SYNCR_REMOTE_SOURCES_MIRROR: keep mirrors in <data_dir>/sources/mirror
  mirror_retention: 720h     # SYNCR_REMOTE_SOURCES_MIRROR_RETENTION: delete a mirror unused this long (at least 1h)
  mount: auto                # SYNCR_REMOTE_SOURCES_MOUNT: auto (when this machine can) or off
  mount_timeout: 30s         # SYNCR_REMOTE_SOURCES_MOUNT_TIMEOUT: wait for a mount to be ready (5s-5m)

# Commands jobs may run on this machine before and after their operation,
# by name (see "Hooks" below). No environment form.
hooks:
  dump-app-db:
    description: Dump the app's database to /srv/data/app/db
    command: ["/usr/local/lib/syncr-hooks/dump-app-db.sh"]
    timeout: 15m             # 1s-24h, default 10m
    env:
      PGPASSFILE: /etc/syncr/app.pgpass

# The link to the controller; written by `syncr-worker setup`. Without a
# mode the worker is not enrolled: it starts, but has no controller.
link:
  mode: active               # SYNCR_LINK_MODE: active or passive
  worker_id: 0b6f8f0e-...    # SYNCR_WORKER_ID (active: required; passive: optional)

  # Active mode: the worker calls the controller.
  controller_url: https://syncr.example.com   # SYNCR_CONTROLLER_URL
  controller_ca_file: ""     # SYNCR_CONTROLLER_CA_FILE (optional)
  worker_secret: syncr_ws_...    # SYNCR_WORKER_SECRET

  # Passive mode: the controller calls the worker over TLS.
  # listen_addr: ":7443"                      # SYNCR_LISTEN_ADDR
  # advertise_url: https://nas.lan:7443       # SYNCR_ADVERTISE_URL
  # tls_cert_file: /var/lib/syncr/tls/worker.crt   # SYNCR_TLS_CERT_FILE
  # tls_key_file: /var/lib/syncr/tls/worker.key    # SYNCR_TLS_KEY_FILE
  # pairing_secret: ...                       # SYNCR_PAIRING_SECRET
```

## Link settings

Settings of the other mode must stay empty, and the mode itself is required as
soon as any link setting is present. Validation, per mode:

| Setting | Active | Passive |
| --- | --- | --- |
| `mode` | `active` | `passive` |
| `worker_id` | required, a UUID | optional, a UUID |
| `controller_url` | required: `https://`, or `http://` for `localhost` and loopback addresses only; no credentials, query or fragment; a path prefix is allowed | not allowed |
| `controller_ca_file` | optional absolute path to a PEM file | not allowed |
| `worker_secret` | required | not allowed |
| `listen_addr` | not allowed | required `host:port`, port 1-65535 (`:7443` listens everywhere) |
| `advertise_url` | not allowed | required `https://` URL as the controller reaches the worker |
| `tls_cert_file`, `tls_key_file` | not allowed | required absolute paths (PEM) |
| `pairing_secret` | not allowed | required: 32-512 printable ASCII characters, no spaces (the controller enforces the same) |

**There is no option to skip TLS verification.** A controller with a private CA
or a self-signed certificate is trusted by pointing `controller_ca_file` at
its CA (or at the certificate itself). The CA is added to the system roots. A
passive worker is authenticated differently: the controller pins the SHA-256
fingerprint of the certificate in `tls_cert_file` (the 64 hex digits that setup
prints), so a self-signed certificate is the normal case.

### At runtime

`syncr-worker run` starts the link of `mode` once the tools are resolved:

- **active**: the worker reports its events about once a second while jobs
  run (a heartbeat every 15 s otherwise) and long-polls the controller for
  commands (25 s). It needs no open port. When the controller is unreachable it
  retries with backoff (up to 30 s) and keeps every result until the
  controller acknowledges it, so a controller restart loses nothing.
- **passive**: the worker serves TLS on `listen_addr` and the controller calls
  it (about once a second while busy, every 15 s while idle). A port already in
  use fails the start.
- **no mode**: the worker starts, logs that it is not enrolled and waits.

On stop (service stop, Ctrl-C, SIGTERM) the worker cancels its running jobs
(rclone and restic get 10 s to exit, then they are killed), reports them as
cancelled by the shutdown (the controller shows them `interrupted`, code
`worker_shutdown`), and gives the controller up to 5 s to collect those
results. Jobs still waiting in the worker's queue never started, so the
controller queues them again for the worker's next start. The whole stop
stays under 20 s, the time a service manager allows. If the worker dies
instead (crash, SIGKILL, out of memory), its rclone and restic processes are
killed with it (on Linux and Windows; on other systems they finish or fail on
their own), and the controller marks its running jobs `interrupted`
(`worker_restarted`) when it comes back.

### Secrets

`worker_secret` and `pairing_secret` are stored in clear text in the config
file, so the file must be private:

- Linux: setup writes it with mode `0600` (owner only), atomically, in a
  directory of mode `0755` (system) or `0700` (user). The private key of a
  generated certificate is `0600` too.
- Windows: setup creates the file with an ACL limited to `SYSTEM` and
  `Administrators` (and, for `--user` installs, the installing user), not
  inherited from the parent folder, already on the temporary file it writes
  before renaming it into place. This is best effort: if the ACL cannot be
  built, setup prints a warning and you should restrict the file yourself.
  Because the `Administrators` entry only applies to an elevated token, run
  `syncr-worker run` by hand from an elevated terminal for a system install.

The directories matter as much as the files: the service runs the tools in
`<data_dir>/tools` and trusts the config, so whoever can change those
directories can run code with the worker's rights. Setup therefore prepares
the data directory, and the tools and config directories where they are not
inside it:

- Windows: a directory setup creates (and any missing parent) gets the same
  private ACL, inherited by everything inside. An existing one must be a real
  directory (not a link or junction) owned by `SYSTEM`, `Administrators`,
  `TrustedInstaller` or the account running setup; otherwise setup stops and
  says so, since another account may have created it in advance. If other
  accounts can change an existing directory, setup restricts it when it holds
  only the worker's files (and every file in it has one of those owners), and
  refuses it otherwise, before contacting the controller.
- Linux: directories are created as before. An existing one that every user
  may write to (without the sticky bit) is refused; one owned by another
  account or writable by its group is reported as a warning.

For a system install, setup also warns when other accounts can change the
`syncr-worker` binary, the directory it is in, or an rclone or restic binary
that is not in the managed tools directory, because the service runs them
with full rights. Keep them where only administrators can change them, such
as `C:\Program Files\Syncr` or `/usr/local/bin`.

In memory the secrets are `redact.Secret` values: printing or logging the
loaded configuration (with `%v`, `%+v`, slog text or JSON) shows `[redacted]`,
and log attributes named like a secret are redacted too. Validation errors
never contain a secret value. Prefer environment variables
(`SYNCR_WORKER_SECRET`, ...) over the file if you inject secrets from a
secret store; they override the file.

## Local folders

Every signed-in user may run jobs on every worker, inside its
`local_roots`. The worker checks each local path a job names after
resolving its links (`path_not_allowed` outside the roots), and also:

- **Links in a folder a job writes into.** rclone writes through a link to
  a folder that it finds where it writes, so before a copy, sync or move
  into a local folder, a two-way sync, or a job on a local restic
  repository (or a union's local folder used that way), the worker reads
  the whole folder. Each link (symbolic link, or Windows junction) must
  lead to a file, which rclone replaces rather than writes through, or to
  a folder inside `local_roots` that is not one of the worker's own
  (below); that folder is checked the same way. A link whose target does
  not exist must name a path inside `local_roots` without `..`. Otherwise
  the job fails with `path_not_allowed` and names the link: remove it, or
  add the folder it leads to to `local_roots`. Folders the worker cannot
  read are skipped, and so are the worker's own folders. The check takes
  about as long as listing the folder.
- **Restores and moves run alone on their folders.** A restore recreates
  the links of its snapshot, and a move with a local source can carry
  links elsewhere, so while one runs, no other job of the worker may use a
  folder that is, holds or lies inside its target or sides (for a job that
  writes, the folders the links in its folder lead to count too): such a
  job fails with `temporary`, and so does a restore or move that would
  start beside one. Run it again when the other job has ended. Other jobs
  share their folders. A job checks its paths again once its folders are
  its own: if a link on one leads elsewhere by then, it fails with
  `path_not_allowed`, or, when the new place is allowed too, with
  `temporary` (a backup or restore was planned for the old one).
- **A path on a union remote** with a local folder is checked too, joined
  with that folder: a link in it may not lead out of `local_roots` or to
  the worker's own folders. This also holds for browsing the remote.
- **The worker's own folders and files** are refused to every job, folder
  listing and folder size, even inside `local_roots`: the data directory,
  the tools directory, the config file and the TLS files
  (`tls_cert_file`, `tls_key_file`, `controller_ca_file`). Jobs on a folder
  that holds one (such as `/`) keep out of it on both sides
  ([restic](restic.md#the-workers-own-folders)); the data directory holds a
  marker file, `.syncr-data`, that backups use for that. A local root that
  is one of them or lies inside one cannot be used; the worker logs a
  warning at startup.

Links that local users create while a job runs are not covered: keep the
folders in `local_roots` out of reach of accounts you do not trust.

## Tools

Each of rclone and restic is looked up in this order and used only if it
reports exactly the version pinned by this release:

1. `tools.rclone_path` / `tools.restic_path` (a configured path that is set but
   unusable is an error, not skipped);
2. a binary next to the `syncr-worker` executable;
3. the managed directory (`tools.dir`), filled by `syncr-worker tools fetch`
   or, when `tools.download` is true, by the worker itself;
4. `PATH`.

Candidates that were found but rejected (wrong version, not executable) are
logged as warnings, and the chosen binary's version, source and path as info,
at startup. If a tool cannot be found, `run` exits non-zero and says how to
fix it. Inspect the sources with `syncr-worker tools status`.

`tools fetch` and `tools status` take `--dir`, else `SYNCR_TOOLS_DIR`, else
`<SYNCR_DATA_DIR or the default data dir>/tools`. A `data_dir` or `tools.dir`
set only in the YAML file is not visible to them: pass `--dir` for those.

`syncr-worker setup` installs missing tools into `SYNCR_TOOLS_DIR` when it is
set, else into `<data_dir>/tools`, and writes what the service needs to find
them again: always `data_dir`, `tools.dir` when it is not `<data_dir>/tools`,
and `tools.rclone_path` / `tools.restic_path` for binaries given with
`SYNCR_RCLONE_PATH` / `SYNCR_RESTIC_PATH`. Its self-check fails if a managed
tool is not where the service will look, and warns about a tool found only on
the setup shell's `PATH` (the service may run with another one).

**The tools directory must be this worker's own.** `setup` and
`syncr-worker upgrade` (once the upgraded worker stayed up) delete the
managed rclone and restic versions in it that this worker no longer pins
(`<dir>/rclone/<version>`, `<dir>/restic/<version>`). Two workers of
different versions sharing one tools directory would delete each other's
tools, and so would any other program that keeps an `rclone` or `restic`
directory there. Configured, bundled and `PATH` binaries are never touched.

## Hooks

`hooks` lists the commands that jobs may run on this machine around their
operation: dump a database before a backup, stop and start containers,
ping a monitor. A job only ever names a hook; the command, its arguments
and its environment come from this file alone, so users of the controller
can run what you list here and nothing else. Everyone who can run jobs on
this worker can run every hook, as the worker's account.

| Setting | |
| --- | --- |
| name (the key) | 1 to 63 lower-case letters, digits, `.`, `_` and `-`, starting with a letter or digit |
| `command` | required list: the program (an absolute path, or a bare name found in `PATH`) and its arguments; started without a shell |
| `description` | optional, one line of at most 200 characters, shown in the web UI |
| `timeout` | `1s` to `24h`, default `10m`; a hook that runs longer is stopped and counts as failed |
| `env` | optional variables for the command; names starting with `SYNCR_` are reserved |

At most 64 hooks. The worker reads them at startup, logs their names and
warns about a hook whose program it cannot find. Restart the worker after
changing them. The phases, the `SYNCR_*` variables a hook receives,
examples for databases and Docker, and the limits are in
[hooks](hooks.md).

## Two-way sync state

A [two-way sync](bisync.md) keeps the state of each pair it ran on this
worker in `<data_dir>/bisync/<key>/`: rclone's listings of both folders
(about 100 to 150 bytes per file, up to six listing files per pair), its
work files and the pair's filters. The folder is created with mode `0700`;
startup's clean-up of the scratch space leaves it alone. Moving `data_dir`
or wiping it makes every pair's next run on this worker a resync (a union
of both folders that deletes nothing; a pair whose folder on this worker
is empty stops and asks for one instead). A two-way sync may not use this
folder, a folder inside it or one that holds it as a side
(`path_not_allowed`), even when `local_roots` covers the data directory.

At startup and then once a day, the worker deletes the state of pairs that
have not run for 180 days (not a setting); a pair that runs again later
starts with a resync. Only one run of a pair uses its state at a time,
also across processes.

## Remote sources

A backup can read a folder of one of the owner's remotes instead of
folders of this worker ([restic](restic.md#back-up-a-folder-of-a-remote)),
through a **mirror** (a copy kept in the data directory) or a **mount**
(`rclone mount`). The `remote_sources` block says which of the two this
worker offers:

| Key | Default | Environment | Meaning |
|---|---|---|---|
| `mirror` | `true` | `SYNCR_REMOTE_SOURCES_MIRROR` | Allow mirrors. `false`: the worker reports "remote_sources.mirror is off in worker.yaml" and refuses mirrored backups. |
| `mirror_retention` | `720h` (30 days) | `SYNCR_REMOTE_SOURCES_MIRROR_RETENTION` | Delete a mirror that no backup used for this long (at least `1h`). |
| `mount` | `auto` | `SYNCR_REMOTE_SOURCES_MOUNT` | `auto`: mount when this machine can (checked at startup); `off`: never. |
| `mount_timeout` | `30s` | `SYNCR_REMOTE_SOURCES_MOUNT_TIMEOUT` | How long a job waits for its mount to be ready (`5s` to `5m`); longer fails the job. |

**What the worker reports.** At startup the worker works out what it can
do and reports it to the controller, which shows it on the Workers page
(**Remote backups**) and sends the worker only backups it can run; a job
sent anyway fails with `tool_unavailable` and the reason. With
`mount: auto` the worker checks, on Linux, that `/dev/fuse` opens
read-write, that `fusermount3` (or `fusermount`) is on the `PATH` and,
when the worker is not root, that the helper is setuid root and the
process may gain privileges (`NoNewPrivs: 0`); on Windows, that WinFsp is
installed. Then it mounts an empty folder once, read-only, for up to 5
seconds, which catches what the checks cannot see (a container without
`SYS_ADMIN`, AppArmor). The reason when it cannot is one line, such as
"/dev/fuse is missing". What each kind of install needs is in
[restic](restic.md#what-a-worker-needs-for-the-mount). Restart the worker
after changing the block or the machine.

### `<data_dir>/sources`

| Path | What it is |
|---|---|
| `sources/mirror/<key>/data` | A mirror: the remote folder's copy (after the backup's filters) |
| `sources/mirror/<key>/lock`, `last-run` | Only one run uses a mirror at a time, also across processes; when it was last used |
| `sources/mount/<key>` | A mount point, mounted only while a job runs |
| `sources/mount/<key>.lock` | The mount point's lock |
| `sources/.syncr-sources` | The marker that keeps the folder out of backups of a folder that holds it |
| `sources/trash/` | Mirrors being deleted after pruning; emptied by the next pass |

`<key>` is 32 hex digits the controller computes from the remote's
non-secret settings and the folder: a changed password keeps the mirror, a
changed bucket or endpoint starts a new one. The folders are created with
mode `0700`.

- **Mirrors are kept** between runs, so a run downloads only what changed.
  At startup and then once a day the worker deletes mirrors whose last run
  is older than `mirror_retention`, skipping those in use. It moves each
  into `sources/trash` first and deletes it from there, so a large mirror's
  deletion does not hold back backups that start meanwhile; what a
  deletion left there (an error, a stopped worker) goes on the next pass.
  A backup with **Delete the mirror after each run** removes its own. A
  mirror is as large as its folder: watch the data directory's disk.
- **Mounts last one job.** The worker unmounts on every way a job ends
  (success, failure, cancel, time limit): rclone is stopped, then killed
  after 10 seconds, then `fusermount3 -u -z` runs if the mount is still
  listed. At startup, before anything else in the data directory is
  touched, the worker unmounts whatever a killed worker left under
  `sources/mount` (it reads only `/proc/self/mountinfo`, because a hung
  FUSE mount blocks anything that looks at the folder), and the start-up
  clean-up of the scratch space never walks into `sources/`.
- **Refused to every job, listing and folder size,** like the rest of the
  data directory ([local folders](#local-folders)). The folder holds
  copies of users' remotes and live mounts, and every signed-in user may
  browse a worker's folders, so a path that is `sources`, or inside it,
  fails with `path_not_allowed`, even when `local_roots` covers the data
  directory (it is refused by its written form before anything on disk is
  looked at, so a hung mount cannot block the check). **Jobs on a folder
  that holds it** (such as `/`, or the data directory's parent) keep out
  of it on both sides, reading and writing:
  - a backup leaves its contents out (`--exclude-if-present=.syncr-sources`,
    and `.syncr-data` for the data directory);
  - a copy, sync or move gets an anchored exclude rule for its path, before
    the job's own filters, so nothing in it is read, written or deleted;
  - a restore excludes what would land in it, and is refused when it
    cannot (selected items that would land there, include patterns, any
    such restore on Windows);
  - a two-way sync side, or a union remote's local folder, that holds it is
    refused;
  - folder sizes count it as empty.

  Details are in [restic](restic.md#the-workers-own-folders).

## Child process limits

Tool output is read line by line; the worker allows lines up to 32 MiB because
restic prints its snapshot list and `forget` result as one JSON line.
