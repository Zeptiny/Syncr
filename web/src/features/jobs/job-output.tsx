import { Link } from "@tanstack/react-router";
import { Archive, ArrowRight, CircleCheck, CircleSlash, TriangleAlert } from "lucide-react";

import { KeyValueList } from "@/components/app/key-value-list";
import { Panel } from "@/components/app/panel";
import { ShortId } from "@/components/app/short-id";
import { HelpLink } from "@/features/docs/doc-link";
import { JobStatus, type Job, type JobRepositoryRef } from "@/gen/syncr/v1/api_pb";
import {
  BisyncResyncReason,
  ResticRemoteSourceMethod,
  type RcloneBisyncOutput,
  type ResticBackupOutput,
  type ResticCheckOutput,
  type ResticCopyOutput,
  type ResticDeleteDataOutput,
  type ResticForgetOutput,
  type ResticRepairIndexOutput,
  type ResticRestoreOutput,
  type ResticTagOutput,
  type ResticUnlockOutput,
} from "@/gen/syncr/v1/link_pb";
import { durationSeconds, formatBytes, formatCount, formatDuration, toNumber } from "@/lib/format";
import { methodLabel, phaseLabel, PHASE_MIRROR } from "@/lib/remote-sources";
import { cn } from "@/lib/utils";

import { bisyncOf, conflictsSummary, resyncModeLabel } from "./bisync-definition";
import { resticSummary } from "./model";
import { remoteSourceOf } from "./remote-source";

function Figure({ label, value, sub }: { label: string; value: React.ReactNode; sub?: string }) {
  return (
    <div className="min-w-0">
      <div className="text-xs text-muted-foreground">{label}</div>
      <div className="tabular mt-0.5 truncate text-lg leading-7 font-semibold">{value}</div>
      {sub && <div className="tabular truncate text-xs text-muted-foreground">{sub}</div>}
    </div>
  );
}

/** ShareBar splits a total into labelled parts, drawn as one bar with a legend. */
function ShareBar({
  parts,
  label,
}: {
  label: string;
  parts: { label: string; value: number; className: string }[];
}) {
  const total = parts.reduce((n, p) => n + p.value, 0);
  return (
    <div className="flex flex-col gap-2">
      <div
        role="img"
        aria-label={`${label}: ${parts.map((p) => `${formatCount(p.value)} ${p.label.toLowerCase()}`).join(", ")}`}
        className="flex h-2 w-full gap-px overflow-hidden rounded-full bg-muted"
      >
        {total > 0 &&
          parts
            .filter((p) => p.value > 0)
            .map((p) => (
              <span
                key={p.label}
                className={cn("h-full", p.className)}
                style={{ width: `${Math.max(1, (p.value / total) * 100)}%` }}
              />
            ))}
      </div>
      <div className="flex flex-wrap gap-x-5 gap-y-1 text-[13px]">
        {parts.map((p) => (
          <span key={p.label} className="inline-flex items-center gap-1.5">
            <span className={cn("size-2 rounded-full", p.className)} aria-hidden />
            <span className="tabular font-medium">{formatCount(p.value)}</span>
            <span className="text-muted-foreground">{p.label.toLowerCase()}</span>
          </span>
        ))}
      </div>
    </div>
  );
}

/**
 * MirrorFigure shows what a backup of a remote mirrored before restic ran:
 * the bytes and files downloaded, the files deleted and how long it took.
 */
function MirrorFigure({ out }: { out: ResticBackupOutput }) {
  const m = out.remoteSource;
  if (!m) return null;
  const secs = durationSeconds(m.mirrorElapsed);
  return (
    <Figure
      label="Mirrored"
      value={formatBytes(m.mirroredBytes)}
      sub={`${formatCount(m.mirroredFiles)} files, ${formatCount(m.deletedFiles)} deleted${secs > 0 ? ` in ${formatDuration(secs)}` : ""}`}
    />
  );
}

/**
 * BackupSummaryCard shows what a backup saved and links to its snapshot.
 * A backup of a remote also shows how the folder was read and, for a
 * mirror, what was downloaded; an empty folder that was allowed ends
 * without a snapshot (restic makes no empty ones), which it says.
 */
