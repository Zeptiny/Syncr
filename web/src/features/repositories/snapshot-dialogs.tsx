import { Lock, TriangleAlert, Undo2, X } from "lucide-react";
import { useState } from "react";

import { ChipsInput, type ChipsResult } from "@/components/app/chips-input";
import { FieldShell } from "@/components/app/descriptor-form";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { docTarget } from "@/features/docs/doc-link";
import type { ResticSnapshot } from "@/gen/syncr/v1/link_pb";
import { formatDateTime, tsDate } from "@/lib/format";
import { cleanTags } from "@/lib/retention";
import { cn } from "@/lib/utils";

import { Toggle } from "../jobs/transfer-editor";
import {
  changedCount,
  snapshotIdsProblem,
  syncrTags,
  tagCounts,
  tagProblem,
  tagSummary,
  toForgetSnapshotsRequest,
  toTagRequest,
  validateTagEdit,
  type ForgetChoice,
  type MaintenanceErrors,
  type TagErrors,
} from "./maintenance";
import {
  DialogForm,
  FormError,
  MaintenanceDialogShell,
  MaintenanceWorkerField,
  useRunMaintenance,
  useWorkerChoice,
  type MaintenanceDialogProps,
} from "./maintenance-dialogs";
import { shortId } from "./model";
import { originText, tagLabel, type RemoteNames } from "./snapshot-origin";

/** SnapshotDialogProps configures the dialogs that change chosen snapshots. */
export interface SnapshotDialogProps extends MaintenanceDialogProps {
  /** snapshots are the chosen ones, from the repository's cached list. */
  snapshots: ResticSnapshot[];
  /** names are the user's remotes, to name the remote of a snapshot of one. */
  names?: RemoteNames;
}

const noNames: RemoteNames = new Map();

/** what names the chosen snapshots: "snapshot 1a2b3c4d" or "3 snapshots". */
function what(snapshots: ResticSnapshot[]): string {
  return snapshots.length === 1
    ? `snapshot ${shortId(snapshots[0].id)}`
    : `${snapshots.length} snapshots`;
}

/** SnapshotList lists the chosen snapshots: ID, time, host and what each backed up. */
function SnapshotList({
  snapshots,
  names,
  label,
}: {
  snapshots: ResticSnapshot[];
  names: RemoteNames;
  label: string;
}) {
  return (
    <ul
      aria-label={label}
      className="flex max-h-48 flex-col divide-y overflow-y-auto rounded-md border bg-muted/40 text-[13px]"
    >
      {snapshots.map((s) => (
        <li key={s.id} className="flex flex-wrap items-baseline gap-x-3 gap-y-0.5 px-3 py-2">
          <span className="font-mono text-[12.5px]" title={s.id}>
            {shortId(s.id)}
          </span>
          <span className="tabular">{formatDateTime(tsDate(s.time))}</span>
          <span className="text-muted-foreground">{s.host || "–"}</span>
          <span
            className="w-full truncate font-mono text-xs text-muted-foreground"
            title={originText(s, names)}
          >
            {originText(s, names) || "–"}
          </span>
        </li>
      ))}
    </ul>
  );
}

/**
 * ForgetSnapshotsDialog forgets chosen snapshots (restic forget with their
 * IDs): it lists them, offers a dry run and a prune afterwards (slow, and
 * the repository is locked exclusively), and asks which worker runs it.
 */
export function ForgetSnapshotsDialog(props: SnapshotDialogProps) {
  return (
    <MaintenanceDialogShell open={props.open} onOpenChange={props.onOpenChange}>
      <ForgetBody {...props} />
    </MaintenanceDialogShell>
  );
}

