import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { create } from "@bufbuild/protobuf";

import { WorkerSchema, type RunJobRequest } from "@/gen/syncr/v1/api_pb";
import { RepositoryCreateMode, type CreateRepositoryRequest } from "@/gen/syncr/v1/restic_pb";
import * as copyMock from "@/mock/copy";
import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";
import { m5Api } from "@/test/m5-api";
import { renderApp } from "@/test/render";

import { emptyRepositoryForm, validateRepositoryForm } from "./repository-form";

const now = Date.now();
const short = (id: string) => id.slice(0, 8);

function api() {
  return m5Api(now, "admin", { maintenance: true, copy: true });
}

// These tests drive whole pages through the router, which is slow under a
// parallel run.
describe("copies on the repository pages", { timeout: 30_000 }, () => {
  it("copies a repository's snapshots to another one, or another one's into it", async () => {
    const user = userEvent.setup();
    const a = api();
    const { router } = renderApp(`/repositories/${copyMock.ids.offsite}`, a.transport);
    await user.click(await screen.findByRole("button", { name: "Copy" }));
    expect(await screen.findByRole("menuitem", { name: "Copy snapshots to…" })).toHaveAttribute(
      "href",
      `/jobs/new?kind=restic_copy&repository=${copyMock.ids.offsite}`,
    );
    await user.click(screen.getByRole("menuitem", { name: "Copy snapshots from…" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/jobs/new"));
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: /^To/ })).toHaveTextContent(copyMock.OFFSITE),
    );
    expect(screen.getByRole("combobox", { name: /^From/ })).toHaveTextContent(
      "Choose a repository",
    );
  });

  it("shows which way each copy goes, among the repository's jobs and schedules", async () => {
    const user = userEvent.setup();
    const a = api();
    const view = renderApp(`/repositories/${m5.ids.nasDocs}?tab=jobs`, a.transport);
    const table = await screen.findByRole("table", { name: "Jobs" });
    const rows = await within(table).findAllByRole("row", {
      name: "Copy snapshots from NAS documents to Offsite B2",
    });
    expect(rows.length).toBeGreaterThan(0);
    expect(rows[0]).toHaveTextContent("Copy to Offsite B2");
    await user.click(screen.getByRole("tab", { name: /^Schedules/ }));
    const item = await screen.findByRole("link", { name: /Daily offsite copy/ });
    expect(item).toHaveTextContent(/Copy to Offsite B2, /);
    expect(screen.getByRole("link", { name: "Copy snapshots" })).toHaveAttribute(
      "href",
      `/schedules/new?kind=restic_copy&repository=${m5.ids.nasDocs}`,
    );
    view.unmount();

    renderApp(`/repositories/${copyMock.ids.offsite}?tab=jobs`, a.transport);
    const dest = await screen.findByRole("table", { name: "Jobs" });
    const [row] = await within(dest).findAllByRole("row", {
      name: "Copy snapshots from NAS documents to Offsite B2",
    });
    expect(row).toHaveTextContent("Copy from NAS documents");
  });

  it("copies the selected snapshots in a one-off job, on the worker of their host", async () => {
    const user = userEvent.setup();
    const a = api();
    const snaps = a.repo(m5.ids.nasDocs).snapshots.slice(0, 2);
    const { router } = renderApp(`/repositories/${m5.ids.nasDocs}`, a.transport);
    const table = await screen.findByRole("table", { name: "Snapshots" });
    for (const s of snaps)
      await user.click(
        await within(table).findByRole("checkbox", { name: `Select snapshot ${short(s.id)}` }),
      );
    const bar = screen.getByRole("region", { name: "Selected snapshots" });
    await user.click(within(bar).getByRole("button", { name: "Copy to…" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/jobs/new"));
    const list = await screen.findByRole("list", { name: "Snapshots to copy" });
    expect(
      within(list)
        .getAllByRole("listitem")
        .map((li) => li.textContent),
    ).toEqual(snaps.map((s) => short(s.id)));
    // Chosen snapshots are copied as they are: no filters.
    expect(screen.queryByLabelText(/^Only snapshots tagged/)).toBeNull();
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: /^From/ })).toHaveTextContent("NAS documents"),
    );
    expect(screen.getByRole("combobox", { name: /^Worker/ })).toHaveTextContent("nas-01");
    await user.click(screen.getByRole("combobox", { name: /^To/ }));
    await user.click(await screen.findByRole("option", { name: /^Offsite B2/ }));
    await user.click(screen.getByRole("button", { name: "Run job" }));
    await waitFor(() => expect(a.of("RunJob")).toHaveLength(1));
    expect(a.of<RunJobRequest>("RunJob")[0]).toMatchObject({
      workerId: fx.ids.nas,
      definition: {
        operation: {
          case: "resticCopy",
          value: {
            sourceRepositoryId: m5.ids.nasDocs,
            destinationRepositoryId: copyMock.ids.offsite,
            snapshotIds: snaps.map((s) => s.id),
            tags: [],
          },
        },
      },
    });
    expect(a.jobs[0].title).toBe(`Copy 2 snapshots from NAS documents to ${copyMock.OFFSITE}`);
  });

  it("copies one snapshot from its row's menu", async () => {
    const user = userEvent.setup();
    const a = api();
    const [snap] = a.repo(m5.ids.nasDocs).snapshots;
    const { router } = renderApp(`/repositories/${m5.ids.nasDocs}`, a.transport);
    const table = await screen.findByRole("table", { name: "Snapshots" });
    await user.click(
      await within(table).findByRole("button", { name: `Actions for snapshot ${short(snap.id)}` }),
    );
    await user.click(await screen.findByRole("menuitem", { name: "Copy to…" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/jobs/new"));
    const list = await screen.findByRole("list", { name: "Snapshots to copy" });
    expect(list).toHaveTextContent(short(snap.id));
    // The chosen snapshot is the source's: the source stays.
    const from = screen.getByRole("combobox", { name: /^From/ });
    await waitFor(() => expect(from).toHaveTextContent("NAS documents"));
    expect(from).toBeDisabled();
    expect(screen.getByText(/The chosen snapshots are from this repository/)).toBeVisible();
    // Removing it copies every snapshot again, through the filters, from
    // any source.
    await user.click(screen.getByRole("button", { name: "Copy every snapshot instead" }));
    expect(screen.queryByRole("list", { name: "Snapshots to copy" })).toBeNull();
    expect(screen.getByLabelText(/^Only snapshots tagged/)).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /^From/ })).toBeEnabled();
    expect(screen.getByText("The repository the snapshots are read from.")).toBeVisible();
  });
});

