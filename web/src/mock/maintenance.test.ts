import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";

import { JobSchema, JobStatus, type JobDefinition } from "@/gen/syncr/v1/api_pb";
import * as fx from "@/test/fixtures";

import * as maintenance from "./maintenance";
import * as m5 from "./m5";

const now = Date.UTC(2026, 10, 20, 12);

function setup() {
  const data = m5.data(now);
  const workers = m5.workers(now);
  maintenance.applyWorkers(workers);
  const docs = data.repositories.find((r) => r.repo.id === m5.ids.nasDocs)!;
  return { data, workers, docs };
}

const def = (operation: JobDefinition["operation"]) => ({ operation }) as unknown as JobDefinition;

describe("maintenance mock", () => {
  it("lets current workers run the kinds and measure, not backup-host", () => {
    const { workers } = setup();
    const nas = workers.find((w) => w.id === fx.ids.nas)!;
    expect(nas.info?.features).toContain("restic.day2");
    expect(nas.info?.probeOps).toContain("restic_stats");
    expect(nas.info?.jobKinds).toContain("restic_tag");
    const old = workers.find((w) => w.id === fx.ids.backupHost)!;
    expect(old.info?.features).not.toContain("restic.day2");
  });

  it("checks like the controller: schedules, snapshot IDs, tags and the worker", () => {
    const { workers, docs } = setup();
    const tag = (add: string[], remove: string[], ids = [docs.snapshots[0].id]) =>
      def({
        case: "resticTag",
        value: { repositoryId: docs.repo.id, snapshotIds: ids, addTags: add, removeTags: remove },
      } as never);
    expect(maintenance.check(tag(["keep"], []), { forSchedule: true, workers })).toEqual([
      { field: "definition.restic_tag", message: "tagging snapshots is run on demand" },
    ]);
    expect(
      maintenance.check(tag(["keep"], []), { forSchedule: false, workers, workerId: fx.ids.nas }),
    ).toEqual([]);
    expect(
      maintenance.check(tag(["syncr-remote:x"], ["keep"], ["abc"]), {
        forSchedule: false,
        workers,
        workerId: fx.ids.backupHost,
      }),
    ).toEqual([
      {
        field: "definition.restic_tag.snapshot_ids[0]",
        message: "must be a full 64-character lowercase hex snapshot ID",
      },
      {
        field: "definition.restic_tag.add_tags[0]",
        message: 'must not start with "syncr-remote:": Syncr manages remote-source tags',
      },
      {
        field: "worker_id",
        message: 'worker "backup-host" must be upgraded to run tag snapshots jobs',
      },
    ]);
  });

  it("plays a forget and a tag on the repository, as a worker reports them", () => {
    const { docs } = setup();
    const [a, b] = docs.snapshots;
    const job = (operation: JobDefinition["operation"]) =>
      create(JobSchema, {
        status: JobStatus.SUCCEEDED,
        definition: { operation } as never,
      });
    const forget = job({
      case: "resticForgetSnapshots",
      value: { repositoryId: docs.repo.id, snapshotIds: [a.id] },
    } as never);
    expect(maintenance.finish(forget, docs)).toBe(true);
    expect(docs.snapshots.some((s) => s.id === a.id)).toBe(false);
    expect(forget.output?.output).toMatchObject({
      case: "resticForgetSnapshots",
      value: { removedSnapshotIds: [a.id] },
    });

    const tag = job({
      case: "resticTag",
      value: { repositoryId: docs.repo.id, snapshotIds: [b.id], addTags: ["keep"], removeTags: [] },
    } as never);
    maintenance.finish(tag, docs);
    const out = tag.output?.output;
    expect(out?.case).toBe("resticTag");
    const change = out?.case === "resticTag" ? out.value.changes[0] : undefined;
    expect(change?.oldSnapshotId).toBe(b.id);
    expect(change?.newSnapshotId).toMatch(/^[0-9a-f]{64}$/);
    const tagged = docs.snapshots.find((s) => s.id === change?.newSnapshotId);
    expect(tagged?.tags).toEqual([...b.tags, "keep"]);

    // A forget of a snapshot that is gone fails as the worker's NOT_FOUND.
    const gone = job({
      case: "resticForgetSnapshots",
      value: { repositoryId: docs.repo.id, snapshotIds: [a.id] },
    } as never);
    maintenance.finish(gone, docs);
    expect(gone.status).toBe(JobStatus.FAILED);
  });

  it("plays the seed's history on NAS documents", () => {
    const { docs } = setup();
    const before = docs.snapshots.length;
    const jobs = maintenance.history(now, docs);
    expect(jobs.map((j) => j.kind)).toEqual([
      "restic_prune",
      "restic_unlock",
      "restic_prune",
      "restic_repair_index",
      "restic_prune",
      "restic_forget_snapshots",
      "restic_tag",
    ]);
    expect(docs.snapshots).toHaveLength(before - 1);
    expect(docs.snapshots.filter((s) => s.tags.includes("keep"))).toHaveLength(1);
  });
});
