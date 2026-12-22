import type { DescMethodUnary } from "@bufbuild/protobuf";
import { createConnectQueryKey } from "@connectrpc/connect-query";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import { describe, expect, it, vi } from "vitest";

import { JobService } from "@/gen/syncr/v1/api_pb";
import { ResticService } from "@/gen/syncr/v1/restic_pb";

import { invalidateService } from "./invalidate";

/** setup caches an answer of method, watched by a page when active. */
async function setup(client: QueryClient, method: DescMethodUnary, active: boolean) {
  const queryKey = createConnectQueryKey({ schema: method, input: {}, cardinality: "finite" });
  const queryFn = vi.fn(() => Promise.resolve("answer"));
  await client.fetchQuery({ queryKey, queryFn });
  if (active)
    new QueryObserver(client, { queryKey, queryFn, staleTime: Infinity }).subscribe(() => {});
  return {
    queryFn,
    invalidated: () => client.getQueryState(queryKey)?.isInvalidated,
  };
}

describe("invalidateService", () => {
  it("asks for the service's queries on screen again, and marks the others stale", async () => {
    const client = new QueryClient();
    const shown = await setup(client, ResticService.method.getRepository, true);
    const cached = await setup(client, ResticService.method.listRepositories, false);
    const other = await setup(client, JobService.method.getJob, true);
    await invalidateService(client, ResticService);
    expect(shown.queryFn).toHaveBeenCalledTimes(2);
    expect(cached.queryFn).toHaveBeenCalledTimes(1);
    expect(cached.invalidated()).toBe(true);
    expect(other.queryFn).toHaveBeenCalledTimes(1);
    expect(other.invalidated()).toBe(false);
  });

  it("leaves what a snapshot holds alone: it never changes", async () => {
    const m = ResticService.method;
    for (const method of [m.browseSnapshot, m.compareSnapshots, m.measureSnapshotFolder]) {
      for (const active of [true, false]) {
        const client = new QueryClient();
        const q = await setup(client, method, active);
        await invalidateService(client, ResticService);
        expect(q.queryFn, method.name).toHaveBeenCalledTimes(1);
        expect(q.invalidated(), method.name).toBe(false);
      }
    }
  });

  it("never searches again for a search on screen, only for one opened later", async () => {
    const client = new QueryClient();
    const shown = await setup(client, ResticService.method.findInRepository, true);
    await invalidateService(client, ResticService);
    expect(shown.queryFn).toHaveBeenCalledTimes(1);
    expect(shown.invalidated()).toBe(false);

    const later = new QueryClient();
    const cached = await setup(later, ResticService.method.findInRepository, false);
    await invalidateService(later, ResticService);
    expect(cached.queryFn).toHaveBeenCalledTimes(1);
    expect(cached.invalidated()).toBe(true);
  });
});