function ForgetBody({
  onOpenChange,
  repository: repo,
  workers,
  preferredWorker,
  host,
  snapshots,
  names = noNames,
}: SnapshotDialogProps) {
  const { workerId, worker, choose } = useWorkerChoice(workers, {
    preferred: preferredWorker,
    host,
  });
  const { errors, setErrors, submit, pending } = useRunMaintenance(onOpenChange);
  const [choice, setChoice] = useState<ForgetChoice>({ prune: false, dryRun: false });
  const ids = snapshots.map((s) => s.id);
  const n = snapshots.length;
  const send = () => {
    const local: MaintenanceErrors = {};
    const problem = snapshotIdsProblem(ids);
    if (problem) local.snapshots = problem;
    if (!workerId) local.worker = "Choose the worker that runs restic.";
    setErrors(local);
    if (Object.keys(local).length) return;
    void submit(
      toForgetSnapshotsRequest(repo.id, workerId, ids, choice),
      choice.dryRun ? "Dry run queued" : "Forget queued",
    );
  };
  const on = worker?.name ?? "the worker you choose";
  return (
    <DialogForm
      title={`Forget ${what(snapshots)}?`}
      description={`restic removes ${n === 1 ? "the snapshot" : "the snapshots"} from ${repo.name}. Their data stays in the repository until a prune deletes what no other snapshot uses.`}
      help={docTarget("restic", "forget-or-tag-a-snapshot")}
      onSubmit={send}
      onCancel={() => onOpenChange(false)}
      confirmLabel={
        choice.dryRun ? "Start dry run" : n === 1 ? "Forget snapshot" : `Forget ${n} snapshots`
      }
      destructive={!choice.dryRun}
      pending={pending}
      disabled={repo.deleting || n === 0}
      summary={`${choice.dryRun ? "Lists what restic would forget of" : "Forgets"} ${what(snapshots)}${choice.prune ? (choice.dryRun ? " and what a prune would delete" : ", then prunes") : ""} on ${on}.`}
    >
      <div className="flex flex-col gap-1.5">
        <SnapshotList
          snapshots={snapshots}
          names={names}
          label={n === 1 ? "Snapshot to forget" : "Snapshots to forget"}
        />
        {errors.snapshots && (
          <p role="alert" className="text-xs text-danger">
            {errors.snapshots}
          </p>
        )}
      </div>
      <Toggle
        id="forget-prune"
        label="Prune afterwards"
        help="Deletes the data no snapshot uses any more, to free the space. Slow on a large repository, and it locks the repository exclusively: backups and other jobs on it wait until it ends."
        checked={choice.prune}
        onChange={(prune) => setChoice((c) => ({ ...c, prune }))}
      />
      <Toggle
        id="forget-dry-run"
        label="Dry run"
        help="Only list what would be removed: nothing changes."
        checked={choice.dryRun}
        onChange={(dryRun) => setChoice((c) => ({ ...c, dryRun }))}
      />
      {!choice.dryRun && (
        <Alert variant="destructive">
          <TriangleAlert aria-hidden />
          <AlertTitle>This cannot be undone</AlertTitle>
          <AlertDescription>
            <p>
              A forgotten snapshot is gone: its files can no longer be restored from it.
              {choice.prune ? " The prune then deletes the data only it used." : ""}
            </p>
          </AlertDescription>
        </Alert>
      )}
      <MaintenanceWorkerField
        id="forget-worker"
        workers={workers}
        value={workerId}
        onChange={(id) => {
          choose(id);
          setErrors((e) => ({ ...e, worker: undefined }));
        }}
        error={errors.worker}
        repository={repo}
      />
      <FormError message={errors.form} />
    </DialogForm>
  );
}

/**
 * TagSnapshotsDialog adds and removes tags on chosen snapshots (restic
 * tag): their tags now, each of which can be marked for removal, new tags
 * to add, checked like the controller does. Syncr's syncr-remote: tags are
 * shown but cannot be changed. restic writes every changed snapshot anew,
 * under a new ID, which the dialog says.
 */
