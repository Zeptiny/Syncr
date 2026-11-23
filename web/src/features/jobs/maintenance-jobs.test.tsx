import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import type { RunJobRequest } from "@/gen/syncr/v1/api_pb";
import * as maintenanceMock from "@/mock/maintenance";
import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";
import { m5Api } from "@/test/m5-api";
import { renderApp } from "@/test/render";

const now = Date.now();

function page(jobId: string) {
  const api = m5Api(now, "admin", { maintenance: true });
  const view = renderApp(`/jobs/${jobId}`, api.transport);
  return { api, user: userEvent.setup(), ...view };
}

/** noRerun checks that a maintenance job offers no form: it starts from its dialogs. */
function noRerun() {
  const main = within(screen.getByRole("main"));
  for (const name of ["Run again", "Edit and run", "Schedule"])
    expect(main.queryByRole("button", { name })).toBeNull();
  expect(main.queryByRole("link", { name: "Edit and run" })).toBeNull();
}

// These tests drive whole pages through the router, which is slow under a
// parallel run.
describe("maintenance jobs on the job page", { timeout: 30_000 }, () => {
  it("offers to remove the locks after a prune met one, on the job's worker", async () => {
    const { api, user, router } = page(maintenanceMock.ids.lockedPrune);
    const main = within(await screen.findByRole("main"));
    expect(await main.findByText(/^Repository locked/)).toHaveTextContent("(exit code 11)");
    expect(main.getByText(/Another restic run holds a lock on the repository/)).toBeVisible();
    expect(main.getByText(/lock held by PID 48213 on ada-laptop/)).toBeVisible();
    expect(await main.findByRole("link", { name: /^Help: Restic backups/ })).toHaveAttribute(
      "href",
      "/docs/restic#locks",
    );
    await user.click(await main.findByRole("button", { name: "Remove stale locks…" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Remove stale locks from NAS documents?",
    });
    expect(within(dialog).getByRole("combobox", { name: "Worker" })).toHaveTextContent("nas-01");
    await user.click(within(dialog).getByRole("checkbox", { name: /Remove all locks/ }));
    await user.click(within(dialog).getByRole("button", { name: "Remove all locks" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    expect(api.of<RunJobRequest>("RunJob")[0]).toMatchObject({
      workerId: fx.ids.nas,
      definition: {
        operation: {
          case: "resticUnlock",
          value: { repositoryId: m5.ids.nasDocs, removeAll: true },
        },
      },
    });
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/jobs\/job-/));
  });

  it("offers to repair the index after a prune found it damaged", async () => {
    const { user } = page(maintenanceMock.ids.brokenPrune);
    const main = within(await screen.findByRole("main"));
    expect(await main.findByText(/^Index repair needed/)).toBeVisible();
    expect(main.getByText(/The prune stopped before it deleted anything/)).toBeVisible();
    expect(await main.findByRole("link", { name: /^Help: Restic backups/ })).toHaveAttribute(
      "href",
      "/docs/restic#repair-the-index",
    );
    await user.click(await main.findByRole("button", { name: "Repair index…" }));
    expect(
      await screen.findByRole("dialog", { name: "Repair the index of NAS documents?" }),
    ).toBeInTheDocument();
  });

  it("offers to repair the index when a check suggests it", async () => {
    const { user } = page(m5.ids.failedCheck);
    const card = (await screen.findByRole("heading", { name: "Check result" })).closest("section")!;
    expect(card).toHaveTextContent("2 errors found");
    expect(card).toHaveTextContent("restic suggests repairing the index.");
    await user.click(await within(card).findByRole("button", { name: "Repair index…" }));
    expect(
      await screen.findByRole("dialog", { name: "Repair the index of Photos vault?" }),
    ).toBeInTheDocument();
  });

  it("shows what an unlock removed and left", async () => {
    page(maintenanceMock.ids.unlock);
    const card = (await screen.findByRole("heading", { name: "Unlock result" })).closest(
      "section",
    )!;
    expect(card).toHaveTextContent("Removed1locks");
    expect(card).toHaveTextContent("Remaining0locks");
    expect(card).toHaveTextContent("The repository has no locks left");
    // The card shows every summary line: no Summary panel.
    expect(screen.queryByRole("heading", { name: "Summary" })).toBeNull();
    expect(screen.getByText("removes all locks")).toBeInTheDocument();
    noRerun();
  });

  it("shows how long a maintenance job ran, and no transfer counters", async () => {
    page(maintenanceMock.ids.unlock);
    const main = within(await screen.findByRole("main"));
    await main.findByRole("heading", { name: "Unlock result" });
    expect(main.getByText("Duration")).toBeVisible();
    for (const label of ["Processed", "Files", "Average speed", "Errors", "Checks and deletes"])
      expect(main.queryByText(label)).toBeNull();
    expect(main.queryByRole("heading", { name: "Throughput" })).toBeNull();
  });

  it("shows how the index was repaired", async () => {
    page(maintenanceMock.ids.repairIndex);
    const card = (await screen.findByRole("heading", { name: "Index repair result" })).closest(
      "section",
    )!;
    expect(card).toHaveTextContent("ModeStandard");
    expect(card).toHaveTextContent("Run a check to find out whether data is missing");
    noRerun();
  });

  it("shows the snapshots a forget removed", async () => {
    const { api } = page(maintenanceMock.ids.forgetOne);
    const job = api.jobs.find((j) => j.id === maintenanceMock.ids.forgetOne)!;
    const id =
      job.definition?.operation.case === "resticForgetSnapshots"
        ? job.definition.operation.value.snapshotIds[0]
        : "";
    const card = (await screen.findByRole("heading", { name: "Forget result" })).closest(
      "section",
    )!;
    expect(card).toHaveTextContent("Removed1snapshots");
    expect(card).not.toHaveTextContent("Kept");
    expect(card).toHaveTextContent(`Removed snapshots${id.slice(0, 8)}`);
    expect(
      screen.getByRole("heading", { name: `Forget snapshot ${id.slice(0, 8)} from NAS documents` }),
    ).toBeInTheDocument();
    noRerun();
  });

  it("links each retagged snapshot's new ID to the browser", async () => {
    const { api } = page(maintenanceMock.ids.tag);
    const card = (await screen.findByRole("heading", { name: "Tag result" })).closest("section")!;
    expect(card).toHaveTextContent("Changed1snapshots");
    expect(card).toHaveTextContent("restic wrote each changed snapshot anew, under a new ID");
    const job = api.jobs.find((j) => j.id === maintenanceMock.ids.tag)!;
    const change =
      job.output?.output.case === "resticTag" ? job.output.output.value.changes[0] : undefined;
    expect(change).toBeDefined();
    const link = within(card).getByRole("link", {
      name: `Browse snapshot ${change!.newSnapshotId.slice(0, 8)}`,
    });
    expect(link).toHaveAttribute(
      "href",
      `/repositories/${m5.ids.nasDocs}/snapshots/${change!.newSnapshotId}`,
    );
    expect(card).toHaveTextContent(change!.oldSnapshotId.slice(0, 8));
    // The new snapshot is the one the repository lists now, with its tag.
    const snap = api.repo(m5.ids.nasDocs).snapshots.find((s) => s.id === change!.newSnapshotId);
    expect(snap?.tags).toContain("keep");
    expect(screen.getByText("adds keep")).toBeInTheDocument();
    noRerun();
  });

  it("shows the warning of a prune that removed a stale lock first", async () => {
    page(maintenanceMock.ids.stalePrune);
    expect(await screen.findByText("1 warning")).toBeInTheDocument();
    expect(screen.getByText(maintenanceMock.messages.staleWarning)).toBeInTheDocument();
  });

  it("lets the jobs list filter by the maintenance kinds", async () => {
    const user = userEvent.setup();
    const api = m5Api(now, "admin", { maintenance: true });
    renderApp("/jobs", api.transport);
    await user.click(await screen.findByRole("combobox", { name: "Kind" }));
    for (const label of ["Unlock", "Repair index", "Forget snapshots", "Tag snapshots"])
      expect(await screen.findByRole("option", { name: label })).toBeInTheDocument();
  });
});
