// Pure logic of a repository's maintenance: removing stale locks,
// repairing the index, forgetting chosen snapshots, editing their tags, and
// the repository's measured size. The four are job kinds of workers that
// report restic.day2, started from the repository, snapshot and job pages;
// none can be scheduled or edited in the job form. No React here.
import type { MessageInitShape } from "@bufbuild/protobuf";

import type { Job, RunJobRequestSchema, Worker } from "@/gen/syncr/v1/api_pb";
import { JobErrorCode, type ResticSnapshot } from "@/gen/syncr/v1/link_pb";
import type { RepositoryJobRef, RepositoryStats } from "@/gen/syncr/v1/restic_pb";
import { errorMessage, fieldViolations } from "@/lib/errors";
import { toNumber, tsDate } from "@/lib/format";
import { isRemoteTag, REMOTE_TAG_PREFIX } from "@/lib/remote-sources";
import { cleanTags, MAX_RESTIC_TAGS, tagsProblem } from "@/lib/retention";

import { lockedRepositories } from "../jobs/copy-definition";
import {
  FEATURE_RESTIC,
  FEATURE_RESTIC_DAY2,
  hasFeature,
  isOnline,
  sortWorkers,
} from "@/lib/workers";

import { shortId } from "./model";

/** MAX_SNAPSHOT_IDS is how many snapshots one forget or tag job takes (jobkind's bound). */
export const MAX_SNAPSHOT_IDS = 100;

/** FULL_ID matches a full restic snapshot ID: 64 lower-case hex digits. */
const FULL_ID = /^[0-9a-f]{64}$/;

/**
 * maintenanceProblem says why a worker cannot run the maintenance kinds
 * (it lacks restic.day2: "outdated", or has not connected yet), or
 * undefined when it can. The pickers show the reason and refuse the
 * worker, as RunJob would.
 */
export function maintenanceProblem(w: Worker): string | undefined {
  if (hasFeature(w, FEATURE_RESTIC_DAY2)) return undefined;
  return w.info ? "outdated" : "not connected yet";
}

/**
 * pickMaintenanceWorker proposes the worker of a maintenance job, among the
 * online ones that can run it: preferred (the worker of the job that met
 * the problem: a lock its own restic left is recognized as stale only
 * there), else the one whose host name is host (the newest snapshot's:
 * its cache is warm), else the first by name.
 */
export function pickMaintenanceWorker(
  workers: Worker[],
  { preferred = "", host = "" }: { preferred?: string; host?: string } = {},
): Worker | undefined {
  const usable = sortWorkers(workers).filter(
    (w) => isOnline(w) && hasFeature(w, FEATURE_RESTIC) && !maintenanceProblem(w),
  );
  const h = host.trim().toLowerCase();
  return (
    usable.find((w) => preferred !== "" && w.id === preferred) ??
    (h ? usable.find((w) => (w.info?.hostname ?? "").toLowerCase() === h) : undefined) ??
    usable[0]
  );
}

/** newestHost is the host of a repository's newest snapshot ("" without one). */
export function newestHost(snapshots: readonly Pick<ResticSnapshot, "host" | "time">[]): string {
  let best: { host: string; at: number } | undefined;
  for (const s of snapshots) {
    const at = tsDate(s.time)?.getTime() ?? 0;
    if (!best || at > best.at) best = { host: s.host, at };
  }
  return best?.host ?? "";
}

type RunJobInit = MessageInitShape<typeof RunJobRequestSchema>;

/** toUnlockRequest builds the RunJob request that removes stale (or all) locks. */
export function toUnlockRequest(
  repositoryId: string,
  workerId: string,
  removeAll: boolean,
): RunJobInit {
  return {
    workerId,
    definition: { operation: { case: "resticUnlock", value: { repositoryId, removeAll } } },
  };
}

/** toRepairIndexRequest builds the RunJob request that rebuilds the index. */
export function toRepairIndexRequest(
  repositoryId: string,
  workerId: string,
  readAllPacks: boolean,
): RunJobInit {
  return {
    workerId,
    definition: { operation: { case: "resticRepairIndex", value: { repositoryId, readAllPacks } } },
  };
}

