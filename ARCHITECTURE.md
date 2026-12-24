# Syncr Architecture

This document is the living architectural contract for Syncr v2. It defines system boundaries, package layering, lifecycle order, storage/security/UI invariants, extension-point contracts, and how each rule is automatically verified.

Design rationale for individual subsystems lives in the ADRs under `docs/adr/` (`0001`–`0028`); read the relevant ADR before changing subsystem behavior.

---

## 1. System Topology & Trust Boundaries

Syncr consists of two Go binaries and one embedded React SPA communicating exclusively over typed Protobuf/ConnectRPC schemas (`proto/syncr/v1/`):

```mermaid
flowchart LR
    Browser["Web UI (React / Vite SPA)\nweb/src/"]
    Controller["syncr-controller\ncmd/syncr-controller/"]
    DB[("PostgreSQL\ninternal/adapters/postgres/")]
    Worker["syncr-worker\ncmd/syncr-worker/"]
    Tools["Pinned Child Processes\nrclone · restic · hooks"]

    Browser -- "ConnectRPC + Cookie/Bearer Token\n(never raw secrets)" --> Controller
    Controller -- "sqlc + pgx + pg_advisory_lock" --> DB
    Controller <-- "Worker Link (Active Poll/Report\nor Passive Pinned-TLS RPC)" --> Worker
    Worker -- "proc.Supervisor\n(allowlisted env, RCLONE_CONFIG_*)" --> Tools
```

### Trust Boundaries

1. **Browser ↔ Controller (`internal/adapters/api/`, `proto/syncr/v1/`):**
   - Authenticated by session cookie (browser) or personal API token (`Authorization: Bearer`, CLI/metrics). `GET /metrics` accepts API tokens only, never browser sessions (ADR 0022).
   - Remote secrets and restic repository passwords are **write-only**: decrypted only inside the controller at dispatch/probe time and never returned to the browser.
   - Multi-tenant ownership: every user may run jobs on every worker inside its `local_roots`, while remotes, schedules, contacts, and restic repositories are owner-scoped (`owner_id`, enforced even for admins where specified; ADR 0006, 0011).
   - Hooks (`JobDefinition.hooks`) carry **hook names only** across the API; commands, arguments, and environment values live exclusively in the worker's `worker.yaml` (ADR 0017).

2. **Controller ↔ Worker (`internal/link/`, `internal/controller/dispatch/`, `internal/worker/transport/`):**
   - Two symmetric link modes carry identical Protobuf envelopes (ADR 0002):
     - **Active mode**: worker dials controller (`Report`/`Poll` long polls).
     - **Passive mode**: controller dials worker over pinned TLS certificate (`internal/worker/tlscert/`).
   - **Epoch & Outbox ordering**: workers buffer job events in a durable outbox keyed by `(epoch, seq)` (`internal/worker/outbox/`). Until a worker process's own `Hello` is stored (`Worker.InfoCurrent`), the dispatcher sends it only cancels—never `StartJob` or probes.
   - **Command priority**: commands per batch share `link.MaxCommands`: job cancels first, probes up to half of the remainder, then job starts.
   - **Single-controller guard**: Postgres advisory lock prevents split-brain controller instances from dispatching against the same database (ADR 0015).

3. **Worker ↔ OS / Child Processes (`internal/worker/proc/`, `internal/worker/localfs/`):**
   - Workers run pinned `rclone` and `restic` binaries (`internal/worker/tools/`) and operator-defined hooks (`internal/worker/hooks/`) via `proc.Supervisor` with an explicit environment allowlist—never through a shell (`sh -c` / `cmd /c`).
   - Remote credentials reach `rclone` solely through `RCLONE_CONFIG_<ALIAS>_*` environment variables (`internal/worker/rcloneenv/`) and restic passwords through `RESTIC_PASSWORD` / `RESTIC_FROM_PASSWORD`, never as CLI flags or connection strings (ADR 0003).
   - Every local filesystem access is mediated by `localfs.Policy` (`Resolve`, `WriteAreas`, `Reserve`, `Claims`) so symlinks and reserved worker directories (`data_dir`, `sources/`, tools, config, TLS files) cannot be escaped or overwritten.

---

## 2. Go Package Layering DAG

Syncr follows Ports & Adapters (Hexagonal Architecture; ADR 0001). Every arrow below points strictly downward; reverse imports and sibling cross-imports are forbidden and enforced by `depguard` in `.golangci.yml`.

