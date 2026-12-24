/**
 * Queries are fetched again when the window gets the focus back, and some
 * pages ask on a timer. When that fails (the controller restarts, the VPN
 * is down) the page keeps what it shows: the error view in its place would
 * throw away a form that is being filled in.
 */
import { Code, ConnectError } from "@connectrpc/connect";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it } from "vitest";

import { JobService, WorkerAdminService } from "@/gen/syncr/v1/api_pb";
import { ChannelService, ContactService } from "@/gen/syncr/v1/notify_pb";
import { BackendService, RemoteService } from "@/gen/syncr/v1/remotes_pb";
import { ScheduleService } from "@/gen/syncr/v1/schedules_pb";
import { signedIn } from "@/test/app-api";
import * as fx from "@/test/fixtures";
import { mockTransport, renderApp } from "@/test/render";

const now = Date.now();
const hist = fx.history(now);
const jobs = hist.jobs.filter((j) => j.definition?.operation.case === "rcloneTransfer");

/** failure is what the calls that carry a page (answer) fail with, once set; failed counts them. */
let failure: Code | undefined;
let failed = 0;

function answer<T>(value: T): T {
  if (failure !== undefined) {
    failed++;
    throw new ConnectError("failed", failure);
  }
  return value;
}

const transport = () =>
  mockTransport((router) => {
    signedIn(router, now);
    router.service(BackendService, { listBackends: () => answer({ backends: fx.backends }) });
    router.service(ChannelService, { listChannels: () => answer({ channels: fx.channels }) });
    router.service(WorkerAdminService, {
      listWorkers: () => ({ workers: fx.workers(now) }),
      getWorker: (req) => answer({ worker: fx.workers(now).find((w) => w.id === req.workerId) }),
    });
    router.service(RemoteService, {
      listRemotes: () => ({ remotes: fx.remotes(now) }),
      getRemote: (req) => answer({ remote: fx.remotes(now).find((r) => r.id === req.remoteId) }),
    });
    router.service(ContactService, {
      listContacts: () => ({ contacts: fx.contacts(now) }),
      getContact: (req) =>
        answer({ contact: fx.contacts(now).find((c) => c.id === req.contactId) }),
      listDeliveries: () => ({ deliveries: [] }),
    });
    router.service(JobService, {
      listJobs: () => ({ jobs: [] }),
      getJob: (req) => answer({ job: jobs.find((j) => j.id === req.jobId) }),
    });
    router.service(ScheduleService, {
      listSchedules: () => ({ schedules: hist.schedules }),
      listScheduleGroups: () => ({ groups: hist.groups }),
      listScheduleRuns: () => ({ runs: [] }),
      previewSchedule: () => ({ nextRuns: [] }),
      getSchedule: (req) =>
        answer({ schedule: hist.schedules.find((s) => s.id === req.scheduleId) }),
    });
  });

/** open renders the page at path; refetch asks for everything it shows again, with code failing. */
function open(path: string) {
  const { queryClient } = renderApp(path, transport());
  return {
    refetch: async (code: Code) => {
      failure = code;
      await act(async () => {
        await queryClient.invalidateQueries();
        // The observers hear of the outcome in a later task.
        await new Promise((r) => setTimeout(r, 20));
      });
      expect(failed).toBeGreaterThan(0);
    },
  };
}

beforeEach(() => {
  failure = undefined;
  failed = 0;
});

// Internal is not retried, so the failure shows at once.
describe("a failed refetch", { timeout: 20_000 }, () => {
  const remote = fx.remotes(now)[0];
  const forms: [string, string, RegExp][] = [
    ["the schedule edit form", `/schedules/${fx.ids.nightly}/edit`, /^Name/],
    ["a duplicated schedule", `/schedules/new?from=${fx.ids.nightly}`, /^Name/],
    ["a schedule from a job", `/schedules/new?job=${jobs[0].id}`, /^Name/],
    ["the remote form", `/remotes/${remote.id}`, /^Name/],
    ["a new remote", "/remotes/new?type=s3", /^Name/],
    ["the contact form", `/notifications/${fx.contacts(now)[0].id}`, /^Name/],
    ["a new contact", "/notifications/new?type=discord", /^Name/],
  ];
  it.each(forms)("keeps what was typed in %s", async (_name, path, label) => {
    const user = userEvent.setup();
    const page = open(path);
    const field = await screen.findByLabelText(label);
    await user.clear(field);
    await user.type(field, "typed by hand");
    await page.refetch(Code.Internal);
    expect(screen.getByLabelText(label)).toBe(field);
    expect(field).toHaveValue("typed by hand");
    expect(screen.queryByText("Couldn't load this")).not.toBeInTheDocument();
  });

  const pages: [string, string, string][] = [
    ["a schedule", `/schedules/${fx.ids.nightly}`, "Run history"],
    ["a worker", `/workers/${fx.ids.nas}`, "Recent jobs"],
  ];
  it.each(pages)("keeps the page of %s, until it is gone", async (_name, path, heading) => {
    const page = open(path);
    await screen.findByRole("heading", { name: heading });
    await page.refetch(Code.Internal);
    expect(screen.getByRole("heading", { name: heading })).toBeInTheDocument();
    await page.refetch(Code.NotFound);
    await waitFor(() => expect(screen.getByText("Couldn't load this")).toBeInTheDocument());
  });

  it("still shows the error when nothing was loaded", async () => {
    failure = Code.Internal;
    open(`/schedules/${fx.ids.nightly}/edit`);
    expect(await screen.findByText("Couldn't load this")).toBeInTheDocument();
  });
});
