// Job drafts: a job definition prepared elsewhere (the file browser, the
// transfer sheet, the snapshots table) and handed to "Run a job" or
// "New schedule" to finish. A draft travels in the router's history state,
// never in the URL: it can be long (filters) and it is nobody's link to
// share. A missing or invalid draft leaves the form empty.
import {
  create,
  fromJson,
  toJson,
  type JsonValue,
  type MessageInitShape,
} from "@bufbuild/protobuf";

import type { HistoryState } from "@tanstack/react-router";

import { JobDefinitionSchema, type JobDefinition } from "@/gen/syncr/v1/api_pb";

import { definitionState, type EditableKind, type JobDefinitionState } from "./definition";
import { formKind } from "./search";

/** RunJobState is the run-job form: a worker and the job definition. */
export interface RunJobState {
  workerId: string;
  definition: JobDefinitionState;
}

/** JobDraft is a job for a form to fill in: its kind, definition and worker. */
export interface JobDraft {
  kind: EditableKind;
  /** definition is the JobDefinition in protobuf JSON, so the history can store it. */
  definition: JsonValue;
  /** workerId proposes the worker that runs it ("" lets the user choose). */
  workerId: string;
}

declare module "@tanstack/history" {
  interface HistoryState {
    /** jobDraft prefills /jobs/new or /schedules/new (see jobs/drafts.ts). */
    jobDraft?: JobDraft;
    /** jobForm names the form of /jobs/new across its own changes of the URL (see jobFormOf). */
    jobForm?: string;
  }
}

/** EntryState is a history entry's state, with the key the router gives every entry. */
type EntryState = HistoryState & { __TSR_key?: string };

/**
 * jobFormOf names the form /jobs/new shows for a history entry. Every way
 * into the page is an entry of its own and opens a new form, also when the
 * page is open already; the entries the form makes itself, to show its
 * kind in the URL (sameJobForm), belong to the form.
 */
export function jobFormOf(state: EntryState): string | undefined {
  return state.jobForm ?? state.__TSR_key;
}

/** sameJobForm is the history state for a change of /jobs/new's URL that keeps the form. */
export function sameJobForm(prev: EntryState): HistoryState {
  return { jobForm: jobFormOf(prev) };
}

const cases: Record<EditableKind, JobDefinition["operation"]["case"]> = {
  rclone_transfer: "rcloneTransfer",
  rclone_bisync: "rcloneBisync",
  restic_backup: "resticBackup",
  restic_forget: "resticForget",
  restic_check: "resticCheck",
  restic_prune: "resticPrune",
  restic_copy: "resticCopy",
};

/** kindOf is the form kind of a definition, or undefined for one no form edits. */
function kindOf(def: JobDefinition): EditableKind | undefined {
  return (Object.keys(cases) as EditableKind[]).find((k) => cases[k] === def.operation.case);
}

/** makeJobDraft builds a draft from a definition (its kind follows the definition). */
export function makeJobDraft(
  definition: MessageInitShape<typeof JobDefinitionSchema>,
  workerId = "",
): JobDraft {
  const def = create(JobDefinitionSchema, definition);
  const kind = kindOf(def);
  if (!kind) throw new Error(`a draft cannot hold a ${def.operation.case ?? "blank"} job`);
  return { kind, definition: toJson(JobDefinitionSchema, def), workerId };
}

/** ParsedDraft is a draft read back: its definition is a message again. */
export interface ParsedDraft {
  kind: EditableKind;
  definition: JobDefinition;
  workerId: string;
}

/**
 * readJobDraft reads a draft from history state, or returns undefined when
 * there is none or it is not a valid draft of a kind a form edits.
 */
export function readJobDraft(state: unknown): ParsedDraft | undefined {
  if (typeof state !== "object" || state === null) return undefined;
  const d = (state as { jobDraft?: unknown }).jobDraft;
  if (typeof d !== "object" || d === null) return undefined;
  const { kind, definition, workerId } = d as Record<string, unknown>;
  const k = formKind(kind);
  if (!k || (workerId !== undefined && typeof workerId !== "string")) return undefined;
  try {
    const def = fromJson(JobDefinitionSchema, definition as JsonValue);
    if (kindOf(def) !== k) return undefined;
    return { kind: k, definition: def, workerId: workerId ?? "" };
  } catch {
    return undefined;
  }
}

/** draftRunJob fills the Run job form from a draft. */
export function draftRunJob(d: ParsedDraft): RunJobState {
  return { workerId: d.workerId, definition: definitionState(d.definition) };
}

/**
 * copyDraft copies snapshots between two of the user's repositories: from
 * a source (its chosen snapshots, if any: a one-off copy) or into a
 * destination, the other one still to choose, on workerId if given.
 */
export function copyDraft(p: {
  sourceRepositoryId?: string;
  destinationRepositoryId?: string;
  snapshotIds?: string[];
  workerId?: string;
}): JobDraft {
  return makeJobDraft(
    {
      operation: {
        case: "resticCopy",
        value: {
          sourceRepositoryId: p.sourceRepositoryId ?? "",
          destinationRepositoryId: p.destinationRepositoryId ?? "",
          snapshotIds: p.snapshotIds ?? [],
        },
      },
    },
    p.workerId,
  );
}