```mermaid
flowchart TD
    CmdCtrl["cmd/syncr-controller/ (Composition Root)"]
    CmdWork["cmd/syncr-worker/ (Composition Root)"]

    Adapters["internal/adapters/{api,postgres,memstore,broker,idgen,secrets,password,oauthclient,notify/*}"]
    Controller["internal/controller/{config,describe,dispatch,probe,scheduler}"]
    App["internal/app/{contacts,dashboard,jobs,notifications,oauth,remotes,restic,schedules,users,workers}"]
    Core["Pure Cores\ninternal/{backend,descriptor,notify,cronexpr,jobkind,link}"]
    Domain["internal/domain/ (stdlib only)"]
    Platform["internal/platform/* (generic leaves)"]
    Worker["internal/worker/* (agent, linkcore, outbox, transport, probe, runner, proc, localfs, ...)"]

    CmdCtrl --> Adapters
    CmdCtrl --> Controller
    CmdCtrl --> App
    CmdCtrl --> Core
    CmdCtrl --> Platform

    Adapters --> App
    Adapters --> Core
    Adapters --> Domain
    Adapters --> Platform

    Controller --> App
    Controller --> Core
    Controller --> Domain
    Controller --> Platform

    App --> Domain
    App --> Core
    App -. "redact leaf only" .-> Platform

    Core --> Domain

    CmdWork --> Worker
    CmdWork --> Core
    CmdWork --> Platform
    Worker --> Core
    Worker --> Platform
```

### Hard Go Layering Rules

| Layer / Package | Allowed Dependencies | Forbidden Dependencies |
|---|---|---|
| `internal/domain/` | Go standard library only | Everything else (zero third-party or `internal/` imports) |
| `internal/platform/*` | Go stdlib + generic third-party libs | `domain`, `app`, `adapters`, `controller`, `worker`, `link`, `backend`, `gen` |
| `internal/link/` | Go stdlib, `gen/`, `protobuf`, `domain` | `app`, `adapters`, `controller`, `worker` |
| `internal/descriptor/`, `internal/backend/`, `internal/notify/`, `internal/cronexpr/` | Go stdlib, `domain`, own package (plus `descriptor$` for `backend`/`notify`; `robfig/cron/v3` for `cronexpr`) | All I/O adapters, `app`, `controller`, `worker` |
| `internal/jobkind/` | Go stdlib, `gen/`, `protobuf`, `domain`, `backend$`, `link$` | `app`, `adapters`, `controller`, `worker` |
| `internal/app/*` (production) | Go stdlib, `domain`, `backend$`, `descriptor$`, `notify$`, `cronexpr$`, `platform/redact$` | Sibling `internal/app/*`, subpackages of cores, `adapters`, `controller`, `worker`, `gen` |
| `internal/adapters/*` | Implements `app` ports; may import `app`, `domain`, `core`, `platform`, `gen` | Sibling `internal/adapters/*`, `controller`, `worker`, test helpers in production code |
| `internal/controller/*` | `app`, `domain`, `jobkind`, `link`, `platform`, `gen` | `adapters` (non-test), `worker`, unrelated sibling controller packages |
| `internal/worker/*` | `link`, `platform`, `gen`, worker leaves (`outbox <- agent <- linkcore <- transport`; `runner$ <- runner/{rclone,restic}`) | `controller`, `app`, `adapters`; `runner/rclone` ↔ `runner/restic`; `transport/active` ↔ `transport/passive`; `runner$` → `proc` |
| `internal/devseed/` | Only imported by `cmd/syncr-controller/` (and itself) | Never imported by `internal/app`, `internal/adapters`, `internal/controller`, or `internal/worker` |
| Test helpers (`storetest`, `backendtest`, `notifytest`, `ftptest`) | Imported by `*_test.go` files only | Never imported by non-test production code |

### Specific Structural Conventions

