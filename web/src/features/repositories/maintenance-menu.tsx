import { Link } from "@tanstack/react-router";
import { ChevronDown, LockOpen, Sparkles, Wrench } from "lucide-react";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import type { Worker } from "@/gen/syncr/v1/api_pb";
import type { Repository } from "@/gen/syncr/v1/restic_pb";

import { RepairIndexDialog, UnlockDialog } from "./maintenance-dialogs";

/**
 * MaintenanceMenu is a repository page's Maintenance button: remove stale
 * locks, repair the index (each in its dialog) and prune (the job form).
 * It is off while the repository's data is being deleted. host is the
 * newest snapshot's host, whose worker the dialogs propose.
 */
export function MaintenanceMenu({
  repository: repo,
  workers,
  host,
}: {
  repository: Repository;
  workers: Worker[];
  host?: string;
}) {
  const [open, setOpen] = useState<"unlock" | "repair" | undefined>();
  const close = (o: boolean) => !o && setOpen(undefined);
  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="outline" disabled={repo.deleting}>
            <Wrench aria-hidden />
            Maintenance
            <ChevronDown aria-hidden />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem onSelect={() => setOpen("unlock")}>
            <LockOpen aria-hidden />
            Remove stale locks…
          </DropdownMenuItem>
          <DropdownMenuItem onSelect={() => setOpen("repair")}>
            <Wrench aria-hidden />
            Repair index…
          </DropdownMenuItem>
          <DropdownMenuSeparator />
          <DropdownMenuItem asChild>
            <Link to="/jobs/new" search={{ kind: "restic_prune", repository: repo.id }}>
              <Sparkles aria-hidden />
              Prune…
            </Link>
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <UnlockDialog
        open={open === "unlock"}
        onOpenChange={close}
        repository={repo}
        workers={workers}
        host={host}
      />
      <RepairIndexDialog
        open={open === "repair"}
        onOpenChange={close}
        repository={repo}
        workers={workers}
        host={host}
      />
    </>
  );
}
