import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { JobStatus } from "@/gen/syncr/v1/api_pb";
import * as m5 from "@/mock/m5";
import { m5Api } from "@/test/m5-api";
import { beforeUnary, renderApp } from "@/test/render";

const now = Date.UTC(2026, 10, 10, 12);
const never = new Promise<void>(() => {});

// What an action refreshes afterwards may take long (a snapshot search takes
// up to a minute) or never answer: the action must not wait for it with its
// button ready for a second press.
describe("actions that queue a job do it once", { timeout: 30_000 }, () => {
  it("opens the restore's job at once, without searching the snapshots again", async () => {
    const user = userEvent.setup();
    const api = m5Api(now);
    const { router } = renderApp(
      `/repositories/${m5.ids.photosVault}/search?q=albums.json`,
      beforeUnary(api.transport, (m, n) =>
        (m === "FindInRepository" || m === "GetRepository") && n > 1 ? never : undefined,
      ),
    );
    await screen.findByText("Ready to search");
    await user.click(screen.getByRole("button", { name: "Search" }));
    const results = await screen.findByRole("region", { name: "Search results" });
    await user.click(within(results).getByRole("button", { name: /albums\.json/ }));
    await user.click(
      (await within(results).findAllByRole("button", { name: /^Restore… from/ }))[0],
    );
    const sheet = await screen.findByRole("dialog");
    await user.dblClick(within(sheet).getByRole("button", { name: "Start restore" }));
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/jobs\//));
    expect(api.of("RunJob")).toHaveLength(1);
    expect(api.of("FindInRepository")).toHaveLength(1);
  });

  it("opens the forget's job at once, without listing the snapshot again", async () => {
    const user = userEvent.setup();
    const api = m5Api(now, "admin", { maintenance: true });
    const snap = api.repo(m5.ids.nasDocs).snapshots[0];
    const { router } = renderApp(
      `/repositories/${m5.ids.nasDocs}/snapshots/${snap.id}`,
      beforeUnary(api.transport, (m, n) =>
        (m === "BrowseSnapshot" || m === "GetRepository") && n > 1 ? never : undefined,
      ),
    );
    await screen.findByRole("grid");
    await user.click(await screen.findByRole("button", { name: "Snapshot actions" }));
    await user.click(await screen.findByRole("menuitem", { name: "Forget snapshot…" }));
    const dialog = await screen.findByRole("dialog");
    await user.dblClick(within(dialog).getByRole("button", { name: "Forget snapshot" }));
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/jobs\//));
    expect(api.of("RunJob")).toHaveLength(1);
    expect(api.of("BrowseSnapshot")).toHaveLength(1);
  });

  it("runs a job again once", async () => {
    const user = userEvent.setup();
    const api = m5Api(now);
    const done = api.jobs.find(
      (j) => j.kind === "restic_check" && j.status === JobStatus.SUCCEEDED,
    )!;
    const { router } = renderApp(
      `/jobs/${done.id}`,
      beforeUnary(api.transport, (m, n) => (m === "GetJob" && n === 2 ? never : undefined)),
    );
    await user.dblClick(await screen.findByRole("button", { name: "Run again" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/jobs/" + api.jobs[0].id));
    expect(api.of("RunJob")).toHaveLength(1);
  });

  it("creates a repository once and opens it", async () => {
    const user = userEvent.setup();
    const api = m5Api(now);
    const { router } = renderApp(
      "/repositories/new",
      beforeUnary(api.transport, (m, n) => (m === "ListRepositories" && n > 1 ? never : undefined)),
    );
    await user.type(await screen.findByLabelText("Name"), "New vault");
    await user.click(screen.getByRole("combobox", { name: "Remote" }));
    await user.click(await screen.findByRole("option", { name: /^B2 offsite/ }));
    await user.type(screen.getByLabelText("Path"), "restic/new");
    await user.click(screen.getByRole("button", { name: "Generate" }));
    await user.dblClick(screen.getByRole("button", { name: "Create repository" }));
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/repositories\/(?!new)/));
    expect(api.of("CreateRepository")).toHaveLength(1);
  });
});