- **No `//nolint:depguard`:** Layering violations must be solved by introducing a narrow consumer port or extracting a leaf package, never by suppressing `depguard`.
- **Worker-eligibility single source of truth:** All four callers (`internal/adapters/api/jobs.go`, `internal/adapters/api/schedules.go`, `internal/controller/scheduler/launch.go`, `internal/controller/dispatch/spec.go`) evaluate worker capability compatibility through `internal/jobkind/eligibility.go` (`Registry.Requirements` / `WorkerRequirements.Check` / `CheckRemoteBackends`), each with the job's effective time limit (its `max_runtime`, else `jobs.default_max_runtime`) and the backends of its remotes and of the remotes holding its restic repositories (a restic definition names only repository IDs). `CheckAll` (API field errors) reports every missing feature and backend; `Check` stops at the first. Schedules (API and scheduler) skip the remote-source method (`CheckOptions.SkipRemoteSourceMethod`): the worker's machine may be set up before the job runs, and the dispatcher fails such a job with `TOOL_UNAVAILABLE` without pausing the schedule. An incompatibility a caller does not name still refuses the worker (fail closed).
- **Dashboard aggregation lives in `internal/app/dashboard/`:** Time-range math, totals, breakdowns, worker counts, and repository growth stay pure (stdlib + `internal/domain`) outside ConnectRPC handlers (`internal/adapters/api/dashboard*.go`, `metrics.go`).
- **Injectable clocks & environment:** Non-test production code in `internal/app/` and `internal/controller/` does not call `time.Now()`, `time.Since()` or `time.Until()` directly (clocks are injected via `clock.Clock` or `func() time.Time`). Environment lookups (`os.Getenv`/`os.LookupEnv`/`os.Environ`) live in `cmd/` (with narrow injectable defaults only in `internal/worker/paths/`, `internal/worker/proc/`, and `internal/worker/service/`).
- **Decoupled runner error contract:** `internal/worker/runner/errors.go` inspects process/tool errors via consumer marker interfaces rather than importing `internal/worker/proc/`.

---

## 3. Composition Roots & Lifecycle Order

`cmd/syncr-controller/wire.go` and `cmd/syncr-worker/wire.go` are the **only** composition roots. Dependencies flow strictly via constructor injection—no package-level mutable globals (`gochecknoglobals`) and no `init()` side effects (`gochecknoinits`).

### Controller Startup & Shutdown (`cmd/syncr-controller/wire.go`, ADR 0005)

1. **Startup:**
   - Parse YAML + `SYNCR_*` env config (`internal/controller/config/`), rejecting unknown keys.
   - Open store (`internal/adapters/postgres/` with single-controller advisory lock, or `internal/adapters/memstore/` when `dev.memory_store` is enabled).
   - Construct pure registries (`backend/builtin`, `notify/builtin`, `jobkind`) and narrow lookup/signal collaborators (`restic.NewLookup`, `restic.NewSignal`) before wiring `jobs`, `remotes`, `schedules`, `restic`, `notifications`, and `workers` services—with zero runtime cycle-breakers.
   - Start background loops (dispatcher, scheduler, retention/pruner, passive link supervisor, notification dispatcher, TLS certificate reloader via `internal/platform/httpserver/certreloader.go`) and HTTP/Connect server.
2. **Shutdown (reverse dependency order):**
   - Stop accepting new HTTP requests and drain active RPCs.
   - Stop scheduler and notification dispatcher so no new work is enqueued.
   - Stop worker link transports (active pollers & passive supervisor) and dispatcher.
   - Close database pool and release advisory lock.

### Worker Startup & Shutdown (`cmd/syncr-worker/commands.go`, `cmd/syncr-worker/wire.go` `buildWorker`, ADR 0020)

1. **Startup (strict ordering for FUSE safety):**
   - Load config (`internal/worker/config/`) and acquire exclusive data-directory lock (`internal/worker/datadir/`).
   - **Sweep stale mounts first (`mount.SweepStale`, once, in `buildWorker`)**: reads `/proc/self/mountinfo` (or OS mount table) and unmounts any leftover mounts under `<data_dir>/sources/mount` **before** anything touches, stats, or walks `<data_dir>` (a hung FUSE mount blocks `stat`).
   - Then clean what earlier runs left (`cleanStart`: scratch files, upgrade leftovers), set up markers (`.syncr-data`, `.syncr-sources`), register reserved paths (`localfs.Policy.Reserve`), resolve pinned tools (`internal/worker/tools/`), probe static & trial-mount remote-source abilities, and register concrete runners (`rclone`, `restic`).
   - Start agent, linkcore, and active/passive transport.
2. **Shutdown:**
   - Stop accepting new link commands, cancel/drain active jobs and hooks cleanly (`before`/`on_success` honor cancel; `on_failure`/`after` run to their own timeouts), flush outbox, and release `datadir` lock.

---

## 4. Storage, Schema & Query Invariants

