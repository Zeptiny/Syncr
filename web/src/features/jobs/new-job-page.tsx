import { useQuery } from "@connectrpc/connect-query";
import { useLocation } from "@tanstack/react-router";
import { useMemo } from "react";

import { ErrorState } from "@/components/app/error-state";
import { Skeleton } from "@/components/ui/skeleton";
import { JobService } from "@/gen/syncr/v1/api_pb";

import type { EditableKind } from "./definition";
import { readJobDraft } from "./drafts";
import { RunJobPage } from "./run-job-page";

/**
 * NewJobPage loads an earlier job ("Edit and run") or reads a draft from
 * router history state, then mounts RunJobPage.
 */
export function NewJobPage({
  from,
  kind,
  repository,
}: {
  from?: string;
  kind?: EditableKind;
  repository?: string;
}) {
  const state = useLocation().state.jobDraft;
  const draft = useMemo(() => readJobDraft({ jobDraft: state }), [state]);
  const q = useQuery(JobService.method.getJob, { jobId: from ?? "" }, { enabled: !!from });
  if (!from) return <RunJobPage draft={draft} kind={kind} repository={repository} />;
  if (q.error) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  if (!q.data?.job) return <Skeleton className="h-96 w-full max-w-5xl" />;
  return <RunJobPage key={from} from={q.data.job} />;
}
