import { createFileRoute } from "@tanstack/react-router";

import { EditSchedulePage } from "@/features/schedules/edit-schedule-page";

export const Route = createFileRoute("/_app/schedules/$scheduleId_/edit")({
  component: EditSchedule,
});

function EditSchedule() {
  const { scheduleId } = Route.useParams();
  return <EditSchedulePage scheduleId={scheduleId} />;
}
