import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";

import { JobSchema, JobStatus, WorkerSchema, type Job } from "@/gen/syncr/v1/api_pb";
import { JobErrorCode } from "@/gen/syncr/v1/link_pb";
import { ScheduleSchema } from "@/gen/syncr/v1/schedules_pb";
import * as copyMock from "@/mock/copy";
import * as m5 from "@/mock/m5";
import * as fx from "@/test/fixtures";

import {
  copyDirection,
  copySnapshotsProblem,
  copyWorkerProblem,
  emptyCopy,
  lockedRepositories,
  lockedSides,
  pickCopyWorker,
  toCopy,
  validateCopy,
  type CopyState,
} from "./copy-definition";
import { definitionError, type DefinitionErrors } from "./definition";

const full = (n: number) => n.toString(16).padStart(64, "a");
const copy = (s: Partial<CopyState> = {}): CopyState => ({
  ...emptyCopy("src"),
  destinationRepositoryId: "dst",
  ...s,
});

describe("validateCopy", () => {
  it("needs two repositories, not the same one", () => {
    expect(validateCopy(emptyCopy())).toEqual({
      copySource: "Choose the repository to copy from.",
      copyDestination: "Choose the repository to copy into.",
    });
    expect(validateCopy(copy({ destinationRepositoryId: "src" }))).toEqual({
      copyDestination: "Choose another repository than the source.",
    });
    expect(validateCopy(copy())).toEqual({});
  });

  it("checks the filters as the controller does", () => {
    expect(validateCopy(copy({ tags: ["a,b"] })).tags).toMatch(/contains a comma/);
    expect(validateCopy(copy({ host: "nas" + String.fromCharCode(1) })).host).toMatch(
      /control characters/,
    );
    expect(
      validateCopy(copy({ paths: Array.from({ length: 101 }, (_, i) => `/p${i}`) })).paths,
    ).toBe("Use at most 100 paths.");
  });

  it("checks chosen snapshots for a run, never for a schedule", () => {
    expect(validateCopy(copy({ snapshotIds: ["1a2b3c4d"] })).snapshots).toBe(
      "1a2b3c4d is not a full snapshot ID: choose the snapshots in the source's list.",
    );
    const many = Array.from({ length: 101 }, (_, i) => full(i));
    expect(copySnapshotsProblem(many)).toBe("Choose at most 100 snapshots at a time.");
    // Chosen snapshots leave the filters out, so they are not checked.
    expect(validateCopy(copy({ snapshotIds: [full(1)], tags: ["a,b"] }))).toEqual({});
    expect(validateCopy(copy({ snapshotIds: ["bad"] }), true)).toEqual({});
  });
});

describe("toCopy", () => {
  it("sends the filters, cleaned, without snapshots", () => {
    expect(
      toCopy(
        copy({ tags: [" documents ", "documents"], host: " nas-01 ", paths: ["/srv/docs", ""] }),
      ),
    ).toEqual({
      sourceRepositoryId: "src",
      destinationRepositoryId: "dst",
      tags: ["documents"],
      host: "nas-01",
      paths: ["/srv/docs"],
    });
  });

  it("sends chosen snapshots alone for a run, and never for a schedule", () => {
    const s = copy({ snapshotIds: [full(1), full(1), full(2)], tags: ["documents"] });
    expect(toCopy(s)).toEqual({
      sourceRepositoryId: "src",
      destinationRepositoryId: "dst",
      snapshotIds: [full(1), full(2)],
    });
    expect(toCopy(s, true)).toEqual({
      sourceRepositoryId: "src",
      destinationRepositoryId: "dst",
      tags: ["documents"],
      host: "",
      paths: [],
    });
  });
});

describe("definitionError on a copy", () => {
  it("places each field's message", () => {
    const e: DefinitionErrors = {};
    for (const [field, message] of [
      ["definition.restic_copy.source_repository_id", "is required"],
      [
        "definition.restic_copy.destination_repository_id",
        "must be another repository than the source",
      ],
      ["definition.restic_copy.snapshot_ids[2]", "is listed twice"],
      ["definition.restic_copy.tags[0]", "bad tag"],
      ["definition.restic_copy.host", "bad host"],
      ["definition.restic_copy.paths[1]", "must not be empty"],
    ])
      expect(definitionError({ field, message } as never, e)).toBe(true);
    expect(e).toEqual({
      copySource: "is required",
      copyDestination: "must be another repository than the source",
      snapshots: "is listed twice",
      tags: "bad tag",
      host: "bad host",
      paths: "must not be empty",
    });
  });
});

describe("the workers of a copy", () => {
  it("refuses workers without restic.copy, saying why", () => {
    const ws = m5.workers(Date.now());
    copyMock.applyWorkers(ws);
    const nas = ws.find((w) => w.id === fx.ids.nas)!;
    const old = ws.find((w) => w.id === fx.ids.backupHost)!;
    expect(copyWorkerProblem(nas)).toBeUndefined();
    expect(copyWorkerProblem(old)).toBe("outdated");
    expect(copyWorkerProblem(create(WorkerSchema, { name: "new" }))).toBe("not connected yet");
    expect(pickCopyWorker(ws, nas.info!.hostname.toUpperCase())?.id).toBe(fx.ids.nas);
    expect(pickCopyWorker(ws, old.info!.hostname)).toBeUndefined();
    expect(pickCopyWorker(ws, "")).toBeUndefined();
  });
});

