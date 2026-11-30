import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import type { Job } from "@/gen/syncr/v1/api_pb";
import { ResticService } from "@/gen/syncr/v1/restic_pb";
import { invalidateService } from "@/lib/invalidate";
import { isResticKind, isTerminal } from "@/lib/status";

/**
 * useResticRefreshOnEnd has the restic pages read their repository again
 * (its snapshot list, its counts, its measured size) when a restic job the
 * page follows ends: the job may have changed it (a tag gives snapshots new
 * IDs, a forget removes some, a copy adds some to its destination). A job first seen finished changes nothing
 * here: whatever it changed was there before the page opened.
 */
export function useResticRefreshOnEnd(job: Pick<Job, "kind" | "status"> | undefined): void {
  const queryClient = useQueryClient();
  const ended = job && isResticKind(job.kind) ? isTerminal(job.status) : undefined;
  const followed = useRef(false);
  useEffect(() => {
    if (ended === false) followed.current = true;
    if (ended && followed.current) {
      followed.current = false;
      void invalidateService(queryClient, ResticService);
    }
  }, [ended, queryClient]);
}
