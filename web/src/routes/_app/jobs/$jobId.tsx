import { createFileRoute } from "@tanstack/react-router";

import { JobDetailPage } from "@/features/jobs/job-detail-page";
import { ResticCheckRecovery, ResticErrorRecovery } from "@/features/repositories/restic-recovery";

export const Route = createFileRoute("/_app/jobs/$jobId")({
  component: JobDetail,
});

function JobDetail() {
  const { jobId } = Route.useParams();
  return (
    <JobDetailPage
      key={jobId}
      jobId={jobId}
      errorRecovery={(p) => <ResticErrorRecovery {...p} />}
      checkRecovery={(p) => <ResticCheckRecovery {...p} />}
    />
  );
}
