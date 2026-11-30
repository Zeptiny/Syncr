import { Link, useNavigate } from "@tanstack/react-router";
import { ArrowDownToLine, ArrowUpFromLine, ChevronDown, Copy } from "lucide-react";

import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import type { Repository } from "@/gen/syncr/v1/restic_pb";

import { copyDraft } from "../files/job-drafts";

/**
 * CopyMenu is the Copy button above a repository's snapshots: copy them
 * into another repository, or another repository's into this one, each in
 * the job form with this repository filled in. It is off while the
 * repository's data is being deleted.
 */
export function CopyMenu({ repository: repo }: { repository: Repository }) {
  const navigate = useNavigate();
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="outline" disabled={repo.deleting}>
          <Copy aria-hidden />
          Copy
          <ChevronDown aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuItem asChild>
          <Link to="/jobs/new" search={{ kind: "restic_copy", repository: repo.id }}>
            <ArrowUpFromLine aria-hidden />
            Copy snapshots to…
          </Link>
        </DropdownMenuItem>
        <DropdownMenuItem
          onSelect={() =>
            void navigate({
              to: "/jobs/new",
              state: (prev) => ({
                ...prev,
                jobDraft: copyDraft({ destinationRepositoryId: repo.id }),
              }),
            })
          }
        >
          <ArrowDownToLine aria-hidden />
          Copy snapshots from…
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
