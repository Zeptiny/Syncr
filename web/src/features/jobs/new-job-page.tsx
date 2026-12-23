import { useQuery } from "@connectrpc/connect-query";
import { useLocation } from "@tanstack/react-router";
import { useMemo, useState } from "react";

import { ErrorState } from "@/components/app/error-state";
import { Skeleton } from "@/components/ui/skeleton";
import { JobService } from "@/gen/syncr/v1/api_pb";

import { jobFormOf, readJobDraft } from "./drafts";
import { RunJobPage } from "./run-job-page";
import { validateRunJobSearch } from "./search";

/**
 * useOwnLocation is the page's location: the one it was opened with, and
 * the later ones with its path. The router announces where a navigation
 * goes before it leaves the page; those are not the page's.
 */
function useOwnLocation() {
  const now = useLocation();
  const [own, setOwn] = useState(now);
  if (now === own || now.pathname !== own.pathname) return own;
  setOwn(now);
  return now;
}

/**
 * NewJobPage loads an earlier job ("Edit and run") or reads a draft from
 * router history state, then mounts RunJobPage. Opening the page again
 * while it is open ("Run a job" in the sidebar) starts a new form. The
 * search params and the state are read from one location: the route's
 * params change later than the state does.
 */
export function NewJobPage() {
  const { search, state } = useOwnLocation();
  const { from, kind, repository } = validateRunJobSearch(search);
  const { jobDraft } = state;
  const draft = useMemo(() => readJobDraft({ jobDraft }), [jobDraft]);
  const form = jobFormOf(state);
  const q = useQuery(JobService.method.getJob, { jobId: from ?? "" }, { enabled: !!from });
  if (!from) return <RunJobPage key={form} draft={draft} kind={kind} repository={repository} />;
  // A failed refetch must not take away the form being filled in.
  const job = q.data?.job;
  if (q.error && !job) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  if (!job) return <Skeleton className="h-96 w-full max-w-5xl" />;
  return <RunJobPage key={form} from={job} />;
}
