import { Code, ConnectError } from "@connectrpc/connect";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";
import { m5Api } from "@/test/m5-api";
import { beforeUnary, renderApp } from "@/test/render";

const now = Date.UTC(2026, 10, 10, 12);
const repository = `/repositories/${m5.ids.photosVault}`;

type User = ReturnType<typeof userEvent.setup>;

/** address fills in the ID of a backup and of a snapshot. */
const address = (path: string, api: ReturnType<typeof m5Api>) =>
  path
    .replace("JOB", api.jobs.find((j) => j.definition?.operation.case === "resticBackup")!.id)
    .replace("SNAPSHOT", api.repo(m5.ids.photosVault).snapshots[0].id);

/** typeIn types into a field and returns a check that the text is still there. */
const typeIn = (label: RegExp | string) => async (user: User) => {
  await user.type(await screen.findByLabelText(label), "typed");
  return () => {
    expect(screen.getByLabelText<HTMLInputElement>(label).value).toContain("typed");
  };
};

// The pages of repositories, files and "Run again" (features/failed-refetch
// has the others): each holds something a user is in the middle of. Its data
// is asked for again when the window gets the focus, or when a job ends.
describe("a failed refetch leaves the page as it is", { timeout: 30_000 }, () => {
  it.each<[string, string, string, (user: User) => Promise<() => void>]>([
    ["Run again with changes", "/jobs/new?from=JOB", "GetJob", typeIn("Path to back up 1")],
    ["a repository's settings", `${repository}?tab=settings`, "GetRepository", typeIn("Name")],
    [
      "a restore from a snapshot",
      `${repository}/snapshots/SNAPSHOT`,
      "GetRepository",
      async (user) => {
        await user.click(await screen.findByRole("button", { name: "Restore whole snapshot" }));
        return typeIn("Target folder")(user);
      },
    ],
    [
      "a comparison",
      `${repository}/compare?to=SNAPSHOT`,
      "GetRepository",
      async () => {
        await screen.findByRole("button", { name: "Swap the snapshots" });
        return () => {
          expect(screen.getByRole("button", { name: "Swap the snapshots" })).toBeInTheDocument();
        };
      },
    ],
    ["a snapshot search", `${repository}/search`, "GetRepository", typeIn("Pattern")],
    ["a worker's files", `/workers/${fx.ids.nas}/files?path=%2Fsrv`, "GetWorker", typeIn("Path")],
    ["a remote's files", `/remotes/${fx.ids.b2}/files`, "GetRemote", typeIn("Path")],
  ])("%s", async (_name, path, method, use) => {
    const api = m5Api(now);
    let failed = 0;
    let failure: Code | undefined;
    const { queryClient } = renderApp(
      address(path, api),
      beforeUnary(api.transport, (name) => {
        if (failure === undefined || name !== method) return;
        failed++;
        throw new ConnectError("failed", failure);
      }),
    );
    const stays = await use(userEvent.setup());
    failure = Code.Internal;
    await act(() => queryClient.refetchQueries({ type: "active" }));
    await waitFor(() => expect(failed).toBeGreaterThan(0));
    expect(screen.queryByText("Couldn't load this")).not.toBeInTheDocument();
    stays();

    // What the page is about is gone; a job run again does not need the old one.
    failure = Code.NotFound;
    await act(() => queryClient.refetchQueries({ type: "active" }));
    if (method === "GetJob") stays();
    else expect(await screen.findByText("Couldn't load this")).toBeInTheDocument();
  });

  it("but a page without data says what went wrong", async () => {
    const api = m5Api(now);
    renderApp(
      address("/jobs/new?from=JOB", api),
      beforeUnary(api.transport, (name) => {
        if (name === "GetJob") throw new ConnectError("the database is away", Code.Internal);
      }),
    );
    expect(await screen.findByText("Couldn't load this")).toBeInTheDocument();
  });
});
