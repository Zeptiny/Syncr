/**
 * Restic maintenance in the dev mock (VITE_SYNCR_MOCK=1) and the test APIs,
 * matching the dev seed (internal/devseed/maintenance_data.go): workers of
 * this release report restic.day2 and the restic_stats probe (backup-host,
 * a release candidate, and the older workers do not); the history of the
 * NAS documents repository on nas-01 (a prune stopped by a lock that
 * restic on Ada's laptop held, the unlock with "remove all" that removed
 * it, a prune that stopped at a damaged index, the index repair, the prune
 * again with a warning, a forget of one snapshot, a tag that gave a
 * snapshot a new ID); the repositories' measured sizes, computed like the
 * seed's canned restic_stats answer (Archive 2019's measurement always
 * runs out of time, to show that error); and the controller's checks of
 * the four kinds, with its messages.
 */
import { create } from "@bufbuild/protobuf";
import { durationFromMs, timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, type ConnectRouter } from "@connectrpc/connect";

import {
  JobSchema,
  JobStatus,
  WorkerStatus,
  type Job,
  type JobDefinition,
  type Worker,
} from "@/gen/syncr/v1/api_pb";
import { JobErrorCode, type JobOutput } from "@/gen/syncr/v1/link_pb";
import type { Remote } from "@/gen/syncr/v1/remotes_pb";
import { ResticService } from "@/gen/syncr/v1/restic_pb";
import type { User } from "@/gen/syncr/v1/users_pb";
import { REMOTE_TAG_PREFIX } from "@/lib/remote-sources";
import { cleanTags, tagsProblem } from "@/lib/retention";
import { kindLabel } from "@/lib/status";
import { FEATURE_RESTIC_DAY2 } from "@/lib/workers";
import * as fx from "@/test/fixtures";

import type { RepoState } from "./m5";

const SEC = 1000;
const MIN = 60 * SEC;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;
const MiB = 1024 ** 2;
const ts = timestampFromMs;

type Violation = { field: string; message: string };

/** FEATURE is the link feature of workers that run the maintenance kinds. */
export const FEATURE = FEATURE_RESTIC_DAY2;
/** STATS_OP is the probe that measures a repository. */
export const STATS_OP = "restic_stats";

/** cases are the maintenance kinds by their definition's oneof case. */
export const cases: Record<string, string> = {
  resticUnlock: "restic_unlock",
  resticRepairIndex: "restic_repair_index",
  resticForgetSnapshots: "restic_forget_snapshots",
  resticTag: "restic_tag",
};

/** MUTATING are the kinds whose end may change a repository's size (restic.MutatingKinds). */
export const MUTATING = new Set([
  "restic_backup",
  "restic_forget",
  "restic_forget_snapshots",
  "restic_tag",
  "restic_prune",
  "restic_repair_index",
  "restic_delete_data",
]);

/** ids of the demo jobs. */
export const ids = {
  lockedPrune: "d2a7c0de-1c0d-4e9f-8a7b-0000000000d1",
  unlock: "d2a7c0de-1c0d-4e9f-8a7b-0000000000d2",
  brokenPrune: "d2a7c0de-1c0d-4e9f-8a7b-0000000000d3",
  repairIndex: "d2a7c0de-1c0d-4e9f-8a7b-0000000000d4",
  stalePrune: "d2a7c0de-1c0d-4e9f-8a7b-0000000000d5",
  forgetOne: "d2a7c0de-1c0d-4e9f-8a7b-0000000000d6",
  tag: "d2a7c0de-1c0d-4e9f-8a7b-0000000000d7",
};

/** The workers' messages of the demo, as the dev seed has them. */
export const messages = {
  locked: (created: string) =>
    `restic prune: repository is locked by another operation (exit code 11): lock held by PID 48213 on ada-laptop (user ada), created ${created} (3m12s ago), storage ID 5b0f2c1e; it is not stale, so the worker left it in place`,
  brokenPack:
    "restic prune: command failed (exit code 1): Fatal: pack size does not match calculated size from index (pack 766d7134: calculated size 16781429 does not match real size 16781437); restic says to repair the index (restic repair index), then prune again",
  staleWarning: "removed 1 stale lock left by an earlier restic run, then ran restic again",
};

