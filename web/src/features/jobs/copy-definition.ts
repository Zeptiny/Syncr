// The editable form of a copy of snapshots (restic_copy) from one of the
// user's repositories into another, with what its pages need: which
// workers can run it, which repository a lock was met in, and how a copy
// reads from a repository's own page. definition.ts joins it with the
// other kinds into JobDefinitionState. No React here.
import type { MessageInitShape } from "@bufbuild/protobuf";

import type {
  Job,
  JobDefinition,
  JobRepositoryRef,
  ResticCopyDefinition,
  ResticCopyDefinitionSchema,
  Worker,
} from "@/gen/syncr/v1/api_pb";
import { JobErrorCode } from "@/gen/syncr/v1/link_pb";
import type { Repository } from "@/gen/syncr/v1/restic_pb";
import { cleanTags, hostProblem, tagsProblem } from "@/lib/retention";
import {
  FEATURE_RESTIC,
  FEATURE_RESTIC_COPY,
  hasFeature,
  isOnline,
  sortWorkers,
} from "@/lib/workers";

/** MAX_COPY_SNAPSHOTS is how many snapshots one copy names (jobkind's bound). */
export const MAX_COPY_SNAPSHOTS = 100;
/** MAX_COPY_PATHS is how many paths its path filter has (jobkind's bound). */
export const MAX_COPY_PATHS = 100;
/** MAX_PATH_BYTES bounds one path of the filter (jobkind's maxLocalPathBytes). */
const MAX_PATH_BYTES = 4096;

const FULL_ID = /^[0-9a-f]{64}$/;

/**
 * CopyState is the editable form of a copy. snapshotIds are full IDs of
 * source snapshots to copy once ("Copy to…" of chosen snapshots, or a job
 * run again): a schedule never sends them (forSchedule), and restic then
 * copies exactly those, so the filters are left out.
 */
export interface CopyState {
  sourceRepositoryId: string;
  destinationRepositoryId: string;
  snapshotIds: string[];
  /** tags, host and paths choose the source snapshots to copy (and, in restic, the copies already made). */
  tags: string[];
  host: string;
  paths: string[];
}

/** CopyErrorKey names the copy's problems in DefinitionErrors. */
export type CopyErrorKey =
  "copySource" | "copyDestination" | "snapshots" | "tags" | "host" | "paths";

type Errors = Partial<Record<CopyErrorKey, string>>;

const clean = (list: string[]) => [...new Set(list.map((x) => x.trim()).filter(Boolean))];

/** emptyCopy is a copy from sourceRepositoryId (if given) of every snapshot. */
export function emptyCopy(sourceRepositoryId = ""): CopyState {
  return {
    sourceRepositoryId,
    destinationRepositoryId: "",
    snapshotIds: [],
    tags: [],
    host: "",
    paths: [],
  };
}

/** copyState fills the form from a stored copy definition. */
export function copyState(d: ResticCopyDefinition): CopyState {
  return {
    sourceRepositoryId: d.sourceRepositoryId,
    destinationRepositoryId: d.destinationRepositoryId,
    snapshotIds: [...d.snapshotIds],
    tags: [...d.tags],
    host: d.host,
    paths: [...d.paths],
  };
}

const utf8Length = (s: string) => new TextEncoder().encode(s).length;
const hasControl = (s: string) =>
  [...s].some((ch) => {
    const c = ch.codePointAt(0) ?? 0;
    return c < 0x20 || (c >= 0x7f && c < 0xa0);
  });

/** pathsProblem explains why the path filter (cleaned) is refused, as jobkind checks it. */
export function pathsProblem(paths: string[]): string | undefined {
  if (paths.length > MAX_COPY_PATHS) return `Use at most ${MAX_COPY_PATHS} paths.`;
  for (const p of paths) {
    if (utf8Length(p) > MAX_PATH_BYTES) return `A path may have at most ${MAX_PATH_BYTES} bytes.`;
    if (hasControl(p)) return "Paths cannot contain control characters.";
  }
  return undefined;
}

/** copySnapshotsProblem explains why chosen snapshots cannot be copied in one job. */
export function copySnapshotsProblem(ids: readonly string[]): string | undefined {
  if (new Set(ids).size > MAX_COPY_SNAPSHOTS)
    return `Choose at most ${MAX_COPY_SNAPSHOTS} snapshots at a time.`;
  const bad = ids.find((id) => !FULL_ID.test(id));
  if (bad !== undefined)
    return `${bad.slice(0, 8)} is not a full snapshot ID: choose the snapshots in the source's list.`;
  return undefined;
}

/**
 * validateCopy checks what the browser can check before sending: both
 * repositories, not the same one, and the snapshots or the filters, by the
 * controller's rules. A schedule's snapshot IDs are not checked: it never
 * sends them.
 */
export function validateCopy(s: CopyState, schedule = false): Errors {
  const e: Errors = {};
  if (!s.sourceRepositoryId) e.copySource = "Choose the repository to copy from.";
  if (!s.destinationRepositoryId) e.copyDestination = "Choose the repository to copy into.";
  else if (s.destinationRepositoryId === s.sourceRepositoryId)
    e.copyDestination = "Choose another repository than the source.";
  if (!schedule && s.snapshotIds.length > 0) {
    const ids = copySnapshotsProblem(s.snapshotIds);
    if (ids) e.snapshots = ids;
    return e;
  }
  const tags = tagsProblem(cleanTags(s.tags));
  if (tags) e.tags = tags;
  const host = hostProblem(s.host.trim());
  if (host) e.host = host;
  const paths = pathsProblem(clean(s.paths));
  if (paths) e.paths = paths;
  return e;
}

