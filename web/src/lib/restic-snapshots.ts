import type { ResticSnapshot } from "@/gen/syncr/v1/link_pb";

/** hostsOf lists the hosts of a snapshot list, sorted. */
export function hostsOf(list: readonly ResticSnapshot[]): string[] {
  return [...new Set(list.map((s) => s.host).filter(Boolean))].sort();
}

/** tagsOf lists the tags of a snapshot list, sorted. */
export function tagsOf(list: readonly ResticSnapshot[]): string[] {
  return [...new Set(list.flatMap((s) => s.tags))].sort();
}