export function BackupSummaryCard({ out, job }: { out: ResticBackupOutput; job: Job }) {
  const repo = job.repository;
  const src = remoteSourceOf(job.definition);
  const dryRun =
    job.definition?.operation.case === "resticBackup" && job.definition.operation.value.dryRun;
  const mirrored = !!src && src.method !== ResticRemoteSourceMethod.MOUNT;
  if (src && !out.snapshotId && !dryRun)
    return (
      <Panel title="Backup summary">
        <div className="flex flex-col gap-4">
          <div className="flex items-start gap-2.5 text-[13px] leading-5">
            <CircleSlash className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden />
            <div>
              <div className="font-semibold">No snapshot: the remote folder was empty</div>
              <p className="text-muted-foreground">
                The backup allows an empty folder, so the run succeeded without a snapshot (restic
                makes no empty ones). The repository's snapshots are as they were.
              </p>
            </div>
          </div>
          <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
            <Figure label="Read through" value={methodLabel(src.method)} />
            {mirrored && <MirrorFigure out={out} />}
          </div>
        </div>
      </Panel>
    );
  return (
    <Panel
      title="Backup summary"
      actions={
        out.snapshotId && repo && !repo.deleted ? (
          <Link
            to="/repositories/$repositoryId/snapshots/$snapshotId"
            params={{ repositoryId: repo.id, snapshotId: out.snapshotId }}
            className="inline-flex items-center gap-1.5 text-[13px] font-medium text-primary hover:underline"
          >
            <Archive className="size-3.5" aria-hidden />
            Browse snapshot {out.snapshotId.slice(0, 8)}
          </Link>
        ) : undefined
      }
    >
      <div className="flex flex-col gap-5">
        <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
          <Figure
            label="Snapshot"
            value={out.snapshotId ? <ShortId id={out.snapshotId} copy /> : "None (dry run)"}
          />
          {src && (
            <Figure
              label="Read through"
              value={methodLabel(src.method)}
              sub={out.remoteSource?.mirrorDiscarded ? "mirror deleted after the run" : undefined}
            />
          )}
          {mirrored && <MirrorFigure out={out} />}
          <Figure
            label="Processed"
            value={formatBytes(out.totalBytesProcessed)}
            sub={`${formatCount(out.totalFilesProcessed)} files`}
          />
          <Figure
            label="Data added"
            value={formatBytes(out.dataAddedBytes)}
            sub="before compression"
          />
          <Figure
            label="Stored"
            value={formatBytes(out.dataAddedPackedBytes)}
            sub="added to the repository"
          />
        </div>
        <ShareBar
          label="Files"
          parts={[
            { label: "New", value: toNumber(out.filesNew), className: "bg-live" },
            { label: "Changed", value: toNumber(out.filesChanged), className: "bg-warning" },
            {
              label: "Unmodified",
              value: toNumber(out.filesUnmodified),
              className: "bg-neutral/50",
            },
          ]}
        />
      </div>
    </Panel>
  );
}

/**
 * RetentionCard shows what a retention job removed and kept, or, for a dry
 * run, what it would remove. A forget of chosen snapshots uses it too
 * (chosen): restic then reports the kept ones only when it groups them.
 */
export function RetentionCard({
  out,
  dryRun = false,
  chosen = false,
}: {
  out: ResticForgetOutput;
  dryRun?: boolean;
  chosen?: boolean;
}) {
  const removed = out.removedSnapshotIds;
  const label = dryRun ? "Would remove" : "Removed";
  return (
    <Panel title={chosen ? "Forget result" : "Retention result"}>
      <div className="flex flex-col gap-4">
        <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
          <Figure label={label} value={formatCount(removed.length)} sub="snapshots" />
          {(!chosen || out.keptCount > 0) && (
            <Figure label="Kept" value={formatCount(out.keptCount)} sub="snapshots" />
          )}
        </div>
        {dryRun && (
          <p className="text-[13px] text-muted-foreground">
            A dry run: nothing was removed. These are the snapshots it would remove.
          </p>
        )}
        {removed.length > 0 ? (
          <div className="flex flex-col gap-1.5">
            <span className="text-xs text-muted-foreground">
              {dryRun ? "Snapshots it would remove" : "Removed snapshots"}
            </span>
            <ul className="flex flex-wrap gap-1.5">
              {removed.slice(0, 60).map((id) => (
                <li key={id} className="rounded bg-muted px-1.5 py-0.5">
                  <ShortId id={id} />
                </li>
              ))}
              {removed.length > 60 && (
                <li className="px-1.5 py-0.5 text-[13px] text-muted-foreground">
                  and {removed.length - 60} more
                </li>
              )}
            </ul>
          </div>
        ) : (
          <p className="text-[13px] text-muted-foreground">
            {chosen
              ? "None of the chosen snapshots was there any more, so nothing was removed."
              : "Every snapshot matched a rule, so nothing was removed."}
          </p>
        )}
      </div>
    </Panel>
  );
}

