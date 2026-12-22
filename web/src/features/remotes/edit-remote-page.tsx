import { useMutation, useQuery } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { FolderSearch, Trash2 } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";

import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { fixedSecretFields, RemoteForm } from "@/components/app/descriptor-form";
import { ErrorState } from "@/components/app/error-state";
import { PageHeader } from "@/components/app/page-header";
import { Panel } from "@/components/app/panel";
import { RelativeTime } from "@/components/app/relative-time";
import { TestRemoteButton } from "@/components/app/test-remote-button";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { WorkerAdminService } from "@/gen/syncr/v1/api_pb";
import { RemoteService, type Backend, type Remote } from "@/gen/syncr/v1/remotes_pb";
import { ResticService } from "@/gen/syncr/v1/restic_pb";
import { ScheduleService } from "@/gen/syncr/v1/schedules_pb";
import { useBackendMap } from "@/hooks/use-backends";
import { tsDate } from "@/lib/format";
import { invalidateService } from "@/lib/invalidate";
import { HelpLink } from "@/features/docs/doc-link";

import { BackendIcon } from "./backend-icon";
import { HOST_KEYS_FIELD, HostKeysField } from "./host-keys";
import { remoteHelp } from "./remote-type-help";

/** EditRemotePage edits a remote and offers to delete it. */
export function EditRemotePage({ remoteId }: { remoteId: string }) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const backends = useBackendMap();
  const q = useQuery(RemoteService.method.getRemote, { remoteId });
  const remotes = useQuery(RemoteService.method.listRemotes, {});
  const usedBy = useQuery(ScheduleService.method.listSchedules, { remoteId });
  const repos = useQuery(ResticService.method.listRepositories, { remoteId });
  const workers = useQuery(WorkerAdminService.method.listWorkers, {});
  const update = useMutation(RemoteService.method.updateRemote);
  const del = useMutation(RemoteService.method.deleteRemote);
  const [deleting, setDeleting] = useState(false);

  // A failed refetch keeps the form: what was typed would be lost.
  if (q.error && !q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const remote = q.data?.remote;
  const backend = remote ? backends.get(remote.backendType) : undefined;
  if (!remote || !backend) {
    return (
      <div className="flex flex-col gap-4">
        <Skeleton className="h-8 w-72" />
        <Skeleton className="h-96 w-full max-w-4xl" />
      </div>
    );
  }
  const schedules = usedBy.data?.schedules ?? [];
  const repositories = repos.data?.repositories ?? [];
  // used_by_unions and wrapped_by hold IDs; show the remotes' names.
  const nameOf = (id: string) => remotes.data?.remotes.find((r) => r.id === id)?.name ?? id;
  const unionNames = remote.usedByUnions.map(nameOf);
  const wrapperNames = remote.wrappedBy.map(nameOf);
  // Every reason the controller refuses the delete, so all of them can be dealt with.
  // Each names its own subject: several of them show together.
  const blockers = [
    repositories.length &&
      `${repositories.map((x) => x.name).join(", ")} ${repositories.length === 1 ? "is a repository" : "are repositories"} on this remote. Forget or delete ${repositories.length === 1 ? "it" : "them"} first: a remote that holds repositories cannot be deleted.`,
    wrapperNames.length &&
      `${wrapperNames.join(", ")} ${wrapperNames.length === 1 ? "stores its" : "store their"} data in this remote. Delete ${wrapperNames.length === 1 ? "that remote" : "those remotes"} first: a remote that holds another remote's data cannot be deleted.`,
    unionNames.length &&
      `This remote is a member of ${unionNames.join(", ")}. Remove it from ${unionNames.length === 1 ? "that union" : "those unions"} first.`,
  ].filter((b): b is string => !!b);
  const notes = [
    schedules.length
      ? `${schedules.map((x) => x.name).join(", ")} ${schedules.length === 1 ? "uses" : "use"} it, and will be paused at ${schedules.length === 1 ? "its" : "their"} next run. Its saved credentials are erased; past jobs keep its name.`
      : "Its saved credentials are erased. Past jobs keep its name; queued jobs that use it will fail.",
    secretLossNote(backend, remote, nameOf),
  ].filter((n): n is string => !!n);

  return (
    <>
      <PageHeader
        back={{ to: "/remotes", label: "Remotes" }}
        title={
          <span className="flex items-center gap-3">
            <BackendIcon id={backend.id} className="size-9" />
            {remote.name}
          </span>
        }
        meta={
          <span className="text-[13px] text-muted-foreground">
            {backend.label}, updated <RelativeTime date={tsDate(remote.updatedAt)} />
          </span>
        }
        actions={
          <>
            <HelpLink {...remoteHelp(backend.id)} />
            <Button variant="outline" asChild>
              <Link to="/remotes/$remoteId/files" params={{ remoteId: remote.id }}>
                <FolderSearch aria-hidden />
                Browse
              </Link>
            </Button>
          </>
        }
      />
      <Panel className="max-w-4xl">
        <RemoteForm
          key={String(remote.version)}
          backend={backend}
          remote={remote}
          remotes={remotes.data?.remotes ?? []}
          backends={backends}
          onCancel={() => void navigate({ to: "/remotes" })}
          onSubmit={async (input) => {
            await update.mutateAsync({ remoteId: remote.id, version: remote.version, input });
            await invalidateService(queryClient, RemoteService);
            toast.success(`Saved ${input.name ?? remote.name}`);
          }}
          renderField={(f, idPrefix) =>
            f.name === HOST_KEYS_FIELD ? (
              <HostKeysField field={f} idPrefix={idPrefix} workers={workers.data?.workers ?? []} />
            ) : undefined
          }
          extra={(input) => (
            <TestRemoteButton
              remoteId={remote.id}
              input={input}
              workers={workers.data?.workers ?? []}
              needsWorker={!!backend.capabilities?.local}
            />
          )}
          footer={
            <Button
              type="button"
              variant="ghost"
              className="text-danger hover:text-danger"
              onClick={() => setDeleting(true)}
            >
              <Trash2 aria-hidden />
              Delete remote
            </Button>
          }
        />
      </Panel>
      <ConfirmDialog
        open={deleting}
        onOpenChange={setDeleting}
        destructive
        title={`Delete ${remote.name}?`}
        description={(blockers.length ? blockers : notes).map((b, i) => (
          // The description is a paragraph: one line per reason or note, without nesting blocks in it.
          <span key={b} className={i > 0 ? "mt-2 block" : "block"}>
            {b}
          </span>
        ))}
        confirmLabel="Delete remote"
        // The controller refuses while repositories, unions or wrapper remotes use the remote.
        confirmDisabled={repos.isPending || blockers.length > 0}
        onConfirm={async () => {
          await del.mutateAsync({ remoteId: remote.id });
          await invalidateService(queryClient, RemoteService);
          toast.success(`Deleted ${remote.name}`);
          await navigate({ to: "/remotes" });
        }}
      />
    </>
  );
}

/**
 * secretLossNote warns, for a remote whose type has fixed secrets (such as
 * an encrypted remote's password), that deleting it erases the only copy
 * Syncr keeps of the ones that are set, while the files it stored stay,
 * unreadable without them. Undefined for other remotes.
 */
function secretLossNote(
  backend: Backend,
  remote: Remote,
  nameOf: (id: string) => string,
): string | undefined {
  const lost = fixedSecretFields(backend).filter((f) => remote.secretsSet.includes(f.name));
  if (!lost.length) return undefined;
  const what = lost.map((f) => (f.label || f.name).toLowerCase()).join(" and ");
  const one = lost.length === 1;
  const w = remote.wrapped;
  const where = w?.remoteId ? ` in ${nameOf(w.remoteId)}${w.path ? ` / ${w.path}` : ""}` : "";
  return `Its ${what} ${one ? "is" : "are"} erased too, and Syncr keeps no other copy. The files it stores${where} are not deleted, but without ${one ? "it" : "them"} nobody can read them.`;
}