describe("a new repository's chunker parameters", { timeout: 30_000 }, () => {
  it("copies them from another repository when one is created, never when connecting", async () => {
    const user = userEvent.setup();
    const a = api();
    const { router } = renderApp(`/repositories/new?remote=${fx.ids.b2}`, a.transport);
    const picker = await screen.findByRole("combobox", { name: /^Copy chunker parameters from/ });
    expect(picker).toHaveTextContent("None: restic chooses them");
    expect(screen.getByText(/It cannot be changed later\./)).toBeVisible();
    await user.click(picker);
    await user.click(await screen.findByRole("option", { name: /^NAS documents/ }));
    await user.type(screen.getByLabelText("Name"), "Second offsite");
    await user.type(screen.getByLabelText("Path"), "restic/second");
    await user.click(screen.getByRole("button", { name: "Generate" }));
    await user.click(screen.getByRole("button", { name: "Create repository" }));
    await waitFor(() => expect(a.of("CreateRepository")).toHaveLength(1));
    expect(a.of<CreateRepositoryRequest>("CreateRepository")[0].input).toMatchObject({
      name: "Second offsite",
      remoteId: fx.ids.b2,
      mode: RepositoryCreateMode.INIT,
      copyChunkerParamsFromRepositoryId: m5.ids.nasDocs,
    });
    await waitFor(() =>
      expect(router.state.location.pathname).toMatch(/^\/repositories\/7d3a1c9e-/),
    );
  });

  it("needs a worker with restic.copy: the picker refuses others, and so does the form", async () => {
    const user = userEvent.setup();
    const a = api();
    renderApp(`/repositories/new?remote=${fx.ids.b2}`, a.transport);
    // A worker chosen before the chunker parameters may lack restic.copy.
    await user.click(await screen.findByRole("combobox", { name: /^Worker/ }));
    await user.click(await screen.findByRole("option", { name: /backup-host/ }));
    await user.click(screen.getByRole("combobox", { name: /^Copy chunker parameters from/ }));
    await user.click(await screen.findByRole("option", { name: /^NAS documents/ }));
    await user.type(screen.getByLabelText("Name"), "Second offsite");
    await user.click(screen.getByRole("button", { name: "Generate" }));
    await user.click(screen.getByRole("button", { name: "Create repository" }));
    expect(
      await screen.findByText(
        "backup-host must be upgraded before it can copy chunker parameters. Choose another worker, or upgrade it.",
      ),
    ).toBeVisible();
    expect(a.of("CreateRepository")).toHaveLength(0);

    // The picker offers it no more while the parameters are copied.
    await user.click(screen.getByRole("combobox", { name: /^Worker/ }));
    const old = await screen.findByRole("option", { name: /backup-host/ });
    expect(old).toHaveTextContent("outdated");
    expect(old).toHaveAttribute("aria-disabled", "true");
    await user.click(screen.getByRole("option", { name: "Automatic" }));
    await user.click(screen.getByRole("button", { name: "Create repository" }));
    await waitFor(() => expect(a.of("CreateRepository")).toHaveLength(1));
    expect(a.of<CreateRepositoryRequest>("CreateRepository")[0].input).toMatchObject({
      workerId: "",
      copyChunkerParamsFromRepositoryId: m5.ids.nasDocs,
    });
  });

  it("refuses a chosen worker without restic.copy only when the parameters are copied", () => {
    const ws = m5.workers(now);
    copyMock.applyWorkers(ws);
    const old = ws.find((w) => w.id === fx.ids.backupHost)!;
    const nas = ws.find((w) => w.id === fx.ids.nas)!;
    const s = {
      ...emptyRepositoryForm(fx.ids.b2, "restic/second"),
      name: "Second offsite",
      password: "pw",
      confirm: "pw",
      chunkerFrom: m5.ids.nasDocs,
    };
    expect(validateRepositoryForm({ ...s, workerId: old.id }, false, undefined, old).worker).toBe(
      "backup-host must be upgraded before it can copy chunker parameters. Choose another worker, or upgrade it.",
    );
    const fresh = create(WorkerSchema, { id: "w-new", name: "new" });
    expect(
      validateRepositoryForm({ ...s, workerId: fresh.id }, false, undefined, fresh).worker,
    ).toMatch(/^new has not connected yet/);
    expect(validateRepositoryForm({ ...s, workerId: nas.id }, false, undefined, nas)).toEqual({});
    expect(validateRepositoryForm({ ...s, workerId: "" }, false)).toEqual({});
    // Without the parameters, or to connect, any worker will do.
    expect(
      validateRepositoryForm({ ...s, chunkerFrom: "", workerId: old.id }, false, undefined, old),
    ).toEqual({});
    expect(
      validateRepositoryForm(
        { ...s, mode: RepositoryCreateMode.CONNECT, workerId: old.id },
        false,
        undefined,
        old,
      ),
    ).toEqual({});
  });

  it("is not offered to connect an existing repository", async () => {
    const user = userEvent.setup();
    renderApp("/repositories/new", api().transport);
    await screen.findByRole("combobox", { name: /^Copy chunker parameters from/ });
    await user.click(screen.getByRole("radio", { name: /^Connect to an existing one/ }));
    expect(screen.queryByRole("combobox", { name: /^Copy chunker parameters from/ })).toBeNull();
  });
});
