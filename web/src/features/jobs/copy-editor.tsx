import { useQuery } from "@connectrpc/connect-query";
import { ArrowRight, X } from "lucide-react";
import { useMemo } from "react";

import { ChipsInput } from "@/components/app/chips-input";
import { FieldShell } from "@/components/app/descriptor-form";
import { FieldWarning } from "@/components/app/field-warning";
import { Panel } from "@/components/app/panel";
import { PathSpaceHint } from "@/components/app/path-space-hint";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { HelpLink } from "@/features/docs/doc-link";
import { ResticService, type Repository } from "@/gen/syncr/v1/restic_pb";
import { exactPaths } from "@/lib/paths";
import { hostsOf, tagsOf } from "@/lib/restic-snapshots";

import { sameResticRepository, type CopyState } from "./copy-definition";
import type { DefinitionErrors } from "./definition";
import { RepositoryField } from "./repository-field";

/** CopyEditorProps configures CopyEditor. */
export interface CopyEditorProps {
  value: CopyState;
  onChange: (v: CopyState) => void;
  errors: DefinitionErrors;
  repositories: Repository[];
  idPrefix: string;
  /**
   * schedule marks the schedule form: a schedule cannot name snapshots, so
   * chosen ones (of a job it repeats) are not offered, only explained.
   */
  schedule?: boolean;
}

/**
 * CopyEditor edits a copy of snapshots from one repository into another:
 * the two repositories (never the same one, nor two records of one restic
 * repository), and which snapshots: chosen ones for a run (from the
 * source's snapshot list), or those the tag, host and path filters select.
 */