/**
 * toCopy builds the copy definition the API takes. Chosen snapshots are
 * copied as they are: restic does not filter them, and the filters would
 * only make it miss copies already made, so they are left out. A schedule
 * (schedule) sends no snapshot IDs: it copies what its filters select.
 */
export function toCopy(
  s: CopyState,
  schedule = false,
): MessageInitShape<typeof ResticCopyDefinitionSchema> {
  const base = {
    sourceRepositoryId: s.sourceRepositoryId,
    destinationRepositoryId: s.destinationRepositoryId,
  };
  if (!schedule && s.snapshotIds.length > 0)
    return { ...base, snapshotIds: [...new Set(s.snapshotIds)] };
  return { ...base, tags: cleanTags(s.tags), host: s.host.trim(), paths: clean(s.paths) };
}

/** copyOf returns a definition's copy, if it is one. */
export function copyOf(def: JobDefinition | undefined): ResticCopyDefinition | undefined {
  const op = def?.operation;
  return op?.case === "resticCopy" ? op.value : undefined;
}

/**
 * copyWorkerProblem says why a worker cannot run copies (it lacks
 * restic.copy: "outdated", or has not connected yet), or undefined when it
 * can. The pickers show the reason and refuse the worker, as RunJob would.
 */
export function copyWorkerProblem(w: Worker): string | undefined {
  if (hasFeature(w, FEATURE_RESTIC) && hasFeature(w, FEATURE_RESTIC_COPY)) return undefined;
  return w.info ? "outdated" : "not connected yet";
}

/**
 * pickCopyWorker proposes the worker of a copy: an online one that can run
 * it, whose host name is host (the one that made the source's snapshots:
 * near the source), else undefined (the user chooses).
 */
export function pickCopyWorker(workers: Worker[], host: string): Worker | undefined {
  const h = host.trim().toLowerCase();
  if (!h) return undefined;
  return sortWorkers(workers).find(
    (w) => isOnline(w) && !copyWorkerProblem(w) && (w.info?.hostname ?? "").toLowerCase() === h,
  );
}

/**
 * sameResticRepository reports whether two repository records are one
 * restic repository (the same restic ID): a copy between them is refused.
 */
export function sameResticRepository(
  a: Repository | undefined,
  b: Repository | undefined,
): boolean {
  return !!a && !!b && a.id !== b.id && a.resticId !== "" && a.resticId === b.resticId;
}

/** LockedSide is the repository of a copy that a lock was met in. */
export type LockedSide = "source" | "destination";

/**
 * lockedSides reads which of a copy's repositories held the lock that
 * stopped it (REPOSITORY_LOCKED): the worker names it in the message
 * ("source repository: lock held by…"), or says it could not tell
 * ("source or destination repository: …"), and then it is either. A
 * message that names neither counts as either too.
 */
export function lockedSides(job: Pick<Job, "error">): LockedSide[] {
  const m = /\b(source or destination|source|destination) repository: /.exec(
    job.error?.message ?? "",
  );
  switch (m?.[1]) {
    case "source":
      return ["source"];
    case "destination":
      return ["destination"];
    default:
      return ["source", "destination"];
  }
}

/**
 * lockedRepositories are the live repositories of a copy that stopped at a
 * lock, in the order of lockedSides: the ones whose locks to remove.
 */
export function lockedRepositories(
  job: Pick<Job, "error" | "repository" | "sourceRepository">,
): JobRepositoryRef[] {
  if (job.error?.code !== JobErrorCode.REPOSITORY_LOCKED) return [];
  return lockedSides(job)
    .map((side) => (side === "source" ? job.sourceRepository : job.repository))
    .filter((r): r is JobRepositoryRef => !!r && !r.deleted);
}

/**
 * copyDirection says how a copy reads on one of its repositories' pages:
 * "Copy to Offsite B2" on its source, "Copy from NAS documents" on its
 * destination; undefined for anything else.
 */
export function copyDirection(
  x: {
    definition?: JobDefinition;
    repository?: JobRepositoryRef;
    sourceRepository?: JobRepositoryRef;
  },
  repositoryId: string,
): string | undefined {
  const c = copyOf(x.definition);
  if (!c) return undefined;
  if (c.sourceRepositoryId === repositoryId)
    return `Copy to ${x.repository?.name || "another repository"}`;
  if (c.destinationRepositoryId === repositoryId)
    return `Copy from ${x.sourceRepository?.name || "another repository"}`;
  return undefined;
}

/** copyFilterSummary lists a copy's filters ("tagged documents, host nas-01, 2 paths"), or "" for none. */
export function copyFilterSummary(
  c: Pick<ResticCopyDefinition, "tags" | "host" | "paths">,
): string {
  return [
    c.tags.length > 0 && `tagged ${c.tags.join(", ")}`,
    c.host && `host ${c.host}`,
    c.paths.length > 0 && (c.paths.length === 1 ? `path ${c.paths[0]}` : `${c.paths.length} paths`),
  ]
    .filter(Boolean)
    .join(", ");
}
