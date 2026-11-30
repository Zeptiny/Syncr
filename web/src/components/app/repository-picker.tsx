import { Archive } from "lucide-react";

import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import type { Repository } from "@/gen/syncr/v1/restic_pb";
import { cn } from "@/lib/utils";

const NONE = "__none__";

/** RepositoryPickerProps configures RepositoryPicker. */
export interface RepositoryPickerProps {
  id?: string;
  repositories: Repository[];
  /** value is a repository ID, or "" for none. */
  value: string;
  onChange: (id: string) => void;
  invalid?: boolean;
  disabled?: boolean;
  className?: string;
  /**
   * unavailable returns why a repository cannot be chosen here ("the
   * source"), or undefined: it is listed, with the reason, but disabled.
   */
  unavailable?: (r: Repository) => string | undefined;
  /** noneLabel adds a first choice with the empty value, e.g. "None". */
  noneLabel?: string;
  /** placeholder is shown while nothing is chosen. */
  placeholder?: string;
}

/**
 * RepositoryPicker selects one of the user's restic repositories. A
 * repository whose data is being deleted is listed but cannot be chosen,
 * nor one that unavailable refuses.
 */
export function RepositoryPicker({
  id,
  repositories,
  value,
  onChange,
  invalid,
  disabled,
  className,
  unavailable,
  noneLabel,
  placeholder = "Choose a repository",
}: RepositoryPickerProps) {
  return (
    <Select
      value={value || (noneLabel ? NONE : undefined)}
      onValueChange={(v) => onChange(v === NONE ? "" : v)}
      disabled={disabled}
    >
      <SelectTrigger
        id={id}
        aria-invalid={invalid || undefined}
        className={cn("w-full", className)}
      >
        <SelectValue placeholder={placeholder} />
      </SelectTrigger>
      <SelectContent>
        {noneLabel && <SelectItem value={NONE}>{noneLabel}</SelectItem>}
        {repositories.map((r) => {
          const why = r.deleting ? "data is being deleted" : unavailable?.(r);
          return (
            <SelectItem key={r.id} value={r.id} disabled={why !== undefined}>
              <Archive className="text-muted-foreground" aria-hidden />
              <span className="truncate">{r.name}</span>
              <span className="ml-1 truncate text-xs text-muted-foreground">
                {why ?? `${r.remote?.name ?? "Unknown remote"}${r.path ? `: ${r.path}` : ""}`}
              </span>
            </SelectItem>
          );
        })}
        {repositories.length === 0 && (
          <div className="px-2 py-3 text-[13px] text-muted-foreground">
            No repositories yet. Add one under Repositories.
          </div>
        )}
      </SelectContent>
    </Select>
  );
}
