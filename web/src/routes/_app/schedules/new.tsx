import { createFileRoute } from "@tanstack/react-router";

import { NewSchedulePage } from "@/features/schedules/new-schedule-page";
import { validateNewScheduleSearch } from "@/features/schedules/search";

export const Route = createFileRoute("/_app/schedules/new")({
  validateSearch: validateNewScheduleSearch,
  component: NewSchedule,
});

function NewSchedule() {
  const search = Route.useSearch();
  return <NewSchedulePage {...search} />;
}
