import { Code, ConnectError } from "@connectrpc/connect";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { JobService, ValidationErrorSchema, type RunJobRequest } from "@/gen/syncr/v1/api_pb";
import * as m5 from "@/mock/m5";
import { signedIn } from "@/test/app-api";
import * as fx from "@/test/fixtures";
import { m5Api } from "@/test/m5-api";
import { mockTransport, renderInRouter } from "@/test/render";

import {
  RepairIndexDialog,
  UnlockDialog,
  type MaintenanceDialogProps,
} from "./maintenance-dialogs";

const now = Date.UTC(2026, 10, 20, 12);

function open(
  Dialog: typeof UnlockDialog,
  props: Partial<MaintenanceDialogProps> = {},
  repoId = m5.ids.nasDocs,
) {
  const api = m5Api(now, "admin", { maintenance: true });
  const view = renderInRouter(
    <Dialog
      open
      onOpenChange={() => {}}
      repository={api.repo(repoId).repo}
      workers={api.workers}
      {...props}
    />,
    { transport: api.transport },
  );
  return { api, user: userEvent.setup(), ...view };
}

describe("UnlockDialog", () => {
  it("removes stale locks on the proposed worker, then opens the job", async () => {
    const { api, user, location } = open(UnlockDialog);
    const dialog = await screen.findByRole("dialog", {
      name: "Remove stale locks from NAS documents?",
    });
    expect(dialog).toHaveTextContent("not been refreshed for 30 minutes");
    expect(dialog).toHaveTextContent("a restic process that is no longer running");
    expect(within(dialog).getByRole("combobox", { name: "Worker" })).toHaveTextContent("nas-01");
    expect(within(dialog).queryByText("A run may still hold them")).toBeNull();
    expect(screen.getByTestId("maintenance-summary")).toHaveTextContent(
      "Runs restic unlock on nas-01.",
    );

    await user.click(within(dialog).getByRole("button", { name: "Remove stale locks" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    const req = api.of<RunJobRequest>("RunJob")[0];
    expect(req.workerId).toBe(fx.ids.nas);
    expect(req.definition?.operation).toMatchObject({
      case: "resticUnlock",
      value: { repositoryId: m5.ids.nasDocs, removeAll: false },
    });
    await waitFor(() => expect(location().pathname).toMatch(/^\/jobs\/job-/));
    expect(api.jobs[0]).toMatchObject({ kind: "restic_unlock", title: "Unlock NAS documents" });
  });

  it("warns before removing all locks, and says so on its button", async () => {
    const { api, user } = open(UnlockDialog);
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("checkbox", { name: /Remove all locks/ }));
    const warning = within(dialog).getByRole("alert");
    expect(warning).toHaveTextContent("A run may still hold them");
    expect(warning).toHaveTextContent("on another worker, or restic outside Syncr");
    expect(screen.getByTestId("maintenance-summary")).toHaveTextContent(
      "Runs restic unlock --remove-all on nas-01.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Remove all locks" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    expect(api.of<RunJobRequest>("RunJob")[0].definition?.operation.value).toMatchObject({
      removeAll: true,
    });
  });

  it("proposes the worker of the job that met the lock, and refuses outdated ones", async () => {
    const { user } = open(UnlockDialog, { preferredWorker: fx.ids.office });
    const dialog = await screen.findByRole("dialog");
    // office-pc is offline: the proposal is the first online worker that can.
    const picker = within(dialog).getByRole("combobox", { name: "Worker" });
    expect(picker).toHaveTextContent("nas-01");
    await user.click(picker);
    expect(await screen.findByRole("option", { name: /backup-host.*outdated/ })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await user.click(screen.getByRole("option", { name: /office-pc/ }));
    expect(dialog).toHaveTextContent("office-pc is offline: the job waits until it is back.");
  });

  it("shows the API's worker error on the worker field", async () => {
    const api = m5Api(now, "admin", { maintenance: true });
    const transport = mockTransport((router) => {
      signedIn(router, now);
      router.service(JobService, {
        runJob: () => {
          throw new ConnectError("invalid argument", Code.InvalidArgument, undefined, [
            {
              desc: ValidationErrorSchema,
              value: {
                violations: [
                  {
                    field: "worker_id",
                    message: 'worker "nas-01" must be upgraded to run unlock jobs',
                  },
                ],
              },
            },
          ]);
        },
      });
    });
    const user = userEvent.setup();
    renderInRouter(
      <UnlockDialog
        open
        onOpenChange={() => {}}
        repository={api.repo(m5.ids.nasDocs).repo}
        workers={api.workers}
      />,
      { transport },
    );
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Remove stale locks" }));
    expect(
      await within(dialog).findByText('Worker "nas-01" must be upgraded to run unlock jobs.'),
    ).toBeInTheDocument();
  });

  it("asks for a worker when none can run it", async () => {
    const api = m5Api(now);
    const user = userEvent.setup();
    renderInRouter(
      <UnlockDialog
        open
        onOpenChange={() => {}}
        repository={api.repo(m5.ids.nasDocs).repo}
        workers={api.workers}
      />,
      { transport: api.transport },
    );
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Remove stale locks" }));
    expect(within(dialog).getByText("Choose the worker that runs restic.")).toBeInTheDocument();
    expect(api.of("RunJob")).toHaveLength(0);
  });
});

describe("RepairIndexDialog", () => {
  it("repairs the index, warning that reading all packs downloads the repository", async () => {
    const { api, user } = open(RepairIndexDialog, {}, m5.ids.photosVault);
    const dialog = await screen.findByRole("dialog", {
      name: "Repair the index of Photos vault?",
    });
    expect(dialog).toHaveTextContent("Afterwards, run a check");
    expect(within(dialog).queryByText("Downloads the whole repository")).toBeNull();
    await user.click(within(dialog).getByRole("checkbox", { name: /Read all packs/ }));
    const warning = within(dialog).getByRole("alert");
    expect(warning).toHaveTextContent("Downloads the whole repository");
    // Photos vault was measured: the warning names its size.
    expect(warning).toHaveTextContent(/about [\d.]+ GiB, as last measured/);
    expect(screen.getByTestId("maintenance-summary")).toHaveTextContent(
      "Runs restic repair index --read-all-packs on nas-01.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Repair index" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    expect(api.of<RunJobRequest>("RunJob")[0]).toMatchObject({
      workerId: fx.ids.nas,
      definition: {
        operation: {
          case: "resticRepairIndex",
          value: { repositoryId: m5.ids.photosVault, readAllPacks: true },
        },
      },
    });
  });

  it("leaves the size out of the warning for a repository never measured", async () => {
    const { user } = open(RepairIndexDialog, {}, m5.ids.officeLaptop);
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("checkbox", { name: /Read all packs/ }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent(
      /^Downloads the whole repositoryEvery pack file is read\. On cloud storage/,
    );
  });
});

describe("the maintenance dialogs' help", () => {
  it("links each dialog to its section of the docs", async () => {
    for (const [Dialog, href] of [
      [UnlockDialog, "/docs/restic#locks"],
      [RepairIndexDialog, "/docs/restic#repair-the-index"],
    ] as const) {
      const { unmount } = open(Dialog);
      const dialog = await screen.findByRole("dialog");
      const link = within(dialog).getByRole("link", { name: /^Help: Restic backups/ });
      expect(link).toHaveAttribute("href", href);
      expect(link).toHaveAttribute("target", "_blank");
      unmount();
    }
  });
});
