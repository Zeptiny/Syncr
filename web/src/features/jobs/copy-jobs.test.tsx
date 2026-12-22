import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { JobSchema, JobStatus, type RunJobRequest } from "@/gen/syncr/v1/api_pb";
import { ResticCopyOutputSchema } from "@/gen/syncr/v1/link_pb";
import type { CreateScheduleRequest } from "@/gen/syncr/v1/schedules_pb";
import * as copyMock from "@/mock/copy";
import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";
import { m5Api } from "@/test/m5-api";
import { renderApp, renderWithProviders } from "@/test/render";

import { matches, searchText } from "../schedules/list";
import { CopyCard } from "./job-output";
import { JobsTable } from "./jobs-table";

const now = Date.now();

function api() {
  return m5Api(now, "admin", { maintenance: true, copy: true });
}

/** pick chooses an option of a select by the combobox's and the option's names. */
async function pick(user: ReturnType<typeof userEvent.setup>, box: RegExp, option: RegExp) {
  await user.click(screen.getByRole("combobox", { name: box }));
  await user.click(await screen.findByRole("option", { name: option }));
}

// These tests drive whole pages through the router, which is slow under a
// parallel run.
describe("copies of snapshots in the job form", { timeout: 30_000 }, () => {
  it("runs a copy: refuses the source as destination and outdated workers, sends the filters", async () => {
    const user = userEvent.setup();
    const a = api();
    const { router } = renderApp(
      `/jobs/new?kind=restic_copy&repository=${m5.ids.nasDocs}`,
      a.transport,
    );
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: /^From/ })).toHaveTextContent("NAS documents"),
    );
    expect(screen.getByRole("radio", { name: /^Copy snapshots/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    expect(screen.getByText(/choose one near the source/)).toBeVisible();
    expect(screen.getByText(/a long first copy delays the backups to the source/)).toBeVisible();
    expect(screen.getByText(/a snapshot its retention removes is copied again/)).toBeVisible();
    // No chosen snapshots: the filters choose.
    expect(screen.queryByRole("list", { name: "Snapshots to copy" })).toBeNull();

    await user.click(screen.getByRole("button", { name: "Run job" }));
    expect(await screen.findByText("Choose the repository to copy into.")).toBeVisible();
    expect(screen.getByText("Choose the worker that runs the job.")).toBeVisible();
    expect(a.of("RunJob")).toHaveLength(0);

    await user.click(screen.getByRole("combobox", { name: /^To/ }));
    const source = await screen.findByRole("option", { name: /^NAS documents/ });
    expect(source).toHaveTextContent("the source");
    expect(source).toHaveAttribute("aria-disabled", "true");
    await user.click(screen.getByRole("option", { name: /^Offsite B2/ }));

    await user.click(screen.getByRole("combobox", { name: /^Worker/ }));
    const old = await screen.findByRole("option", { name: /backup-host/ });
    expect(old).toHaveTextContent("outdated");
    expect(old).toHaveAttribute("aria-disabled", "true");
    await user.click(screen.getByRole("option", { name: /nas-01/ }));

    await user.type(screen.getByLabelText(/^Only snapshots tagged/), "documents,");
    await user.type(screen.getByLabelText(/^Only snapshots of the paths/), "/srv/docs{Enter}");
    await user.click(screen.getByRole("button", { name: "Run job" }));
    await waitFor(() => expect(a.of("RunJob")).toHaveLength(1));
    const req = a.of<RunJobRequest>("RunJob")[0];
    expect(req.workerId).toBe(fx.ids.nas);
    expect(req.definition?.operation).toMatchObject({
      case: "resticCopy",
      value: {
        sourceRepositoryId: m5.ids.nasDocs,
        destinationRepositoryId: copyMock.ids.offsite,
        snapshotIds: [],
        tags: ["documents"],
        host: "",
        paths: ["/srv/docs"],
      },
    });
    await waitFor(() => expect(router.state.location.pathname).toMatch(/^\/jobs\/job-/));
    expect(a.jobs[0]).toMatchObject({
      kind: "restic_copy",
      title: "Copy snapshots from NAS documents to Offsite B2",
      sourceRepository: { id: m5.ids.nasDocs },
      repository: { id: copyMock.ids.offsite },
    });
  });

  it("refuses a filter the controller would refuse", async () => {
    const user = userEvent.setup();
    const a = api();
    renderApp(`/jobs/new?kind=restic_copy&repository=${m5.ids.nasDocs}`, a.transport);
    await screen.findByRole("combobox", { name: /^To/ });
    await pick(user, /^To/, /^Offsite B2/);
    await pick(user, /^Worker/, /nas-01/);
    await user.type(screen.getByLabelText(/^Only snapshots tagged/), `${"x".repeat(129)}{Enter}`);
    await user.click(screen.getByRole("button", { name: "Run job" }));
    expect(await screen.findByText(/is too long: a tag may have at most 128 bytes/)).toBeVisible();
    expect(a.of("RunJob")).toHaveLength(0);
  });

  it("schedules a copy without chosen snapshots", async () => {
    const user = userEvent.setup();
    const a = api();
    renderApp(`/schedules/new?kind=restic_copy&repository=${m5.ids.nasDocs}`, a.transport);
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: /^From/ })).toHaveTextContent("NAS documents"),
    );
    await user.type(screen.getByLabelText("Name"), "Offsite copy");
    await pick(user, /^To/, /^Offsite B2/);
    await pick(user, /^Worker/, /nas-01/);
    await user.click(screen.getByRole("button", { name: "Create schedule" }));
    await waitFor(() => expect(a.of("CreateSchedule")).toHaveLength(1));
    expect(
      a.of<CreateScheduleRequest>("CreateSchedule")[0].input?.definition?.operation,
    ).toMatchObject({
      case: "resticCopy",
      value: {
        sourceRepositoryId: m5.ids.nasDocs,
        destinationRepositoryId: copyMock.ids.offsite,
        snapshotIds: [],
      },
    });
  });

  it("leaves a job's chosen snapshots out of its schedule, and says so", async () => {
    const user = userEvent.setup();
    const a = api();
    const ids = a
      .repo(m5.ids.nasDocs)
      .snapshots.slice(0, 2)
      .map((s) => s.id);
    a.jobs.push(
      create(JobSchema, {
        id: "copy-chosen",
        kind: "restic_copy",
        status: JobStatus.SUCCEEDED,
        workerId: fx.ids.nas,
        ownerId: fx.ids.admin,
        createdAt: timestampFromMs(now),
        title: "Copy 2 snapshots from NAS documents to Offsite B2",
        definition: {
          operation: {
            case: "resticCopy",
            value: {
              sourceRepositoryId: m5.ids.nasDocs,
              destinationRepositoryId: copyMock.ids.offsite,
              snapshotIds: ids,
            },
          },
        },
      }),
    );
    renderApp("/schedules/new?job=copy-chosen", a.transport);
    expect(
      await screen.findByText(
        /The job copied 2 chosen snapshots. A schedule cannot name snapshots/,
      ),
    ).toBeVisible();
    expect(screen.queryByRole("list", { name: "Snapshots to copy" })).toBeNull();
    await user.type(screen.getByLabelText("Name"), "Offsite copy");
    await user.click(screen.getByRole("button", { name: "Create schedule" }));
    await waitFor(() => expect(a.of("CreateSchedule")).toHaveLength(1));
    const op = a.of<CreateScheduleRequest>("CreateSchedule")[0].input?.definition?.operation;
    expect(op?.case).toBe("resticCopy");
    expect(op?.case === "resticCopy" && op.value.snapshotIds).toEqual([]);
  });
});