export function CopyEditor({
  value: s,
  onChange,
  errors,
  repositories,
  idPrefix,
  schedule = false,
}: CopyEditorProps) {
  const set = <K extends keyof CopyState>(k: K, v: CopyState[K]) => onChange({ ...s, [k]: v });
  const source = repositories.find((r) => r.id === s.sourceRepositoryId);
  // The source's cached snapshots suggest the filters' values.
  const snaps = useQuery(
    ResticService.method.listSnapshots,
    { repositoryId: s.sourceRepositoryId, refresh: false, workerId: "" },
    { enabled: s.sourceRepositoryId !== "" },
  );
  const list = useMemo(() => snaps.data?.snapshots ?? [], [snaps.data]);
  const tags = useMemo(() => tagsOf(list), [list]);
  const host = useMemo(() => hostsOf(list)[0] ?? "", [list]);
  const paths = useMemo(() => [...new Set(list.flatMap((x) => x.paths))].sort(), [list]);
  const chosen = s.snapshotIds;
  const oneOff = !schedule && chosen.length > 0;
  const destinationUnavailable = (r: Repository) =>
    r.id === s.sourceRepositoryId
      ? "the source"
      : sameResticRepository(r, source)
        ? "the same restic repository as the source"
        : undefined;
  return (
    <>
      <Panel
        title="What to copy"
        actions={<HelpLink page="restic" anchor="copy-snapshots-to-a-second-repository" />}
        description="restic copies the snapshots of the source that the destination has no copy of yet: one copied before is skipped, so a schedule copies only what is new."
      >
        <div className="flex flex-col gap-5">
          <div className="grid items-start gap-x-3 gap-y-5 md:grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)]">
            {/* Chosen snapshots belong to the source: another one would not
                have them, so it is kept while they are. */}
            <RepositoryField
              id={`${idPrefix}-copy-from`}
              label="From"
              help={
                oneOff
                  ? "The chosen snapshots are from this repository. To copy from another one, choose “Copy every snapshot instead” first."
                  : "The repository the snapshots are read from."
              }
              repositories={repositories}
              value={s.sourceRepositoryId}
              onChange={(v) => set("sourceRepositoryId", v)}
              error={errors.copySource}
              disabled={oneOff}
            />
            <ArrowRight className="mt-8 hidden size-4 text-muted-foreground md:block" aria-hidden />
            <RepositoryField
              id={`${idPrefix}-copy-to`}
              label="To"
              help="Another of your repositories, the copies' destination."
              repositories={repositories}
              value={s.destinationRepositoryId}
              onChange={(v) => set("destinationRepositoryId", v)}
              error={errors.copyDestination}
              unavailable={destinationUnavailable}
            />
          </div>
          <ul
            className="flex list-disc flex-col gap-1 rounded-md bg-muted/60 py-2 pr-3 pl-7 text-xs leading-5 text-muted-foreground"
            aria-label="About copies"
          >
            <li>
              The copy holds both repositories until it ends: a long first copy delays the backups
              to the source, and other jobs on either.
            </li>
            <li>
              Keep at least as much in the destination as in the source: a snapshot its retention
              removes is copied again by the next copy.
            </li>
          </ul>
        </div>
      </Panel>

      <Panel
        title="Which snapshots"
        actions={<HelpLink page="restic" anchor="which-snapshots-are-copied" />}
        description={
          oneOff
            ? "restic copies exactly these snapshots, skipping any the destination already holds a copy of."
            : "Every snapshot of the source that the filters select. Leave them empty to copy every snapshot."
        }
      >
        {oneOff ? (
          <div className="flex flex-col gap-3">
            <ul className="flex flex-wrap gap-1.5" aria-label="Snapshots to copy">
              {chosen.map((id) => (
                <li
                  key={id}
                  className="inline-flex h-6 items-center gap-1 rounded bg-secondary pr-0.5 pl-1.5 font-mono text-[12px] text-secondary-foreground"
                  title={id}
                >
                  {id.slice(0, 8)}
                  <button
                    type="button"
                    onClick={() =>
                      set(
                        "snapshotIds",
                        chosen.filter((x) => x !== id),
                      )
                    }
                    className="grid size-5 place-items-center rounded text-muted-foreground hover:bg-background hover:text-foreground"
                    aria-label={`Remove snapshot ${id.slice(0, 8)}`}
                  >
                    <X className="size-3" aria-hidden />
                  </button>
                </li>
              ))}
            </ul>
            {errors.snapshots && (
              <p role="alert" className="text-xs text-danger">
                {errors.snapshots}
              </p>
            )}
            <div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => set("snapshotIds", [])}
              >
                Copy every snapshot instead
              </Button>
            </div>
          </div>
        ) : (
          <div className="flex flex-col gap-5">
            {schedule && chosen.length > 0 && (
              <FieldWarning>
                The job copied{" "}
                {chosen.length === 1 ? "1 chosen snapshot" : `${chosen.length} chosen snapshots`}. A
                schedule cannot name snapshots: it copies every snapshot of the source that the
                filters select.
              </FieldWarning>
            )}
            <div className="grid gap-6 md:grid-cols-2">
              <FieldShell id={`${idPrefix}-copy-tags`} label="Only snapshots tagged" optional>
                <ChipsInput
                  id={`${idPrefix}-copy-tags`}
                  noun="tag"
                  value={s.tags}
                  onChange={(v) => set("tags", v)}
                  placeholder="documents…"
                  separators={/,$/}
                  suggestions={tags}
                  error={errors.tags}
                  help="Any of these tags."
                />
              </FieldShell>
              <FieldShell
                id={`${idPrefix}-copy-host`}
                label="Only snapshots of host"
                optional
                error={errors.host}
              >
                <Input
                  id={`${idPrefix}-copy-host`}
                  className="bg-card"
                  value={s.host}
                  onChange={(e) => set("host", e.target.value)}
                  placeholder={host}
                  autoComplete="off"
                  spellCheck={false}
                  aria-invalid={errors.host ? true : undefined}
                />
              </FieldShell>
              <div className="md:col-span-2">
                <FieldShell
                  id={`${idPrefix}-copy-paths`}
                  label="Only snapshots of the paths"
                  optional
                >
                  <ChipsInput
                    id={`${idPrefix}-copy-paths`}
                    noun="path"
                    value={s.paths}
                    onChange={(v) => set("paths", v)}
                    add={(values, raw) => ({ values: exactPaths([...values, raw]) })}
                    placeholder={paths[0] ?? "/srv/docs"}
                    separators={/\n$/}
                    suggestions={paths}
                    error={errors.paths}
                    help="Snapshots that include all of these paths, as the snapshots list them. Press Enter after each."
                  />
                  {s.paths.map((p) => (
                    <PathSpaceHint key={p} path={p} what={p.trim()} />
                  ))}
                </FieldShell>
              </div>
            </div>
          </div>
        )}
        {errors.options && (
          <p role="alert" className="mt-3 text-xs text-danger">
            {errors.options}
          </p>
        )}
      </Panel>
    </>
  );
}
