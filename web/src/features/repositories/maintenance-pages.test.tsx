import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import type { RunJobRequest } from "@/gen/syncr/v1/api_pb";
import type { RefreshRepositoryStatsRequest } from "@/gen/syncr/v1/restic_pb";
import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";
import { m5Api } from "@/test/m5-api";
import { renderApp } from "@/test/render";

const now = Date.now();
const ARCHIVE_2019 = "7d3a1c9e-5b2f-4a6d-8c1e-3f5a7b9d1e05";

/** size is the repository page's "Data in snapshots" figure. */
const size = () => screen.findByRole("group", { name: "Data in snapshots" });

// These tests drive whole pages through the router, which is slow under a
// parallel run.
describe("a repository's maintenance and size", { timeout: 30_000 }, () => {
  it("shows the measured size: stored, uncompressed, saving, blobs and when", async () => {
    const api = m5Api(now, "admin", { maintenance: true });
    renderApp(`/repositories/${m5.ids.photosVault}`, api.transport);
    const card = await size();
    expect(card).toHaveTextContent(/Data in snapshots[\d.]+ GiB/);
    expect(card).toHaveTextContent("deduplicated and compressed");
    expect(card).toHaveTextContent(/[\d.]+ GiB uncompressed/);
    expect(card).toHaveTextContent(/33% saved, [\d,]+ blobs/);
    expect(card).toHaveTextContent("measured 2 days ago");
    expect(card).not.toHaveTextContent("out of date");
    expect(
      within(card).getByRole("link", {
        name: "What Data in snapshots counts (opens in a new tab)",
      }),
    ).toHaveAttribute("href", "/docs/restic#repository-size");
  });

  it("marks a size a job changed since it was measured", async () => {
    const api = m5Api(now, "admin", { maintenance: true });
    renderApp(`/repositories/${m5.ids.nasDocs}`, api.transport);
    expect(await size()).toHaveTextContent(/measured 7 days ago, out of date$/);
  });

  it("measures a repository never measured, through a worker Syncr chooses", async () => {
    const user = userEvent.setup();
    const api = m5Api(now, "admin", { maintenance: true });
    renderApp(`/repositories/${m5.ids.officeLaptop}`, api.transport);
    const card = await size();
    expect(card).toHaveTextContent("Data in snapshots–not measured yet");
    await user.click(within(card).getByRole("button", { name: "Measure" }));
    await waitFor(() => expect(card).toHaveTextContent("measured just now"));
    expect(card).toHaveTextContent(/^Data in snapshots[\d.]+ GiBdeduplicated and compressed/);
    expect(api.of<RefreshRepositoryStatsRequest>("RefreshRepositoryStats")).toMatchObject([
      { repositoryId: m5.ids.officeLaptop, workerId: "" },
    ]);
    expect(await screen.findByText("Measured Office laptop through nas-01")).toBeInTheDocument();
  });

  it("measures through a chosen worker, and shows the API's error as it is", async () => {
    const user = userEvent.setup();
    const api = m5Api(now, "admin", { maintenance: true });
    renderApp(`/repositories/${ARCHIVE_2019}`, api.transport);
    const card = await size();
    await user.click(
      within(card).getByRole("button", { name: "Measure through a worker you choose" }),
    );
    expect(await screen.findByRole("menuitem", { name: /backup-host.*outdated/ })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await user.click(screen.getByRole("menuitem", { name: "nas-01" }));
    const alert = await screen.findByText(/^Couldn't measure the repository:/);
    expect(alert).toHaveTextContent(
      `Couldn't measure the repository: Refresh repository stats of repository ${ARCHIVE_2019}: measure the repository: unavailable: restic stats did not finish within 45s on worker "nas-01"; the repository's cache on that worker may be cold: try again on the worker that runs the repository's backups`,
    );
    expect(api.of<RefreshRepositoryStatsRequest>("RefreshRepositoryStats")).toMatchObject([
      { repositoryId: ARCHIVE_2019, workerId: fx.ids.nas },
    ]);
    // The size measured a month before stays.
    expect(card).toHaveTextContent(/GiB uncompressed.*measured \d+ \w+ \d{4}$/);
  });

  it("offers maintenance from a menu, off while the data is being deleted", async () => {
    const user = userEvent.setup();
    const api = m5Api(now, "admin", { maintenance: true });
    const { unmount } = renderApp(`/repositories/${m5.ids.nasDocs}`, api.transport);
    const main = within(await screen.findByRole("main"));
    await user.click(await main.findByRole("button", { name: "Maintenance" }));
    expect(screen.getAllByRole("menuitem").map((m) => m.textContent)).toEqual([
      "Remove stale locks…",
      "Repair index…",
      "Prune…",
    ]);
    expect(screen.getByRole("menuitem", { name: "Prune…" })).toHaveAttribute(
      "href",
      `/jobs/new?kind=restic_prune&repository=${m5.ids.nasDocs}`,
    );
    await user.click(screen.getByRole("menuitem", { name: "Repair index…" }));
    expect(
      await screen.findByRole("dialog", { name: "Repair the index of NAS documents?" }),
    ).toBeInTheDocument();
    unmount();

    renderApp(`/repositories/${m5.ids.oldLaptop}`, api.transport);
    const locked = within(await screen.findByRole("main"));
    expect(await locked.findByRole("button", { name: "Maintenance" })).toBeDisabled();
    expect(within(await size()).getByRole("button", { name: "Measure" })).toBeDisabled();
  });

  it("forgets the snapshots ticked in the list", async () => {
    const user = userEvent.setup();
    const api = m5Api(now, "admin", { maintenance: true });
    const snaps = api.repo(m5.ids.photosVault).snapshots;
    const { router } = renderApp(`/repositories/${m5.ids.photosVault}`, api.transport);
    const table = await screen.findByRole("table", { name: "Snapshots" });
    await waitFor(() => expect(within(table).getAllByRole("row")).toHaveLength(31));
    for (const s of [snaps[1], snaps[2]])
      await user.click(
        within(table).getByRole("checkbox", { name: `Select snapshot ${s.id.slice(0, 8)}` }),
      );
    const bar = screen.getByRole("region", { name: "Selected snapshots" });
    expect(bar).toHaveTextContent("2 selected");
    // Ticking a row does not open the snapshot.
    expect(router.state.location.pathname).toBe(`/repositories/${m5.ids.photosVault}`);
    await user.click(within(bar).getByRole("button", { name: "Forget 2 snapshots…" }));
    const dialog = await screen.findByRole("dialog", { name: "Forget 2 snapshots?" });
    await user.click(within(dialog).getByRole("button", { name: "Forget 2 snapshots" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    expect(api.of<RunJobRequest>("RunJob")[0].definition?.operation).toMatchObject({
      case: "resticForgetSnapshots",
      value: { snapshotIds: [snaps[1].id, snaps[2].id] },
    });
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/jobs\/job-/));
  });

  it("edits the tags of one snapshot from its row's menu, and of all ticked ones", async () => {
    const user = userEvent.setup();
    const api = m5Api(now, "admin", { maintenance: true });
    const snaps = api.repo(m5.ids.photosVault).snapshots;
    renderApp(`/repositories/${m5.ids.photosVault}`, api.transport);
    const table = await screen.findByRole("table", { name: "Snapshots" });
    await waitFor(() => expect(within(table).getAllByRole("row")).toHaveLength(31));
    await user.click(
      within(table).getByRole("button", {
        name: `Actions for snapshot ${snaps[0].id.slice(0, 8)}`,
      }),
    );
    await user.click(await screen.findByRole("menuitem", { name: "Edit tags…" }));
    const one = await screen.findByRole("dialog", {
      name: `Edit the tags of snapshot ${snaps[0].id.slice(0, 8)}`,
    });
    await user.click(within(one).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    await user.click(within(table).getByRole("checkbox", { name: "Select every snapshot listed" }));
    const bar = screen.getByRole("region", { name: "Selected snapshots" });
    expect(bar).toHaveTextContent("30 selected");
    await user.click(within(bar).getByRole("button", { name: "Edit tags…" }));
    expect(
      await screen.findByRole("dialog", { name: "Edit the tags of 30 snapshots" }),
    ).toBeInTheDocument();
  });
});
