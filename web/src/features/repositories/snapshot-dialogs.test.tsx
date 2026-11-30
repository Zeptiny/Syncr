import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import type { RunJobRequest } from "@/gen/syncr/v1/api_pb";
import type { ResticSnapshot } from "@/gen/syncr/v1/link_pb";
import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";
import { m5Api } from "@/test/m5-api";
import { renderInRouter } from "@/test/render";

import { remoteNames } from "./snapshot-origin";
import {
  ForgetSnapshotsDialog,
  TagSnapshotsDialog,
  type SnapshotDialogProps,
} from "./snapshot-dialogs";

const now = Date.UTC(2026, 10, 20, 12);
const short = (id: string) => id.slice(0, 8);

function open(
  Dialog: typeof ForgetSnapshotsDialog,
  pick: (snaps: ResticSnapshot[]) => ResticSnapshot[],
  props: Partial<SnapshotDialogProps> = {},
  repoId = m5.ids.photosVault,
) {
  const api = m5Api(now, "admin", { maintenance: true, remoteBackup: true });
  const state = api.repo(repoId);
  const snapshots = pick(state.snapshots);
  const view = renderInRouter(
    <Dialog
      open
      onOpenChange={() => {}}
      repository={state.repo}
      workers={api.workers}
      snapshots={snapshots}
      names={remoteNames(fx.remotes(now))}
      {...props}
    />,
    { transport: api.transport },
  );
  return { api, snapshots, user: userEvent.setup(), ...view };
}

