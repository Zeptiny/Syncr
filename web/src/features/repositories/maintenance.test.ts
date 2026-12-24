import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";

import { JobSchema, ValidationErrorSchema, WorkerStatus } from "@/gen/syncr/v1/api_pb";
import { JobErrorCode } from "@/gen/syncr/v1/link_pb";
import { RepositoryStatsSchema } from "@/gen/syncr/v1/restic_pb";
import * as maintenanceMock from "@/mock/maintenance";
import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";

import {
  changedCount,
  latestSave,
  maintenanceErrors,
  maintenanceProblem,
  newestHost,
  pickMaintenanceWorker,
  recoveryOf,
  snapshotIdsProblem,
  storageFigures,
  suggestsRepairIndex,
  syncrTags,
  tagCounts,
  tagProblem,
  tagSummary,
  toForgetSnapshotsRequest,
  toRepairIndexRequest,
  toTagRequest,
  toUnlockRequest,
  validateTagEdit,
} from "./maintenance";

const now = Date.UTC(2026, 10, 20, 12);
const id = (c: string) => c.repeat(64);

function workers() {
  const list = m5.workers(now);
  maintenanceMock.applyWorkers(list);
  return list;
}

describe("maintenance workers", () => {
  it("refuses workers without restic.day2, saying why", () => {
    const list = workers();
    const by = (wid: string) => list.find((w) => w.id === wid)!;
    expect(maintenanceProblem(by(fx.ids.nas))).toBeUndefined();
    expect(maintenanceProblem(by(fx.ids.backupHost))).toBe("outdated");
    const pending = by(fx.ids.nas);
    pending.info = undefined;
    expect(maintenanceProblem(pending)).toBe("not connected yet");
  });

  it("proposes the preferred worker, then the newest snapshot's host, then the first by name", () => {
    const list = workers();
    // backup-host is online but outdated: never proposed, even when preferred.
    expect(pickMaintenanceWorker(list, { preferred: fx.ids.backupHost })?.name).toBe("nas-01");
    const office = list.find((w) => w.id === fx.ids.office)!;
    office.status = WorkerStatus.ONLINE;
    expect(pickMaintenanceWorker(list, { host: "office-pc" })?.name).toBe("office-pc");
    expect(pickMaintenanceWorker(list, { preferred: fx.ids.nas, host: "office-pc" })?.name).toBe(
      "nas-01",
    );
    expect(pickMaintenanceWorker(list)?.name).toBe("nas-01");
    expect(pickMaintenanceWorker(m5.workers(now))).toBeUndefined();
  });

  it("finds the newest snapshot's host", () => {
    const snaps = [
      { host: "old", time: timestampFromMs(now - 5000) },
      { host: "new", time: timestampFromMs(now) },
    ];
    expect(newestHost(snaps)).toBe("new");
    expect(newestHost([])).toBe("");
  });
});

describe("maintenance requests", () => {
  it("builds the four RunJob requests", () => {
    expect(toUnlockRequest("r1", "w1", true)).toEqual({
      workerId: "w1",
      definition: {
        operation: { case: "resticUnlock", value: { repositoryId: "r1", removeAll: true } },
      },
    });
    expect(toRepairIndexRequest("r1", "w1", false).definition).toEqual({
      operation: { case: "resticRepairIndex", value: { repositoryId: "r1", readAllPacks: false } },
    });
    expect(
      toForgetSnapshotsRequest("r1", "w1", [id("a"), id("b"), id("a")], {
        prune: true,
        dryRun: false,
      }).definition,
    ).toEqual({
      operation: {
        case: "resticForgetSnapshots",
        value: { repositoryId: "r1", snapshotIds: [id("a"), id("b")], prune: true, dryRun: false },
      },
    });
    expect(
      toTagRequest("r1", "w1", [id("a")], { add: [" keep ", "keep", ""], remove: ["old"] })
        .definition,
    ).toEqual({
      operation: {
        case: "resticTag",
        value: {
          repositoryId: "r1",
          snapshotIds: [id("a")],
          addTags: ["keep"],
          removeTags: ["old"],
        },
      },
    });
  });

  it("checks the snapshot IDs like the controller", () => {
    expect(snapshotIdsProblem([])).toBe("Select at least one snapshot.");
    expect(snapshotIdsProblem([id("a")])).toBeUndefined();
    const many = Array.from({ length: 101 }, (_, i) => i.toString(16).padStart(64, "0"));
    expect(snapshotIdsProblem(many)).toBe("Select at most 100 snapshots at a time.");
    expect(snapshotIdsProblem(many.slice(0, 100))).toBeUndefined();
    expect(snapshotIdsProblem(["1a2b3c4d"])).toBe(
      "1a2b3c4d is not a full snapshot ID: refresh the snapshots.",
    );
  });
});

