import type { Transport } from "@connectrpc/connect";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import type { RunJobRequest } from "@/gen/syncr/v1/api_pb";
import type {
  BrowseSnapshotRequest,
  ListSnapshotsRequest,
  ListSnapshotsResponse,
} from "@/gen/syncr/v1/restic_pb";
import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";
import { m5Api } from "@/test/m5-api";
import { renderApp } from "@/test/render";

const now = Date.UTC(2026, 10, 10, 12);

function open(index: number, path = "/srv/photos") {
  const api = m5Api(now);
  const snaps = api.repo(m5.ids.photosVault).snapshots;
  // The second snapshot comes from another host and paths.
  snaps[1].host = "laptop";
  snaps[1].paths = ["/home/ada"];
  const view = renderApp(
    `/repositories/${m5.ids.photosVault}/snapshots/${snaps[index].id}?path=${encodeURIComponent(path)}`,
    api.transport,
  );
  return { api, snaps, user: userEvent.setup(), ...view };
}

describe("snapshot browser", () => {
  it("switches to a newer snapshot of the same host and paths, keeping the folder", async () => {
    const { snaps, user, router } = open(2);
    await screen.findByRole("grid", { name: "Contents of /srv/photos" });
    // The laptop's snapshot in between is skipped.
    const newer = await screen.findByRole("button", { name: /^Newer snapshot, / });
    await user.click(newer);
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(
        `/repositories/${m5.ids.photosVault}/snapshots/${snaps[0].id}`,
      ),
    );
    expect(router.state.location.search).toEqual({ path: "/srv/photos" });
    expect(screen.getByRole("button", { name: "Newer snapshot" })).toBeDisabled();

    await user.click(screen.getByRole("button", { name: "Choose a snapshot" }));
    const menu = await screen.findByRole("menu");
    const labels = within(menu)
      .getAllByText(/^(Same host and paths|Other snapshots)$/)
      .map((e) => e.textContent);
    expect(labels).toEqual(["Same host and paths", "Other snapshots"]);
    expect(within(menu).getAllByRole("menuitemradio")).toHaveLength(30);
    await user.click(within(menu).getByRole("menuitemradio", { name: /laptop/ }));
    await waitFor(() =>
      expect(router.state.location.pathname).toBe(
        `/repositories/${m5.ids.photosVault}/snapshots/${snaps[1].id}`,
      ),
    );
    expect(router.state.location.search).toEqual({ path: "/srv/photos" });
  });

  it("lists through the chosen worker and keeps it in the URL", async () => {
    const { api, user, router } = open(0);
    await screen.findByRole("grid", { name: "Contents of /srv/photos" });
    await user.click(await screen.findByRole("button", { name: /^Listing worker: nas-01/ }));
    await user.click(await screen.findByRole("menuitemradio", { name: "backup-host" }));
    await waitFor(() =>
      expect(router.state.location.search).toEqual({
        path: "/srv/photos",
        worker: fx.ids.backupHost,
      }),
    );
    await waitFor(() =>
      expect(api.of<BrowseSnapshotRequest>("BrowseSnapshot").at(-1)).toMatchObject({
        workerId: fx.ids.backupHost,
        path: "/srv/photos",
      }),
    );
  });

  it("shows a folder the snapshot lacks and climbs to the nearest parent", async () => {
    const { user, router } = open(0, "/srv/photos/1999/12");
    expect(await screen.findByText("This folder isn't here")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Go to the nearest parent" }));
    await waitFor(() => expect(router.state.location.search).toEqual({ path: "/srv/photos" }));
    expect(await screen.findByRole("button", { name: "2026" })).toBeInTheDocument();
  });

  it("restores what the tray holds, leaving items inside a selected folder to it", async () => {
    const { api, user } = open(0);
    const grid = await screen.findByRole("grid", { name: "Contents of /srv/photos" });
    await user.click(await within(grid).findByRole("checkbox", { name: "Select README.txt" }));
    await user.click(within(grid).getByRole("button", { name: "2026" }));
    const inner = await screen.findByRole("grid", { name: "Contents of /srv/photos/2026" });
    await user.click(await within(inner).findByRole("checkbox", { name: "Select 01" }));
    await user.click(screen.getByRole("button", { name: "Up one folder" }));
    const back = await screen.findByRole("grid", { name: "Contents of /srv/photos" });
    await user.click(await within(back).findByRole("checkbox", { name: "Select 2026" }));
    const tray = screen.getByRole("region", { name: "Selection" });
    expect(within(tray).getByText("in 2026")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Restore selected (3)" }));
    const sheet = await screen.findByRole("dialog");
    await user.click(within(sheet).getByRole("button", { name: "Start restore" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    expect(api.of<RunJobRequest>("RunJob")[0].definition?.operation?.value).toMatchObject({
      paths: ["/srv/photos/README.txt", "/srv/photos/2026"],
    });
  });

  it("restores a row from its menu, also back to its original location", async () => {
    const { api, user } = open(0);
    const grid = await screen.findByRole("grid", { name: "Contents of /srv/photos" });
    await user.click(await within(grid).findByRole("button", { name: "Actions for README.txt" }));
    const menu = await screen.findByRole("menu");
    expect(
      within(menu)
        .getAllByRole("menuitem")
        .map((m) => m.textContent),
    ).toEqual(["Restore…", "Restore to original location…", "Show versions", "Copy path"]);
    await user.click(within(menu).getByRole("menuitem", { name: "Restore to original location…" }));
    const sheet = await screen.findByRole("dialog", { name: /^Restore from snapshot/ });
    expect(within(sheet).getByText("1 item")).toBeInTheDocument();
    expect(within(sheet).getByLabelText("Target folder")).toHaveValue("/srv/photos");
    await user.click(within(sheet).getByRole("button", { name: "Start restore" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    expect(api.of<RunJobRequest>("RunJob")[0].definition?.operation?.value).toMatchObject({
      subfolder: "/srv/photos",
      paths: ["/srv/photos/README.txt"],
      excludes: [],
    });
  });

  describe("of a snapshot the cached list lacks", () => {
    /**
     * openUnlisted opens the newest snapshot, which the list has only once
     * a worker made it again (listed); answer lets that request end.
     */
    function openUnlisted(tags: string[], listed = true) {
      const api = m5Api(now);
      const [snapshot] = api.repo(m5.ids.photosVault).snapshots;
      snapshot.tags = tags;
      let has = false;
      let answer!: () => void;
      const asked = new Promise<void>((resolve) => (answer = resolve));
      const transport: Transport = {
        ...api.transport,
        unary: async (method, signal, timeoutMs, header, input, context) => {
          const refresh = "refresh" in input && input.refresh === true;
          if (refresh) await asked;
          const res = await api.transport.unary(method, signal, timeoutMs, header, input, context);
          if (refresh) has = listed;
          if (method.name === "ListSnapshots" && !has) {
            const message = res.message as unknown as ListSnapshotsResponse;
            message.snapshots = message.snapshots.filter((s) => s.id !== snapshot.id);
          }
          return res;
        },
      };
      renderApp(
        `/repositories/${m5.ids.photosVault}/snapshots/${snapshot.id}?path=%2Fsrv%2Fphotos`,
        transport,
      );
      return { api, answer, user: userEvent.setup() };
    }

    const refreshes = (api: ReturnType<typeof m5Api>) =>
      api.of<ListSnapshotsRequest>("ListSnapshots").filter((r) => r.refresh);

    const rowMenu = async (user: ReturnType<typeof userEvent.setup>) => {
      await user.click(await screen.findByRole("button", { name: "Actions for README.txt" }));
      const labels = within(await screen.findByRole("menu"))
        .getAllByRole("menuitem")
        .map((m) => m.textContent);
      await user.keyboard("{Escape}");
      return labels;
    };
    const elsewhere = ["Restore…", "Show versions", "Copy path"];

    it("offers no original location until the list has it", async () => {
      const { api, answer, user } = openUnlisted(["photos"]);
      expect(await screen.findByText(/Listing the repository's snapshots again/)).toBeVisible();
      expect(await rowMenu(user)).toEqual(elsewhere);
      // Nor in the sheet, for the open folder.
      await user.click(screen.getByRole("button", { name: /^Restore this folder/ }));
      const sheet = await screen.findByRole("dialog", { name: /^Restore from snapshot/ });
      expect(within(sheet).queryByRole("button", { name: /original location/ })).toBeNull();
      await user.click(within(sheet).getByRole("button", { name: "Cancel" }));

      answer();
      await waitFor(() => expect(screen.queryByText(/not in the last listing/)).toBeNull());
      expect(await rowMenu(user)).toContain("Restore to original location…");
      expect(refreshes(api)).toEqual([expect.objectContaining({ workerId: "" })]);
    });

    it("never offers one for a snapshot of a remote", async () => {
      const { answer, user } = openUnlisted([`syncr-remote:${fx.ids.b2}`]);
      expect(await rowMenu(user)).toEqual(elsewhere);
      answer();
      expect((await screen.findAllByText(/^From /)).length).toBeGreaterThan(0);
      expect(await rowMenu(user)).toEqual(elsewhere);
    });

    it("asks for the list once, and says that the snapshot is not there", async () => {
      const { api, answer, user } = openUnlisted(["photos"], false);
      answer();
      expect(await screen.findByText(/it may have been forgotten/)).toBeVisible();
      expect(await rowMenu(user)).toEqual(elsewhere);
      expect(refreshes(api)).toHaveLength(1);
    });
  });

  it("restores a row as an item", async () => {
    const { user } = open(0);
    const grid = await screen.findByRole("grid", { name: "Contents of /srv/photos" });
    await user.click(await within(grid).findByRole("button", { name: "Actions for 2026" }));
    await user.click(await screen.findByRole("menuitem", { name: "Restore…" }));
    const sheet = await screen.findByRole("dialog", { name: /^Restore from snapshot/ });
    expect(within(sheet).getByText("/srv/photos/2026")).toBeInTheDocument();
    expect(
      within(sheet).getByText(/Files keep their original path under the target/),
    ).toBeInTheDocument();
  });

  it("lists nothing on a repository on a worker's disk before the backends are known", async () => {
    let release!: () => void;
    const known = new Promise<void>((resolve) => (release = resolve));
    const api = m5Api(now, "admin", {
      backends: async () => {
        await known;
        return { backends: fx.backends };
      },
    });
    const state = api.repo(m5.ids.photosVault);
    state.repo.remote = {
      ...state.repo.remote!,
      id: fx.ids.media,
      name: "Media disk",
      backendType: "local",
    };
    renderApp(
      `/repositories/${m5.ids.photosVault}/snapshots/${state.snapshots[0].id}?path=%2Fsrv%2Fphotos`,
      api.transport,
    );
    await waitFor(() => expect(api.of("GetRepository").length).toBeGreaterThan(0));
    await new Promise((resolve) => setTimeout(resolve, 50));
    // Without the descriptors the page cannot tell the repository is local:
    // it must not list through a worker Syncr would pick.
    expect(api.of("BrowseSnapshot")).toEqual([]);

    release();
    expect(
      await screen.findByText(
        "This repository is on a worker's disk: choose that worker above to list the snapshot.",
      ),
    ).toBeInTheDocument();
    expect(api.of("BrowseSnapshot")).toEqual([]);
  });
});
