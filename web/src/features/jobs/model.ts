import type {
  Job,
  JobDefinition,
  JobLocation,
  JobRemoteRef,
  JobRepositoryRef,
  RcloneTransferDefinition,
} from "@/gen/syncr/v1/api_pb";
import {
  JobErrorCode,
  ResticRemoteSourceMethod,
  ResticRestoreOverwrite,
} from "@/gen/syncr/v1/link_pb";
import type { Backend } from "@/gen/syncr/v1/remotes_pb";
import { fixedSecretFields } from "@/components/app/descriptor-form/schema";
import { durationSeconds, toNumber, tsDate } from "@/lib/format";
import { describeRetention } from "@/lib/retention";
import { errorCodeLabel, isTerminal, transferModeLabel } from "@/lib/status";

import { bisyncOf } from "./bisync-definition";
import { copyFilterSummary, lockedSides } from "./copy-definition";
import { remoteSourceTitle } from "./remote-source";
import { retentionState } from "./restic-definition";

/** transferOf returns the job's transfer definition, if it is one. */
export function transferOf(job: Job): RcloneTransferDefinition | undefined {
  const op = job.definition?.operation;
  return op?.case === "rcloneTransfer" ? op.value : undefined;
}

/** EndpointLabel is a job location ready for display. */
export interface EndpointLabel {
  /** name is the remote's name; undefined for the worker filesystem. */
  name: string | undefined;
  backendType: string | undefined;
  path: string;
  deleted: boolean;
  local: boolean;
}

/** endpoint labels a job location using the job's remote refs. */
export function endpoint(job: Job, loc: JobLocation | undefined): EndpointLabel {
  if (!loc || !loc.remoteId) {
    return {
      name: undefined,
      backendType: undefined,
      path: loc?.path ?? "",
      deleted: false,
      local: true,
    };
  }
  const ref = job.remotes.find((r) => r.id === loc.remoteId);
  return {
    name: ref?.name ?? "Unknown remote",
    backendType: ref?.backendType,
    path: loc.path,
    deleted: ref?.deleted ?? false,
    local: false,
  };
}

/**
 * JobRoute is the two locations of a transfer or a two-way sync, ready for
 * display: from and to of a transfer, Folder A and Folder B of a two-way
 * sync.
 */
export interface JobRoute {
  a: EndpointLabel;
  b: EndpointLabel;
  aLabel: string;
  bLabel: string;
  /** twoWay marks a two-way sync, whose changes go both ways. */
  twoWay: boolean;
  /** mode names the operation: "Copy", "Sync", "Move" or "Two-way sync". */
  mode: string;
}

/**
 * jobRoute returns the locations of a transfer or a two-way sync, or
 * undefined for other kinds. It takes a job, or a schedule shaped as one
 * (its definition and remotes).
 */
export function jobRoute(job: Job): JobRoute | undefined {
  const t = transferOf(job);
  if (t)
    return {
      a: endpoint(job, t.source),
      b: endpoint(job, t.destination),
      aLabel: "From",
      bLabel: "To",
      twoWay: false,
      mode: transferModeLabel(t.mode),
    };
  const b = bisyncOf(job.definition);
  if (b)
    return {
      a: endpoint(job, b.path1),
      b: endpoint(job, b.path2),
      aLabel: "Folder A",
      bLabel: "Folder B",
      twoWay: true,
      mode: "Two-way sync",
    };
  return undefined;
}

/** ResticSummary describes a restic definition in two short lines. */
export interface ResticSummary {
  /** title is the one-line name, e.g. "Back up /srv/photos → Photos vault". */
  title: string;
  /** detail lists the options worth knowing, e.g. "keeps 7 daily; prunes". */
  detail: string;
}

/** overwriteLabel says what a restore does with files that are in the way. */
export function overwriteLabel(o: ResticRestoreOverwrite): string {
  switch (o) {
    case ResticRestoreOverwrite.ALWAYS:
      return "replaces all files";
    case ResticRestoreOverwrite.IF_CHANGED:
      return "replaces files that differ";
    case ResticRestoreOverwrite.IF_NEWER:
      return "replaces older files";
    default:
      return "keeps existing files";
  }
}

/**
 * resticSummary describes a restic definition (of a job or a schedule), or
 * returns undefined for a transfer. repo names its repository, remotes
 * (the job's or schedule's remote refs) the remote a backup reads, and
 * source the repository a copy reads (repo is its destination).
 */