/** ForgetChoice is the forget dialog's form. */
export interface ForgetChoice {
  /** prune deletes the data no snapshot uses afterwards. */
  prune: boolean;
  /** dryRun only lists what would be removed. */
  dryRun: boolean;
}

/** toForgetSnapshotsRequest builds the RunJob request that forgets chosen snapshots. */
export function toForgetSnapshotsRequest(
  repositoryId: string,
  workerId: string,
  snapshotIds: string[],
  c: ForgetChoice,
): RunJobInit {
  return {
    workerId,
    definition: {
      operation: {
        case: "resticForgetSnapshots",
        value: {
          repositoryId,
          snapshotIds: [...new Set(snapshotIds)],
          prune: c.prune,
          dryRun: c.dryRun,
        },
      },
    },
  };
}

/** TagEdit is what the tag dialog changes on every chosen snapshot. */
export interface TagEdit {
  add: string[];
  remove: string[];
}

/** toTagRequest builds the RunJob request that adds and removes tags. */
export function toTagRequest(
  repositoryId: string,
  workerId: string,
  snapshotIds: string[],
  edit: TagEdit,
): RunJobInit {
  return {
    workerId,
    definition: {
      operation: {
        case: "resticTag",
        value: {
          repositoryId,
          snapshotIds: [...new Set(snapshotIds)],
          addTags: cleanTags(edit.add),
          removeTags: cleanTags(edit.remove),
        },
      },
    },
  };
}

/**
 * snapshotIdsProblem explains why snapshots cannot be forgotten or tagged
 * in one job: none, more than MAX_SNAPSHOT_IDS, or an ID that is not a full
 * one (the cached list always has full IDs). Undefined when they can.
 */
export function snapshotIdsProblem(ids: readonly string[]): string | undefined {
  if (ids.length === 0) return "Select at least one snapshot.";
  if (new Set(ids).size > MAX_SNAPSHOT_IDS)
    return `Select at most ${MAX_SNAPSHOT_IDS} snapshots at a time.`;
  const bad = ids.find((id) => !FULL_ID.test(id));
  if (bad !== undefined) return `${shortId(bad)} is not a full snapshot ID: refresh the snapshots.`;
  return undefined;
}

/**
 * tagProblem explains why one typed tag is refused, as the controller
 * checks it (restic's rules, and Syncr's own syncr-remote: tag, which only
 * Syncr sets); undefined when it is fine.
 */
export function tagProblem(tag: string): string | undefined {
  if (tag.startsWith(REMOTE_TAG_PREFIX))
    return `Tags cannot start with “${REMOTE_TAG_PREFIX}”: Syncr manages that tag.`;
  return tagsProblem([tag]);
}

/** TagErrors are the tag dialog's problems: the tags to add, those to remove, or the change as a whole. */
export type TagErrors = Partial<Record<"add" | "remove" | "change", string>>;

/**
 * validateTagEdit checks a tag change before sending: at least one tag to
 * add or remove, each a valid tag, at most MAX_RESTIC_TAGS of each, none
 * both added and removed, and some snapshot that changes.
 */
export function validateTagEdit(
  edit: TagEdit,
  snapshots: readonly Pick<ResticSnapshot, "tags">[],
): TagErrors {
  const e: TagErrors = {};
  const add = cleanTags(edit.add);
  const remove = cleanTags(edit.remove);
  const listProblem = (tags: string[]) =>
    tags.length > MAX_RESTIC_TAGS
      ? `Use at most ${MAX_RESTIC_TAGS} tags.`
      : tags.map(tagProblem).find((p) => p !== undefined);
  const a = listProblem(add);
  if (a) e.add = a;
  const r = listProblem(remove);
  if (r) e.remove = r;
  const both = add.find((t) => remove.includes(t));
  if (both !== undefined && !e.add) e.add = `“${both}” cannot be both added and removed.`;
  if (add.length === 0 && remove.length === 0) e.change = "Add or remove at least one tag.";
  else if (!e.add && !e.remove && changedCount(snapshots, { add, remove }) === 0)
    e.change = "Nothing changes: the snapshots' tags are already like that.";
  return e;
}

/** changes reports whether a tag change changes one snapshot (and so gives it a new ID). */
function changes(s: Pick<ResticSnapshot, "tags">, edit: TagEdit): boolean {
  return edit.add.some((t) => !s.tags.includes(t)) || edit.remove.some((t) => s.tags.includes(t));
}

