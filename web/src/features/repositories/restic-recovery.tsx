import { useQuery } from "@connectrpc/connect-query";
import { LockOpen, Wrench } from "lucide-react";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { HelpLink } from "@/features/docs/doc-link";
import type { Job, JobRepositoryRef, Worker } from "@/gen/syncr/v1/api_pb";
import { ResticService } from "@/gen/syncr/v1/restic_pb";

import { lockedRepositories } from "../jobs/copy-definition";
import { recoveryOf, suggestsRepairIndex, type Recovery } from "./maintenance";
import { RepairIndexDialog, UnlockDialog } from "./maintenance-dialogs";

/**
 * ResticRecovery offers the maintenance a restic job's outcome calls for,
 * on its repository: "Remove stale locks…" after REPOSITORY_LOCKED, "Repair
 * index…" after INDEX_REPAIR_NEEDED or a check that suggests it. A copy
 * locks two repositories: it offers to remove the locks of the one the
 * worker found the lock in ("Remove stale locks from NAS documents…"), or
 * of either when it could not tell. Its dialog proposes the job's own
 * worker: a lock that worker's restic left is found stale only there. A
 * job of someone else (canRun false) gets only the help link; the button
 * is off while the repository's data is being deleted.
 */
export function ResticRecovery({
  job,
  action,
  canRun,
  workers = [],
}: {
  job: Job;
  action: Recovery;
  canRun: boolean;
  workers?: Worker[];
}) {
  const copy = !!job.sourceRepository && action === "unlock";
  const targets = copy ? lockedRepositories(job) : job.repository ? [job.repository] : [];
  const help = (
    <HelpLink
      page="restic"
      anchor={action === "unlock" ? (copy ? "locks-during-a-copy" : "locks") : "repair-the-index"}
    />
  );
  if (!canRun) return <div className="mt-3 flex flex-wrap items-center gap-2">{help}</div>;
  return (
    <div className="mt-3 flex flex-wrap items-center gap-2">
      {targets.map((t) => (
        <RecoveryButton
          key={t.id}
          target={t}
          job={job}
          action={action}
          named={copy}
          workers={workers}
        />
      ))}
      {help}
    </div>
  );
}

/** ResticErrorRecovery renders maintenance recovery actions for a failed restic job. */
export function ResticErrorRecovery({
  job,
  canRun,
  workers,
}: {
  job: Job;
  canRun: boolean;
  workers?: Worker[];
}) {
  const action = recoveryOf(job);
  if (!action) return null;
  return <ResticRecovery job={job} action={action} canRun={canRun} workers={workers} />;
}

/** ResticCheckRecovery renders the index-repair action when a check output suggests it. */
export function ResticCheckRecovery({
  job,
  canRun,
  workers,
}: {
  job: Job;
  canRun: boolean;
  workers?: Worker[];
}) {
  if (!suggestsRepairIndex(job)) return null;
  return <ResticRecovery job={job} action="repair" canRun={canRun} workers={workers} />;
}

/** RecoveryButton opens the maintenance dialog of one repository, once it is loaded. */
function RecoveryButton({
  target,
  job,
  action,
  named,
  workers,
}: {
  target: JobRepositoryRef;
  job: Job;
  action: Recovery;
  /** named puts the repository's name on the button (a copy's two repositories). */
  named: boolean;
  workers: Worker[];
}) {
  const [open, setOpen] = useState(false);
  const q = useQuery(ResticService.method.getRepository, { repositoryId: target.id });
  const repo = q.data?.repository;
  if (!repo) return null;
  const Dialog = action === "unlock" ? UnlockDialog : RepairIndexDialog;
  const label =
    action === "unlock"
      ? named
        ? `Remove stale locks from ${repo.name}…`
        : "Remove stale locks…"
      : "Repair index…";
  return (
    <>
      <Button
        size="sm"
        variant="outline"
        className="bg-card"
        disabled={repo.deleting}
        onClick={() => setOpen(true)}
      >
        {action === "unlock" ? <LockOpen aria-hidden /> : <Wrench aria-hidden />}
        {label}
      </Button>
      {repo.deleting && (
        <span className="text-xs text-muted-foreground">
          {named
            ? `The data of ${repo.name} is being deleted.`
            : "The repository's data is being deleted."}
        </span>
      )}
      <Dialog
        open={open}
        onOpenChange={setOpen}
        repository={repo}
        workers={workers}
        preferredWorker={job.workerId}
      />
    </>
  );
}