/** UnlockCard shows what removing a repository's locks did. */
export function UnlockCard({ out, job }: { out: ResticUnlockOutput; job: Job }) {
  const all =
    job.definition?.operation.case === "resticUnlock" && job.definition.operation.value.removeAll;
  return (
    <Panel title="Unlock result">
      <div className="flex flex-col gap-4">
        <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
          <Figure label="Removed" value={formatCount(out.removedLocks)} sub="locks" />
          <Figure label="Remaining" value={formatCount(out.remainingLocks)} sub="locks" />
        </div>
        <p className="text-[13px] leading-5 text-muted-foreground">
          {out.remainingLocks > 0
            ? all
              ? "Some locks remain: a restic run made them after the unlock had started."
              : "The locks that remain are not stale: a restic run that may still be going holds them, on another worker or outside Syncr. Remove all locks only when you know nothing uses the repository."
            : out.removedLocks > 0
              ? "The repository has no locks left: jobs can change it again."
              : "The repository had no stale locks."}
        </p>
      </div>
    </Panel>
  );
}

/** RepairIndexCard shows how a repository's index was rebuilt. */
export function RepairIndexCard({ out }: { out: ResticRepairIndexOutput }) {
  return (
    <Panel title="Index repair result">
      <div className="flex flex-col gap-4">
        <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
          <Figure
            label="Mode"
            value={out.readAllPacks ? "Read all packs" : "Standard"}
            sub={out.readAllPacks ? "every pack file read" : undefined}
          />
        </div>
        <p className="text-[13px] leading-5 text-muted-foreground">
          {out.readAllPacks
            ? "The index was rebuilt from every pack file."
            : "The index was rebuilt from the index files restic could read and the pack files they lacked or listed with another size."}{" "}
          Run a check to find out whether data is missing (a pack file that could not be read is
          left out), then prune again if a prune stopped.
        </p>
      </div>
    </Panel>
  );
}

/**
 * TagCard shows what tagging snapshots did: restic writes a changed
 * snapshot anew under a new ID, so each change pairs the old ID with the
 * new one, which opens in the snapshot browser.
 */
export function TagCard({ out, job }: { out: ResticTagOutput; job: Job }) {
  const repo = job.repository;
  const changes = out.changes;
  return (
    <Panel title="Tag result">
      <div className="flex flex-col gap-4">
        <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
          <Figure label="Changed" value={formatCount(out.changedSnapshots)} sub="snapshots" />
        </div>
        <p className="text-[13px] leading-5 text-muted-foreground">
          {out.changedSnapshots > 0
            ? "restic wrote each changed snapshot anew, under a new ID, and removed the old one."
            : "No snapshot changed: their tags were already like that."}
        </p>
        {changes.length > 0 && (
          <div className="flex flex-col gap-1.5">
            <span className="text-xs text-muted-foreground">New IDs</span>
            <ul className="flex flex-col gap-1" aria-label="New snapshot IDs">
              {changes.slice(0, 60).map((c) => (
                <li
                  key={c.oldSnapshotId + c.newSnapshotId}
                  className="flex flex-wrap items-center gap-2 text-[13px]"
                >
                  <span className="rounded bg-muted px-1.5 py-0.5 text-muted-foreground line-through">
                    <ShortId id={c.oldSnapshotId} />
                  </span>
                  <ArrowRight className="size-3.5 text-muted-foreground" aria-label="now" />
                  {repo && !repo.deleted ? (
                    <Link
                      to="/repositories/$repositoryId/snapshots/$snapshotId"
                      params={{ repositoryId: repo.id, snapshotId: c.newSnapshotId }}
                      className="rounded bg-muted px-1.5 py-0.5 font-mono text-[12.5px] font-medium text-primary hover:underline"
                      title={c.newSnapshotId}
                      aria-label={`Browse snapshot ${c.newSnapshotId.slice(0, 8)}`}
                    >
                      {c.newSnapshotId.slice(0, 8)}
                    </Link>
                  ) : (
                    <span className="rounded bg-muted px-1.5 py-0.5">
                      <ShortId id={c.newSnapshotId} />
                    </span>
                  )}
                </li>
              ))}
              {changes.length > 60 && (
                <li className="text-[13px] text-muted-foreground">
                  and {changes.length - 60} more
                </li>
              )}
            </ul>
          </div>
        )}
      </div>
    </Panel>
  );
}