describe("tag changes", () => {
  const snaps = [
    { tags: ["docs", "nightly"] },
    { tags: ["docs", "syncr-remote:r1"] },
    { tags: [] },
  ];

  it("refuses the tags the controller refuses", () => {
    expect(tagProblem("keep")).toBeUndefined();
    expect(tagProblem("syncr-remote:r9")).toBe(
      "Tags cannot start with “syncr-remote:”: Syncr manages that tag.",
    );
    expect(tagProblem("a,b")).toMatch(/contains a comma/);
    expect(tagProblem("x".repeat(129))).toMatch(/at most 128 bytes/);
    expect(tagProblem("tab\there")).toMatch(/control characters/);
  });

  it("validates a change: something to do, valid tags, no tag both added and removed", () => {
    expect(validateTagEdit({ add: [], remove: [] }, snaps)).toEqual({
      change: "Add or remove at least one tag.",
    });
    expect(validateTagEdit({ add: ["keep"], remove: ["keep"] }, snaps)).toEqual({
      add: "“keep” cannot be both added and removed.",
    });
    expect(validateTagEdit({ add: ["syncr-remote:x"], remove: [] }, snaps).add).toMatch(
      /Syncr manages that tag/,
    );
    expect(validateTagEdit({ add: [], remove: ["syncr-remote:r1"] }, snaps).remove).toMatch(
      /Syncr manages that tag/,
    );
    const many = Array.from({ length: 33 }, (_, i) => `t${i}`);
    expect(validateTagEdit({ add: many, remove: [] }, snaps).add).toBe("Use at most 32 tags.");
    expect(validateTagEdit({ add: ["docs"], remove: [] }, [snaps[0]])).toEqual({
      change: "Nothing changes: the snapshots' tags are already like that.",
    });
    expect(validateTagEdit({ add: ["keep"], remove: ["nightly"] }, snaps)).toEqual({});
  });

  it("counts the snapshots a change rewrites and says so", () => {
    expect(changedCount(snaps, { add: ["docs"], remove: [] })).toBe(1);
    expect(changedCount(snaps, { add: [], remove: ["nightly"] })).toBe(1);
    expect(changedCount(snaps, { add: ["keep"], remove: [] })).toBe(3);
    expect(tagSummary({ add: ["keep"], remove: ["nightly"] }, snaps)).toBe(
      "Add keep to 3 snapshots and remove nightly from 1 snapshot. Each gets a new ID.",
    );
    expect(tagSummary({ add: ["docs"], remove: [] }, snaps)).toBe(
      "Add docs to 1 snapshot. It gets a new ID. The other 2 stay as they are.",
    );
    expect(tagSummary({ add: [], remove: ["docs"] }, snaps)).toBe(
      "Remove docs from 2 snapshots. Each gets a new ID. The other one stays as it is.",
    );
    expect(tagSummary({ add: ["docs"], remove: ["nightly"] }, snaps)).toBe(
      "Add docs to 1 snapshot and remove nightly from 1 snapshot. The 2 that change get new IDs. The other one stays as it is.",
    );
    expect(tagSummary({ add: [], remove: ["docs"] }, [snaps[2]])).toBe(
      "The snapshot's tags are already like that.",
    );
    expect(tagSummary({ add: ["docs"], remove: [] }, [snaps[0], snaps[1]])).toBe(
      "The snapshots' tags are already like that.",
    );
    expect(tagSummary({ add: ["a", "b"], remove: [] }, [snaps[2]])).toBe(
      "Add a, b to the snapshot. It gets a new ID.",
    );
    expect(tagSummary({ add: ["keep"], remove: ["nightly"] }, [snaps[0]])).toBe(
      "Add keep to the snapshot and remove nightly from it. It gets a new ID.",
    );
    expect(tagSummary({ add: [], remove: [] }, snaps)).toBe("Choose the tags to add or remove.");
  });

  it("lists the users' tags with counts, and Syncr's apart", () => {
    expect(tagCounts(snaps)).toEqual([
      { tag: "docs", count: 2 },
      { tag: "nightly", count: 1 },
    ]);
    expect(syncrTags(snaps)).toEqual(["syncr-remote:r1"]);
  });
});