export function TagSnapshotsDialog(props: SnapshotDialogProps) {
  return (
    <MaintenanceDialogShell open={props.open} onOpenChange={props.onOpenChange}>
      <TagBody {...props} />
    </MaintenanceDialogShell>
  );
}

function TagBody({
  onOpenChange,
  repository: repo,
  workers,
  preferredWorker,
  host,
  snapshots,
  names = noNames,
}: SnapshotDialogProps) {
  const { workerId, worker, choose } = useWorkerChoice(workers, {
    preferred: preferredWorker,
    host,
  });
  const { errors, setErrors, submit, pending } = useRunMaintenance(onOpenChange);
  const [add, setAdd] = useState<string[]>([]);
  const [remove, setRemove] = useState<string[]>([]);
  // The typed tag not added yet: Save includes it, as if Enter was pressed.
  const [draft, setDraft] = useState("");
  const [tagErrors, setTagErrors] = useState<TagErrors>({});
  const counts = tagCounts(snapshots);
  const managed = syncrTags(snapshots);
  const n = snapshots.length;
  const ids = snapshots.map((s) => s.id);
  // A valid typed tag counts as added; an invalid one is refused on Save.
  const pendingAdd = draft.trim() && !tagProblem(draft.trim()) ? cleanTags([...add, draft]) : add;
  const changed = changedCount(snapshots, { add: pendingAdd, remove });

  const addTag = (values: string[], raw: string): ChipsResult => {
    const t = raw.trim();
    if (!t || values.includes(t)) return { values };
    const problem = tagProblem(t);
    if (problem) return { values, problem };
    if (remove.includes(t))
      return { values, problem: `“${t}” is marked for removal above: press it to keep it.` };
    setTagErrors((e) => ({ ...e, add: undefined, change: undefined }));
    return { values: [...values, t] };
  };
  const toggle = (tag: string) => {
    setRemove((r) => (r.includes(tag) ? r.filter((x) => x !== tag) : [...r, tag]));
    setTagErrors((e) => ({ ...e, remove: undefined, change: undefined }));
  };
  const send = () => {
    const typed = draft.trim();
    const typedProblem = typed ? tagProblem(typed) : undefined;
    const local = typedProblem
      ? { add: typedProblem }
      : validateTagEdit({ add: pendingAdd, remove }, snapshots);
    setTagErrors(local);
    const others: MaintenanceErrors = {};
    const problem = snapshotIdsProblem(ids);
    if (problem) others.snapshots = problem;
    if (!workerId) others.worker = "Choose the worker that runs restic.";
    setErrors(others);
    if (Object.keys(local).length || Object.keys(others).length) return;
    if (typed) {
      setAdd(pendingAdd);
      setDraft("");
    }
    void submit(
      toTagRequest(repo.id, workerId, ids, { add: pendingAdd, remove }),
      "Tagging queued",
    );
  };
  const one = n === 1 ? snapshots[0] : undefined;
  return (
    <DialogForm
      title={
        one ? `Edit the tags of snapshot ${shortId(one.id)}` : `Edit the tags of ${n} snapshots`
      }
      description={
        one
          ? `${repo.name}${one.time ? `, taken ${formatDateTime(tsDate(one.time))}` : ""}${one.host ? ` on ${one.host}` : ""}.`
          : `${repo.name}. The same change applies to every chosen snapshot.`
      }
      help={docTarget("restic", "snapshot-tags")}
      onSubmit={send}
      onCancel={() => onOpenChange(false)}
      confirmLabel="Save tags"
      pending={pending}
      disabled={repo.deleting || n === 0}
      summary={`${tagSummary({ add: pendingAdd, remove }, snapshots)}${changed > 0 ? ` Runs on ${worker?.name ?? "the worker you choose"}.` : ""}`}
    >
      {n > 1 && (
        <div className="flex flex-col gap-1.5">
          <SnapshotList snapshots={snapshots} names={names} label="Snapshots to tag" />
          {errors.snapshots && (
            <p role="alert" className="text-xs text-danger">
              {errors.snapshots}
            </p>
          )}
        </div>
      )}
      <section className="flex flex-col gap-1.5" aria-labelledby="tags-now">
        <h3 id="tags-now" className="text-[13px] font-medium">
          Tags now
        </h3>
        {counts.length + managed.length === 0 ? (
          <p className="text-[13px] text-muted-foreground">
            {n === 1 ? "The snapshot has no tags." : "None of the snapshots has a tag."}
          </p>
        ) : (
          <>
            <ul className="flex flex-wrap gap-1.5">
              {counts.map(({ tag, count }) => {
                const off = remove.includes(tag);
                return (
                  <li key={tag}>
                    <button
                      type="button"
                      aria-pressed={off}
                      aria-label={`Remove ${tag}`}
                      title={off ? `${tag} is removed: press to keep it` : `Press to remove ${tag}`}
                      onClick={() => toggle(tag)}
                      className={cn(
                        "inline-flex h-6 items-center gap-1 rounded pr-1 pl-1.5 font-mono text-[12px]",
                        off
                          ? "bg-danger-soft text-danger"
                          : "bg-secondary text-secondary-foreground hover:bg-accent",
                      )}
                    >
                      <span className={cn(off && "line-through")}>{tag}</span>
                      {n > 1 && (
                        <span className="font-sans text-[11px] text-muted-foreground">
                          {count} of {n}
                        </span>
                      )}
                      {off ? (
                        <Undo2 className="size-3" aria-hidden />
                      ) : (
                        <X className="size-3" aria-hidden />
                      )}
                    </button>
                  </li>
                );
              })}
              {managed.map((t) => (
                <li key={t}>
                  <span
                    title={`${t}: Syncr set this tag to name the remote the snapshot was backed up from. It cannot be changed.`}
                    className="inline-flex h-6 items-center gap-1 rounded border border-dashed px-1.5 text-[12px] text-muted-foreground"
                  >
                    <Lock className="size-3" aria-hidden />
                    {tagLabel(t, names)}
                    <span className="sr-only"> (set by Syncr, cannot be changed)</span>
                  </span>
                </li>
              ))}
            </ul>
            {counts.length > 0 && (
              <p className="text-xs leading-5 text-muted-foreground">
                Press a tag to remove it{n > 1 ? " from every snapshot that has it" : ""}.
              </p>
            )}
          </>
        )}
        {tagErrors.remove && (
          <p role="alert" className="text-xs text-danger">
            {tagErrors.remove}
          </p>
        )}
      </section>
      <FieldShell id="tags-add" label="Add tags" optional>
        <ChipsInput
          id="tags-add"
          noun="tag"
          value={add}
          onChange={(v) => {
            setAdd(v);
            setErrors((e) => ({ ...e, tags: undefined }));
          }}
          add={addTag}
          text={draft}
          onTextChange={setDraft}
          separators={/,$/}
          placeholder="keep, before-upgrade…"
          suggestions={counts.map((c) => c.tag).filter((t) => !remove.includes(t))}
          error={tagErrors.add ?? errors.tags}
          help="Press Enter or type a comma after each tag."
        />
      </FieldShell>
      {tagErrors.change && (
        <p role="alert" className="text-[13px] text-danger">
          {tagErrors.change}
        </p>
      )}
      <p className="rounded-md bg-muted/60 px-3 py-2 text-xs leading-5 text-muted-foreground">
        restic writes each changed snapshot anew, under a new ID, and removes the old one: links to
        the old ID stop working. The job's page lists the new IDs.
      </p>
      <MaintenanceWorkerField
        id="tags-worker"
        workers={workers}
        value={workerId}
        onChange={(id) => {
          choose(id);
          setErrors((e) => ({ ...e, worker: undefined }));
        }}
        error={errors.worker}
        repository={repo}
      />
      <FormError message={errors.form} />
    </DialogForm>
  );
}