/** changedCount is how many snapshots a tag change rewrites. */
export function changedCount(
  snapshots: readonly Pick<ResticSnapshot, "tags">[],
  edit: TagEdit,
): number {
  const clean = { add: cleanTags(edit.add), remove: cleanTags(edit.remove) };
  return snapshots.filter((s) => changes(s, clean)).length;
}

/** TagCount is one tag of the chosen snapshots and how many of them have it. */
export interface TagCount {
  tag: string;
  count: number;
}

/**
 * tagCounts lists the tags users set on the chosen snapshots, by name, with
 * how many have each. Syncr's syncr-remote: tags are left out: they cannot
 * be changed (syncrTags lists them).
 */
export function tagCounts(snapshots: readonly Pick<ResticSnapshot, "tags">[]): TagCount[] {
  const m = new Map<string, number>();
  for (const s of snapshots)
    for (const t of new Set(s.tags)) if (!isRemoteTag(t)) m.set(t, (m.get(t) ?? 0) + 1);
  return [...m].map(([tag, count]) => ({ tag, count })).sort((a, b) => a.tag.localeCompare(b.tag));
}

/** syncrTags are the syncr-remote: tags of the chosen snapshots, which only Syncr sets. */
export function syncrTags(snapshots: readonly Pick<ResticSnapshot, "tags">[]): string[] {
  return [...new Set(snapshots.flatMap((s) => s.tags.filter(isRemoteTag)))].sort();
}

/**
 * tagSummary says what a tag change does to the chosen snapshots, in the
 * words of a job title: "Add keep to 2 snapshots. Each gets a new ID. The
 * other one stays as it is." It counts the snapshots each part
 * changes (a snapshot that already has a tag to add, or lacks one to
 * remove, is left alone) and says that restic rewrites them.
 */
export function tagSummary(
  edit: TagEdit,
  snapshots: readonly Pick<ResticSnapshot, "tags">[],
): string {
  const add = cleanTags(edit.add);
  const remove = cleanTags(edit.remove);
  if (add.length === 0 && remove.length === 0) return "Choose the tags to add or remove.";
  const single = snapshots.length === 1;
  const n = changedCount(snapshots, { add, remove });
  if (n === 0)
    return single
      ? "The snapshot's tags are already like that."
      : "The snapshots' tags are already like that.";
  const adding = changedCount(snapshots, { add, remove: [] });
  const removing = changedCount(snapshots, { add: [], remove });
  const count = (k: number, again: boolean) =>
    single ? (again ? "it" : "the snapshot") : k === 1 ? "1 snapshot" : `${k} snapshots`;
  const parts: string[] = [];
  if (adding > 0) parts.push(`add ${add.join(", ")} to ${count(adding, false)}`);
  if (removing > 0)
    parts.push(`remove ${remove.join(", ")} from ${count(removing, parts.length > 0)}`);
  const what = parts.join(" and ");
  const others = snapshots.length - n;
  const ids =
    n === 1
      ? "It gets a new ID."
      : others === 0 || parts.length === 1
        ? "Each gets a new ID."
        : `The ${n} that change get new IDs.`;
  const rest =
    others === 0
      ? ""
      : others === 1
        ? " The other one stays as it is."
        : ` The other ${others} stay as they are.`;
  return `${what.charAt(0).toUpperCase()}${what.slice(1)}. ${ids}${rest}`;
}

/** MaintenanceErrors are a maintenance dialog's problems. */
export type MaintenanceErrors = Partial<Record<"worker" | "snapshots" | "tags" | "form", string>>;

/**
 * maintenanceErrors places a RunJob error on the dialog: the worker (one
 * that must be upgraded, or is not the owner's to use), the snapshot IDs,
 * the tags, or the form for anything else, with the API's message as is.
 */
