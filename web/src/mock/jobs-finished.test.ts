import { timestampDate, timestampFromMs } from "@bufbuild/protobuf/wkt";
import { createClient } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";

import { JobService } from "@/gen/syncr/v1/api_pb";
import { AuthService } from "@/gen/syncr/v1/auth_pb";
import { DashboardRange, DashboardService } from "@/gen/syncr/v1/dashboard_pb";
import { finishedSince } from "@/lib/periods";
import { browserTimeZone } from "@/lib/timezones";

import { createMockTransport } from "./transport";

describe("mock transport, jobs by finish time", () => {
  it("lists the jobs the dashboard counts", async () => {
    const t = createMockTransport();
    await createClient(AuthService, t).login({ username: "admin", password: "syncr-demo-admin" });
    const dash = await createClient(DashboardService, t).getDashboard({
      range: DashboardRange.WEEK,
    });
    const jobs = createClient(JobService, t);
    const since = finishedSince("7d", Date.now(), browserTimeZone());
    expect(timestampDate(dash.from!).getTime()).toBe(since);
    const count = (g: (typeof dash.kinds)[number]) =>
      Number(g.succeeded + g.failed + g.interrupted + g.cancelled);
    expect(dash.kinds.length).toBeGreaterThan(1);
    for (const g of dash.kinds) {
      const list = await jobs.listJobs({
        kinds: [g.key],
        finishedAfter: timestampFromMs(since),
        pageSize: 500,
      });
      expect(list.jobs, g.key).toHaveLength(count(g));
    }
    const before = await jobs.listJobs({ finishedBefore: timestampFromMs(since), pageSize: 500 });
    expect(before.jobs.length).toBeGreaterThan(0);
    for (const j of before.jobs) expect(timestampDate(j.finishedAt!).getTime()).toBeLessThan(since);
  });
});
