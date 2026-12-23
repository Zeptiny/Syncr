import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";

import { JobStatus } from "@/gen/syncr/v1/api_pb";
import { ActivityGroupSchema, ScheduleHealthSchema } from "@/gen/syncr/v1/dashboard_pb";
import { ScheduleRunSchema, ScheduleRunStatus } from "@/gen/syncr/v1/schedules_pb";
import { durationFromSeconds } from "@/lib/format";

import { formatRate, groupStats, runState, scheduleCounts, signedBytes } from "./breakdowns";

describe("groupStats", () => {
  it("averages over the jobs that ran or waited only", () => {
    const s = groupStats(
      create(ActivityGroupSchema, {
        succeeded: 3n,
        failed: 1n,
        cancelled: 2n,
        bytes: 10n,
        runTime: durationFromSeconds(90),
        started: 3n,
        queueWait: durationFromSeconds(4),
        dispatched: 2n,
      }),
    );
    expect(s).toMatchObject({ jobs: 6, successRate: 0.75, bytes: 10, avgRun: 30, avgWait: 2 });
  });

  it("leaves rates and averages unset without jobs to count", () => {
    const s = groupStats(create(ActivityGroupSchema, { cancelled: 2n }));
    expect(s).toMatchObject({
      jobs: 2,
      successRate: undefined,
      avgRun: undefined,
      avgWait: undefined,
    });
  });
});

describe("formatRate", () => {
  it.each([
    [undefined, "–"],
    [1, "100%"],
    [0, "0%"],
    [0.5, "50%"],
    [0.9523, "95.2%"],
    [0.99961, "100%"],
  ])("%s → %s", (rate, want) => expect(formatRate(rate)).toBe(want));
});

describe("runState", () => {
  const run = (status: ScheduleRunStatus, jobStatus = JobStatus.UNSPECIFIED) =>
    create(ScheduleRunSchema, { status, jobStatus });
  it.each([
    [run(ScheduleRunStatus.PENDING), "Starting", false],
    [run(ScheduleRunStatus.MISSED), "Missed", true],
    [run(ScheduleRunStatus.FAILED), "Didn't start", true],
    [run(ScheduleRunStatus.CANCELLED), "Cancelled", true],
    [run(ScheduleRunStatus.LAUNCHED, JobStatus.RUNNING), "Running", false],
    [run(ScheduleRunStatus.LAUNCHED, JobStatus.SUCCEEDED), "Succeeded", false],
    [run(ScheduleRunStatus.LAUNCHED, JobStatus.FAILED), "Failed", true],
    [run(ScheduleRunStatus.LAUNCHED, JobStatus.INTERRUPTED), "Interrupted", true],
  ])("%#: %s", (r, label, problem) => {
    expect(runState(r)).toMatchObject({ meta: { label }, problem });
  });

  it("knows nothing of a launched run without a job, or of no run", () => {
    expect(runState(run(ScheduleRunStatus.LAUNCHED))).toBeUndefined();
    expect(runState(undefined)).toBeUndefined();
  });
});

describe("scheduleCounts", () => {
  const launched = (jobStatus: JobStatus) =>
    create(ScheduleRunSchema, { status: ScheduleRunStatus.LAUNCHED, jobStatus });
  // Each case is a schedule and the one count it adds to.
  const none = { healthy: 0, attention: 0, paused: 0, neverRan: 0 };
  it.each<[string, MessageInitShape<typeof ScheduleHealthSchema>, keyof typeof none]>([
    ["succeeded", { enabled: true, latestRun: launched(JobStatus.SUCCEEDED) }, "healthy"],
    ["failed", { enabled: true, latestRun: launched(JobStatus.FAILED) }, "attention"],
    ["missed", { enabled: true, latestRun: { status: ScheduleRunStatus.MISSED } }, "attention"],
    // Someone cancelled it: nothing to fix.
    ["cancelled", { enabled: true, latestRun: launched(JobStatus.CANCELLED) }, "healthy"],
    ["never ran", { enabled: true }, "neverRan"],
    // Its owner paused it, whatever its last run did.
    ["paused", { enabled: false, latestRun: launched(JobStatus.FAILED) }, "paused"],
    [
      "paused by Syncr",
      {
        enabled: false,
        pausedReason: "remote_unavailable",
        latestRun: launched(JobStatus.SUCCEEDED),
      },
      "attention",
    ],
  ])("%s", (_name, schedule, key) => {
    expect(scheduleCounts([create(ScheduleHealthSchema, schedule)])).toEqual({ ...none, [key]: 1 });
  });
});

describe("signedBytes", () => {
  it("signs the change", () => {
    expect(signedBytes(0)).toBe("no change");
    expect(signedBytes(200 * 1024 ** 2)).toBe("+200 MiB");
    expect(signedBytes(-2 * 1024 ** 3)).toBe("−2.00 GiB");
  });
});