describe("a copy's lock", () => {
  const job = (message: string, deleted = false): Job =>
    create(JobSchema, {
      error: { code: JobErrorCode.REPOSITORY_LOCKED, message },
      repository: { id: "dst", name: "Offsite B2" },
      sourceRepository: { id: "src", name: "NAS documents", deleted },
    });

  it("is in the repository the worker names, or either", () => {
    expect(lockedSides(job(copyMock.messages.locked("2026-11-28 10:00:00")))).toEqual(["source"]);
    expect(lockedSides(job("restic copy: …: destination repository: lock held by …"))).toEqual([
      "destination",
    ]);
    expect(lockedSides(job("restic copy: …: source or destination repository: lock held"))).toEqual(
      ["source", "destination"],
    );
    expect(lockedSides(job("lock held by PID 1"))).toEqual(["source", "destination"]);
  });

  it("offers only live repositories", () => {
    const m = "x: source repository: lock held";
    expect(lockedRepositories(job(m)).map((r) => r.name)).toEqual(["NAS documents"]);
    expect(lockedRepositories(job(m, true))).toEqual([]);
    expect(lockedRepositories(job("lock held", true)).map((r) => r.name)).toEqual(["Offsite B2"]);
  });
});

describe("copyDirection", () => {
  it("says which way a copy goes from a repository's page", () => {
    const s = create(ScheduleSchema, {
      definition: {
        operation: {
          case: "resticCopy",
          value: { sourceRepositoryId: "src", destinationRepositoryId: "dst" },
        },
      },
      repository: { id: "dst", name: "Offsite B2" },
      sourceRepository: { id: "src", name: "NAS documents" },
    });
    expect(copyDirection(s, "src")).toBe("Copy to Offsite B2");
    expect(copyDirection(s, "dst")).toBe("Copy from NAS documents");
    expect(copyDirection(s, "other")).toBeUndefined();
    expect(copyDirection(create(ScheduleSchema, {}), "src")).toBeUndefined();
  });
});

describe("the mock's checks of a copy", () => {
  const now = Date.now();
  const data = m5.data(now);
  const ws = m5.workers(now);
  copyMock.applyWorkers(ws);
  const def = (snapshotIds: string[] = []) =>
    ({
      operation: {
        case: "resticCopy",
        value: {
          sourceRepositoryId: m5.ids.nasDocs,
          destinationRepositoryId: m5.ids.photosVault,
          snapshotIds,
          tags: [],
          host: "",
          paths: [],
        },
      },
    }) as never;
  const mine = data.repositories.filter((r) => r.ownerId === fx.ids.admin);

  it("refuses snapshot IDs in a schedule, and accepts them for a run", () => {
    const id = data.repositories[1].snapshots[0].id;
    expect(copyMock.check(def([id]), { forSchedule: true, mine, workers: ws })).toEqual([
      { field: "definition.restic_copy.snapshot_ids", message: "can only be set for a single run" },
    ]);
    expect(copyMock.check(def([id]), { forSchedule: false, mine, workers: ws })).toEqual([]);
  });

  it("refuses a worker that must be upgraded", () => {
    expect(
      copyMock.check(def(), { forSchedule: false, mine, workers: ws, workerId: fx.ids.backupHost }),
    ).toEqual([
      {
        field: "worker_id",
        message: 'worker "backup-host" must be upgraded to run copy snapshots jobs',
      },
    ]);
  });

  it("copies what the destination lacks when a copy ends, and skips the rest", () => {
    const docs = data.repositories.find((r) => r.repo.id === m5.ids.nasDocs)!;
    const offsite = copyMock.repository(now, docs);
    expect(offsite.snapshots).toHaveLength(docs.snapshots.length);
    offsite.snapshots.shift();
    const job = create(JobSchema, {
      status: JobStatus.SUCCEEDED,
      definition: {
        operation: {
          case: "resticCopy",
          value: { sourceRepositoryId: docs.repo.id, destinationRepositoryId: offsite.repo.id },
        },
      },
    });
    expect(copyMock.finish(job, docs, offsite)).toBe(true);
    const out = job.output?.output.case === "resticCopy" ? job.output.output.value : undefined;
    expect(out).toMatchObject({ copiedCount: 1, skippedCount: docs.snapshots.length - 1 });
    expect(out?.copied[0]).toMatchObject({
      sourceSnapshotId: docs.snapshots[0].id.slice(0, 8),
      snapshotId: offsite.snapshots[0].id.slice(0, 8),
    });
    expect(offsite.snapshots).toHaveLength(docs.snapshots.length);
  });
});