describe("copies on the job page", { timeout: 30_000 }, () => {
  it("shows what a copy saved, linking each snapshot in its repository", async () => {
    const a = api();
    renderApp(`/jobs/${copyMock.ids.firstCopy}`, a.transport);
    const job = a.jobs.find((j) => j.id === copyMock.ids.firstCopy)!;
    const out = job.output?.output.case === "resticCopy" ? job.output.output.value : undefined;
    expect(out?.copiedCount).toBeGreaterThan(1);
    const card = (await screen.findByRole("heading", { name: "Copy result" })).closest("section")!;
    expect(card).toHaveTextContent(`Copied${out!.copiedCount}snapshots`);
    expect(card).toHaveTextContent("Skipped0already in the destination");
    const [first] = out!.copied;
    expect(
      within(card).getByRole("link", {
        name: `Browse snapshot ${first.snapshotId} in Offsite B2`,
      }),
    ).toHaveAttribute(
      "href",
      `/repositories/${copyMock.ids.offsite}/snapshots/${first.snapshotId}`,
    );
    expect(
      within(card).getByRole("link", {
        name: `Browse snapshot ${first.sourceSnapshotId} in NAS documents`,
      }),
    ).toHaveAttribute(
      "href",
      `/repositories/${m5.ids.nasDocs}/snapshots/${first.sourceSnapshotId}`,
    );
    // The card shows the summary lines: no Summary panel, and no transfer counters.
    expect(screen.queryByRole("heading", { name: "Summary" })).toBeNull();
    expect(screen.queryByRole("heading", { name: "Throughput" })).toBeNull();
    const main = within(screen.getByRole("main"));
    expect(
      main.getByRole("heading", { name: "Copy snapshots from NAS documents to Offsite B2" }),
    ).toBeInTheDocument();
    expect(main.getAllByRole("link", { name: "NAS documents" })[0]).toHaveAttribute(
      "href",
      `/repositories/${m5.ids.nasDocs}`,
    );
    expect(main.getAllByRole("link", { name: "Offsite B2" })[0]).toHaveAttribute(
      "href",
      `/repositories/${copyMock.ids.offsite}`,
    );
    expect(main.getByText("Every one the destination lacks")).toBeInTheDocument();
    // It can be run again, edited and scheduled like the other kinds.
    expect(main.getByRole("button", { name: "Run again" })).toBeInTheDocument();
    expect(main.getByRole("link", { name: /Edit and run/ })).toHaveAttribute(
      "href",
      `/jobs/new?from=${copyMock.ids.firstCopy}`,
    );
    expect(main.getByRole("link", { name: /^Schedule$/ })).toBeInTheDocument();
  });

  it("shows no skipped count for a copy that failed, which the worker cannot tell", () => {
    const out = create(ResticCopyOutputSchema, {
      copied: [{ sourceSnapshotId: "f69a9dd3", snapshotId: "6ca9f10f" }],
      copiedCount: 1,
    });
    const job = (status: JobStatus) =>
      create(JobSchema, {
        id: "0195f0a4-3b7c-7d1e-9f00-00000000c0f1",
        kind: "restic_copy",
        status,
        repository: { id: copyMock.ids.offsite, name: "Offsite B2" },
        sourceRepository: { id: m5.ids.nasDocs, name: "NAS documents" },
      });
    const failed = renderWithProviders(<CopyCard out={out} job={job(JobStatus.FAILED)} />);
    const card = screen.getByRole("heading", { name: "Copy result" }).closest("section")!;
    expect(card).toHaveTextContent("Copied1snapshot");
    expect(card).not.toHaveTextContent("Skipped");
    expect(card).toHaveTextContent(
      "The copy stopped, after it had saved this snapshot in Offsite B2: it is complete.",
    );
    failed.unmount();

    renderWithProviders(<CopyCard out={out} job={job(JobStatus.SUCCEEDED)} />);
    expect(
      screen.getByRole("heading", { name: "Copy result" }).closest("section")!,
    ).toHaveTextContent("Skipped0already in the destination");
  });

  it("says when every snapshot was already there", async () => {
    renderApp(`/jobs/${copyMock.ids.copyAgain}`, api().transport);
    const card = (await screen.findByRole("heading", { name: "Copy result" })).closest("section")!;
    expect(card).toHaveTextContent("Copied0snapshots");
    expect(card).toHaveTextContent(
      "The destination already held a copy of every snapshot: nothing was copied.",
    );
  });

  it("removes the stale locks of the repository the worker found the lock in", async () => {
    const user = userEvent.setup();
    const a = api();
    renderApp(`/jobs/${copyMock.ids.lockedCopy}`, a.transport);
    const main = within(await screen.findByRole("main"));
    expect(await main.findByText(/^Repository locked/)).toHaveTextContent("(exit code 11)");
    expect(
      main.getByText(/Another restic run holds a lock on the source repository \(NAS documents\)/),
    ).toBeVisible();
    expect(main.queryByRole("button", { name: /Remove stale locks from Offsite B2/ })).toBeNull();
    await user.click(
      await main.findByRole("button", { name: "Remove stale locks from NAS documents…" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "Remove stale locks from NAS documents?",
    });
    expect(within(dialog).getByRole("combobox", { name: "Worker" })).toHaveTextContent("nas-01");
    await user.click(within(dialog).getByRole("button", { name: "Remove stale locks" }));
    await waitFor(() => expect(a.of("RunJob")).toHaveLength(1));
    expect(a.of<RunJobRequest>("RunJob")[0].definition?.operation).toMatchObject({
      case: "resticUnlock",
      value: { repositoryId: m5.ids.nasDocs, removeAll: false },
    });
  });

  it("offers both repositories when the worker could not tell which held the lock", async () => {
    const a = api();
    const job = a.jobs.find((j) => j.id === copyMock.ids.lockedCopy)!;
    job.error!.message = "restic copy: source or destination repository: lock held by PID 1";
    renderApp(`/jobs/${copyMock.ids.lockedCopy}`, a.transport);
    const main = within(await screen.findByRole("main"));
    expect(
      await main.findByRole("button", { name: "Remove stale locks from NAS documents…" }),
    ).toBeInTheDocument();
    expect(
      await main.findByRole("button", { name: "Remove stale locks from Offsite B2…" }),
    ).toBeInTheDocument();
  });

  it("edits and runs a copy again with its repositories", async () => {
    const a = api();
    renderApp(`/jobs/new?from=${copyMock.ids.firstCopy}`, a.transport);
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: /^From/ })).toHaveTextContent("NAS documents"),
    );
    expect(screen.getByRole("combobox", { name: /^To/ })).toHaveTextContent("Offsite B2");
  });
});