describe("ForgetSnapshotsDialog", () => {
  it("lists the snapshots, warns, and forgets them on the chosen worker", async () => {
    const { api, snapshots, user, location } = open(ForgetSnapshotsDialog, (s) => s.slice(0, 3));
    const dialog = await screen.findByRole("dialog", { name: "Forget 3 snapshots?" });
    const list = within(dialog).getByRole("list", { name: "Snapshots to forget" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(3);
    for (const s of snapshots) expect(list).toHaveTextContent(short(s.id));
    expect(list).toHaveTextContent("/srv/photos");
    expect(within(dialog).getByRole("alert")).toHaveTextContent("This cannot be undone");
    expect(screen.getByTestId("maintenance-summary")).toHaveTextContent(
      "Forgets 3 snapshots on nas-01.",
    );

    await user.click(within(dialog).getByRole("switch", { name: "Prune afterwards" }));
    expect(screen.getByTestId("maintenance-summary")).toHaveTextContent(
      "Forgets 3 snapshots, then prunes on nas-01.",
    );
    await user.click(within(dialog).getByRole("button", { name: "Forget 3 snapshots" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    expect(api.of<RunJobRequest>("RunJob")[0]).toMatchObject({
      workerId: fx.ids.nas,
      definition: {
        operation: {
          case: "resticForgetSnapshots",
          value: {
            repositoryId: m5.ids.photosVault,
            snapshotIds: snapshots.map((s) => s.id),
            prune: true,
            dryRun: false,
          },
        },
      },
    });
    await waitFor(() => expect(location().pathname).toMatch(/^\/jobs\/job-/));
    expect(api.jobs[0].title).toBe("Forget 3 snapshots from Photos vault, then prune");
  });

  it("only lists what would go in a dry run", async () => {
    const { api, snapshots, user } = open(ForgetSnapshotsDialog, (s) => [s[4]]);
    const dialog = await screen.findByRole("dialog", {
      name: `Forget snapshot ${short(snapshots[0].id)}?`,
    });
    await user.click(within(dialog).getByRole("switch", { name: "Dry run" }));
    expect(within(dialog).queryByText("This cannot be undone")).toBeNull();
    expect(screen.getByTestId("maintenance-summary")).toHaveTextContent(
      `Lists what restic would forget of snapshot ${short(snapshots[0].id)} on nas-01.`,
    );
    await user.click(within(dialog).getByRole("button", { name: "Start dry run" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    expect(api.of<RunJobRequest>("RunJob")[0].definition?.operation.value).toMatchObject({
      snapshotIds: [snapshots[0].id],
      prune: false,
      dryRun: true,
    });
  });

  it("refuses more than 100 snapshots in one job", async () => {
    const api = m5Api(now, "admin", { maintenance: true });
    const state = api.repo(m5.ids.photosVault);
    const many = Array.from({ length: 101 }, (_, i) => ({
      ...state.snapshots[0],
      id: i.toString(16).padStart(64, "0"),
    }));
    const user = userEvent.setup();
    renderInRouter(
      <ForgetSnapshotsDialog
        open
        onOpenChange={() => {}}
        repository={state.repo}
        workers={api.workers}
        snapshots={many}
      />,
      { transport: api.transport },
    );
    const dialog = await screen.findByRole("dialog", { name: "Forget 101 snapshots?" });
    await user.click(within(dialog).getByRole("button", { name: "Forget 101 snapshots" }));
    expect(within(dialog).getByText("Select at most 100 snapshots at a time.")).toBeVisible();
    expect(api.of("RunJob")).toHaveLength(0);
  });
});

describe("TagSnapshotsDialog", () => {
  it("removes a current tag and adds a new one, saying restic gives a new ID", async () => {
    const { api, snapshots, user, location } = open(TagSnapshotsDialog, (s) => [s[0]]);
    const dialog = await screen.findByRole("dialog", {
      name: `Edit the tags of snapshot ${short(snapshots[0].id)}`,
    });
    expect(dialog).toHaveTextContent("restic writes each changed snapshot anew, under a new ID");
    const photos = within(dialog).getByRole("button", { name: "Remove photos" });
    expect(photos).toHaveAttribute("aria-pressed", "false");
    await user.click(photos);
    expect(photos).toHaveAttribute("aria-pressed", "true");
    const input = within(dialog).getByLabelText(/Add tags/);
    await user.type(input, "keep,");
    expect(within(dialog).getByRole("button", { name: "Remove tag keep" })).toBeInTheDocument();
    expect(screen.getByTestId("maintenance-summary")).toHaveTextContent(
      "Add keep to the snapshot and remove photos from it. It gets a new ID. Runs on nas-01.",
    );
    // A tag typed but not added yet is saved too.
    await user.type(input, "before-upgrade");
    await user.click(within(dialog).getByRole("button", { name: "Save tags" }));
    await waitFor(() => expect(api.of("RunJob")).toHaveLength(1));
    expect(api.of<RunJobRequest>("RunJob")[0]).toMatchObject({
      workerId: fx.ids.nas,
      definition: {
        operation: {
          case: "resticTag",
          value: {
            repositoryId: m5.ids.photosVault,
            snapshotIds: [snapshots[0].id],
            addTags: ["keep", "before-upgrade"],
            removeTags: ["photos"],
          },
        },
      },
    });
    await waitFor(() => expect(location().pathname).toMatch(/^\/jobs\/job-/));
  });

  it("refuses Syncr's tag and a change that changes nothing", async () => {
    const { api, user } = open(TagSnapshotsDialog, (s) => s.slice(0, 2));
    const dialog = await screen.findByRole("dialog", { name: "Edit the tags of 2 snapshots" });
    // Both have "photos": its chip counts them.
    expect(within(dialog).getByRole("button", { name: "Remove photos" })).toHaveTextContent(
      "photos2 of 2",
    );
    const input = within(dialog).getByLabelText(/Add tags/);
    await user.type(input, "syncr-remote:abc{Enter}");
    expect(
      within(dialog).getByText("Tags cannot start with “syncr-remote:”: Syncr manages that tag."),
    ).toBeVisible();
    await user.clear(input);
    await user.click(within(dialog).getByRole("button", { name: "Save tags" }));
    expect(within(dialog).getByText("Add or remove at least one tag.")).toBeVisible();
    await user.type(input, "photos{Enter}");
    await user.click(within(dialog).getByRole("button", { name: "Save tags" }));
    expect(
      within(dialog).getByText("Nothing changes: the snapshots' tags are already like that."),
    ).toBeVisible();
    expect(api.of("RunJob")).toHaveLength(0);
  });

  it("shows the tag of a snapshot of a remote, which cannot be changed", async () => {
    const { user } = open(
      TagSnapshotsDialog,
      (s) => [s[0]],
      {},
      "7c3a9e1f-5b2d-4e8a-9f1c-0d2e3f4a5b81",
    );
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("From Nextcloud");
    expect(within(dialog).getByText(/set by Syncr, cannot be changed/)).toBeInTheDocument();
    expect(within(dialog).queryByRole("button", { name: /Remove syncr-remote/ })).toBeNull();
    await user.type(within(dialog).getByLabelText(/Add tags/), "keep{Enter}");
    expect(within(dialog).getByRole("button", { name: "Remove tag keep" })).toBeInTheDocument();
  });
});

describe("the snapshot dialogs' help", () => {
  it("links each dialog to its section of the docs", async () => {
    for (const [Dialog, href] of [
      [ForgetSnapshotsDialog, "/docs/restic#forget-or-tag-a-snapshot"],
      [TagSnapshotsDialog, "/docs/restic#snapshot-tags"],
    ] as const) {
      const { unmount } = open(Dialog, (s) => s.slice(0, 1));
      const dialog = await screen.findByRole("dialog");
      expect(within(dialog).getByRole("link", { name: /^Help: Restic backups/ })).toHaveAttribute(
        "href",
        href,
      );
      unmount();
    }
  });
});
