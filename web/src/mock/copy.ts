/**
 * Copies of snapshots (restic_copy) in the dev mock (VITE_SYNCR_MOCK=1)
 * and the test APIs, matching the dev seed (internal/devseed/copy_data.go):
 * workers of this release report restic.copy (backup-host, a release
 * candidate, and the older workers do not); the repository "Offsite B2"
 * holds a copy of each snapshot of NAS documents; three copies by hand
 * (the first copied every snapshot there was, the same copy again skipped
 * them all, a third met a lock that restic on Ada's laptop held in the
 * source) and the schedule "Daily offsite copy" with two runs; the
 * controller's checks of a copy, with its messages; and what a copy does
 * when it ends: every source snapshot the destination has no copy of gets
 * one, under a new ID.
 */
import { create } from "@bufbuild/protobuf";
import { durationFromMs, timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";

import {
  JobSchema,
  JobStatus,
  type Job,
  type JobDefinition,
  type Worker,
} from "@/gen/syncr/v1/api_pb";
import {
  JobErrorCode,
  ResticSnapshotSchema,
  type JobOutput,
  type ResticSnapshot,
} from "@/gen/syncr/v1/link_pb";
import { RepositorySchema } from "@/gen/syncr/v1/restic_pb";
import {
  MissedRunAction,
  OverlapPolicy,
  ScheduleRunSchema,
  ScheduleRunStatus,
  ScheduleRunTrigger,
  ScheduleSchema,
  type Schedule,
  type ScheduleRun,
} from "@/gen/syncr/v1/schedules_pb";
import { cleanTags, hostProblem, tagsProblem } from "@/lib/retention";
import { FEATURE_RESTIC_COPY } from "@/lib/workers";
import * as fx from "@/test/fixtures";

import type { RepoState } from "./m5";

const SEC = 1000;
const MIN = 60 * SEC;
const HOUR = 60 * MIN;
const ts = timestampFromMs;

type Violation = { field: string; message: string };

/** KIND is the job kind of a copy. */
export const KIND = "restic_copy";
/** FEATURE is the link feature of workers that run copies. */
export const FEATURE = FEATURE_RESTIC_COPY;

/** ids of the demo objects. */
export const ids = {
  offsite: "7d3a1c9e-5b2f-4a6d-8c1e-3f5a7b9d1e08",
  firstCopy: "c0b1e5a0-1c0d-4e9f-8a7b-0000000000c1",
  copyAgain: "c0b1e5a0-1c0d-4e9f-8a7b-0000000000c2",
  lockedCopy: "c0b1e5a0-1c0d-4e9f-8a7b-0000000000c3",
  schedule: "4b8f0d2a-6c1e-4f3a-9d5b-7e2c1a0f3b21",
};

/** OFFSITE is the destination's name; SCHEDULE_NAME the daily copy's. */
export const OFFSITE = "Offsite B2";
export const SCHEDULE_NAME = "Daily offsite copy";

// When things happened, counted back from now as the seed does.
const offsiteAge = 50 * HOUR;
const firstAgo = 49 * HOUR;
const againAgo = 48 * HOUR;
const lockedAgo = 46 * HOUR;
const scheduleAge = 44 * HOUR;
const lastRunAgo = 5 * HOUR;

/** messages are the workers' messages of the demo, as the dev seed has them. */
export const messages = {
  locked: (created: string) =>
    `restic copy: repository is locked by another operation (exit code 11): source repository: exclusive lock held by PID 48290 on ada-laptop (user ada), created ${created} (1m4s ago), storage ID 9d3e7a10; it is not stale, so the worker left it in place`,
};

/**
 * applyWorkers lets the workers of this release run copies: those with
 * restic, except backup-host (a release candidate, outdated).
 */
export function applyWorkers(workers: Worker[]): void {
  for (const w of workers) {
    if (!w.info?.features.includes("restic.v2") || w.id === fx.ids.backupHost) continue;
    if (!w.info.features.includes(FEATURE)) w.info.features.push(FEATURE);
    if (!w.info.jobKinds.includes(KIND)) w.info.jobKinds.push(KIND);
  }
}

/** copyId is the ID of the copy, in the repository with ID repo, of the snapshot source. */
export function copyId(repo: string, source: string): string {
  let x = 2166136261;
  for (const ch of `${repo} ${source}`) x = Math.imul(x ^ ch.charCodeAt(0), 16777619) >>> 0;
  let s = "";
  while (s.length < 64) {
    x ^= x << 13;
    x ^= x >>> 17;
    x ^= x << 5;
    s += ((x >>> 0) % 16).toString(16);
  }
  return s;
}

/** copyOf is the copy of snapshot s in the repository with ID repo: a new ID, no parent. */
function copyOf(repo: string, s: ResticSnapshot): ResticSnapshot {
  return create(ResticSnapshotSchema, { ...s, id: copyId(repo, s.id), parent: "" });
}

const at = (s: ResticSnapshot) => Number(s.time?.seconds ?? 0n) * 1000;

/**
 * repository builds "Offsite B2" on the B2 remote: a copy of every
 * snapshot of docs (the NAS documents, as they are after the maintenance
 * history if it was applied) taken before the schedule's last run.
 */
export function repository(now: number, docs: RepoState): RepoState {
  const b2 = fx.remotes(now).find((r) => r.id === fx.ids.b2);
  const snaps = docs.snapshots
    .filter((s) => at(s) < now - lastRunAgo)
    .map((s) => copyOf(ids.offsite, s));
  const latest = snaps[0];
  return {
    ownerId: fx.ids.admin,
    snapshots: snaps,
    tree: docs.tree,
    refreshedAt: now - 20 * MIN,
    stale: false,
    deleted: false,
    repo: create(RepositorySchema, {
      id: ids.offsite,
      name: OFFSITE,
      description: "Copies of the NAS documents, off site.",
      remoteId: fx.ids.b2,
      path: "restic/offsite",
      remote: { id: fx.ids.b2, name: b2?.name ?? "B2", backendType: b2?.backendType ?? "b2" },
      resticId: copyId("restic-id", ids.offsite),
      formatVersion: 2,
      createdAt: ts(now - offsiteAge),
      updatedAt: ts(now - offsiteAge),
      version: 1n,
      stats: {
        snapshotCount: snaps.length,
        latestSnapshotAt: latest?.time,
        latestSnapshotBytes: latest?.summary?.totalBytesProcessed ?? 0n,
        snapshotsRefreshedAt: ts(now - 20 * MIN),
        snapshotsStale: false,
        statsStale: true,
      },
    }),
  };
}

/** output is what a copy reported: the snapshots it saved (source → copy) and how many it skipped. */
export function output(
  dst: string,
  copied: ResticSnapshot[],
  skipped: number,
): JobOutput["output"] {
  return {
    case: "resticCopy",
    value: {
      $typeName: "syncr.v1.ResticCopyOutput",
      copied: copied.map((s) => ({
        $typeName: "syncr.v1.ResticCopiedSnapshot" as const,
        sourceSnapshotId: s.id.slice(0, 8),
        snapshotId: copyId(dst, s.id).slice(0, 8),
      })),
      copiedCount: copied.length,
      skippedCount: skipped,
    },
  };
}

/** details are the controller's summary rows of a copy (jobkind's Summarize). */
function details(o: JobOutput["output"]): [string, string][] {
  if (o.case !== "resticCopy") return [];
  const count = (n: number) => `${n} snapshot${n === 1 ? "" : "s"}`;
  const rows: [string, string][] = [
    ["Copied", count(o.value.copiedCount)],
    ["Skipped", count(o.value.skippedCount)],
  ];
  const [one] = o.value.copied;
  if (o.value.copiedCount === 1 && one)
    rows.push(["Snapshot", `${one.sourceSnapshotId} → ${one.snapshotId}`]);
  return rows;
}

/** History is the demo's copies: the destination's schedule, its runs and every copy job. */
export interface History {
  schedule: Schedule;
  runs: ScheduleRun[];
  jobs: Job[];
}

const definition = (src: string, dst: string) =>
  ({
    operation: {
      case: "resticCopy",
      value: { sourceRepositoryId: src, destinationRepositoryId: dst },
    },
  }) as unknown as JobDefinition;

/**
 * history builds the copies of docs into offsite: the three by hand
 * (all copied, all skipped, locked on the source) and the daily schedule's
 * two runs (29 hours ago nothing new, 5 hours ago the newest snapshot).
 */
export function history(now: number, docs: RepoState, offsite: RepoState): History {
  const srcRef = { id: docs.repo.id, name: docs.repo.name, deleted: false };
  const dstRef = { id: offsite.repo.id, name: offsite.repo.name, deleted: false };
  const remotes = [docs.repo.remote, offsite.repo.remote].filter((r) => !!r);
  const title = `Copy snapshots from ${docs.repo.name} to ${offsite.repo.name}`;
  // The source's snapshots taken before a time, oldest first.
  const before = (t: number) => docs.snapshots.filter((s) => at(s) < t).reverse();
  const jobs: Job[] = [];
  const job = (p: {
    id: string;
    ago: number;
    run: number;
    status?: JobStatus;
    out?: JobOutput["output"];
    error?: [JobErrorCode, string];
    exitCode?: number;
    scheduled?: boolean;
  }): Job => {
    const created = now - p.ago;
    const started = created + 2 * SEC;
    const j = create(JobSchema, {
      id: p.id,
      workerId: fx.ids.nas,
      kind: KIND,
      status: p.status ?? JobStatus.SUCCEEDED,
      ownerId: fx.ids.admin,
      createdAt: ts(created),
      dispatchedAt: ts(created + SEC),
      startedAt: ts(started),
      finishedAt: ts(started + p.run),
      definition: definition(docs.repo.id, offsite.repo.id),
      title,
      repository: dstRef,
      sourceRepository: srcRef,
      remotes,
      output: p.out ? { output: p.out } : undefined,
      details: (p.out ? details(p.out) : []).map(([label, value]) => ({ label, value })),
      error: p.error ? { code: p.error[0], message: p.error[1] } : undefined,
      exitCode: p.exitCode ?? (p.error ? undefined : 0),
      stats: { elapsed: durationFromMs(p.run) },
      scheduleId: p.scheduled ? ids.schedule : "",
      schedule: p.scheduled ? { id: ids.schedule, name: SCHEDULE_NAME } : undefined,
    });
    jobs.push(j);
    return j;
  };
  const first = before(now - firstAgo);
  job({
    id: ids.firstCopy,
    ago: firstAgo,
    run: 4 * MIN + 18 * SEC,
    out: output(offsite.repo.id, first, 0),
  });
  job({
    id: ids.copyAgain,
    ago: againAgo,
    run: 9 * SEC,
    out: output(offsite.repo.id, [], first.length),
  });
  const created = new Date(now - lockedAgo - 64 * SEC).toISOString().replace("T", " ").slice(0, 19);
  job({
    id: ids.lockedCopy,
    ago: lockedAgo,
    run: 3 * SEC,
    status: JobStatus.FAILED,
    exitCode: 11,
    error: [JobErrorCode.REPOSITORY_LOCKED, messages.locked(created)],
  });

  // The schedule's runs: each copies what was taken since the one before.
  const runs: ScheduleRun[] = [];
  const last = now - lastRunAgo;
  const fires = [last - 24 * HOUR, last];
  let since = now - firstAgo;
  fires.forEach((t, n) => {
    const all = before(t);
    const fresh = all.filter((s) => at(s) >= since);
    since = t;
    const j = job({
      id: `c0b1e5a0-1c0d-4e9f-8a7b-0000000001${n.toString(16).padStart(2, "0")}`,
      ago: now - t,
      run: (40 + n * 37) * SEC,
      out: output(offsite.repo.id, fresh, all.length - fresh.length),
      scheduled: true,
    });
    runs.push(
      create(ScheduleRunSchema, {
        id: `e6f7c0b1-1c0d-4e9f-8a7b-0000000001${n.toString(16).padStart(2, "0")}`,
        scheduleId: ids.schedule,
        trigger: ScheduleRunTrigger.CRON,
        scheduledFor: ts(t),
        deadline: ts(t + 6 * HOUR),
        status: ScheduleRunStatus.LAUNCHED,
        workerId: fx.ids.nas,
        jobId: j.id,
        jobStatus: j.status,
        createdAt: ts(t),
        updatedAt: ts(t + 2 * SEC),
      }),
    );
  });
  const d = new Date(last);
  const schedule = create(ScheduleSchema, {
    id: ids.schedule,
    ownerId: fx.ids.admin,
    name: SCHEDULE_NAME,
    description: "Copy the new snapshots of the NAS documents to B2 every day.",
    cron: `${d.getUTCMinutes()} ${d.getUTCHours()} * * *`,
    timezone: "UTC",
    target: { target: { case: "workerId", value: fx.ids.nas } },
    missedRun: { action: MissedRunAction.RUN_LATE, maxDelay: durationFromMs(6 * HOUR) },
    overlap: OverlapPolicy.SKIP,
    enabled: true,
    definition: definition(docs.repo.id, offsite.repo.id),
    remotes,
    repository: dstRef,
    sourceRepository: srcRef,
    nextRunAt: ts(last + 24 * HOUR),
    lastFiredAt: ts(last),
    createdAt: ts(now - scheduleAge),
    updatedAt: ts(now - scheduleAge),
    version: 1n,
  });
  return { schedule, runs: runs.reverse(), jobs };
}

/** title names a copy as the controller does (jobkind Describe). */
export function title(
  def: JobDefinition | undefined,
  name: (id: string) => string,
): string | undefined {
  const op = def?.operation;
  if (op?.case !== "resticCopy") return undefined;
  const n = op.value.snapshotIds.length;
  const what =
    n === 0
      ? "snapshots"
      : n === 1
        ? `snapshot ${op.value.snapshotIds[0].slice(0, 8)}`
        : `${n} snapshots`;
  return `Copy ${what} from ${name(op.value.sourceRepositoryId)} to ${name(op.value.destinationRepositoryId)}`;
}

/** CheckDeps is what check needs of the mock. */
export interface CheckDeps {
  forSchedule: boolean;
  /** mine are the caller's live repositories. */
  mine: RepoState[];
  workers: Worker[];
  workerId?: string;
}

/**
 * check returns the problems of a copy, like the API: both repositories
 * must be the caller's (NOT_FOUND otherwise) and not being deleted
 * (FAILED_PRECONDITION), not the same one nor two records of one restic
 * repository; snapshot IDs are one-shot (a schedule refuses them) and
 * full; the filters follow jobkind's rules; a chosen worker without
 * restic.copy must be upgraded.
 */
export function check(def: JobDefinition | undefined, d: CheckDeps): Violation[] {
  const op = def?.operation;
  if (op?.case !== "resticCopy") return [];
  const field = "definition.restic_copy";
  const c = op.value;
  const v: Violation[] = [];
  const repo = (id: string, name: string) => {
    if (!id) {
      v.push({ field: `${field}.${name}`, message: "is required" });
      return undefined;
    }
    const r = d.mine.find((x) => x.repo.id === id);
    if (!r) throw new ConnectError("repository not found", Code.NotFound);
    if (r.repo.deleting)
      throw new ConnectError(
        `the data of repository ${r.repo.name} is being deleted`,
        Code.FailedPrecondition,
      );
    return r;
  };
  const src = repo(c.sourceRepositoryId, "source_repository_id");
  const dst = repo(c.destinationRepositoryId, "destination_repository_id");
  if (src && dst && src === dst)
    v.push({
      field: `${field}.destination_repository_id`,
      message: "must be another repository than the source",
    });
  else if (src && dst && src.repo.resticId === dst.repo.resticId)
    v.push({
      field: `${field}.destination_repository_id`,
      message: "is the same restic repository as the source (it has the same repository ID)",
    });
  if (d.forSchedule && c.snapshotIds.length > 0)
    v.push({ field: `${field}.snapshot_ids`, message: "can only be set for a single run" });
  else if (c.snapshotIds.length > 100)
    v.push({ field: `${field}.snapshot_ids`, message: "must have at most 100 snapshot IDs" });
  else {
    const seen = new Set<string>();
    c.snapshotIds.forEach((id, i) => {
      const f = `${field}.snapshot_ids[${i}]`;
      if (!/^[0-9a-f]{64}$/.test(id))
        v.push({ field: f, message: "must be a full 64-character lowercase hex snapshot ID" });
      else if (seen.has(id)) v.push({ field: f, message: "is listed twice" });
      seen.add(id);
    });
  }
  c.tags.forEach((t, i) => {
    const problem = t === "" ? "must not be empty" : tagsProblem([t]);
    if (problem) v.push({ field: `${field}.tags[${i}]`, message: problem });
  });
  const host = hostProblem(c.host);
  if (host) v.push({ field: `${field}.host`, message: host });
  if (c.paths.length > 100)
    v.push({ field: `${field}.paths`, message: "must have at most 100 paths" });
  c.paths.forEach((p, i) => {
    if (p === "") v.push({ field: `${field}.paths[${i}]`, message: "must not be empty" });
  });
  const w = d.workers.find((x) => x.id === d.workerId);
  if (!d.forSchedule && w?.info && !w.info.features.includes(FEATURE))
    v.push({
      field: "worker_id",
      message: `worker "${w.name}" must be upgraded to run copy snapshots jobs`,
    });
  return v;
}

/** matches reports whether a source snapshot passes a copy's filters (restic's --tag, --host, --path). */
function matches(s: ResticSnapshot, c: { tags: string[]; host: string; paths: string[] }): boolean {
  const tags = cleanTags(c.tags);
  if (tags.length && !tags.some((t) => s.tags.includes(t))) return false;
  if (c.host && s.host !== c.host) return false;
  if (c.paths.length && !c.paths.every((p) => s.paths.includes(p))) return false;
  return true;
}

/**
 * finish plays a finished copy: every chosen source snapshot (or every one
 * the filters select) that the destination has no copy of gets one, under
 * a new ID; the others are skipped. Chosen snapshots none of which is in
 * the source fail the job with NOT_FOUND. It reports whether the job was a
 * copy.
 */
export function finish(j: Job, src: RepoState | undefined, dst: RepoState | undefined): boolean {
  const op = j.definition?.operation;
  if (op?.case !== "resticCopy") return false;
  if (!src || !dst) return true;
  const c = op.value;
  const wanted = new Set(c.snapshotIds);
  const picked =
    wanted.size > 0
      ? src.snapshots.filter((s) => wanted.has(s.id))
      : src.snapshots.filter((s) => matches(s, c));
  if (wanted.size > 0 && picked.length === 0) {
    j.status = JobStatus.FAILED;
    j.error = {
      $typeName: "syncr.v1.JobError",
      code: JobErrorCode.NOT_FOUND,
      message: `none of the snapshots to copy is in ${src.repo.name}`,
    };
    return true;
  }
  const have = new Set(dst.snapshots.map((s) => s.id));
  const fresh = [...picked].reverse().filter((s) => !have.has(copyId(dst.repo.id, s.id)));
  for (const s of [...fresh].reverse()) dst.snapshots.unshift(copyOf(dst.repo.id, s));
  dst.snapshots.sort((a, b) => at(b) - at(a));
  dst.stale = fresh.length > 0 || dst.stale;
  const out = output(dst.repo.id, fresh, picked.length - fresh.length);
  j.output = { $typeName: "syncr.v1.JobOutput", output: out };
  j.warnings = [...wanted]
    .filter((id) => !picked.some((s) => s.id === id))
    .map((id) => `snapshot ${id.slice(0, 8)} was not found in ${src.repo.name} and was skipped`);
  j.details = details(out).map(([label, value]) => ({
    $typeName: "syncr.v1.JobDetail" as const,
    label,
    value,
  }));
  return true;
}
