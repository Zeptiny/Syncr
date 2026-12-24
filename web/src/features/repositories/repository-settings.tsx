import { Code } from "@connectrpc/connect";
import { useMutation } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { Trash2 } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";

import { FieldShell } from "@/components/app/descriptor-form";
import { Panel } from "@/components/app/panel";
import { WorkerPicker } from "@/components/app/worker-picker";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import type { Worker } from "@/gen/syncr/v1/api_pb";
import { ResticService, type Repository } from "@/gen/syncr/v1/restic_pb";
import { errorMessage, fieldViolations, hasCode } from "@/lib/errors";
import { invalidateService } from "@/lib/invalidate";

import { useLocalRepository } from "./use-local-repository";

type Errors = Partial<Record<"name" | "description" | "password" | "worker" | "form", string>>;

function serverErrors(err: unknown): Errors {
  const e: Errors = {};
  const rest: string[] = [];
  for (const v of fieldViolations(err)) {
    const m = v.message.charAt(0).toUpperCase() + v.message.slice(1);
    if (v.field === "name" || v.field === "description" || v.field === "password") e[v.field] = m;
    else if (v.field === "worker_id") e.worker = m;
    else rest.push(`${v.field}: ${v.message}`);
  }
  if (rest.length) e.form = rest.join(" ");
  else if (!Object.keys(e).length) {
    const message = errorMessage(err);
    if (/with this name already exists/i.test(message)) e.name = message;
    else e.form = message;
  }
  return e;
}

/** Typed is what someone typed into a field, and what was stored when they began. */
interface Typed {
  text: string;
  from: string;
}

/** after is what is still typed in a field once saved was saved from it. */
function after(typed: Typed | undefined, saved: string): Typed | undefined {
  return typed && typed.text !== saved ? { text: typed.text, from: saved.trim() } : undefined;
}

/**
 * changedElsewhere says that a field someone is typing in was changed
 * elsewhere since they began, and to what: saving would replace it.
 */
function changedElsewhere(
  what: string,
  typed: Typed | undefined,
  stored: string,
): string | undefined {
  if (!typed || typed.from === stored || typed.text.trim() === stored) return undefined;
  return `The ${what} was changed elsewhere to ${stored ? `“${stored}”` : "nothing"}.`;
}

/**
 * RepositorySettings renames a repository, replaces its stored password
 * and offers to delete it. The stored password is never shown: the field
 * starts empty and only a new value is sent. The two forms are saved apart,
 * and what is typed in one stays while the other, or anyone else, changes
 * the repository; fields nobody typed in follow it. When the stored text of
 * a field that was typed in changes, a notice says so before it is replaced.
 */
