import { createFileRoute } from "@tanstack/react-router";

import { NewJobPage } from "@/features/jobs/new-job-page";
import { validateRunJobSearch } from "@/features/jobs/search";

export const Route = createFileRoute("/_app/jobs/new")({
  validateSearch: validateRunJobSearch,
  component: NewJob,
});

function NewJob() {
  const { from, kind, repository } = Route.useSearch();
  return <NewJobPage from={from} kind={kind} repository={repository} />;
}