export function maintenanceErrors(err: unknown): MaintenanceErrors {
  const out: MaintenanceErrors = {};
  const other: string[] = [];
  const add = (key: keyof MaintenanceErrors, message: string) => {
    const m = sentence(message);
    out[key] = out[key] ? `${out[key]} ${m}` : m;
  };
  for (const v of fieldViolations(err)) {
    if (v.field.includes("worker")) add("worker", v.message);
    else if (v.field.includes(".snapshot_ids")) add("snapshots", v.message);
    else if (/\.(add_tags|remove_tags)/.test(v.field)) add("tags", v.message);
    else other.push(`${v.field}: ${v.message}`);
  }
  if (other.length) out.form = other.join(" ");
  else if (!Object.keys(out).length) out.form = errorMessage(err);
  return out;
}

function sentence(s: string): string {
  return s ? s.charAt(0).toUpperCase() + s.slice(1) + (s.endsWith(".") ? "" : ".") : s;
}

/** Recovery is the maintenance a failed job calls for. */
export type Recovery = "unlock" | "repair";

/**
 * recoveryOf says what a failed restic job calls for: removing locks when
 * the repository was locked (REPOSITORY_LOCKED; for a copy, the one the
 * message names: lockedRepositories), repairing the index when a prune
 * found it damaged (INDEX_REPAIR_NEEDED); undefined otherwise, and for a
 * job without a live repository.
 */
export function recoveryOf(job: Job): Recovery | undefined {
  if (job.sourceRepository && job.error?.code === JobErrorCode.REPOSITORY_LOCKED)
    return lockedRepositories(job).length > 0 ? "unlock" : undefined;
  if (!job.repository || job.repository.deleted) return undefined;
  switch (job.error?.code) {
    case JobErrorCode.REPOSITORY_LOCKED:
      return "unlock";
    case JobErrorCode.INDEX_REPAIR_NEEDED:
      return "repair";
    default:
      return undefined;
  }
}

/** suggestsRepairIndex reports whether a check's result says to repair the index. */
export function suggestsRepairIndex(job: Job): boolean {
  const out = job.output?.output;
  return (
    !!job.repository &&
    !job.repository.deleted &&
    out?.case === "resticCheck" &&
    out.value.suggestRepairIndex
  );
}

/** StorageFigures are a repository's measured size (restic stats --mode=raw-data). */
export interface StorageFigures {
  /** stored is the data in snapshots as stored: deduplicated and compressed. */
  stored: number;
  /**
   * uncompressed is the same data before compression (undefined if unknown:
   * restic does not report it for a repository of format version 1).
   */
  uncompressed?: number;
  /** saving is the share compression saves, in percent (undefined if unknown). */
  saving?: number;
  blobs?: number;
  measuredAt?: Date;
  /** stale marks figures a job may have changed since they were taken. */
  stale: boolean;
}

/** storageFigures reads a repository's measured size; undefined until it is measured. */
export function storageFigures(s: RepositoryStats | undefined): StorageFigures | undefined {
  if (s?.rawSizeBytes === undefined) return undefined;
  const stored = toNumber(s.rawSizeBytes);
  // restic reports no uncompressed size for a repository of format
  // version 1 (it has no compression): 0 then means unknown.
  const reported =
    s.uncompressedSizeBytes === undefined ? undefined : toNumber(s.uncompressedSizeBytes);
  const uncompressed = reported === 0 && stored > 0 ? undefined : reported;
  const saving =
    uncompressed !== undefined && uncompressed > 0 && stored <= uncompressed
      ? (1 - stored / uncompressed) * 100
      : undefined;
  return {
    stored,
    uncompressed,
    saving,
    blobs: s.blobCount === undefined ? undefined : toNumber(s.blobCount),
    measuredAt: tsDate(s.statsRefreshedAt),
    stale: s.statsStale,
  };
}

/** LatestSave is what last put snapshots into a repository. */
export interface LatestSave {
  job?: RepositoryJobRef;
  /** copied tells a copy into the repository from a backup. */
  copied: boolean;
}

/**
 * latestSave picks the newer of a repository's last backup and the last
 * copy into it: a second repository is filled by copies and may never have
 * had a backup of its own.
 */
export function latestSave(s: RepositoryStats | undefined): LatestSave {
  const at = (j: RepositoryJobRef | undefined) => tsDate(j?.createdAt)?.getTime() ?? 0;
  if (s?.lastCopy && at(s.lastCopy) > at(s.lastBackup)) return { job: s.lastCopy, copied: true };
  return { job: s?.lastBackup, copied: false };
}