export function RepositorySettings({
  repository: repo,
  workers,
  onDelete,
}: {
  repository: Repository;
  workers: Worker[];
  onDelete: () => void;
}) {
  const queryClient = useQueryClient();
  const update = useMutation(ResticService.method.updateRepository);
  const [typed, setTyped] = useState<{ name?: Typed; description?: Typed }>({});
  const name = typed.name?.text ?? repo.name;
  const description = typed.description?.text ?? repo.description;
  const type = (field: "name" | "description", text: string) =>
    setTyped((t) => ({ ...t, [field]: { text, from: t[field]?.from ?? repo[field] } }));
  const replaces = [
    changedElsewhere("name", typed.name, repo.name),
    changedElsewhere("description", typed.description, repo.description),
  ].filter((x) => x !== undefined);
  const [password, setPassword] = useState("");
  const [workerId, setWorkerId] = useState("");
  const [errors, setErrors] = useState<Errors>({});
  const [saving, setSaving] = useState<"details" | "password" | undefined>();
  const locked = repo.deleting;
  const local = useLocalRepository(repo);

  const save = async (what: "details" | "password") => {
    const localErrors: Errors = {};
    if (what === "details" && !name.trim()) localErrors.name = "Give the repository a name.";
    if (what === "password" && !password) localErrors.password = "Enter the repository's password.";
    if (what === "password" && local && !workerId)
      localErrors.worker = "Choose the worker whose disk holds this repository.";
    setErrors(localErrors);
    if (Object.keys(localErrors).length) return;
    setSaving(what);
    try {
      await update.mutateAsync({
        repositoryId: repo.id,
        version: repo.version,
        name: what === "details" ? name.trim() : repo.name,
        description: what === "details" ? description.trim() : repo.description,
        password: what === "password" ? password : "",
        workerId: what === "password" ? workerId : "",
      });
      await invalidateService(queryClient, ResticService);
      // What was typed while it was being saved stays, now over what was saved.
      if (what === "password") setPassword((p) => (p === password ? "" : p));
      else
        setTyped((t) => ({
          name: after(t.name, name),
          description: after(t.description, description),
        }));
      toast.success(what === "password" ? "Stored the new password" : `Saved ${name.trim()}`);
    } catch (err) {
      setErrors(serverErrors(err));
      // Someone changed the repository meanwhile: with the stored one on
      // screen, the notice says what saving again replaces.
      if (hasCode(err, Code.Aborted)) await invalidateService(queryClient, ResticService);
    } finally {
      setSaving(undefined);
    }
  };

  return (
    <div className="flex max-w-3xl flex-col gap-6">
      <Panel title="Name and description">
        <form
          noValidate
          className="flex flex-col gap-5"
          onSubmit={(e) => {
            e.preventDefault();
            void save("details");
          }}
        >
          <FieldShell id="repo-set-name" label="Name" error={errors.name}>
            <Input
              id="repo-set-name"
              className="max-w-md bg-card"
              value={name}
              onChange={(e) => type("name", e.target.value)}
              maxLength={64}
              autoComplete="off"
              disabled={locked}
              aria-invalid={errors.name ? true : undefined}
            />
          </FieldShell>
          <FieldShell id="repo-set-desc" label="Description" optional error={errors.description}>
            <Input
              id="repo-set-desc"
              className="bg-card"
              value={description}
              onChange={(e) => type("description", e.target.value)}
              autoComplete="off"
              disabled={locked}
            />
          </FieldShell>
          {replaces.length > 0 && saving === undefined && (
            <p
              role="alert"
              className="rounded-md bg-warning-soft px-3 py-2 text-[13px] leading-5 text-warning"
            >
              {replaces.join(" ")} Saving replaces {replaces.length > 1 ? "both" : "it"} with what
              you entered here.
            </p>
          )}
          <div className="flex justify-end">
            <Button type="submit" disabled={locked || saving !== undefined}>
              {saving === "details" ? "Saving…" : "Save changes"}
            </Button>
          </div>
        </form>
      </Panel>

      <Panel
        title="Update stored password"
        description="Use this after the repository's password was changed with restic. A worker opens the repository with the new password before it is stored. The stored password is never shown."
      >
        <form
          noValidate
          className="flex flex-col gap-5"
          onSubmit={(e) => {
            e.preventDefault();
            void save("password");
          }}
        >
          <div className="grid gap-5 md:grid-cols-2">
            <FieldShell id="repo-set-password" label="New password" error={errors.password}>
              <Input
                id="repo-set-password"
                type="password"
                className="bg-card font-mono text-[13px]"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoComplete="new-password"
                disabled={locked}
                aria-invalid={errors.password ? true : undefined}
              />
            </FieldShell>
            <FieldShell
              id="repo-set-worker"
              label="Check it on"
              optional={!local}
              error={errors.worker}
            >
              <WorkerPicker
                id="repo-set-worker"
                workers={workers}
                value={workerId}
                onChange={setWorkerId}
                autoLabel={local ? undefined : "Automatic"}
                disabled={locked}
                invalid={!!errors.worker}
                className="bg-card"
              />
            </FieldShell>
          </div>
          <div className="flex justify-end">
            <Button
              type="submit"
              variant="outline"
              disabled={locked || saving !== undefined || local === undefined}
            >
              {saving === "password" ? "Checking…" : "Update password"}
            </Button>
          </div>
        </form>
      </Panel>

      {errors.form && (
        <p role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-[13px] text-danger">
          {errors.form}
        </p>
      )}

      <Panel
        title="Delete"
        description="Forget the repository in Syncr and keep the backups where they are, or also delete the backup data."
      >
        <div className="flex flex-wrap items-center justify-between gap-3">
          <p className="max-w-prose text-[13px] text-muted-foreground">
            {locked
              ? "The data is being deleted. Cancel the deletion job to keep the repository."
              : "Forgetting is the default and can be undone by connecting the repository again."}
          </p>
          <Button
            type="button"
            variant="outline"
            className="text-danger hover:text-danger"
            disabled={locked}
            onClick={onDelete}
          >
            <Trash2 aria-hidden />
            Delete repository
          </Button>
        </div>
      </Panel>
    </div>
  );
}
