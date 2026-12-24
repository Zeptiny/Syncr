import type { MessageInitShape } from "@bufbuild/protobuf";
import { useMutation } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { TriangleAlert } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";

import { FieldShell } from "@/components/app/descriptor-form";
import { WorkerPicker } from "@/components/app/worker-picker";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { docTarget, HelpLink, type DocTarget } from "@/features/docs/doc-link";
import { JobService, type RunJobRequestSchema, type Worker } from "@/gen/syncr/v1/api_pb";
import { ResticService, type Repository } from "@/gen/syncr/v1/restic_pb";
import { useBusy } from "@/hooks/use-busy";
import { formatBytes } from "@/lib/format";
import { invalidateService } from "@/lib/invalidate";
import { isOnline } from "@/lib/workers";
import { cn } from "@/lib/utils";

import {
  maintenanceErrors,
  maintenanceProblem,
  pickMaintenanceWorker,
  storageFigures,
  toRepairIndexRequest,
  toUnlockRequest,
  type MaintenanceErrors,
} from "./maintenance";
import { useLocalRepository } from "./use-local-repository";

/** MaintenanceDialogProps configures the dialogs that start a maintenance job. */
export interface MaintenanceDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  repository: Repository;
  workers: Worker[];
  /**
   * preferredWorker is proposed first: the worker of the job that met the
   * problem. Otherwise the worker of host (the newest snapshot's host), or
   * the first online one that can run the job.
   */
  preferredWorker?: string;
  host?: string;
}

/**
 * useWorkerChoice is a dialog's worker: a proposal made once (a background
 * refetch of the workers cannot move the job to another machine while the
 * dialog is open), until the user chooses.
 */
export function useWorkerChoice(
  workers: Worker[],
  opts: { preferred?: string; host?: string },
): { workerId: string; worker: Worker | undefined; choose: (id: string) => void } {
  const [chosen, setChosen] = useState<string | undefined>();
  const [proposed, setProposed] = useState<string | undefined>();
  const proposal = proposed ?? pickMaintenanceWorker(workers, opts)?.id;
  if (proposed === undefined && proposal !== undefined) setProposed(proposal);
  const workerId = chosen ?? proposal ?? "";
  return { workerId, worker: workers.find((w) => w.id === workerId), choose: setChosen };
}

/**
 * useRunMaintenance sends a maintenance job: on success it says so, closes
 * the dialog and opens the job, like a restore; on failure it places the
 * API's errors on the dialog.
 */
export function useRunMaintenance(onOpenChange: (open: boolean) => void) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const run = useMutation(JobService.method.runJob);
  const { busy, run: once } = useBusy();
  const [errors, setErrors] = useState<MaintenanceErrors>({});
  const submit = (req: MessageInitShape<typeof RunJobRequestSchema>, queued: string) =>
    once(async () => {
      setErrors({});
      try {
        const res = await run.mutateAsync(req);
        void invalidateService(queryClient, JobService);
        void invalidateService(queryClient, ResticService);
        toast.success(queued);
        onOpenChange(false);
        if (res.job) await navigate({ to: "/jobs/$jobId", params: { jobId: res.job.id } });
      } catch (err) {
        setErrors(maintenanceErrors(err));
      }
    });
  return { errors, setErrors, submit, pending: busy };
}

/**
 * MaintenanceWorkerField chooses the worker that runs a maintenance job.
 * Workers that cannot (too old for restic.day2) are listed but refused.
 */
export function MaintenanceWorkerField({
  id,
  workers,
  value,
  onChange,
  error,
  repository,
  help,
}: {
  id: string;
  workers: Worker[];
  value: string;
  onChange: (id: string) => void;
  error?: string;
  repository: Repository;
  /** help replaces the field's usual explanation. */
  help?: string;
}) {
  const local = useLocalRepository(repository);
  const w = workers.find((x) => x.id === value);
  return (
    <FieldShell
      id={id}
      label="Worker"
      error={error}
      help={
        w && !isOnline(w)
          ? `${w.name} is offline: the job waits until it is back.`
          : local
            ? "This repository is on a worker's disk: choose that worker."
            : (help ?? "The worker that runs restic.")
      }
    >
      <WorkerPicker
        id={id}
        workers={workers}
        value={value}
        onChange={onChange}
        invalid={!!error}
        unavailable={maintenanceProblem}
        className="bg-card"
      />
    </FieldShell>
  );
}

/** FormError shows a dialog's error that belongs to no field. */
export function FormError({ message }: { message?: string }) {
  if (!message) return null;
  return (
    <p role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-[13px] text-danger">
      {message}
    </p>
  );
}