/** SnapshotLink opens a snapshot (by its short ID) in a live repository's browser, or shows the ID. */
function SnapshotLink({
  repo,
  id,
  label,
  className,
}: {
  repo: JobRepositoryRef | undefined;
  id: string;
  label: string;
  className?: string;
}) {
  if (!repo || repo.deleted)
    return (
      <span className={cn("rounded bg-muted px-1.5 py-0.5", className)}>
        <ShortId id={id} />
      </span>
    );
  return (
    <Link
      to="/repositories/$repositoryId/snapshots/$snapshotId"
      params={{ repositoryId: repo.id, snapshotId: id }}
      className={cn(
        "rounded bg-muted px-1.5 py-0.5 font-mono text-[12.5px] font-medium text-primary hover:underline",
        className,
      )}
      title={`${id} in ${repo.name}`}
      aria-label={label}
    >
      {id.slice(0, 8)}
    </Link>
  );
}

/**
 * CopyCard shows what a copy of snapshots did: how many it copied into the
 * destination and how many it skipped (the destination already held a
 * copy), and each copy's source snapshot and new ID, both opening in the
 * snapshot browser of their repository (by their short IDs, which the
 * browser accepts). A copy that failed may still have saved some: they are
 * complete snapshots. It has no Skipped figure: restic decides each skip
 * as it reaches the snapshot, so the worker cannot tell which ones a
 * failed copy got to, and reports none.
 */
export function CopyCard({ out, job }: { out: ResticCopyOutput; job: Job }) {
  const src = job.sourceRepository;
  const dst = job.repository;
  const copied = Math.max(out.copiedCount, out.copied.length);
  const failed = job.status !== JobStatus.SUCCEEDED;
  const more = copied - Math.min(out.copied.length, 60);
  return (
    <Panel
      title="Copy result"
      actions={
        <>
          {dst && !dst.deleted && (
            <Link
              to="/repositories/$repositoryId"
              params={{ repositoryId: dst.id }}
              className="inline-flex items-center gap-1.5 text-[13px] font-medium text-primary hover:underline"
            >
              <Archive className="size-3.5" aria-hidden />
              Snapshots of {dst.name}
            </Link>
          )}
          <HelpLink page="restic" anchor="what-a-copy-shows" />
        </>
      }
    >
      <div className="flex flex-col gap-4">
        <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
          <Figure
            label="Copied"
            value={formatCount(copied)}
            sub={copied === 1 ? "snapshot" : "snapshots"}
          />
          {!failed && (
            <Figure
              label="Skipped"
              value={formatCount(out.skippedCount)}
              sub="already in the destination"
            />
          )}
        </div>
        <p className="text-[13px] leading-5 text-muted-foreground">
          {failed
            ? copied > 0
              ? `The copy stopped, after it had saved ${copied === 1 ? "this snapshot" : "these snapshots"} in ${dst?.name ?? "the destination"}: ${copied === 1 ? "it is" : "they are"} complete. Run it again to copy the rest.`
              : "The copy stopped before it saved a snapshot."
            : copied > 0
              ? `Each copy is a new snapshot of ${dst?.name ?? "the destination"}, with its own ID.`
              : out.skippedCount > 0
                ? "The destination already held a copy of every snapshot: nothing was copied."
                : "No snapshot was there to copy."}
        </p>
        {out.copied.length > 0 && (
          <div className="flex flex-col gap-1.5">
            <span className="text-xs text-muted-foreground">Copied snapshots</span>
            <ul className="flex flex-col gap-1" aria-label="Copied snapshots">
              {out.copied.slice(0, 60).map((c) => (
                <li
                  key={c.sourceSnapshotId + c.snapshotId}
                  className="flex flex-wrap items-center gap-2 text-[13px]"
                >
                  <SnapshotLink
                    repo={src}
                    id={c.sourceSnapshotId}
                    label={`Browse snapshot ${c.sourceSnapshotId.slice(0, 8)} in ${src?.name ?? "the source"}`}
                    className="text-muted-foreground"
                  />
                  <ArrowRight className="size-3.5 text-muted-foreground" aria-label="copied as" />
                  <SnapshotLink
                    repo={dst}
                    id={c.snapshotId}
                    label={`Browse snapshot ${c.snapshotId.slice(0, 8)} in ${dst?.name ?? "the destination"}`}
                  />
                </li>
              ))}
              {more > 0 && (
                <li className="text-[13px] text-muted-foreground">and {formatCount(more)} more</li>
              )}
            </ul>
          </div>
        )}
      </div>
    </Panel>
  );
}

