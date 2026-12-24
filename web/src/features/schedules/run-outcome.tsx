import { ScheduleRunStatusBadge, StatusBadge, WarningsBadge } from "@/components/app/status-badge";
import { JobStatus } from "@/gen/syncr/v1/api_pb";
import { ScheduleRunStatus, type ScheduleRun } from "@/gen/syncr/v1/schedules_pb";

/**
 * RunOutcome shows how a run ended: its job's status once it launched a
 * job, otherwise the run's own status (waiting, missed, failed).
 */
export function RunOutcome({ run, className }: { run: ScheduleRun; className?: string }) {
  if (run.status === ScheduleRunStatus.LAUNCHED && run.jobStatus !== JobStatus.UNSPECIFIED) {
    return (
      <span className="inline-flex flex-wrap items-center gap-1.5">
        <StatusBadge job={run.jobStatus} className={className} />
        <WarningsBadge count={run.jobWarnings} />
      </span>
    );
  }
  return <ScheduleRunStatusBadge status={run.status} className={className} />;
}