/**
 * MaintenanceDialogShell is the frame of a maintenance dialog: a title, an
 * explanation, the body (options and the worker), the summary line, and
 * Cancel and the button that queues the job. The body is mounted with each
 * opening, so no choice carries over.
 */
export function MaintenanceDialogShell({
  open,
  onOpenChange,
  className,
  children,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  className?: string;
  children: React.ReactNode;
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        className={cn("max-h-[calc(100dvh-2rem)] overflow-y-auto sm:max-w-lg", className)}
      >
        {open && children}
      </DialogContent>
    </Dialog>
  );
}

/** DialogForm lays out a maintenance dialog's form. */
export function DialogForm({
  title,
  description,
  help,
  onSubmit,
  onCancel,
  confirmLabel,
  destructive,
  pending,
  disabled,
  summary,
  children,
}: {
  title: React.ReactNode;
  description: React.ReactNode;
  /** help is the docs section that explains the job, opened in a new tab. */
  help?: DocTarget;
  onSubmit: () => void;
  onCancel: () => void;
  confirmLabel: string;
  destructive?: boolean;
  pending: boolean;
  disabled?: boolean;
  /** summary is one line above the buttons saying what the job will do. */
  summary?: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit();
      }}
      noValidate
      className="flex flex-col gap-4"
    >
      <DialogHeader>
        <DialogTitle className="leading-6">{title}</DialogTitle>
        <DialogDescription className="text-[13px] leading-5">{description}</DialogDescription>
        {help && <HelpLink {...help} className="-ml-2.5 self-start" />}
      </DialogHeader>
      <div className="flex flex-col gap-4">{children}</div>
      {summary && (
        <p className="text-[13px] text-muted-foreground" data-testid="maintenance-summary">
          {summary}
        </p>
      )}
      <DialogFooter>
        <Button type="button" variant="outline" disabled={pending} onClick={onCancel}>
          Cancel
        </Button>
        <Button
          type="submit"
          variant={destructive ? "destructive" : "default"}
          disabled={pending || disabled}
        >
          {pending ? "Queuing…" : confirmLabel}
        </Button>
      </DialogFooter>
    </form>
  );
}

/** CheckOption is an opt-in choice with a checkbox, in a bordered box. */
export function CheckOption({
  id,
  checked,
  onChange,
  children,
}: {
  id: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  children: React.ReactNode;
}) {
  return (
    <Label
      htmlFor={id}
      className="flex cursor-pointer items-start gap-2.5 rounded-md border px-3 py-2.5 text-[13px] leading-5 font-normal"
    >
      <Checkbox
        id={id}
        className="mt-0.5"
        checked={checked}
        onCheckedChange={(c) => onChange(c === true)}
      />
      <span className="flex flex-col gap-0.5">{children}</span>
    </Label>
  );
}

/**
 * UnlockDialog removes a repository's stale locks: restic unlock removes
 * locks not refreshed for 30 minutes, and locks left on the same machine
 * by a process that is gone. "Remove all locks" (restic unlock
 * --remove-all) is opt-in and warns: it also removes the locks of a run
 * still in progress.
 */
export function UnlockDialog(props: MaintenanceDialogProps) {
  return (
    <MaintenanceDialogShell open={props.open} onOpenChange={props.onOpenChange}>
      <UnlockBody {...props} />
    </MaintenanceDialogShell>
  );
}