/**
 * CheckCard shows what a check found. action is what to do about restic's
 * suggestion to repair the index (the job page's Repair index).
 */
export function CheckCard({ out, action }: { out: ResticCheckOutput; action?: React.ReactNode }) {
  const errors = toNumber(out.numErrors);
  const read =
    out.readDataPercent <= 0
      ? "Structure only"
      : out.readDataPercent >= 100
        ? "All data read"
        : `${out.readDataPercent}% of the data read`;
  return (
    <Panel title="Check result">
      <div className="flex flex-col gap-3">
        <div
          className={cn(
            "flex items-center gap-2 text-[15px] font-semibold",
            errors > 0 ? "text-danger" : "text-success",
          )}
        >
          {errors > 0 ? (
            <TriangleAlert className="size-4" aria-hidden />
          ) : (
            <CircleCheck className="size-4" aria-hidden />
          )}
          {errors > 0
            ? `${formatCount(errors)} ${errors === 1 ? "error" : "errors"} found`
            : "No errors found"}
        </div>
        <p className="text-[13px] text-muted-foreground">{read}.</p>
        {(out.suggestRepairIndex || out.suggestPrune) && (
          <ul className="flex list-disc flex-col gap-1 pl-5 text-[13px]">
            {out.suggestRepairIndex && <li>restic suggests repairing the index.</li>}
            {out.suggestPrune && <li>restic suggests running a prune.</li>}
          </ul>
        )}
        {out.suggestRepairIndex && action && <div>{action}</div>}
        {out.brokenPacks.length > 0 && (
          <div className="flex flex-col gap-1.5">
            <span className="text-xs text-muted-foreground">Damaged pack files</span>
            <ul className="flex flex-wrap gap-1.5">
              {out.brokenPacks.slice(0, 40).map((id) => (
                <li key={id} className="rounded bg-danger-soft px-1.5 py-0.5">
                  <ShortId id={id} />
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
    </Panel>
  );
}

/** RestoreCard shows what a restore wrote and what it left alone. */
export function RestoreCard({ out }: { out: ResticRestoreOutput }) {
  return (
    <Panel title="Restore result">
      <div className="flex flex-col gap-5">
        <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
          <Figure
            label="Restored"
            value={formatBytes(out.bytesRestored)}
            sub={`${formatCount(out.filesRestored)} files`}
          />
          <Figure
            label="Left as they were"
            value={formatCount(out.filesSkipped)}
            sub={`${formatBytes(out.bytesSkipped)} already there`}
          />
          <Figure
            label="In the selection"
            value={formatBytes(out.totalBytes)}
            sub={`${formatCount(out.totalFiles)} files`}
          />
        </div>
        <ShareBar
          label="Files"
          parts={[
            { label: "Restored", value: toNumber(out.filesRestored), className: "bg-success" },
            { label: "Skipped", value: toNumber(out.filesSkipped), className: "bg-neutral/50" },
          ]}
        />
      </div>
    </Panel>
  );
}

/** DeleteDataCard shows what deleting a repository's data removed. */
export function DeleteDataCard({ out }: { out: ResticDeleteDataOutput }) {
  return (
    <Panel title="Deletion result">
      {out.alreadyGone ? (
        <p className="text-[13px]">
          The repository's files were already gone, so there was nothing left to delete.
        </p>
      ) : (
        <div className="flex flex-col gap-4">
          <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
            <Figure label="Objects deleted" value={formatCount(out.deletedObjects)} />
            <Figure
              label="Parts removed"
              value={formatCount(out.removedParts.length)}
              sub={out.removedParts.join(", ") || undefined}
            />
          </div>
          <p className="text-[13px] text-muted-foreground">
            {out.directoryRemoved
              ? "The repository's folder was removed."
              : "The folder was kept: other files remain in it, or it is the remote's root."}
          </p>
        </div>
      )}
    </Panel>
  );
}

/** BisyncCard shows what a two-way sync did: a resync and why, and the files changed on both sides. */
export function BisyncCard({ out, job }: { out: RcloneBisyncOutput; job: Job }) {
  const b = bisyncOf(job.definition);
  const conflicts = toNumber(out.conflicts);
  const more = conflicts - out.conflictPaths.length;
  const resync = out.resyncReason !== BisyncResyncReason.UNSPECIFIED;
  const keep = resyncModeLabel(b?.options?.resyncMode);
  return (
    <Panel title="Two-way sync result">
      <div className="flex flex-col gap-5">
        <div className="grid grid-cols-2 gap-4 md:grid-cols-4">
          <Figure
            label="Run"
            value={resync ? "Resync" : "Normal"}
            sub={
              out.resyncReason === BisyncResyncReason.FIRST_RUN
                ? "first run on this worker"
                : out.resyncReason === BisyncResyncReason.REQUESTED
                  ? "asked for"
                  : "changes spread both ways"
            }
          />
          <Figure
            label="Conflicts"
            value={formatCount(conflicts)}
            sub={conflicts > 0 ? "changed on both sides" : "none"}
          />
          {out.dryRun && <Figure label="Changes" value="None" sub="dry run" />}
        </div>
        {resync && (
          <p className="text-[13px] leading-5">
            {out.resyncReason === BisyncResyncReason.FIRST_RUN
              ? "This worker had no state for the pair yet, so the run was a resync."
              : "This run was a resync, as asked."}{" "}
            {out.dryRun
              ? `As a dry run, it only found what a resync would do: merge both folders, each getting the files it lacks, deleting nothing, and keeping ${keep} where a file differs.`
              : `It merged both folders: each got the files it lacked, nothing was deleted, and where a file differed ${keep} was kept.`}
          </p>
        )}
        {out.dryRun && (
          <p className="text-[13px] leading-5 text-muted-foreground">
            A dry run: nothing was changed and the pair's state was kept as it was. The conflicts
            are the ones it found.
          </p>
        )}
        {conflicts > 0 && (
          <div className="flex flex-col gap-1.5">
            <span className="text-xs text-muted-foreground">
              Changed on both sides: {conflictsSummary(b)}
            </span>
            <ul className="flex flex-col gap-1" aria-label="Conflicts">
              {out.conflictPaths.map((p) => (
                <li
                  key={p}
                  className="w-fit max-w-full rounded bg-warning-soft px-1.5 py-0.5 font-mono text-[12.5px] break-all"
                >
                  {p}
                </li>
              ))}
              {more > 0 && (
                <li className="px-1.5 py-0.5 text-[13px] text-muted-foreground">
                  and {formatCount(more)} more
                </li>
              )}
            </ul>
          </div>
        )}
      </div>
    </Panel>
  );
}

/**
 * covered are the outputs whose card already shows each of the
 * controller's summary lines: a two-way sync's (resync, conflicts, dry
 * run) and the maintenance kinds'. They have no Summary.
 */
const covered = new Set<string | undefined>([
  "rcloneBisync",
  "resticUnlock",
  "resticRepairIndex",
  "resticForgetSnapshots",
  "resticTag",
  "resticCopy",
]);

/**
 * JobOutputCards renders what a finished job reported: the card of its
 * kind, then the controller's summary lines for any kind whose card does
 * not show them (covered). checkAction is offered on a check's card when
 * restic suggests repairing the index.
 */
export function JobOutputCards({ job, checkAction }: { job: Job; checkAction?: React.ReactNode }) {
  const out = job.output?.output;
  const summary = job.details.length > 0 && !covered.has(out?.case);
  const op = job.definition?.operation;
  const dryRun =
    (op?.case === "resticForget" || op?.case === "resticForgetSnapshots") && op.value.dryRun;
  return (
    <>
      {out?.case === "rcloneBisync" && <BisyncCard out={out.value} job={job} />}
      {out?.case === "resticBackup" && <BackupSummaryCard out={out.value} job={job} />}
      {out?.case === "resticForget" && <RetentionCard out={out.value} dryRun={dryRun} />}
      {out?.case === "resticForgetSnapshots" && (
        <RetentionCard out={out.value} dryRun={dryRun} chosen />
      )}
      {out?.case === "resticCheck" && <CheckCard out={out.value} action={checkAction} />}
      {out?.case === "resticRestore" && <RestoreCard out={out.value} />}
      {out?.case === "resticDeleteData" && <DeleteDataCard out={out.value} />}
      {out?.case === "resticUnlock" && <UnlockCard out={out.value} job={job} />}
      {out?.case === "resticRepairIndex" && <RepairIndexCard out={out.value} />}
      {out?.case === "resticTag" && <TagCard out={out.value} job={job} />}
      {out?.case === "resticCopy" && <CopyCard out={out.value} job={job} />}
      {summary && (
        <Panel title="Summary">
          <KeyValueList items={job.details.map((d) => ({ label: d.label, value: d.value }))} />
        </Panel>
      )}
    </>
  );
}

/**
 * PhaseChip shows the live phase of a backup of a remote: "Mirroring…"
 * (step 1 of 2) or "Backing up…" (step 2 of 2, or the one step of a mount).
 */
export function PhaseChip({ phase, steps }: { phase: string; steps: number }) {
  const label = phaseLabel(phase);
  if (!label) return null;
  const step = phase === PHASE_MIRROR ? 1 : steps;
  return (
    <span
      role="status"
      className="inline-flex items-center gap-2 rounded-full bg-live-soft px-2.5 py-1 text-[13px] font-medium text-live"
    >
      <span
        className="size-1.5 animate-pulse rounded-full bg-current motion-reduce:animate-none"
        aria-hidden
      />
      {label}
      {steps > 1 && (
        <span className="text-xs font-normal">
          step {step} of {steps}
        </span>
      )}
    </span>
  );
}

/**
 * ResticBand says what a restic job does, where a transfer shows its two
 * ends. phase is the live phase of a backup of a remote, shown while it runs.
 */
export function ResticBand({ job, worker, phase }: { job: Job; worker?: string; phase?: string }) {
  const summary = resticSummary(job.definition, job.repository, job.remotes, job.sourceRepository);
  const src = remoteSourceOf(job.definition);
  const repo = job.repository;
  const from = job.sourceRepository;
  if (!summary) return null;
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border bg-card px-4 py-3.5">
      <div className="min-w-0">
        <div className="text-xs text-muted-foreground">
          {worker ? `On ${worker}` : "On a removed worker"}
        </div>
        <div className="mt-1 font-semibold break-words">{job.title || summary.title}</div>
        {summary.detail && (
          <div className="mt-0.5 text-[13px] text-muted-foreground">{summary.detail}</div>
        )}
      </div>
      {phase && src && (
        <PhaseChip phase={phase} steps={src.method === ResticRemoteSourceMethod.MOUNT ? 1 : 2} />
      )}
      {from ? (
        <span className="inline-flex flex-wrap items-center gap-2">
          <RepositoryLink repo={from} />
          <ArrowRight className="size-3.5 text-muted-foreground" aria-label="to" />
          {repo && <RepositoryLink repo={repo} />}
        </span>
      ) : (
        repo && <RepositoryLink repo={repo} />
      )}
    </div>
  );
}

/** RepositoryLink opens a job's repository, or names it once it is removed. */
export function RepositoryLink({ repo }: { repo: JobRepositoryRef }) {
  if (repo.deleted)
    return (
      <span className="text-[13px] text-muted-foreground">
        {repo.name} <span className="text-xs">(repository removed)</span>
      </span>
    );
  return (
    <Link
      to="/repositories/$repositoryId"
      params={{ repositoryId: repo.id }}
      className="inline-flex items-center gap-1.5 text-[13px] font-medium text-primary hover:underline"
    >
      <Archive className="size-3.5" aria-hidden />
      {repo.name}
    </Link>
  );
}