- **Store Parity (`internal/adapters/storetest/`):** `internal/adapters/postgres/` and `internal/adapters/memstore/` implement the exact same `internal/app/*` repository ports and must both pass the contract suite in `internal/adapters/storetest/`. Every store method declared on an `internal/app/*` port must have contract test coverage in `storetest/`.
- **Numbered Goose Migrations (`internal/adapters/postgres/migrations/`):** Schema changes go in a new numbered SQL migration; previously released migrations are immutable. `internal/adapters/postgres/db/` is generated exclusively by `sqlc` from `migrations/` + `queries/`.
- **64-bit Counters:** All byte counts, file counts, durations, and sequence numbers are `bigint` (`int64`), verified by `TestCountersAreBigint` in `internal/adapters/postgres/schema_integration_test.go`.
- **UTC Microsecond Timestamps & Sanitized Output:** Stored timestamps round-trip in UTC at microsecond precision (`timestamptz`), and untrusted tool output is stripped of NUL bytes / invalid UTF-8 before persistence (`TestToolOutputIsSanitized`).
- **Covering & Partial Hot-Path Indexes:**
  - `jobs_worker_unfinished_idx`, `jobs_queued_idx`, `jobs_failed_idx`, `schedule_runs_one_pending_key`, and `schedule_runs_problem_idx` keep hot dispatcher/dashboard queries off full table scans (`TestUnfinishedJobsUsesPartialIndex`, `TestDashboardQueriesUsePartialIndexes`).
  - `jobs_totals_idx` (`INCLUDE (kind, worker_id, status, error_code, stat_bytes, stat_files, created_at, dispatched_at, started_at) WHERE finished_at IS NOT NULL`) serves `queries/activity.sql:JobTotals` as an **`Index Only Scan`** (`TestJobTotalsUsesIndexOnlyScan`). Any new column read by `JobTotals` must be added to `jobs_totals_idx`'s `INCLUDE` list.
- **No Clock Comparisons for Cache Freshness:** Restic snapshot and stats caches track staleness via monotonic `ChangeMark` counters (`restic.MutatingKinds`), never wall-clock comparison (ADR 0011, 0025).

---

## 5. Security & Process Isolation Invariants

- **Secrets Never Leak:**
  - Secrets are wrapped with `redact.Secret` (`internal/platform/redact/`), encrypted at rest via `internal/adapters/secrets/`, never logged (`sloglint` + scrubbing), and scrubbed from tool stderr/stdout via `internal/worker/runner/scrub/`.
  - `Field.Fixed` secrets (e.g., `crypt` passwords) cannot be modified or probed after creation (`UpdateRemote` rejects any submitted value—no password oracle; ADR 0021).
- **Zero Shell Execution:** All subprocess invocations (`rclone`, `restic`, user hooks) pass explicit `argv` slices through `internal/worker/proc/` with an allowlisted environment.
- **Filesystem Containment (`internal/worker/localfs/`):**
  - Paths are verified against `local_roots` after symlink resolution (`Policy.Resolve`).
  - Write targets are walked for escaping symlinks (`Policy.WriteAreas`), protected by per-worker `Claims` (exclusive for restores and local moves; shared otherwise; a claimed path is checked against the policy again), and isolated from reserved worker paths (`Policy.Reserve`: `data_dir`, `sources/`, tools, config, TLS files).
- **Encrypted Remotes (`crypt`, ADR 0021):**
  - Wrapper remotes reference a typed `Wrapped` remote ID (no nesting with local, union, or wrapper remotes), force `strict_names` at runtime, refuse unsafe rclone options (`remote`, `strict_names`, `pass_bad_blocks`, `no_data_encryption`), and run `rclonetool.CryptCheck` before destructive or listing operations.
- **Browser & API Hardening:**
  - `web/vite.config.ts` sets `assetsInlineLimit: 0` so CSP can forbid inline scripts.
  - Only `web/src/features/docs/doc-body.tsx` renders build-time sanitized documentation HTML (no raw author HTML, link schemes validated at build time by `web/docs-plugin/`).
  - Session termination (`web/src/lib/session.ts:endSession`) cancels in-flight queries and clears TanStack Query caches so one user's data cannot linger for the next.

---

## 6. Extension-Point Registration Contracts

Adding a new capability requires touching only the documented registration points below (several enforced mechanically by cross-check tests):

