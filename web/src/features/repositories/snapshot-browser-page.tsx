import { Code } from "@connectrpc/connect";
import { useMutation, useQuery } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  ArchiveRestore,
  Eraser,
  FolderDown,
  GitCompareArrows,
  Layers,
  ListChecks,
  MoreHorizontal,
  Search,
  Tags,
  Undo2,
} from "lucide-react";
import { useEffect, useRef, useState } from "react";

import { ErrorState } from "@/components/app/error-state";
import { FileBrowser } from "@/components/app/file-browser/file-browser";
import { copyPathItem } from "@/components/app/file-browser/helpers";
import type { RowMenuItem } from "@/components/app/file-table";
import { useBrowserSelection } from "@/components/app/file-browser/use-selection";
import { KeyValueList } from "@/components/app/key-value-list";
import { PageHeader } from "@/components/app/page-header";
import { HelpLink } from "@/features/docs/doc-link";
import { Panel } from "@/components/app/panel";
import { RelativeTime } from "@/components/app/relative-time";
import { ShortId } from "@/components/app/short-id";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Skeleton } from "@/components/ui/skeleton";
import { WorkerAdminService } from "@/gen/syncr/v1/api_pb";
import { ProbeEntryType, type ProbeEntry, type ResticSnapshot } from "@/gen/syncr/v1/link_pb";
import { RemoteService } from "@/gen/syncr/v1/remotes_pb";
import { ResticService } from "@/gen/syncr/v1/restic_pb";
import { useBackendMap, useBackends } from "@/hooks/use-backends";
import { useFolderMeasure } from "@/hooks/use-folder-measure";
import { sourceKey, type PathSource } from "@/hooks/use-path-listing";
import { hasCode } from "@/lib/errors";
import { formatBytes, formatCount, formatDateTime, formatDuration, tsDate } from "@/lib/format";
import { invalidateService } from "@/lib/invalidate";
import { normalizePath } from "@/lib/paths";
import { isWindowsTree } from "@/lib/restic-paths";

import { DeletingBadge } from "./repositories-page";
import { FileVersionsSheet } from "./file-versions-sheet";
import { isLocalRepository, type RestoreWhat } from "./model";
import { RestoreSheet, type RestoreSheetProps } from "./restore-sheet";
import { ForgetSnapshotsDialog, TagSnapshotsDialog } from "./snapshot-dialogs";
import { runScan } from "./scan-run";
import { olderFirst } from "./scans";
import type { SnapshotSearch } from "./search";
import { RemoteBadge } from "./remote-badge";
import { findSnapshot } from "./snapshot-groups";
import { SnapshotMenu } from "./snapshot-menu";
import { isRemoteSnapshot, REMOTE_RESTORE_HINT, remoteNames, userTags } from "./snapshot-origin";
import { SnapshotSwitcher } from "./snapshot-switcher";

/**
 * SnapshotBrowserPage walks one snapshot's files, a folder at a time, and
 * starts restores: of ticked items, of the open folder, or of everything,
 * and of items back to their original location (each row's menu and the
 * selection). The switcher moves to another snapshot and keeps the open
 * folder. A snapshot of a remote is named after its remote, and is never
 * restored to an original location: it has none on any worker, and
 * neither is one missing from the repository's list, which may be such a
 * snapshot (the list is then refreshed once). The snapshot's menu edits
 * its tags or forgets it.
 */