/**
 * applyWorkers lets the workers of this release run the maintenance kinds
 * and measure repositories: those with restic, except backup-host (a
 * release candidate, outdated).
 */
export function applyWorkers(workers: Worker[]): void {
  for (const w of workers) {
    if (!w.info?.features.includes("restic.v2") || w.id === fx.ids.backupHost) continue;
    if (!w.info.features.includes(FEATURE)) w.info.features.push(FEATURE);
    if (!w.info.probeOps.includes(STATS_OP)) w.info.probeOps.push(STATS_OP);
    for (const k of Object.values(cases)) if (!w.info.jobKinds.includes(k)) w.info.jobKinds.push(k);
  }
}

/**
 * statsOf is what restic stats --mode=raw-data reports of a repository, as
 * the seed computes it: what its first backup read plus a twentieth of it
 * for every later one, compressed to two thirds, in blobs of about 1 MiB.
 */
export function statsOf(r: RepoState): { raw: bigint; uncompressed: bigint; blobs: bigint } {
  const n = r.snapshots.length;
  const first = r.snapshots.at(-1)?.summary;
  if (n === 0 || !first) return { raw: 0n, uncompressed: 0n, blobs: 0n };
  const processed = Number(first.totalBytesProcessed);
  const uncompressed = Math.round(processed + (n - 1) * (processed / 20));
  const raw = Math.round((uncompressed / 3) * 2);
  return {
    raw: BigInt(raw),
    uncompressed: BigInt(uncompressed),
    blobs: BigInt(Math.round(uncompressed / MiB) + Number(first.totalFilesProcessed)),
  };
}

/** measure records a measurement of r taken at "at". */
function measure(r: RepoState, at: number): void {
  const s = r.repo.stats!;
  const m = statsOf(r);
  s.rawSizeBytes = m.raw;
  s.uncompressedSizeBytes = m.uncompressed;
  s.blobCount = m.blobs;
  s.statsRefreshedAt = ts(at);
  s.statsStale = false;
}

/**
 * applyStats gives the demo repositories their measured sizes: Photos
 * vault measured two days ago, NAS documents a week ago and changed since
 * (out of date), Archive 2019 a month ago; the others are not measured
 * yet (stale, as the controller says of figures never taken).
 */
export function applyStats(repositories: RepoState[], now: number): void {
  const ago: Record<string, number> = {
    "7d3a1c9e-5b2f-4a6d-8c1e-3f5a7b9d1e01": 2 * DAY,
    "7d3a1c9e-5b2f-4a6d-8c1e-3f5a7b9d1e02": 7 * DAY,
    "7d3a1c9e-5b2f-4a6d-8c1e-3f5a7b9d1e05": 30 * DAY,
  };
  for (const r of repositories) {
    const s = r.repo.stats;
    if (!s) continue;
    const a = ago[r.repo.id];
    if (a === undefined) {
      s.statsStale = true;
      continue;
    }
    measure(r, now - a);
    // NAS documents had jobs since (the maintenance history).
    if (r.repo.id === "7d3a1c9e-5b2f-4a6d-8c1e-3f5a7b9d1e02") s.statsStale = true;
  }
}

/** hex64 is a deterministic full snapshot ID from a seed. */
function hex64(seed: number): string {
  let x = seed >>> 0 || 1;
  let s = "";
  while (s.length < 64) {
    x ^= x << 13;
    x ^= x >>> 17;
    x ^= x << 5;
    s += ((x >>> 0) % 16).toString(16);
  }
  return s;
}

/** short is the first eight characters of an ID, as the controller's titles show it. */
const short = (id: string) => id.slice(0, 8);

/**
 * history plays the dev seed's maintenance on NAS documents: it removes the
 * forgotten snapshot from the repository, gives the tagged one its new ID
 * and tag, and returns the jobs, oldest first.
 */