| Extension Point | Primary Implementation | Registration / Required Touchpoints | Automated Parity Check |
|---|---|---|---|
| **Remote Backend Type** | `internal/backend/builtin/<type>/` | 1. `internal/backend/builtin/builtin.go`<br>2. `internal/worker/rcloneenv/` (`SupportedBackends`, `checkCredentials`, `lineOptions`, `revealedSecrets`)<br>3. `internal/jobkind/features.go` + `internal/link/features.go` (if worker feature-gated)<br>4. `web/src/features/remotes/remote-type-help.ts`<br>5. `web/src/features/remotes/backend-icon.tsx` | `internal/backend/builtin/builtin_test.go`, `internal/worker/rcloneenv/`, `internal/archtest/arch_test.go` |
| **Notification Channel** | `internal/adapters/notify/<channel>/` | 1. `internal/adapters/notify/builtin/builtin.go`<br>2. `web/src/features/notifications/channel-help.ts` | `internal/notify/notifytest/`, `internal/archtest/arch_test.go` |
| **Job Kind** | `internal/jobkind/<kind>.go` | 1. `internal/jobkind/jobkind.go` (`Builtin()`)<br>2. Eligibility hooks (`RequiredFeatures`, `OSBound`, `RemoteChecker`, `DefinitionRequirer`, `SingleWorker`, `OneShot`)<br>3. `internal/app/restic/repo.go` (`MutatingKinds` if it mutates snapshots)<br>4. Worker runner registration in `cmd/syncr-worker/wire.go` | `internal/jobkind/eligibility_test.go`, `cmd/syncr-controller/eligibility_parity_test.go` |
| **Worker Runner** | `internal/worker/runner/<tool>/` | 1. Register in `cmd/syncr-worker/wire.go`<br>2. Share cross-runner code in a leaf (`runner/rclonetool`, `runner/scrub`, `runner/tally`), never sibling imports | `.golangci.yml` (`runner-rclone`, `runner-restic`, `runner-rclonetool`) |
| **Store Method** | `internal/app/<area>/ports.go` | 1. `internal/adapters/postgres/` (migration + `queries/*.sql` + `sqlc generate` + Go wrapper)<br>2. `internal/adapters/memstore/`<br>3. Contract test in `internal/adapters/storetest/` | `internal/archtest/arch_test.go`, `storetest` suite |
| **Documentation Page** | `docs/<page>.md` | 1. Ordered entry in `docs/README.md` (unless matching `githubOnly` in `web/vite.config.ts`)<br>2. `npm --prefix web run generate:docs` (`web/src/features/docs/docs.gen.ts`) | `web/docs-plugin/` build checks + `web/docs-plugin/*.test.ts` |

---

## 7. Web UI Architecture (`web/src/`)

The frontend is a React + Vite + TanStack Router/Query/Table SPA speaking ConnectRPC over generated Protobuf clients (`web/src/gen/`).

### Strict Layering DAG

```mermaid
flowchart TD
    Routes["src/routes/ (Thin route composition & guards)"]
    Features["src/features/<area>/ (Domain pages, forms, models — strictly acyclic)"]
    CompApp["src/components/app/ (Shared app components)"]
    CompUI["src/components/ui/ (shadcn-style primitives)"]
    Hooks["src/hooks/ (Shared React hooks)"]
    Lib["src/lib/ (Pure helpers, transport, session, formatting)"]
    Gen["src/gen/ (Generated Connect/Protobuf TS)"]

    Routes --> Features
    Routes --> CompApp
    Features --> CompApp
    CompApp --> CompUI
    CompUI --> Hooks
    Hooks --> Lib
    Lib --> Gen
```

### Hard Web UI Rules

1. **No upward imports:**
   - `src/lib/**` may only import `src/gen/**` and `src/lib/**` (never `hooks`, `components`, `features`, `routes`, `mock`).
   - `src/hooks/**` may not import `components`, `features`, `routes`, or `mock`.
   - `src/components/ui/**` may not import `components/app`, `features`, `routes`, or `mock`.
   - `src/components/app/**` may not import `features`, `routes`, or `mock` (pass feature widgets such as `<WhatsNewNotice />` via slots from routes/features).
   - `src/features/**` may not import `routes` or `mock`.
   - `src/mock/**` is imported in production only by `src/main.tsx` (for `VITE_SYNCR_MOCK=1`).
