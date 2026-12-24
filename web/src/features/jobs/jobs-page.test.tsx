import { timestampDate, timestampFromMs } from "@bufbuild/protobuf/wkt";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import {
  JobService,
  JobStatus,
  WorkerAdminService,
  type ListJobsRequest,
} from "@/gen/syncr/v1/api_pb";
import { RemoteService } from "@/gen/syncr/v1/remotes_pb";
import { ResticService } from "@/gen/syncr/v1/restic_pb";
import { ScheduleService } from "@/gen/syncr/v1/schedules_pb";
import { finishedSince } from "@/lib/periods";
import { browserTimeZone } from "@/lib/timezones";
import { signedIn } from "@/test/app-api";
import * as fx from "@/test/fixtures";
import { mockTransport, renderApp } from "@/test/render";

import { validateJobsSearch } from "./search";

const now = Date.now();

function api() {
  const asked: ListJobsRequest[] = [];
  const transport = mockTransport((router) => {
    signedIn(router, now);
    router.service(WorkerAdminService, { listWorkers: () => ({ workers: fx.workers(now) }) });
    router.service(RemoteService, { listRemotes: () => ({ remotes: [] }) });
    router.service(ScheduleService, { listSchedules: () => ({ schedules: [] }) });
    router.service(ResticService, { listRepositories: () => ({ repositories: [] }) });
    router.service(JobService, {
      listJobs: (req) => {
        asked.push(req);
        return { jobs: [] };
      },
    });
  });
  return { transport, last: () => asked[asked.length - 1] };
}

describe("the jobs list's period", () => {
  it("lists jobs by when they finished, as the dashboard counts them", async () => {
    const user = userEvent.setup();
    const { transport, last } = api();
    const { router } = renderApp("/jobs?period=7d&time=finished&status=5,6", transport);
    const period = await screen.findByRole("combobox", { name: "Period" });
    expect(period).toHaveTextContent("Finished, last 7 days");
    await waitFor(() => expect(last()).toBeDefined());
    expect(last().createdAfter).toBeUndefined();
    expect(timestampDate(last().finishedAfter!).getTime()).toBe(
      finishedSince("7d", now, browserTimeZone()),
    );

    // The same period by creation is another choice of the same filter.
    await user.click(period);
    await user.click(screen.getByRole("option", { name: "Last 7 days" }));
    await waitFor(() => expect(last().createdAfter).toBeDefined());
    expect(last().finishedAfter).toBeUndefined();
    expect(router.state.location.search).toMatchObject({ period: "7d", status: "5,6" });
    expect(router.state.location.search).not.toHaveProperty("time");

    await user.click(screen.getByRole("combobox", { name: "Period" }));
    await user.click(screen.getByRole("option", { name: "Finished, last 24 hours" }));
    await waitFor(() => expect(last().finishedAfter).toBeDefined());
    expect(router.state.location.search).toMatchObject({ period: "24h", time: "finished" });
  });

  it("takes a custom range of finish times", async () => {
    const { transport, last } = api();
    renderApp("/jobs?period=custom&time=finished&from=2026-03-01&to=2026-03-02", transport);
    expect(await screen.findByLabelText("Finished from")).toHaveValue("2026-03-01");
    expect(screen.getByLabelText("Finished until")).toHaveValue("2026-03-02");
    await waitFor(() => expect(last()).toBeDefined());
    expect(timestampDate(last().finishedAfter!)).toEqual(new Date("2026-03-01T00:00:00"));
    expect(timestampDate(last().finishedBefore!)).toEqual(new Date("2026-03-02T23:59:59.999"));
    expect(last().createdAfter).toBeUndefined();
    expect(last().createdBefore).toBeUndefined();
  });

  it("reads the time only with a period", () => {
    expect(validateJobsSearch({ period: "7d", time: "finished" }).time).toBe("finished");
    expect(validateJobsSearch({ time: "finished" }).time).toBeUndefined();
    expect(validateJobsSearch({ period: "7d", time: "queued" }).time).toBeUndefined();
  });
});

describe("a job that succeeded with warnings", () => {
  it("says so in the list", async () => {
    const job = (id: string, warnings: string[]) => ({
      id,
      workerId: fx.ids.nas,
      kind: "rclone_transfer",
      status: JobStatus.SUCCEEDED,
      warnings,
      createdAt: timestampFromMs(now),
    });
    const transport = mockTransport((router) => {
      signedIn(router, now);
      router.service(WorkerAdminService, { listWorkers: () => ({ workers: fx.workers(now) }) });
      router.service(RemoteService, { listRemotes: () => ({ remotes: [] }) });
      router.service(ScheduleService, { listSchedules: () => ({ schedules: [] }) });
      router.service(ResticService, { listRepositories: () => ({ repositories: [] }) });
      router.service(JobService, {
        listJobs: () => ({
          jobs: [
            job("j1", ["2 items could not be read", "open /srv/a: permission denied"]),
            job("j2", []),
          ],
        }),
      });
    });
    renderApp("/jobs", transport);
    const table = await screen.findByRole("table", { name: "Jobs" });
    await waitFor(() => expect(within(table).getAllByText("Succeeded")).toHaveLength(2));
    expect(within(table).getAllByText(/warning/)).toHaveLength(1);
    expect(within(table).getByText("2 warnings")).toBeInTheDocument();
  });
});
