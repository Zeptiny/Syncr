import { useMutation } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { ChevronDown, CircleHelp, RefreshCw } from "lucide-react";
import { toast } from "sonner";

import { RelativeTime } from "@/components/app/relative-time";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { DocLink } from "@/features/docs/doc-link";
import type { Worker } from "@/gen/syncr/v1/api_pb";
import { ResticService, type Repository } from "@/gen/syncr/v1/restic_pb";
import { errorMessage } from "@/lib/errors";
import { formatBytes, formatCount } from "@/lib/format";
import { invalidateService } from "@/lib/invalidate";
import { isOnline, sortWorkers } from "@/lib/workers";
import { cn } from "@/lib/utils";

import { storageFigures } from "./maintenance";
import { useLocalRepository } from "./use-local-repository";

/** STATS_OP is the probe that measures a repository (restic stats --mode=raw-data). */
const STATS_OP = "restic_stats";

/** measureProblem says why a worker cannot measure a repository now, or undefined. */
function measureProblem(w: Worker): string | undefined {
  if (!isOnline(w)) return "offline";
  if (!w.info?.probeOps.includes(STATS_OP)) return w.info ? "outdated" : "not connected yet";
  return undefined;
}

/**
 * useMeasureRepository measures a repository's size through a worker
 * (RefreshRepositoryStats, a heavy probe of up to the controller's scan
 * timeout). The new figures reach the page through the repository's
 * queries; a failure stays in error, with the API's message, until the
 * next attempt.
 */
export function useMeasureRepository(repositoryId: string, name: string) {
  const queryClient = useQueryClient();
  const m = useMutation(ResticService.method.refreshRepositoryStats);
  const measure = async (workerId: string) => {
    try {
      const res = await m.mutateAsync({ repositoryId, workerId });
      await invalidateService(queryClient, ResticService);
      toast.success(`Measured ${name}${res.worker?.name ? ` through ${res.worker.name}` : ""}`);
    } catch {
      // The mutation keeps the error; the page shows it.
    }
  };
  return { measure, pending: m.isPending, error: m.error ?? undefined };
}

/** MeasureError says why the last measurement failed, in the API's words. */
export function MeasureError({ error }: { error: unknown }) {
  if (error === undefined || error === null) return null;
  return (
    <p role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-[13px] text-danger">
      Couldn't measure the repository: {errorMessage(error)}
    </p>
  );
}

/**
 * RepositorySizeCard is the "Data in snapshots" figure of a repository's
 * page: what its snapshots take in the repository, deduplicated and
 * compressed, as restic stats --mode=raw-data measured it last, with the
 * size before compression, the blob count, when it was measured and
 * whether a job changed the repository since. Measure asks a worker
 * (Syncr chooses one, or the user does; a repository on a worker's disk
 * always needs that worker). It is a cell of a StatGrid.
 */
export function RepositorySizeCard({
  repository: repo,
  workers,
  pending,
  onMeasure,
}: {
  repository: Repository;
  workers: Worker[];
  pending: boolean;
  onMeasure: (workerId: string) => void;
}) {
  const local = useLocalRepository(repo);
  const f = storageFigures(repo.stats);
  // Compression's saving, in whole percent; none below half a percent.
  const saved = f?.saving !== undefined && f.saving >= 0.5 ? Math.round(f.saving) : undefined;
  // Until it is known whether a worker's disk holds the repository, the
  // choice of worker is not offered.
  const off = pending || repo.deleting || local === undefined;
  const label = f ? "Measure again" : "Measure";
  const choices = (
    <DropdownMenuContent align="end" className="min-w-52">
      <DropdownMenuLabel className="text-xs text-muted-foreground">
        Measure through
      </DropdownMenuLabel>
      {sortWorkers(workers).map((w) => {
        const why = measureProblem(w);
        return (
          <DropdownMenuItem
            key={w.id}
            disabled={why !== undefined}
            onSelect={() => onMeasure(w.id)}
          >
            <span className="truncate">{w.name}</span>
            {why && <span className="ml-auto text-xs text-muted-foreground">{why}</span>}
          </DropdownMenuItem>
        );
      })}
      {workers.length === 0 && (
        <div className="px-2 py-2 text-[13px] text-muted-foreground">No workers yet.</div>
      )}
    </DropdownMenuContent>
  );
  const spinner = <RefreshCw className={cn(pending && "animate-spin")} aria-hidden />;
  return (
    <div className="min-w-0 bg-card px-4 py-3.5" role="group" aria-label="Data in snapshots">
      <div className="flex items-start justify-between gap-2">
        <div className="flex items-center gap-1 text-[13px] text-muted-foreground">
          Data in snapshots
          <DocLink
            page="restic"
            anchor="repository-size"
            newTab
            className="rounded-sm text-muted-foreground hover:text-foreground"
            aria-label="What Data in snapshots counts (opens in a new tab)"
          >
            <CircleHelp className="size-3.5" aria-hidden />
          </DocLink>
        </div>
        <div className="-my-1 -mr-2 flex shrink-0 items-center">
          {local ? (
            // A repository on a worker's disk is measured by that worker.
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  disabled={off}
                  aria-label={label}
                  title="Measure the data in snapshots through the worker whose disk holds the repository"
                >
                  {spinner}
                </Button>
              </DropdownMenuTrigger>
              {choices}
            </DropdownMenu>
          ) : (
            <>
              <Button
                variant="ghost"
                size="icon-sm"
                disabled={off}
                onClick={() => onMeasure("")}
                aria-label={label}
                title="Measure the data in snapshots (restic stats) through a worker Syncr chooses"
              >
                {spinner}
              </Button>
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    className="w-5"
                    disabled={off}
                    aria-label="Measure through a worker you choose"
                  >
                    <ChevronDown aria-hidden />
                  </Button>
                </DropdownMenuTrigger>
                {choices}
              </DropdownMenu>
            </>
          )}
        </div>
      </div>
      <div className="tabular mt-1 truncate text-xl leading-7 font-semibold tracking-[-0.01em]">
        {f ? formatBytes(f.stored) : "–"}
      </div>
      <div className="tabular mt-0.5 flex flex-col text-xs leading-5 text-muted-foreground">
        {pending ? (
          <span role="status">Measuring…</span>
        ) : !f ? (
          <span>not measured yet</span>
        ) : (
          <>
            <span>deduplicated and compressed</span>
            {f.uncompressed !== undefined && (
              <span>{formatBytes(f.uncompressed)} uncompressed</span>
            )}
            {(saved !== undefined || f.blobs !== undefined) && (
              <span>
                {[
                  saved !== undefined && `${saved}% saved`,
                  f.blobs !== undefined && `${formatCount(f.blobs)} blobs`,
                ]
                  .filter(Boolean)
                  .join(", ")}
              </span>
            )}
            <span>
              measured <RelativeTime date={f.measuredAt} empty="at an unknown time" />
              {f.stale && (
                <span
                  className="text-warning"
                  title="A job changed the repository since it was measured."
                >
                  , out of date
                </span>
              )}
            </span>
          </>
        )}
      </div>
    </div>
  );
}
