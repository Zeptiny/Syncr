// File-browser job drafts: turn a browser selection or open folder into a
// JobDraft handed to "Run a job" or "New schedule".
import type { SelectedItem } from "@/components/app/file-browser/selection";
import type { Worker } from "@/gen/syncr/v1/api_pb";
import { FilterAction, ProbeEntryType, ResticRemoteSourceMethod } from "@/gen/syncr/v1/link_pb";
import { parseFilterLine } from "@/lib/rclone-filters";
import { methodProblem } from "@/lib/remote-sources";

import { makeJobDraft, type JobDraft } from "../jobs/drafts";
import { transferSource, type Place } from "./transfer";

/**
 * DraftTarget is what the file browser's "New job" menu acts on: the
 * selection's uncovered items or, with none, the open folder.
 */
export interface DraftTarget {
  place: Place;
  items: SelectedItem[];
  /** parent is the items' common parent (SelectionContext.parent). */
  parent: string | undefined;
  /** folder is the open folder ("" for a worker's list of folders or a remote's root). */
  folder: string;
  /** workerId proposes the worker of the job: the place's worker, or the listing one. */
  workerId: string;
  /** worker is the place's worker (for its allowed folders). */
  worker?: Worker;
}

/**
 * draftFolder is the one folder a target names: the single selected
 * folder, or the open one when nothing is selected. A worker's list of
 * folders is not a folder; several items or a file name none.
 */
export function draftFolder(t: DraftTarget): string | undefined {
  if (t.items.length === 0)
    return t.place.kind === "worker" && t.folder === "" ? undefined : t.folder;
  const [only] = t.items;
  return t.items.length === 1 && only.entry.type === ProbeEntryType.DIR ? only.path : undefined;
}

const loc = (p: Place, path: string) => ({
  remoteId: p.kind === "remote" ? p.remoteId : "",
  path,
});

/** backupDraft backs up the selected paths (or the open folder) of a worker. */
export function backupDraft(t: DraftTarget): JobDraft | undefined {
  if (t.place.kind !== "worker") return undefined;
  const paths = t.items.length ? t.items.map((i) => i.path) : t.folder ? [t.folder] : [];
  if (!paths.length) return undefined;
  return makeJobDraft(
    { operation: { case: "resticBackup", value: { repositoryId: "", paths } } },
    t.workerId,
  );
}

/**
 * remoteBackupDraft backs up the target's folder of a remote (the open
 * folder, or the one folder selected) with restic, through a mirror, on
 * the worker that listed it when workers (if given) says it can mirror. A
 * Local directory remote is a folder on a worker: back that up instead.
 */
export function remoteBackupDraft(t: DraftTarget, workers?: Worker[]): JobDraft | undefined {
  if (t.place.kind !== "remote" || t.place.local) return undefined;
  const folder = draftFolder(t);
  if (folder === undefined) return undefined;
  // The listing worker, unless it cannot keep a mirror (outdated, or
  // mirrors off): then the editor asks for one.
  const lister = workers?.find((w) => w.id === t.workerId);
  const workerId =
    lister && methodProblem(lister, ResticRemoteSourceMethod.MIRROR) ? "" : t.workerId;
  return makeJobDraft(
    {
      operation: {
        case: "resticBackup",
        value: {
          repositoryId: "",
          remoteSource: {
            remoteId: t.place.remoteId,
            path: folder.replace(/^\/+|\/+$/g, ""),
            method: ResticRemoteSourceMethod.MIRROR,
          },
        },
      },
    },
    workerId,
  );
}

/**
 * transferDraft copies the selection (its common parent with filters that
 * keep only the items) or the open folder somewhere still to choose.
 */
export function transferDraft(t: DraftTarget): JobDraft | undefined {
  let source: { path: string; filters: string[] };
  if (t.items.length === 0) {
    const folder = draftFolder(t);
    if (folder === undefined) return undefined;
    source = { path: folder, filters: [] };
  } else {
    const r = transferSource({ place: t.place, items: t.items, parent: t.parent }, t.worker);
    if ("error" in r) return undefined;
    source = r;
  }
  return makeJobDraft(
    {
      operation: {
        case: "rcloneTransfer",
        value: {
          source: loc(t.place, source.path),
          destination: { remoteId: "", path: "" },
          options: {
            // A selected empty folder must arrive too.
            createEmptySrcDirs: source.filters.length > 0,
            filters: source.filters.map((l) => {
              const f = parseFilterLine(l);
              return {
                action: f.include ? FilterAction.INCLUDE : FilterAction.EXCLUDE,
                pattern: f.pattern,
              };
            }),
          },
        },
      },
    },
    t.workerId,
  );
}

/** bisyncDraft keeps the target's folder in step with another one (Folder A). */
export function bisyncDraft(t: DraftTarget): JobDraft | undefined {
  const folder = draftFolder(t);
  if (folder === undefined) return undefined;
  return makeJobDraft(
    { operation: { case: "rcloneBisync", value: { path1: loc(t.place, folder) } } },
    t.workerId,
  );
}