export function resticSummary(
  def: JobDefinition | undefined,
  repo?: JobRepositoryRef,
  remotes: Pick<JobRemoteRef, "id" | "name">[] = [],
  source?: JobRepositoryRef,
): ResticSummary | undefined {
  const op = def?.operation;
  const name = repo?.name || "a repository";
  const parts = (...p: (string | false | undefined)[]) => p.filter(Boolean).join(", ");
  switch (op?.case) {
    case "resticBackup": {
      const d = op.value;
      const src = d.remoteSource;
      if (src) {
        const n = src.filters.length;
        return {
          title: `Back up ${remoteSourceTitle(src, remotes)} → ${name}`,
          detail: parts(
            n > 0 && `${n} ${n === 1 ? "filter" : "filters"}`,
            src.discardMirror && "deletes the mirror after each run",
            src.allowEmpty && "an empty folder is allowed",
            d.tags.length > 0 && `tagged ${d.tags.join(", ")}`,
            d.excludeCaches && "skips caches",
            d.host && `as host ${d.host}`,
            d.dryRun && "dry run",
          ),
        };
      }
      const paths =
        d.paths.length > 2 ? `${d.paths[0]} and ${d.paths.length - 1} more` : d.paths.join(", ");
      return {
        title: `Back up ${paths || "files"} → ${name}`,
        detail: parts(
          d.tags.length > 0 && `tagged ${d.tags.join(", ")}`,
          d.excludes.length > 0 &&
            `${d.excludes.length} ${d.excludes.length === 1 ? "exclude" : "excludes"}`,
          d.useFsSnapshot && "volume snapshot (VSS)",
          d.excludeCaches && "skips caches",
          d.oneFileSystem && "one file system",
          d.allowEmpty && "empty folders are allowed",
          d.host && `as host ${d.host}`,
          d.dryRun && "dry run",
        ),
      };
    }
    case "resticForget": {
      const d = op.value;
      return {
        title: `Apply retention to ${name}`,
        detail: parts(
          describeRetention(retentionState(d).policy).replace(/\.$/, ""),
          d.prune ? "prunes afterwards" : "does not prune",
          d.host && `host ${d.host}`,
          d.tags.length > 0 && `tagged ${d.tags.join(", ")}`,
          d.dryRun && "dry run",
        ),
      };
    }
    case "resticPrune":
      return { title: `Prune ${name}`, detail: op.value.dryRun ? "dry run" : "" };
    case "resticCheck": {
      const pct = op.value.readDataPercent;
      return {
        title: `Check ${name}`,
        detail:
          pct <= 0 ? "structure only" : pct >= 100 ? "reads all data" : `reads ${pct}% of the data`,
      };
    }
    case "resticRestore": {
      const d = op.value;
      // As the controller's titles: items of a subfolder are restored as
      // they were in it (back to the original location).
      const what =
        d.paths.length === 1
          ? d.paths[0]
          : d.paths.length > 1
            ? `${d.paths.length} items${d.subfolder ? ` of ${d.subfolder}` : ""}`
            : d.subfolder || `snapshot ${d.snapshotId.slice(0, 8)}`;
      return {
        title: `Restore ${what} from ${name} → ${d.target}`,
        detail: parts(
          overwriteLabel(d.overwrite),
          d.verify && "verifies the restored files",
          d.excludes.length > 0 &&
            `${d.excludes.length} ${d.excludes.length === 1 ? "exclude" : "excludes"}`,
        ),
      };
    }
    case "resticDeleteData":
      return { title: `Delete the data of ${name}`, detail: "" };
    case "resticUnlock":
      return {
        title: `Unlock ${name}`,
        detail: op.value.removeAll ? "removes all locks" : "removes stale locks",
      };
    case "resticRepairIndex":
      return {
        title: `Repair index of ${name}`,
        detail: op.value.readAllPacks ? "reads all pack files" : "",
      };
    case "resticForgetSnapshots": {
      const d = op.value;
      return {
        title: `Forget ${snapshotsText(d.snapshotIds)} from ${name}`,
        detail: parts(d.prune && "prunes afterwards", d.dryRun && "dry run"),
      };
    }
    case "resticCopy": {
      // As the controller's titles (Job.title): "Copy snapshots from NAS
      // documents to Offsite B2".
      const d = op.value;
      const what = d.snapshotIds.length > 0 ? snapshotsText(d.snapshotIds) : "snapshots";
      return {
        title: `Copy ${what} from ${source?.name || "a repository"} to ${name}`,
        detail:
          copyFilterSummary(d) ||
          (d.snapshotIds.length > 0 ? "chosen snapshots" : "every snapshot it lacks"),
      };
    }
    case "resticTag": {
      const d = op.value;
      return {
        title: `Tag ${snapshotsText(d.snapshotIds)} in ${name}`,
        detail: parts(
          d.addTags.length > 0 && `adds ${d.addTags.join(", ")}`,
          d.removeTags.length > 0 && `removes ${d.removeTags.join(", ")}`,
        ),
      };
    }
    default:
      return undefined;
  }
}