describe("copies in a repository's job list", () => {
  it("say when the source was removed", () => {
    const job = create(JobSchema, {
      id: "0195f0a4-3b7c-7d1e-9f00-00000000c0de",
      kind: "restic_copy",
      status: JobStatus.SUCCEEDED,
      title: "Copy snapshots from Old NAS to Offsite B2",
      repository: { id: copyMock.ids.offsite, name: "Offsite B2" },
      sourceRepository: { id: m5.ids.nasDocs, name: "Old NAS", deleted: true },
      definition: {
        operation: {
          case: "resticCopy",
          value: {
            sourceRepositoryId: m5.ids.nasDocs,
            destinationRepositoryId: copyMock.ids.offsite,
          },
        },
      },
      createdAt: timestampFromMs(now),
    });
    renderWithProviders(
      <JobsTable jobs={[job]} workers={new Map()} repositoryId={copyMock.ids.offsite} />,
    );
    const [row] = screen.getAllByRole("row", { name: /Copy snapshots from Old NAS/ });
    expect(row).toHaveTextContent("Copy from Old NAS, repository removed");
  });
});

describe("copy schedules in the list", () => {
  it("are found by either repository", () => {
    const a = api();
    const s = copyMock.history(now, a.repo(m5.ids.nasDocs), a.repo(copyMock.ids.offsite)).schedule;
    const ctx = { workers: new Map(), groups: [] };
    expect(searchText(s, ctx)).toContain("nas documents");
    expect(searchText(s, ctx)).toContain("offsite b2");
    expect(matches(s, { q: "nas documents" }, ctx)).toBe(true);
    expect(matches(s, { kind: "restic_copy" }, ctx)).toBe(true);
  });
});
