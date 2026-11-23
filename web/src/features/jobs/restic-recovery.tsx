import { useQuery } from "@connectrpc/connect-query";
import { LockOpen, Wrench } from "lucide-react";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { HelpLink } from "@/features/docs/doc-link";
import type { Job, Worker } from "@/gen/syncr/v1/api_pb";
import { ResticService } from "@/gen/syncr/v1/restic_pb";

import type { Recovery } from "../repositories/maintenance";
import { RepairIndexDialog, UnlockDialog } from "../repositories/maintenance-dialogs";

/**
 * ResticRecovery offers the maintenance a restic job's outcome calls for,
 * on its repository: "Remove stale locks…" after REPOSITORY_LOCKED, "Repair
 * index…" after INDEX_REPAIR_NEEDED or a check that suggests it. Its
 * dialog proposes the job's own worker: a lock that worker's restic left
 * is found stale only there. A job of someone else (canRun false) gets
 * only the help link; the button is off while the repository's data is
 * being deleted.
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
  const [open, setOpen] = useState(false);
  const repositoryId = job.repository?.id ?? "";
  const q = useQuery(
    ResticService.method.getRepository,
    { repositoryId },
    { enabled: canRun && repositoryId !== "" },
  );
  const repo = q.data?.repository;
  const help = (
    <HelpLink page="restic" anchor={action === "unlock" ? "locks" : "repair-the-index"} />
  );
  if (!canRun) return <div className="mt-3 flex flex-wrap items-center gap-2">{help}</div>;
  if (!repo) return null;
  const Dialog = action === "unlock" ? UnlockDialog : RepairIndexDialog;
  return (
    <div className="mt-3 flex flex-wrap items-center gap-2">
      <Button
        size="sm"
        variant="outline"
        className="bg-card"
        disabled={repo.deleting}
        onClick={() => setOpen(true)}
      >
        {action === "unlock" ? <LockOpen aria-hidden /> : <Wrench aria-hidden />}
        {action === "unlock" ? "Remove stale locks…" : "Repair index…"}
      </Button>
      {help}
      {repo.deleting && (
        <span className="text-xs text-muted-foreground">
          The repository's data is being deleted.
        </span>
      )}
      <Dialog
        open={open}
        onOpenChange={setOpen}
        repository={repo}
        workers={workers}
        preferredWorker={job.workerId}
      />
    </div>
  );
}