export function history(now: number, docs: RepoState): Job[] {
  const forgotten = docs.snapshots[2];
  const tagged = docs.snapshots[5];
  if (!forgotten || !tagged) return [];
  const newId = hex64(0x7a66ed);
  const oldId = tagged.id;
  docs.snapshots = docs.snapshots
    .filter((s) => s !== forgotten)
    .map((s) => (s === tagged ? { ...s, id: newId, tags: [...s.tags, "keep"] } : s));
  const ref = { id: docs.repo.id, name: docs.repo.name, deleted: false };
  const remotes = docs.repo.remote ? [docs.repo.remote] : [];
  const name = docs.repo.name;
  const job = (p: {
    id: string;
    kind: string;
    ago: number;
    run: number;
    title: string;
    definition: JobDefinition["operation"];
    status?: JobStatus;
    output?: JobOutput["output"];
    error?: [JobErrorCode, string];
    exitCode?: number;
    warnings?: string[];
    details?: [string, string][];
  }): Job => {
    const created = now - p.ago;
    const started = created + 2 * SEC;
    return create(JobSchema, {
      id: p.id,
      workerId: fx.ids.nas,
      kind: p.kind,
      status: p.status ?? JobStatus.SUCCEEDED,
      ownerId: fx.ids.admin,
      createdAt: ts(created),
      dispatchedAt: ts(created + SEC),
      startedAt: ts(started),
      finishedAt: ts(started + p.run),
      definition: { operation: p.definition },
      title: p.title,
      repository: ref,
      remotes,
      output: p.output ? { output: p.output } : undefined,
      error: p.error ? { code: p.error[0], message: p.error[1] } : undefined,
      exitCode: p.exitCode,
      warnings: p.warnings ?? [],
      details: (p.details ?? []).map(([label, value]) => ({ label, value })),
      stats: { elapsed: durationFromMs(p.run) },
    });
  };
  const prune = { case: "resticPrune", value: { repositoryId: docs.repo.id } } as const;
  const lockedAgo = 5 * DAY + 3 * HOUR;
  const created = new Date(now - lockedAgo - 3 * MIN - 12 * SEC)
    .toISOString()
    .replace("T", " ")
    .slice(0, 19);
  return [
    job({
      id: ids.lockedPrune,
      kind: "restic_prune",
      ago: lockedAgo,
      run: 3 * SEC,
      title: `Prune ${name}`,
      definition: prune as never,
      status: JobStatus.FAILED,
      exitCode: 11,
      error: [JobErrorCode.REPOSITORY_LOCKED, messages.locked(created)],
    }),
    job({
      id: ids.unlock,
      kind: "restic_unlock",
      ago: 5 * DAY + 2 * HOUR,
      run: 4 * SEC,
      title: `Unlock ${name} (remove all locks)`,
      definition: {
        case: "resticUnlock",
        value: { repositoryId: docs.repo.id, removeAll: true },
      } as never,
      output: { case: "resticUnlock", value: { removedLocks: 1, remainingLocks: 0 } } as never,
      details: [
        ["Removed", "1 lock"],
        ["Remaining", "0 locks"],
      ],
    }),
    job({
      id: ids.brokenPrune,
      kind: "restic_prune",
      ago: 4 * DAY + 20 * HOUR,
      run: 41 * SEC,
      title: `Prune ${name}`,
      definition: prune as never,
      status: JobStatus.FAILED,
      exitCode: 1,
      error: [JobErrorCode.INDEX_REPAIR_NEEDED, messages.brokenPack],
    }),
    job({
      id: ids.repairIndex,
      kind: "restic_repair_index",
      ago: 4 * DAY + 19 * HOUR,
      run: 2 * MIN + 12 * SEC,
      title: `Repair index of ${name}`,
      definition: { case: "resticRepairIndex", value: { repositoryId: docs.repo.id } } as never,
      output: { case: "resticRepairIndex", value: { readAllPacks: false } } as never,
      details: [["Mode", "Standard"]],
    }),
    job({
      id: ids.stalePrune,
      kind: "restic_prune",
      ago: 4 * DAY + 18 * HOUR,
      run: 3 * MIN + 5 * SEC,
      title: `Prune ${name}`,
      definition: prune as never,
      warnings: [messages.staleWarning],
    }),
    job({
      id: ids.forgetOne,
      kind: "restic_forget_snapshots",
      ago: 3 * DAY + 5 * HOUR,
      run: 6 * SEC,
      title: `Forget snapshot ${short(forgotten.id)} from ${name}`,
      definition: {
        case: "resticForgetSnapshots",
        value: { repositoryId: docs.repo.id, snapshotIds: [forgotten.id] },
      } as never,
      output: {
        case: "resticForgetSnapshots",
        value: { removedSnapshotIds: [forgotten.id], keptCount: 0 },
      } as never,
      details: [
        ["Removed", "1 snapshot"],
        ["Kept", "0 snapshots"],
      ],
    }),
    job({
      id: ids.tag,
      kind: "restic_tag",
      ago: 2 * DAY + 4 * HOUR,
      run: 5 * SEC,
      title: `Tag snapshot ${short(oldId)} in ${name}`,
      definition: {
        case: "resticTag",
        value: { repositoryId: docs.repo.id, snapshotIds: [oldId], addTags: ["keep"] },
      } as never,
      output: {
        case: "resticTag",
        value: {
          changedSnapshots: 1,
          changes: [{ oldSnapshotId: oldId, newSnapshotId: newId }],
        },
      } as never,
      details: [
        ["Changed", "1 snapshot"],
        ["New ID", `${short(oldId)} → ${short(newId)}`],
      ],
    }),
  ];
}

