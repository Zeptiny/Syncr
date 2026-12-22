import { useQuery } from "@connectrpc/connect-query";

import { ErrorState } from "@/components/app/error-state";
import { Skeleton } from "@/components/ui/skeleton";
import { ScheduleService } from "@/gen/syncr/v1/schedules_pb";

import { scheduleState } from "./model";
import { ScheduleFormPage } from "./schedule-form-page";

/** EditSchedulePage fetches a schedule and mounts ScheduleFormPage for editing. */
export function EditSchedulePage({ scheduleId }: { scheduleId: string }) {
  const q = useQuery(ScheduleService.method.getSchedule, { scheduleId });
  // A failed refetch keeps the form: what was typed would be lost.
  if (q.error && !q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const s = q.data?.schedule;
  if (!s) return <Skeleton className="h-96 w-full max-w-5xl" />;
  return (
    <ScheduleFormPage
      key={`${s.id}:${s.version}`}
      schedule={s}
      title={`Edit ${s.name}`}
      initial={scheduleState(s)}
    />
  );
}
