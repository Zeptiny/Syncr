# Running the controller

The [quick start](../README.md#quick-start) gets a controller running with
Docker Compose. This page covers the rest: the first start, versions,
HTTPS, backups, upgrades and the container images. Every setting is listed in
[configuration](configuration.md).

## First start

On its first start, and on every start until the first administrator
exists, the controller writes a one-time setup code to its log, as a
warning: "first-run setup: open the web UI and enter this setup code",
with the code as `setup_code`. With the compose file:

```sh
docker compose logs controller | grep setup_code
```

Open the web UI and enter the code (`XXXXX-XXXXX-XXXXX-XXXXX`; case,
dashes and spaces do not matter), create the administrator account, then
add the first worker, or skip that step and add workers later from
**Workers**. Each start before the setup is done logs a new code, and the
previous one stops working.

To choose the code yourself, for automation, set `SYNCR_SETUP_CODE`
(`auth.setup_code`, at least 16 characters besides dashes and spaces): the
controller then uses it on every start instead and logs only that a preset
code is in use, never the code. Once the first administrator exists, no
setup code works any more: the setup page is no longer offered, and
administrators add more users under **Users**.

## Versions and the compose file

The compose file runs `ghcr.io/zeptiny/syncr-controller:2`, the newest 2.x
release; `SYNCR_VERSION` in `.env` pins another tag, for example `2.6.0`.
To try a release candidate, take its files (`v=v2.5.0-rc.1`) and set
`SYNCR_VERSION=2.5.0-rc.1`. From a checkout, use
`docker compose -f deploy/docker-compose.yml ...` with `deploy/.env`, and
add `-f deploy/docker-compose.build.yml` to build the images from source.

## HTTPS and reverse proxies

The controller serves the web UI and the API with plain HTTP on port 8080.
Browsers should, and workers on other machines must, reach it over HTTPS:
put a TLS-terminating reverse proxy in front of it (read/idle timeout above
60 s, request bodies up to 16 MiB) and set `SYNCR_PUBLIC_URL` to its
`https://` address, or let the controller serve TLS itself
(`SYNCR_HTTP_TLS_CERT_FILE`, `SYNCR_HTTP_TLS_KEY_FILE`; see the comments in
[`deploy/docker-compose.yml`](../deploy/docker-compose.yml)). Behind a proxy,
also set `SYNCR_HTTP_CLIENT_IP_HEADER` and `SYNCR_HTTP_TRUSTED_PROXIES` so
the login and enrollment rate limits see clients, not the proxy.

The read timeout matters for more than the workers' long polls (25 s):
folder sizes, snapshot searches and comparisons answer within
`probe.scan_timeout` (45 s by default) plus a margin for the controller's
own work. 60 s, nginx's default `proxy_read_timeout`, is enough for the
defaults. If you raise `SYNCR_PROBE_SCAN_TIMEOUT`, raise the proxy's read
timeout above it plus 15 s; otherwise the proxy cuts long scans off and the
browser shows a gateway error instead of a partial result.

## Backups

Back up the Postgres database (everything Syncr stores) and
`SYNCR_SECRETS_KEY` (it encrypts the stored credentials of remotes,
repositories and workers: a database backup without it cannot be used).
With the compose file:

```sh
docker compose exec -T postgres pg_dump -U syncr -d syncr -Fc > syncr-$(date +%F).dump
```

Workers keep their enrollment in their config file and can be set up again
from the UI; the backups themselves live in your restic repositories, whose
passwords you keep a copy of.

## A forgotten password

An administrator resets another user's password under **Users**. When the
only administrator has forgotten theirs, reset it on the controller's host:

```sh
docker compose exec controller /usr/local/bin/syncr-controller reset-password
```

It prints a new password, which works at once: sign in and choose your own
under **Settings**. The user's sessions end; their API tokens keep working.
The controller can keep running.

- With several administrators, name one: `reset-password -username ada`. Any
  user works.
- `-password-stdin` takes the new password (at least 12 characters) from
  the first line of standard input instead of making one up.
- Without Docker, run `syncr-controller reset-password` with the
  configuration the controller uses (`-config` and the same `SYNCR_*`
  variables): it needs `database.url`.

Whoever can run it can already read the whole database, so it asks for
nothing else.

## Upgrading

Back up, upgrade the controller (`docker compose pull &&
docker compose up -d --wait`; it migrates the database at start), then each
worker with the command its page shows (`syncr-worker upgrade`, which puts
the old version back if the new one does not start). A worker older than
the controller shows as **Outdated**. Details, the manual steps and
containers: [upgrading](upgrade.md).

## One controller per database

A second controller started against the same database waits, logging
"another controller is running against this database", and takes over when
the first one stops, or about a minute after the first one's host crashed
(the log names the old session and how to end it at once,
`SELECT pg_terminate_backend(<pid>)`;
[ADR 0015](adr/0015-single-controller-guard.md)). Run one controller; a
standby is fine.

## Images

Releases publish `ghcr.io/zeptiny/syncr-controller` and
`ghcr.io/zeptiny/syncr-worker` for linux/amd64 and linux/arm64, tagged
`2.0.0`, `2.0`, `2` and `latest` (a release candidate only with its own
tag, such as `2.0.0-rc.1`). To build them from source:

```sh
docker build -f deploy/Dockerfile.controller -t syncr-controller .   # web UI embedded, distroless, non-root, HEALTHCHECK via -healthcheck
docker build -f deploy/Dockerfile.worker -t syncr-worker .           # Debian slim, rclone v1.76.1, restic 0.20.0 (with their licences), fuse3, non-root
```

[`deploy/docker-compose.yml`](../deploy/docker-compose.yml) runs the
controller with Postgres;
[`deploy/docker-compose.build.yml`](../deploy/docker-compose.build.yml)
builds the images from the checkout instead. The compose file has an
optional, commented worker service that enrolls on first start and keeps its
configuration in a volume. The worker image's default command is
`run --config /var/lib/syncr/worker.yaml`; enroll it once with
`setup --no-service --config /var/lib/syncr/worker.yaml ...`. A worker in a
container is upgraded by pulling its new image.

### Mounting remotes in a container

A worker can back up a folder of a remote through a mirror (the default:
a copy in its data volume, which needs nothing more) or through
`rclone mount` ([restic](restic.md#back-up-a-folder-of-a-remote)). The
worker image ships `fuse3` with its setuid `fusermount3`, but a container
cannot mount by default. To allow it, uncomment the three lines in the
compose file's worker service, or pass the same to `docker run`:

```yaml
    devices:
      - /dev/fuse              # the host's FUSE device
    cap_add:
      - SYS_ADMIN              # the mount system call needs it
    security_opt:
      - apparmor:unconfined    # Docker's default AppArmor profile denies mounts
```

```sh
docker run --device /dev/fuse --cap-add SYS_ADMIN --security-opt apparmor:unconfined ...
```

These widen what the container may do, which is why they are off. Do not
add `no-new-privileges`: the non-root worker mounts through the setuid
helper. The mounts stay inside the container (`rclone mount` runs there,
in the data volume's `sources/mount`); nothing is mounted on the host.
After a restart the worker's page shows **Mount ✓** under **Remote
backups**, or the reason it still cannot (its startup check includes a
trial mount). A worker in an LXC container needs `/dev/fuse` from the
host as well ([Linux setup](setup-linux.md#backing-up-remotes-with-the-mount-method)).

Release files and how releases are versioned:
[ADR 0016](adr/0016-releases-versioning.md).
