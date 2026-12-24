import type { DescMethod, DescService } from "@bufbuild/protobuf";
import { createConnectQueryKey } from "@connectrpc/connect-query";
import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { ResticService } from "@/gen/syncr/v1/restic_pb";

const isOf = (key: QueryKey, m: DescMethod) => {
  const p = key[1] as { serviceName?: string; methodName?: string } | undefined;
  return p?.serviceName === m.parent.typeName && p.methodName === m.name;
};

/**
 * snapshotContent are the queries of what a snapshot holds: its folders,
 * their sizes and what differs between two snapshots. A snapshot never
 * changes, so their answers stay right whatever a job does to its
 * repository.
 */
const snapshotContent: DescMethod[] = [
  ResticService.method.browseSnapshot,
  ResticService.method.measureSnapshotFolder,
  ResticService.method.compareSnapshots,
];

/**
 * invalidateService marks the cached queries of a service as stale, and
 * asks for the ones on screen again; the promise ends when they are
 * answered, so an action must not wait for it before it moves on. What a
 * worker would work out again for nothing is left alone: the content of
 * snapshots, and the results of a snapshot search on screen (a scan of up
 * to a minute; its page searches again when asked). Search results that no
 * page shows are searched again the next time one opens.
 */
export function invalidateService(client: QueryClient, service: DescService): Promise<void> {
  return client.invalidateQueries({
    queryKey: createConnectQueryKey({ schema: service, cardinality: undefined }),
    predicate: (q) =>
      !snapshotContent.some((m) => isOf(q.queryKey, m)) &&
      !(isOf(q.queryKey, ResticService.method.findInRepository) && q.isActive()),
  });
}
