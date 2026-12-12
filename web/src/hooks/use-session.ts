import { useQuery } from "@connectrpc/connect-query";

import { AuthMethod, AuthService } from "@/gen/syncr/v1/auth_pb";
import { UserRole, type User } from "@/gen/syncr/v1/users_pb";
import { SESSION_STALE_MS } from "@/lib/session";

export {
  currentSession,
  displayName,
  endSession,
  forgetSession,
  isSessionKey,
  sessionKey,
  sessionQueryOptions,
} from "@/lib/session";

/** Session is the signed-in user as the UI needs it. */
export interface Session {
  user: User | undefined;
  isAdmin: boolean;
  /** viaToken is true when the page authenticated with an API token. */
  viaToken: boolean;
  isPending: boolean;
}

/** useSession returns the signed-in user (already loaded by the route guard). */
export function useSession(): Session {
  const q = useQuery(AuthService.method.getSession, {}, { staleTime: SESSION_STALE_MS });
  const user = q.data?.user;
  return {
    user,
    isAdmin: user?.role === UserRole.ADMIN,
    viaToken: q.data?.method === AuthMethod.API_TOKEN,
    isPending: q.isPending,
  };
}