2. **Acyclic feature graph:** Cross-feature imports inside `src/features/*` must form a DAG (zero feature-level cycles and zero runtime module cycles). Cross-cutting feature composition (such as rendering repository recovery dialogs inside `JobDetailPage`) is wired at the route layer (`src/routes/`) via render-prop/slot injection.
3. **Thin routes:** Files under `src/routes/**` declare route metadata, search validation, guards (`beforeLoad`), loaders, and page composition only—no `useQuery`/`useMutation` RPC calls or form state inside route files.
4. **Centralized transport & secrets:**
   - Only `src/lib/transport.ts` may call global `fetch` in production code.
   - All client-side cryptographic random generation uses `src/lib/random-secret.ts` (CSPRNG with rejection sampling).
5. **Capability-driven UI:** Remote/backend behavior is driven by `BackendCapabilities` (`capabilities.local`, `capabilities.noChecksum`, `capabilities.wrapper`, `Field.fixed`, `FieldKind.WRAPPED`), never hardcoded `backendType === "..."` checks. *(Explicit exception: `src/features/remotes/host-keys.tsx` handles the SFTP SSH host-key handshake probe.)*
6. **Docs bundle isolation (ADR 0023):**
   - Only `src/features/docs/manifest.ts` and `src/features/docs/load.ts` (plus `src/features/docs/virtual-modules.d.ts` and tests) may import `virtual:syncr-docs/*`.
   - `virtual:syncr-docs/*` must never land in the entry chunk (`web/docs-plugin/bundle.ts`), and `web/dist` must remain ≤ 6,000,000 bytes.
   - In-app help links use `DocLink`, `HelpLink`, and `docTarget`, statically type-checked against `web/src/features/docs/docs.gen.ts`.

---

## 8. Cross-Cutting Operational Invariants & Verification

### Operational Invariants

- **Generated code is committed and checked for drift:** Never hand-edit `gen/go/`, `web/src/gen/`, `internal/adapters/postgres/db/`, `web/src/routeTree.gen.ts`, or `web/src/features/docs/docs.gen.ts`. Edit the source and regenerate (`make generate`).
- **Cross-platform builds:** Both `GOOS=linux` and `GOOS=windows` must pass compilation and `golangci-lint` cleanly (platform-specific files use build tags).
- **Structured logging:** Every `slog` call uses static messages, key-value pairs only, and `snake_case` keys (`sloglint`).
- **Golden tool recordings:** Output parsers for `rclone` (`internal/worker/runner/rclone/testdata/`, `internal/worker/runner/rclonetool/testdata/`) and `restic` (`internal/worker/runner/restic/testdata/`) are pinned to recorded tool outputs and must be re-recorded whenever pinned tool versions bump.

### Automated Verification Tiers

| Tier | Scope | Enforcement Mechanism | Command |
|---|---|---|---|
| **Tier 1 (Compile & Lint)** | Go layering DAG, sibling isolation, test-helper & `devseed` prod bans, cross-OS (`linux` + `windows`), Protobuf lint, ESLint Web UI layer/virtual-doc/fetch/mock bans | `.golangci.yml` (`depguard`, `revive`, `sloglint`, `gochecknoglobals`, `gochecknoinits`), `buf.yaml`, `web/eslint.config.js` | `make lint`, `GOOS=windows golangci-lint run ./...`, `npm --prefix web run lint` |
| **Tier 2 (Unit & Architecture Tests)** | Zero `//nolint:depguard`, no ambient `time.Now()`/`time.Since()`/`time.Until()` in `app`/`controller`, no `os.Getenv` outside `cmd/`, `storetest` port coverage, Go ↔ Web backend/channel parity, `ARCHITECTURE.md` path freshness, Web UI zero-cycle DAG + thin-route + capability checks, ESLint import restrictions resolved per layer, worker eligibility cross-caller parity, worker startup mount-sweep ordering | `internal/archtest/arch_test.go`, `cmd/syncr-controller/eligibility_parity_test.go`, `cmd/syncr-worker/sources_test.go`, `web/docs-plugin/architecture.test.ts` | `go test -race ./...`, `make web-check` |
| **Tier 3 (Integration & Build Budgets)** | Postgres `EXPLAIN` plan checks (`Index Only Scan` on `jobs_totals_idx`, partial index usage), 64-bit counter check, real `rclone`/`restic`/MinIO/SFTP/FUSE E2E, docs link/chunk checks, 6 MB `web/dist` budget | `internal/adapters/postgres/schema_integration_test.go`, `internal/e2e/system/`, `web/docs-plugin/bundle.ts` | `go vet -tags integration ./...`, `make test-integration`, `npm --prefix web run build` |