/** title names a maintenance definition as the controller does (jobkind Describe). */
export function title(def: JobDefinition | undefined, name: string): string | undefined {
  const op = def?.operation;
  const ids = (list: string[]) =>
    list.length === 1 ? `snapshot ${short(list[0])}` : `${list.length} snapshots`;
  switch (op?.case) {
    case "resticUnlock":
      return `Unlock ${name}${op.value.removeAll ? " (remove all locks)" : ""}`;
    case "resticRepairIndex":
      return `Repair index of ${name}${op.value.readAllPacks ? " (read all packs)" : ""}`;
    case "resticForgetSnapshots":
      return `Forget ${ids(op.value.snapshotIds)} from ${name}${op.value.prune ? ", then prune" : ""}${op.value.dryRun ? " (dry run)" : ""}`;
    case "resticTag":
      return `Tag ${ids(op.value.snapshotIds)} in ${name}`;
    default:
      return undefined;
  }
}

/** snapshotIdsViolations checks snapshot IDs as jobkind's checkFullSnapshotIDs does. */
function snapshotIdsViolations(field: string, list: string[]): Violation[] {
  if (list.length === 0) return [{ field, message: "needs at least one snapshot ID" }];
  if (list.length > 100) return [{ field, message: "must have at most 100 snapshot IDs" }];
  const seen = new Set<string>();
  return list.flatMap((id, i) => {
    const f = `${field}[${i}]`;
    if (!/^[0-9a-f]{64}$/.test(id))
      return [{ field: f, message: "must be a full 64-character lowercase hex snapshot ID" }];
    if (seen.has(id)) return [{ field: f, message: "is listed twice" }];
    seen.add(id);
    return [];
  });
}

const unschedulable: Record<string, string> = {
  resticUnlock: "unlocks are run on demand",
  resticRepairIndex: "index repairs are run on demand",
  resticForgetSnapshots: "forgetting specific snapshots is run on demand",
  resticTag: "tagging snapshots is run on demand",
};

/**
 * check returns the problems of a maintenance definition, like the API: a
 * schedule refuses the four kinds; snapshot IDs and tags follow jobkind's
 * rules; a chosen worker without restic.day2 must be upgraded.
 */
export function check(
  def: JobDefinition | undefined,
  opts: { forSchedule: boolean; workers: Worker[]; workerId?: string },
): Violation[] {
  const op = def?.operation;
  if (!op?.case || !(op.case in cases)) return [];
  const kind = cases[op.case];
  const field = `definition.${kind}`;
  if (opts.forSchedule) return [{ field, message: unschedulable[op.case] }];
  const v: Violation[] = [];
  if (op.case === "resticForgetSnapshots")
    v.push(...snapshotIdsViolations(`${field}.snapshot_ids`, op.value.snapshotIds));
  if (op.case === "resticTag") {
    v.push(...snapshotIdsViolations(`${field}.snapshot_ids`, op.value.snapshotIds));
    const { addTags: add, removeTags: remove } = op.value;
    if (add.length === 0 && remove.length === 0)
      v.push({ field: `${field}.add_tags`, message: "needs at least one tag to add or remove" });
    for (const [list, name] of [
      [add, "add_tags"],
      [remove, "remove_tags"],
    ] as const) {
      list.forEach((t, i) => {
        const f = `${field}.${name}[${i}]`;
        const problem = tagsProblem([t]);
        if (t === "") v.push({ field: f, message: "must not be empty" });
        else if (problem) v.push({ field: f, message: problem });
        else if (t.startsWith(REMOTE_TAG_PREFIX))
          v.push({
            field: f,
            message: `must not start with "${REMOTE_TAG_PREFIX}": Syncr manages remote-source tags`,
          });
        else if (name === "remove_tags" && add.includes(t))
          v.push({ field: f, message: "cannot both add and remove the same tag" });
      });
    }
  }
  const w = opts.workers.find((x) => x.id === opts.workerId);
  if (w?.info && !w.info.features.includes(FEATURE))
    v.push({
      field: "worker_id",
      message: `worker "${w.name}" must be upgraded to run ${kindLabel(kind).toLowerCase()} jobs`,
    });
  return v;
}

