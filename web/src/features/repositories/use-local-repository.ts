import type { Repository } from "@/gen/syncr/v1/restic_pb";
import { useBackendMap, useBackends } from "@/hooks/use-backends";

import { isLocalRepository } from "./model";

/**
 * useLocalRepository tells whether repo lives on a worker's own disk, from
 * its backend's capabilities. It is undefined until both the repository and
 * the backend descriptors are loaded (or while the descriptors cannot be),
 * so that a page neither treats a local repository as remote (asking a
 * worker Syncr picks, which the controller refuses) nor guesses.
 */
export function useLocalRepository(repo: Repository | undefined): boolean | undefined {
  const { data } = useBackends();
  const backends = useBackendMap();
  if (!repo || !data) return undefined;
  return isLocalRepository(repo, backends);
}
