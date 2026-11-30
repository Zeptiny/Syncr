import { create } from "@bufbuild/protobuf";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { JobSchema, JobStatus } from "@/gen/syncr/v1/api_pb";

import { useResticRefreshOnEnd } from "./restic-refresh";

function setup(kind: string, status: JobStatus) {
  const client = new QueryClient();
  const invalidate = vi.spyOn(client, "invalidateQueries").mockResolvedValue();
  const view = renderHook(
    ({ status }) => useResticRefreshOnEnd(create(JobSchema, { kind, status })),
    {
      initialProps: { status },
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    },
  );
  return { invalidate, rerender: (s: JobStatus) => view.rerender({ status: s }) };
}

describe("useResticRefreshOnEnd", () => {
  it("refetches the restic queries once when a followed restic job ends", () => {
    const { invalidate, rerender } = setup("restic_tag", JobStatus.QUEUED);
    rerender(JobStatus.RUNNING);
    expect(invalidate).not.toHaveBeenCalled();
    rerender(JobStatus.SUCCEEDED);
    expect(invalidate).toHaveBeenCalledTimes(1);
    rerender(JobStatus.SUCCEEDED);
    expect(invalidate).toHaveBeenCalledTimes(1);
  });

  it("refetches after a copy too, even a failed one: the destination may have new snapshots", () => {
    const { invalidate, rerender } = setup("restic_copy", JobStatus.RUNNING);
    rerender(JobStatus.FAILED);
    expect(invalidate).toHaveBeenCalledTimes(1);
  });

  it("leaves a job first seen finished, and other kinds, alone", () => {
    expect(setup("restic_forget_snapshots", JobStatus.FAILED).invalidate).not.toHaveBeenCalled();
    const transfer = setup("rclone_transfer", JobStatus.RUNNING);
    transfer.rerender(JobStatus.SUCCEEDED);
    expect(transfer.invalidate).not.toHaveBeenCalled();
  });
});