/** snapshotsText names the snapshots of a job: "snapshot 1a2b3c4d" or "3 snapshots". */
function snapshotsText(ids: string[]): string {
  return ids.length === 1 ? `snapshot ${ids[0].slice(0, 8)}` : `${ids.length} snapshots`;
}

/**
 * jobTitle is a one-line description. A transfer is "Photos → B2 offsite";
 * every other kind uses the title the controller gives the job.
 */
export function jobTitle(job: Job): string {
  const t = transferOf(job);
  if (!t)
    return (
      job.title ||
      resticSummary(job.definition, job.repository, job.remotes, job.sourceRepository)?.title ||
      job.kind
    );
  const name = (e: EndpointLabel) => e.name ?? (e.path || "Worker filesystem");
  return `${name(endpoint(job, t.source))} → ${name(endpoint(job, t.destination))}`;
}

/** jobElapsed is how long the job has run (or ran), in seconds. */
export function jobElapsed(job: Job, now = Date.now()): number | undefined {
  const started = tsDate(job.startedAt);
  if (!started) return undefined;
  const finished = tsDate(job.finishedAt);
  if (finished) return (finished.getTime() - started.getTime()) / 1000;
  if (isTerminal(job.status)) return durationSeconds(job.stats?.elapsed) || undefined;
  return Math.max(0, (now - started.getTime()) / 1000);
}

/** jobProgress returns bytes done and total (0 if unknown). */
export function jobProgress(job: Job): {
  bytes: number;
  total: number;
  files: number;
  totalFiles: number;
} {
  return {
    bytes: toNumber(job.stats?.bytes),
    total: toNumber(job.stats?.totalBytes),
    files: toNumber(job.stats?.files),
    totalFiles: toNumber(job.stats?.totalFiles),
  };
}

/**
 * maintenanceKinds are the restic maintenance kinds (unlock, repair index,
 * forgetting chosen snapshots, tags) and copies: they report no transfer
 * counters (hasCounters). A copy's only progress from restic counts pack
 * files per snapshot, so the worker reports its elapsed time only.
 */
const maintenanceKinds = new Set([
  "restic_unlock",
  "restic_repair_index",
  "restic_forget_snapshots",
  "restic_tag",
  "restic_copy",
]);

/**
 * hasCounters reports whether a job of kind has transfer counters to show
 * (bytes, files, speed, checks and deletes, the throughput chart). The
 * maintenance kinds have none: their page shows how long they ran, and
 * their result card what they did.
 */
export function hasCounters(kind: string): boolean {
  return !maintenanceKinds.has(kind);
}

/** jobRemoteIds lists the remotes of a job's locations: its sides, or the folder a backup reads. */
function jobRemoteIds(def: JobDefinition | undefined): string[] {
  const op = def?.operation;
  switch (op?.case) {
    case "rcloneTransfer":
      return [op.value.source?.remoteId ?? "", op.value.destination?.remoteId ?? ""];
    case "rcloneBisync":
      return [op.value.path1?.remoteId ?? "", op.value.path2?.remoteId ?? ""];
    case "resticBackup":
      return [op.value.remoteSource?.remoteId ?? ""];
    default:
      return [];
  }
}

/**
 * secretHint explains the errors of a job on a remote whose data depends
 * on a secret set when it was created (a fixed secret, e.g. the password
 * of an encrypted remote), in the words the worker uses (rclone 1.76.1):
 * a folder that is not found may only look missing, since with another
 * password its name encrypts to another one; names or blocks that cannot
 * be decrypted mean the password is wrong. Undefined for other errors, or
 * when the worker's message already names the password.
 */
function secretHint(job: Job, backends: Map<string, Backend>): string | undefined {
  const code = job.error?.code;
  const message = job.error?.message ?? "";
  if (code !== JobErrorCode.NOT_FOUND && code !== JobErrorCode.EXECUTION_FAILED) return undefined;
  if (/password is wrong/.test(message)) return undefined;
  for (const id of jobRemoteIds(job.definition)) {
    const ref = job.remotes.find((r) => r.id === id);
    const backend = ref && backends.get(ref.backendType);
    const secrets = backend ? fixedSecretFields(backend) : [];
    if (!ref || !secrets.length) continue;
    const what = secrets.map((f) => f.label.toLowerCase()).join(" or ");
    if (code === JobErrorCode.NOT_FOUND)
      return `If the folder exists on ${ref.name}, the remote's ${what} may be wrong: with another one, the folder's stored name differs, so it is not found.`;
    if (/undecryptable|bad password/.test(message))
      return `${ref.name} could not be read: its ${what} is probably wrong, or its folder holds files it did not write.`;
    return undefined;
  }
  return undefined;
}

/**
 * lockedText names the repository of a copy that held the lock it met:
 * "the source repository, NAS documents", or both when the worker could
 * not tell.
 */