describe("maintenance errors", () => {
  const err = (violations: { field: string; message: string }[]) =>
    new ConnectError("invalid argument", Code.InvalidArgument, undefined, [
      { desc: ValidationErrorSchema, value: { violations } },
    ]);

  it("places the API's violations on the worker, the snapshots, the tags or the form", () => {
    expect(
      maintenanceErrors(
        err([
          { field: "worker_id", message: 'worker "old" must be upgraded to run unlock jobs' },
          { field: "definition.restic_tag.add_tags[0]", message: "must not be empty" },
          { field: "definition.restic_tag.snapshot_ids[1]", message: "is listed twice" },
        ]),
      ),
    ).toEqual({
      worker: 'Worker "old" must be upgraded to run unlock jobs.',
      tags: "Must not be empty.",
      snapshots: "Is listed twice.",
    });
    expect(maintenanceErrors(err([{ field: "definition", message: "is required" }]))).toEqual({
      form: "definition: is required",
    });
    expect(
      maintenanceErrors(
        new ConnectError("the repository's data is being deleted", Code.FailedPrecondition),
      ),
    ).toEqual({ form: "The repository's data is being deleted" });
  });
});

describe("recovery", () => {
  const job = (code: JobErrorCode, deleted = false) =>
    create(JobSchema, {
      kind: "restic_prune",
      repository: { id: "r1", name: "Docs", deleted },
      error: { code, message: "x" },
    });

  it("asks for an unlock after a lock and an index repair after a damaged index", () => {
    expect(recoveryOf(job(JobErrorCode.REPOSITORY_LOCKED))).toBe("unlock");
    expect(recoveryOf(job(JobErrorCode.INDEX_REPAIR_NEEDED))).toBe("repair");
    expect(recoveryOf(job(JobErrorCode.EXECUTION_FAILED))).toBeUndefined();
    expect(recoveryOf(job(JobErrorCode.REPOSITORY_LOCKED, true))).toBeUndefined();
  });

  it("offers an index repair when a check suggests it", () => {
    const check = (suggest: boolean) =>
      create(JobSchema, {
        kind: "restic_check",
        repository: { id: "r1", name: "Docs" },
        output: {
          output: { case: "resticCheck", value: { suggestRepairIndex: suggest, numErrors: 1n } },
        },
      });
    expect(suggestsRepairIndex(check(true))).toBe(true);
    expect(suggestsRepairIndex(check(false))).toBe(false);
  });
});

describe("storage figures", () => {
  it("is undefined until measured, then reads the sizes, the saving and the staleness", () => {
    expect(storageFigures(undefined)).toBeUndefined();
    expect(storageFigures(create(RepositoryStatsSchema, { statsStale: true }))).toBeUndefined();
    const f = storageFigures(
      create(RepositoryStatsSchema, {
        rawSizeBytes: 2n * 1024n ** 3n,
        uncompressedSizeBytes: 3n * 1024n ** 3n,
        blobCount: 4200n,
        statsRefreshedAt: timestampFromMs(now),
        statsStale: true,
      }),
    );
    expect(f).toEqual({
      stored: 2 * 1024 ** 3,
      uncompressed: 3 * 1024 ** 3,
      saving: (1 - 2 / 3) * 100,
      blobs: 4200,
      measuredAt: new Date(now),
      stale: true,
    });
    // An empty repository reports zeros: no saving to speak of.
    expect(
      storageFigures(create(RepositoryStatsSchema, { rawSizeBytes: 0n, uncompressedSizeBytes: 0n }))
        ?.saving,
    ).toBeUndefined();
    // A repository of format version 1 has no compression: restic reports
    // no uncompressed size, which is unknown, not 0 B.
    expect(
      storageFigures(
        create(RepositoryStatsSchema, { rawSizeBytes: 1024n, uncompressedSizeBytes: 0n }),
      ),
    ).toMatchObject({ stored: 1024, uncompressed: undefined, saving: undefined });
  });
});

describe("what last put snapshots into a repository", () => {
  const job = (jobId: string, at: number) => ({ jobId, createdAt: timestampFromMs(at) });
  const stats = (init: MessageInitShape<typeof RepositoryStatsSchema>) =>
    create(RepositoryStatsSchema, init);

  it("is the newer of a backup and a copy into it", () => {
    expect(latestSave(undefined)).toEqual({ copied: false });
    expect(latestSave(stats({}))).toEqual({ copied: false });
    // A second repository that only copies fill never had a backup.
    expect(latestSave(stats({ lastCopy: job("copy", now) }))).toMatchObject({
      job: { jobId: "copy" },
      copied: true,
    });
    const both = { lastBackup: job("backup", now), lastCopy: job("copy", now - 1000) };
    expect(latestSave(stats(both))).toMatchObject({ job: { jobId: "backup" }, copied: false });
  });
});
