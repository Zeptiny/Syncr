import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";
import { m5Api } from "@/test/m5-api";
import { renderApp } from "@/test/render";

import { makeJobDraft } from "./drafts";

const now = Date.UTC(2026, 10, 10, 12);

const kind = async (name: RegExp) =>
  within(await screen.findByRole("radiogroup", { name: "Kind of job" })).getByRole("radio", {
    name,
  });

/** again presses "Run a job" in the sidebar. */
const again = async (user: ReturnType<typeof userEvent.setup>) =>
  user.click(screen.getAllByRole("link", { name: "Run a job" })[0]);

describe("Run a job while its page is open", { timeout: 30_000 }, () => {
  it("empties a form prefilled from the URL, which keeps the form when its kind changes", async () => {
    const user = userEvent.setup();
    const { router } = renderApp(
      `/jobs/new?kind=restic_backup&repository=${m5.ids.photosVault}`,
      m5Api(now).transport,
    );
    expect(await kind(/^Backup/)).toBeChecked();
    await user.click(screen.getByRole("combobox", { name: /^Worker/ }));
    await user.click(await screen.findByRole("option", { name: /nas-01/ }));

    // The form's own change of the URL: everything stays.
    await user.click(await kind(/^Check/));
    await waitFor(() =>
      expect(router.state.location.search).toMatchObject({ kind: "restic_check" }),
    );
    expect(await kind(/^Check/)).toBeChecked();
    expect(screen.getByRole("combobox", { name: /^Worker/ })).toHaveTextContent("nas-01");
    expect(screen.getByRole("combobox", { name: /^Repository/ })).toHaveTextContent("Photos vault");

    await again(user);
    await waitFor(() => expect(router.state.location.search).toEqual({}));
    expect(await kind(/^Transfer/)).toBeChecked();
    expect(screen.getByRole("combobox", { name: /^Worker/ })).not.toHaveTextContent("nas-01");
  });

  it("empties a form filled from a draft, also once the URL says nothing of it", async () => {
    const user = userEvent.setup();
    const { router } = renderApp("/", m5Api(now).transport);
    const open = () =>
      act(() =>
        router.navigate({
          to: "/jobs/new",
          state: {
            jobDraft: makeJobDraft(
              {
                operation: {
                  case: "rcloneBisync",
                  value: { path1: { remoteId: "", path: "/srv/shared" } },
                },
              },
              fx.ids.nas,
            ),
          },
        }),
      );
    await open();
    expect(await screen.findByDisplayValue("/srv/shared")).toBeInTheDocument();
    await again(user);
    await waitFor(() => expect(screen.queryByDisplayValue("/srv/shared")).toBeNull());

    // The draft's form as a transfer has the address of a blank one.
    await open();
    expect(await screen.findByDisplayValue("/srv/shared")).toBeInTheDocument();
    await user.click(await kind(/^Transfer/));
    await waitFor(() => expect(router.state.location.state.jobDraft).toBeUndefined());
    expect(router.state.location.href).toBe("/jobs/new");
    expect(await screen.findByDisplayValue("/srv/shared")).toBeInTheDocument();
    await again(user);
    await waitFor(() => expect(screen.queryByDisplayValue("/srv/shared")).toBeNull());
  });
});