function UnlockBody({
  onOpenChange,
  repository: repo,
  workers,
  preferredWorker,
  host,
}: MaintenanceDialogProps) {
  const { workerId, worker, choose } = useWorkerChoice(workers, {
    preferred: preferredWorker,
    host,
  });
  const { errors, setErrors, submit, pending } = useRunMaintenance(onOpenChange);
  const [removeAll, setRemoveAll] = useState(false);
  const send = () => {
    if (!workerId) {
      setErrors({ worker: "Choose the worker that runs restic." });
      return;
    }
    void submit(toUnlockRequest(repo.id, workerId, removeAll), "Unlock queued");
  };
  return (
    <DialogForm
      title={`Remove stale locks from ${repo.name}?`}
      description="restic keeps a lock in the repository while it works on it. A run that was killed leaves its lock behind, and jobs that change the repository then fail as locked."
      help={docTarget("restic", "locks")}
      onSubmit={send}
      onCancel={() => onOpenChange(false)}
      confirmLabel={removeAll ? "Remove all locks" : "Remove stale locks"}
      destructive={removeAll}
      pending={pending}
      disabled={repo.deleting}
      summary={`Runs restic unlock${removeAll ? " --remove-all" : ""} on ${worker?.name ?? "the worker you choose"}.`}
    >
      <p className="text-[13px] leading-5">
        A lock is stale when it has not been refreshed for 30 minutes, or when it was made on the
        same machine by a restic process that is no longer running. Only stale locks are removed: a
        backup or prune still running keeps its lock. On the worker's own machine, though, restic
        cannot check another user's processes and takes their locks for stale: if someone else runs
        restic there, make sure it has ended. Jobs remove stale locks themselves and try once more,
        but leave other users' locks of their machine alone.
      </p>
      <CheckOption id="unlock-remove-all" checked={removeAll} onChange={setRemoveAll}>
        <span>Remove all locks, also those that are not stale</span>
        <span className="text-xs text-muted-foreground">restic unlock --remove-all</span>
      </CheckOption>
      {removeAll && (
        <Alert variant="destructive">
          <TriangleAlert aria-hidden />
          <AlertTitle>A run may still hold them</AlertTitle>
          <AlertDescription>
            <p>
              A lock that is not stale belongs to a restic run that may still be going: a job on
              another worker, or restic outside Syncr (a laptop that backs up directly, a script).
              Removing its lock can break that run and damage the repository. Remove all locks only
              when you know nothing else uses the repository.
            </p>
          </AlertDescription>
        </Alert>
      )}
      <MaintenanceWorkerField
        id="unlock-worker"
        workers={workers}
        value={workerId}
        onChange={(id) => {
          choose(id);
          setErrors((e) => ({ ...e, worker: undefined }));
        }}
        error={errors.worker}
        repository={repo}
        help="A lock left by a process that is gone is found stale only on the machine that made it: choose that worker."
      />
      <FormError message={errors.form} />
    </DialogForm>
  );
}

/**
 * RepairIndexDialog rebuilds a repository's index from its pack files
 * (restic repair index), when a check or a prune finds it damaged. "Read
 * all packs" is opt-in and warns that it downloads the whole repository.
 */
export function RepairIndexDialog(props: MaintenanceDialogProps) {
  return (
    <MaintenanceDialogShell open={props.open} onOpenChange={props.onOpenChange}>
      <RepairIndexBody {...props} />
    </MaintenanceDialogShell>
  );
}

function RepairIndexBody({
  onOpenChange,
  repository: repo,
  workers,
  preferredWorker,
  host,
}: MaintenanceDialogProps) {
  const { workerId, worker, choose } = useWorkerChoice(workers, {
    preferred: preferredWorker,
    host,
  });
  const { errors, setErrors, submit, pending } = useRunMaintenance(onOpenChange);
  const [readAll, setReadAll] = useState(false);
  const size = storageFigures(repo.stats);
  const send = () => {
    if (!workerId) {
      setErrors({ worker: "Choose the worker that runs restic." });
      return;
    }
    void submit(toRepairIndexRequest(repo.id, workerId, readAll), "Index repair queued");
  };
  return (
    <DialogForm
      title={`Repair the index of ${repo.name}?`}
      description="Rebuilds the repository's index from its pack files, when a check or a prune finds it damaged. restic locks the repository while it runs: other jobs on it wait."
      help={docTarget("restic", "repair-the-index")}
      onSubmit={send}
      onCancel={() => onOpenChange(false)}
      confirmLabel="Repair index"
      pending={pending}
      disabled={repo.deleting}
      summary={`Runs restic repair index${readAll ? " --read-all-packs" : ""} on ${worker?.name ?? "the worker you choose"}.`}
    >
      <p className="text-[13px] leading-5">
        Afterwards, run a check: a pack file the repair cannot read is left out of the index, and
        the check tells whether data is missing. If a prune stopped, prune again.
      </p>
      <CheckOption id="repair-read-all" checked={readAll} onChange={setReadAll}>
        <span>Read all packs</span>
        <span className="text-xs text-muted-foreground">
          Rebuild the index from scratch, from the contents of every pack file, instead of from the
          index files that are still there.
        </span>
      </CheckOption>
      {readAll && (
        <Alert>
          <TriangleAlert aria-hidden className="text-warning" />
          <AlertTitle>Downloads the whole repository</AlertTitle>
          <AlertDescription>
            <p>
              Every pack file is read
              {size ? `: about ${formatBytes(size.stored)}, as last measured` : ""}. On cloud
              storage that can take hours and cost download fees. Without it, restic reads only the
              pack files the index does not know or lists with another size.
            </p>
          </AlertDescription>
        </Alert>
      )}
      <MaintenanceWorkerField
        id="repair-worker"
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
