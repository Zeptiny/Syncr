import { useQuery } from "@connectrpc/connect-query";
import { useLocation } from "@tanstack/react-router";
import { useMemo } from "react";

import { ErrorState } from "@/components/app/error-state";
import { Skeleton } from "@/components/ui/skeleton";
import { JobService } from "@/gen/syncr/v1/api_pb";
import { ScheduleService } from "@/gen/syncr/v1/schedules_pb";

import type { EditableKind } from "../jobs/definition";
import { readJobDraft } from "../jobs/drafts";
import { draftSchedule, emptySchedule, scheduleFromJob, scheduleState } from "./model";
import { ScheduleFormPage } from "./schedule-form-page";

const DESCRIPTION =
  "Run a job by itself at the times you choose. If its worker is offline then, it can run when the worker is back.";

/**
 * NewSchedulePage prepares a new schedule from an existing schedule
 * (duplicate), a past job, a history draft, or URL defaults.
 */
export function NewSchedulePage({
  from,
  job,
  kind,
  repository,
  group,
}: {
  from?: string;
  job?: string;
  kind?: EditableKind;
  repository?: string;
  group?: string;
}) {
  const state = useLocation().state.jobDraft;
  const draft = useMemo(() => readJobDraft({ jobDraft: state }), [state]);
  const src = useQuery(
    ScheduleService.method.getSchedule,
    { scheduleId: from ?? "" },
    { enabled: !!from },
  );
  const j = useQuery(JobService.method.getJob, { jobId: job ?? "" }, { enabled: !!job && !from });

  // A failed refetch keeps the form: what was typed would be lost.
  if (from) {
    if (src.error && !src.data)
      return <ErrorState error={src.error} onRetry={() => void src.refetch()} />;
    if (!src.data?.schedule) return <Skeleton className="h-96 w-full max-w-5xl" />;
    const s = src.data.schedule;
    return (
      <ScheduleFormPage
        key={from}
        title={`Duplicate ${s.name}`}
        description={DESCRIPTION}
        initial={{ ...scheduleState(s), name: `${s.name} (copy)`, enabled: true }}
      />
    );
  }
  if (job) {
    if (j.error && !j.data) return <ErrorState error={j.error} onRetry={() => void j.refetch()} />;
    if (!j.data?.job) return <Skeleton className="h-96 w-full max-w-5xl" />;
    return (
      <ScheduleFormPage
        key={job}
        title="Schedule this job"
        description={DESCRIPTION}
        initial={scheduleFromJob(j.data.job)}
      />
    );
  }
  return (
    <ScheduleFormPage
      title="New schedule"
      description={DESCRIPTION}
      initial={
        draft
          ? { ...draftSchedule(draft), groupId: group ?? "" }
          : emptySchedule(undefined, kind, repository, group)
      }
    />
  );
}