function lockedText(job: Job): string {
  const sides = lockedSides(job);
  const name = (r: JobRepositoryRef | undefined) => (r?.name ? ` (${r.name})` : "");
  if (sides.length > 1) return "the source or the destination repository";
  return sides[0] === "source"
    ? `the source repository${name(job.sourceRepository)}`
    : `the destination repository${name(job.repository)}`;
}

/**
 * errorHint says what to do about a job that failed for a reason of its
 * own: a repository locked by a run that is not over, as far as the worker
 * can tell (REPOSITORY_LOCKED), or whose index a prune found damaged
 * (INDEX_REPAIR_NEEDED); a sync from an empty source or a backup of an
 * empty folder (SOURCE_EMPTY); a sync that met its delete limit
 * (SAFETY_ABORT); a way of reading the remote its worker cannot use
 * (TOOL_UNAVAILABLE); with the backends, a job on a remote whose data
 * needs the password it was made with (secretHint). Undefined otherwise.
 */
export function errorHint(job: Job, backends?: Map<string, Backend>): string | undefined {
  const op = job.definition?.operation;
  const copy = op?.case === "resticCopy";
  switch (job.error?.code) {
    case JobErrorCode.REPOSITORY_LOCKED:
      return `Another restic run holds a lock on ${copy ? lockedText(job) : "the repository"}: restic outside Syncr, a run on another worker whose lock is not stale yet (refreshed in the last 30 minutes), or another user's restic on this job's worker, which the worker cannot check. Wait for it to end, then run the job again. If nothing uses the repository any more, remove its locks: one that is not stale needs “Remove all locks”.`;
    case JobErrorCode.WRONG_PASSWORD:
      if (copy)
        return "The stored password of the source or of the destination does not open it: restic does not say which. Set the right one in that repository's settings.";
      break;
    case JobErrorCode.INDEX_REPAIR_NEEDED:
      return `The prune stopped before it deleted anything: a pack file's size differs from what the repository's index says.${op?.case === "resticPrune" ? "" : " The snapshots were already forgotten."} Repair the index, then prune again; a check afterwards tells whether data is missing.`;
  }
  if (op?.case === "rcloneTransfer")
    switch (job.error?.code) {
      case JobErrorCode.SOURCE_EMPTY:
        return "Nothing was changed. The source holds no file that the job's filters keep, at any depth, so the sync would have deleted every file in the destination. Check that its drive is mounted and the path is right. To empty the destination on purpose, turn on “Allow an empty source” in the sync's options.";
      case JobErrorCode.SAFETY_ABORT:
        return "The sync wanted to delete more files in the destination than its delete limit allows. If they should go, raise the limit or run the sync once without it. If not, put the files back in the source or fix its path.";
    }
  const src = op?.case === "resticBackup" ? op.value.remoteSource : undefined;
  if (op?.case === "resticBackup" && !src && job.error?.code === JobErrorCode.SOURCE_EMPTY)
    return "None of the backup's folders holds a file, at any depth. Nothing was backed up, so an emptied folder or a drive that is not mounted cannot push real snapshots out of retention. Check that the drive is mounted and the path is right; if the folder may be empty, turn on “Back up empty folders” in the backup's options.";
  switch (src && job.error?.code) {
    case JobErrorCode.SOURCE_EMPTY:
      return "The folder holds no file that the backup's filters keep, at any depth (empty sub-folders don't count). Nothing was backed up, so an emptied or wrong folder cannot push real snapshots out of retention. Check the folder and the filters; if it may be empty, turn on “Back up an empty folder” under Advanced.";
    case JobErrorCode.TOOL_UNAVAILABLE:
      return src?.method === ResticRemoteSourceMethod.MOUNT
        ? "Its worker cannot mount remotes, so the job never started. Choose the mirror, or a worker that can mount: the Workers page shows what each one can do."
        : "Its worker does not keep mirrors, so the job never started. Choose the mount, or another worker: the Workers page shows what each one can do.";
    default:
      return backends ? secretHint(job, backends) : undefined;
  }
}

/**
 * errorTitle names a job's error: the code's label, except for a backup of
 * a remote whose worker cannot use its method (TOOL_UNAVAILABLE, which the
 * controller also sets before dispatch), named after what happened.
 */
export function errorTitle(job: Job): string {
  const code = job.error?.code ?? JobErrorCode.UNSPECIFIED;
  const op = job.definition?.operation;
  const src = op?.case === "resticBackup" ? op.value.remoteSource : undefined;
  if (src && code === JobErrorCode.TOOL_UNAVAILABLE)
    return src.method === ResticRemoteSourceMethod.MOUNT
      ? "The worker cannot mount remotes"
      : "The worker does not keep mirrors";
  return errorCodeLabel(code);
}