/**
 * finish plays a finished maintenance job on its repository, as a worker
 * would report it: an unlock removes one stale lock; a forget removes the
 * chosen snapshots that are there (a dry run only lists them); a tag gives
 * every snapshot it changes a new ID. It reports whether the job was one.
 */
export function finish(j: Job, r: RepoState): boolean {
  const op = j.definition?.operation;
  if (!op?.case || !(op.case in cases)) return false;
  const detail = (label: string, value: string) => ({
    $typeName: "syncr.v1.JobDetail" as const,
    label,
    value,
  });
  const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? "" : "s"}`;
  const notFound = (missing: string[]) => {
    j.status = JobStatus.FAILED;
    j.error = {
      $typeName: "syncr.v1.JobError",
      code: JobErrorCode.NOT_FOUND,
      message: `requested snapshot(s) not found: ${missing.map(short).join(", ")}`,
    };
  };
  switch (op.case) {
    case "resticUnlock":
      j.output = {
        $typeName: "syncr.v1.JobOutput",
        output: {
          case: "resticUnlock",
          value: { $typeName: "syncr.v1.ResticUnlockOutput", removedLocks: 1, remainingLocks: 0 },
        },
      };
      j.details = [detail("Removed", "1 lock"), detail("Remaining", "0 locks")];
      return true;
    case "resticRepairIndex":
      j.output = {
        $typeName: "syncr.v1.JobOutput",
        output: {
          case: "resticRepairIndex",
          value: {
            $typeName: "syncr.v1.ResticRepairIndexOutput",
            readAllPacks: op.value.readAllPacks,
          },
        },
      };
      j.details = [detail("Mode", op.value.readAllPacks ? "Read all packs" : "Standard")];
      return true;
    case "resticForgetSnapshots": {
      const wanted = new Set(op.value.snapshotIds);
      const found = r.snapshots.filter((s) => wanted.has(s.id)).map((s) => s.id);
      if (found.length === 0) {
        notFound([...wanted]);
        return true;
      }
      if (!op.value.dryRun) {
        r.snapshots = r.snapshots.filter((s) => !wanted.has(s.id));
        r.stale = true;
      }
      j.output = {
        $typeName: "syncr.v1.JobOutput",
        output: {
          case: "resticForgetSnapshots",
          value: {
            $typeName: "syncr.v1.ResticForgetOutput",
            removedSnapshotIds: found,
            keptCount: 0,
          },
        },
      };
      j.warnings = [...wanted]
        .filter((id) => !found.includes(id))
        .map((id) => `snapshot ${short(id)} was not found and was ignored`);
      j.details = [
        detail(op.value.dryRun ? "Would remove" : "Removed", count(found.length, "snapshot")),
        detail("Kept", "0 snapshots"),
      ];
      return true;
    }
    case "resticTag": {
      const add = cleanTags(op.value.addTags);
      const remove = cleanTags(op.value.removeTags);
      const wanted = new Set(op.value.snapshotIds);
      const changes: { oldSnapshotId: string; newSnapshotId: string }[] = [];
      let found = 0;
      r.snapshots = r.snapshots.map((s, i) => {
        if (!wanted.has(s.id)) return s;
        found++;
        const tags = [...s.tags.filter((t) => !remove.includes(t))];
        for (const t of add) if (!tags.includes(t)) tags.push(t);
        if (tags.length === s.tags.length && tags.every((t) => s.tags.includes(t))) return s;
        const id = hex64((Date.now() & 0xffffff) + i * 7919);
        changes.push({ oldSnapshotId: s.id, newSnapshotId: id });
        return { ...s, id, tags };
      });
      if (found === 0) {
        notFound([...wanted]);
        return true;
      }
      r.stale = true;
      j.output = {
        $typeName: "syncr.v1.JobOutput",
        output: {
          case: "resticTag",
          value: {
            $typeName: "syncr.v1.ResticTagOutput",
            changedSnapshots: changes.length,
            changes: changes.map((c) => ({ $typeName: "syncr.v1.ResticTagChange", ...c })),
          },
        },
      };
      j.details = [
        detail("Changed", count(changes.length, "snapshot")),
        ...(changes.length === 1
          ? [
              detail(
                "New ID",
                `${short(changes[0].oldSnapshotId)} → ${short(changes[0].newSnapshotId)}`,
              ),
            ]
          : changes.length > 1
            ? [detail("New IDs", count(changes.length, "snapshot"))]
            : []),
      ];
      return true;
    }
    default:
      return false;
  }
}

/** MaintenanceDeps is what the mock's RefreshRepositoryStats needs. */
export interface MaintenanceDeps {
  me: () => User;
  workers: Worker[];
  remotes: () => Remote[];
  repositories: () => RepoState[];
  invalid: (v: Violation[]) => ConnectError;
  sleep: (ms: number) => Promise<void>;
  /** probeDelay is how long a measurement takes (default 1200 ms; tests use 0). */
  probeDelay?: number;
}

/** ARCHIVE_2019 is the repository whose measurement runs out of time. */
const ARCHIVE_2019 = "7d3a1c9e-5b2f-4a6d-8c1e-3f5a7b9d1e05";

/**
 * registerMaintenance adds RefreshRepositoryStats: it measures one of the
 * user's repositories through the chosen worker, or nas-01 (or the first
 * usable one) when Syncr chooses, with the controller's errors.
 */
export function registerMaintenance(router: ConnectRouter, d: MaintenanceDeps): void {
  router.rpc(ResticService.method.refreshRepositoryStats, async (req) => {
    const u = d.me();
    const r = d
      .repositories()
      .find((x) => !x.deleted && x.ownerId === u.id && x.repo.id === req.repositoryId);
    if (!r) throw new ConnectError("repository not found", Code.NotFound);
    const op = `refresh repository stats of repository ${r.repo.id}`;
    if (r.repo.deleting)
      throw new ConnectError(
        `${op}: the repository's data is being deleted; cancel job ${r.repo.deletionJobId} first`,
        Code.FailedPrecondition,
      );
    const usable = (w: Worker) =>
      w.status === WorkerStatus.ONLINE && !!w.info?.probeOps.includes(STATS_OP);
    let w: Worker | undefined;
    if (req.workerId) {
      w = d.workers.find((x) => x.id === req.workerId);
      if (!w) throw new ConnectError("worker not found", Code.NotFound);
      if (w.status !== WorkerStatus.ONLINE)
        throw new ConnectError(`${op}: worker ${w.name} is offline`, Code.Unavailable);
      if (!usable(w))
        throw new ConnectError(
          `${op}: measure the repository: worker ${w.name} cannot do this; upgrade it`,
          Code.FailedPrecondition,
        );
    } else {
      const local = !!fx.backends.find(
        (b) => b.id === d.remotes().find((x) => x.id === r.repo.remoteId)?.backendType,
      )?.capabilities?.local;
      if (local)
        throw d.invalid([
          { field: "worker_id", message: "choose the worker whose disk holds this repository" },
        ]);
      const list = d.workers.filter(usable).sort((a, b) => a.name.localeCompare(b.name));
      w = list.find((x) => x.id === fx.ids.nas) ?? list[0];
      if (!w)
        throw new ConnectError(
          `${op}: measure the repository: no usable worker; upgrade a worker`,
          Code.FailedPrecondition,
        );
    }
    await d.sleep(d.probeDelay ?? 1200);
    if (r.repo.id === ARCHIVE_2019)
      throw new ConnectError(
        `${op}: measure the repository: unavailable: restic stats did not finish within 45s on worker "${w.name}"; the repository's cache on that worker may be cold: try again on the worker that runs the repository's backups`,
        Code.Unavailable,
      );
    measure(r, Date.now());
    return { repository: r.repo, worker: { id: w.id, name: w.name } };
  });
}