export function SnapshotBrowserPage({
  repositoryId,
  snapshotId,
  path: searchPath,
  worker,
}: {
  repositoryId: string;
  snapshotId: string;
} & SnapshotSearch) {
  const navigate = useNavigate();
  const path = normalizePath(searchPath ?? "/", "snapshot");
  const repoQ = useQuery(ResticService.method.getRepository, { repositoryId });
  const snaps = useQuery(ResticService.method.listSnapshots, {
    repositoryId,
    refresh: false,
    workerId: "",
  });
  const workers = useQuery(WorkerAdminService.method.listWorkers, {});
  const remotes = useQuery(RemoteService.method.listRemotes, {});
  const source: PathSource = { kind: "snapshot", repositoryId, snapshotId, workerId: worker };
  const [selection, setSelection] = useBrowserSelection(sourceKey(source));
  // A restore takes from this snapshot, or from another one a version is in.
  const [restoring, setRestoring] = useState<
    { what: RestoreWhat; from?: RestoreSheetProps["snapshot"] } | undefined
  >();
  const setRestore = (what: RestoreWhat | undefined) => setRestoring(what ? { what } : undefined);
  const [versionsOf, setVersionsOf] = useState<ProbeEntry | undefined>();
  const [changing, setChanging] = useState<"tags" | "forget" | undefined>();
  // Whether a worker's disk holds the repository decides if listing and
  // measuring wait for a chosen worker: nothing runs before it is known.
  const backendsQ = useBackends();
  const backends = useBackendMap();
  const local = isLocalRepository(repoQ.data?.repository, backends);
  const waiting = (!backendsQ.data || local) && !worker;
  const measure = useFolderMeasure(source, path, { enabled: !!repoQ.data && !waiting });

  // A snapshot the cached list lacks (made since, say) is looked for once:
  // a worker lists the repository again.
  const queryClient = useQueryClient();
  const { mutateAsync: listAgain, ...refresh } = useMutation(ResticService.method.listSnapshots);
  const lookedFor = useRef<string | undefined>(undefined);
  const snapshot = findSnapshot(snaps.data?.snapshots ?? [], snapshotId);
  const missing = !!snaps.data && !snaps.isFetching && !snapshot;
  const canList = !!repoQ.data?.repository && !repoQ.data.repository.deleting && !waiting;
  useEffect(() => {
    if (!missing || !canList || lookedFor.current === snapshotId) return;
    lookedFor.current = snapshotId;
    listAgain({ repositoryId, refresh: true, workerId: worker ?? "" }).then(
      () => invalidateService(queryClient, ResticService),
      () => {
        // The panel says that the snapshot is not in the list.
      },
    );
  }, [missing, canList, snapshotId, repositoryId, worker, listAgain, queryClient]);

  // A failed refetch must not take away what is on screen or typed, unless
  // the repository is gone.
  if (repoQ.error && (!repoQ.data || hasCode(repoQ.error, Code.NotFound)))
    return <ErrorState error={repoQ.error} onRetry={() => void repoQ.refetch()} />;
  if (backendsQ.error && !backendsQ.data)
    return <ErrorState error={backendsQ.error} onRetry={() => void backendsQ.refetch()} />;
  const repo = repoQ.data?.repository;
  if (!repo || !backendsQ.data) {
    return (
      <div className="flex flex-col gap-4">
        <Skeleton className="h-8 w-72" />
        <Skeleton className="h-96 w-full" />
      </div>
    );
  }
  const names = remoteNames(remotes.data?.remotes ?? []);
  // A snapshot of a remote has no original location to restore to, and one
  // that is not in the list may be of a remote.
  const fromRemote = isRemoteSnapshot(snapshot);
  const inPlace = !!snapshot && !fromRemote;
  // Until the list on screen is the one a worker made for this page; then
  // that lacks the snapshot too.
  const looking =
    refresh.isPending || (snaps.isFetching && snaps.dataUpdatedAt < refresh.submittedAt);
  const gone = refresh.isSuccess && !refresh.data.refreshError;
  const sum = snapshot?.summary;
  const windows = isWindowsTree(snapshot?.paths ?? []);
  const open = (id: string, to: string, via = worker) =>
    void navigate({
      to: "/repositories/$repositoryId/snapshots/$snapshotId",
      params: { repositoryId, snapshotId: id },
      search: { path: to === "/" ? undefined : to, worker: via },
    });
  const go = (to: string) => open(snapshotId, to);
  const duration =
    sum?.backupStart && sum.backupEnd
      ? (tsDate(sum.backupEnd)!.getTime() - tsDate(sum.backupStart)!.getTime()) / 1000
      : undefined;
  const locked = repo.deleting;
  // Each row's menu: restore it, put it back where it was, a file's
  // versions in every snapshot, copy its path.
  const rowMenu = (e: ProbeEntry): RowMenuItem[] => [
    {
      label: "Restore…",
      icon: ArchiveRestore,
      disabled: locked,
      onSelect: () => setRestore({ mode: "items", paths: [e.path] }),
    },
    ...(inPlace
      ? [
          {
            label: "Restore to original location…",
            icon: Undo2,
            disabled: locked,
            onSelect: () => setRestore({ mode: "original", paths: [e.path] }),
          },
        ]
      : []),
    // Versions of files and links only: a folder's mean little, and its
    // whole subtree would use up the search's matches.
    ...(e.type === ProbeEntryType.DIR
      ? [{ ...copyPathItem(e), separated: true }]
      : [
          {
            label: "Show versions",
            icon: Layers,
            separated: true,
            onSelect: () => setVersionsOf(e),
          },
          copyPathItem(e),
        ]),
  ];
  const list = snaps.data?.snapshots ?? [];
  // "Compare with…": the older of the two is "from"; the open folder stays.
  const compareWith = (other: ResticSnapshot) => {
    const { from, to } = olderFirst(other, snapshot ?? other);
    void navigate({
      to: "/repositories/$repositoryId/compare",
      params: { repositoryId },
      search: { from: from.id, to: to.id, path: path === "/" ? undefined : path, worker },
      state: runScan,
    });
  };

  return (
    <>
      <PageHeader
        back={{ to: "/repositories", label: "Repositories" }}
        title={
          <span className="flex flex-wrap items-center gap-3">
            Snapshot {snapshotId.slice(0, 8)}
            {locked && <DeletingBadge />}
          </span>
        }
        meta={
          <span className="text-[13px] text-muted-foreground">
            <button
              type="button"
              className="font-medium text-primary hover:underline"
              onClick={() =>
                void navigate({ to: "/repositories/$repositoryId", params: { repositoryId } })
              }
            >
              {repo.name}
            </button>
            {snapshot?.time && (
              <>
                , taken <RelativeTime date={tsDate(snapshot.time)} />
              </>
            )}
            {snapshot && fromRemote && (
              <>
                {" "}
                <RemoteBadge snapshot={snapshot} names={names} className="align-middle" />
              </>
            )}
          </span>
        }
        actions={
          <>
            <HelpLink page="restic" anchor="browsing-a-snapshot" />
            <SnapshotSwitcher
              snapshots={snaps.data?.snapshots ?? []}
              current={snapshot}
              onSwitch={(id) => open(id, path)}
            />
            <SnapshotMenu
              snapshots={list}
              value=""
              onChange={(id) => {
                const other = list.find((s) => s.id === id);
                if (other) compareWith(other);
              }}
              label="Compare with"
              near={snapshot}
              exclude={snapshot?.id}
              disabled={!snapshot}
              trigger={
                <>
                  <GitCompareArrows aria-hidden />
                  Compare with…
                </>
              }
            />
            <Button variant="outline" asChild>
              <Link
                to="/repositories/$repositoryId/search"
                params={{ repositoryId }}
                search={{ worker }}
              >
                <Search aria-hidden />
                Search
              </Link>
            </Button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="outline" size="icon" aria-label="Snapshot actions">
                  <MoreHorizontal aria-hidden />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem
                  disabled={locked || !snapshot}
                  onSelect={() => setChanging("tags")}
                >
                  <Tags aria-hidden />
                  Edit tags…
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                <DropdownMenuItem
                  variant="destructive"
                  disabled={locked || !snapshot}
                  onSelect={() => setChanging("forget")}
                >
                  <Eraser aria-hidden />
                  Forget snapshot…
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
            <Button disabled={locked} onClick={() => setRestore({ mode: "snapshot" })}>
              <ArchiveRestore aria-hidden />
              Restore whole snapshot
            </Button>
          </>
        }
      />
      <div className="grid items-start gap-6 lg:grid-cols-[19rem_minmax(0,1fr)]">
        <Panel title="Snapshot">
          {snaps.isPending ? (
            <Skeleton className="h-40 w-full" />
          ) : (
            <KeyValueList
              className="sm:grid-cols-[6.5rem_1fr]"
              items={[
                { label: "ID", value: <ShortId id={snapshot?.id ?? snapshotId} copy /> },
                {
                  label: "Time",
                  value: snapshot?.time ? formatDateTime(tsDate(snapshot.time)) : "–",
                },
                { label: "Host", value: snapshot?.host || "–" },
                { label: "User", value: snapshot?.username || "–" },
                {
                  label: fromRemote ? "Source" : "Paths",
                  value:
                    snapshot && fromRemote ? (
                      <RemoteBadge snapshot={snapshot} names={names} />
                    ) : snapshot?.paths.length ? (
                      <span className="flex flex-col gap-0.5">
                        {snapshot.paths.map((p) => (
                          <span key={p} className="break-all">
                            {p}
                          </span>
                        ))}
                      </span>
                    ) : (
                      "–"
                    ),
                  mono: !fromRemote,
                },
                { label: "Tags", value: (snapshot ? userTags(snapshot) : []).join(", ") || "–" },
                ...(sum
                  ? [
                      { label: "Files", value: formatCount(sum.totalFilesProcessed) },
                      { label: "Size", value: formatBytes(sum.totalBytesProcessed) },
                      { label: "Data added", value: formatBytes(sum.dataAddedPackedBytes) },
                      {
                        label: "Duration",
                        value: duration === undefined ? "–" : formatDuration(duration),
                      },
                    ]
                  : []),
              ]}
            />
          )}
          {fromRemote && (
            <p className="mt-3 text-xs leading-5 text-muted-foreground">{REMOTE_RESTORE_HINT}.</p>
          )}
          {!snaps.isPending && !snapshot && (
            <p className="mt-3 text-xs leading-5 text-muted-foreground">
              {looking
                ? "This snapshot is not in the last listing. Listing the repository's snapshots again…"
                : gone
                  ? "This snapshot is not in the repository's list: it may have been forgotten, or be older than the snapshots listed."
                  : "This snapshot is not in the last listing. Refresh the snapshots on the repository's page to see its details."}
            </p>
          )}
        </Panel>

        <FileBrowser
          className="min-w-0"
          source={source}
          path={path}
          onNavigate={go}
          selection={selection}
          onSelectionChange={setSelection}
          rootLabel="Snapshot"
          driveRoot={windows}
          rowMenu={rowMenu}
          measure={measure}
          selectionActions={(ctx) =>
            inPlace ? (
              <Button
                size="sm"
                variant="outline"
                disabled={locked}
                onClick={() =>
                  setRestore({ mode: "original", paths: ctx.items.map((i) => i.path) })
                }
              >
                <Undo2 aria-hidden />
                Restore to original location…
              </Button>
            ) : (
              <Button
                size="sm"
                variant="outline"
                disabled={locked}
                onClick={() => setRestore({ mode: "items", paths: ctx.items.map((i) => i.path) })}
              >
                <ListChecks aria-hidden />
                Restore…
              </Button>
            )
          }
          workerChoice={{
            workers: workers.data?.workers ?? [],
            op: "restic_ls",
            required: local,
            onChange: (id) => open(snapshotId, path, id || undefined),
          }}
          waitingForWorker={
            local && !worker
              ? "This repository is on a worker's disk: choose that worker above to list the snapshot."
              : undefined
          }
          toolbarActions={(ctx) => (
            <>
              <Button
                variant="outline"
                size="sm"
                disabled={locked || selection.size === 0}
                onClick={() => setRestore({ mode: "items", paths: ctx.items.map((i) => i.path) })}
              >
                <ListChecks aria-hidden />
                Restore selected ({selection.size})
              </Button>
              <Button
                variant="outline"
                size="sm"
                disabled={locked || path === "/"}
                onClick={() => setRestore({ mode: "folder", folder: path })}
              >
                <FolderDown aria-hidden />
                Restore this folder…
              </Button>
            </>
          )}
        />
      </div>

      <FileVersionsSheet
        entry={versionsOf}
        onClose={() => setVersionsOf(undefined)}
        repositoryId={repositoryId}
        snapshots={list}
        workerId={worker}
        locked={locked}
        onOpen={(id, folder) => {
          setVersionsOf(undefined);
          open(id, folder);
        }}
        onRestore={(id, p) => {
          setVersionsOf(undefined);
          setRestoring({
            what: { mode: "items", paths: [p] },
            from: list.find((s) => s.id === id) ?? { id },
          });
        }}
      />
      {snapshot && (
        <>
          <TagSnapshotsDialog
            open={changing === "tags"}
            onOpenChange={(o) => !o && setChanging(undefined)}
            repository={repo}
            workers={workers.data?.workers ?? []}
            preferredWorker={worker}
            host={snapshot.host}
            snapshots={[snapshot]}
            names={names}
          />
          <ForgetSnapshotsDialog
            open={changing === "forget"}
            onOpenChange={(o) => !o && setChanging(undefined)}
            repository={repo}
            workers={workers.data?.workers ?? []}
            preferredWorker={worker}
            host={snapshot.host}
            snapshots={[snapshot]}
            names={names}
          />
        </>
      )}
      {restoring && (
        <RestoreSheet
          open
          onOpenChange={(o) => !o && setRestore(undefined)}
          repository={repo}
          snapshot={restoring.from ?? snapshot ?? { id: snapshotId }}
          what={restoring.what}
          workers={workers.data?.workers ?? []}
        />
      )}
    </>
  );
}
