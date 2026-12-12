import type { Transport } from "@connectrpc/connect";
import { createConnectQueryKey, createQueryOptions } from "@connectrpc/connect-query";
import type { QueryClient, QueryKey } from "@tanstack/react-query";

import { AuthService, type GetSessionResponse } from "@/gen/syncr/v1/auth_pb";
import type { User } from "@/gen/syncr/v1/users_pb";
import { isUnauthenticated } from "@/lib/errors";

/** SESSION_STALE_MS is how long a GetSession answer is reused. */
export const SESSION_STALE_MS = 60_000;

/** sessionQueryOptions is the GetSession query, shared by guards and hooks. */
export function sessionQueryOptions(transport: Transport) {
  return {
    ...createQueryOptions(AuthService.method.getSession, {}, { transport }),
    staleTime: SESSION_STALE_MS,
  };
}

/** sessionKey matches the GetSession query for any transport. */
export const sessionKey: QueryKey = createConnectQueryKey({
  schema: AuthService.method.getSession,
  cardinality: undefined,
});

/** isSessionKey reports whether a query key belongs to GetSession. */
export function isSessionKey(key: QueryKey): boolean {
  const props = key[1] as { serviceName?: string; methodName?: string } | undefined;
  return props?.serviceName === AuthService.typeName && props.methodName === "GetSession";
}

/** currentSession returns the session, or undefined when signed out. */
export async function currentSession(ctx: {
  queryClient: QueryClient;
  transport: Transport;
}): Promise<GetSessionResponse | undefined> {
  try {
    return await ctx.queryClient.fetchQuery(sessionQueryOptions(ctx.transport));
  } catch (err) {
    if (isUnauthenticated(err)) return undefined;
    throw err;
  }
}

/** forgetSession drops the cached session so the next guard asks again. */
export function forgetSession(client: QueryClient): void {
  client.removeQueries({ queryKey: sessionKey });
}

/**
 * endSession is the one place that runs when a session ends, whatever the
 * reason (sign out, UNAUTHENTICATED from any call, or the login page opening
 * on a stale cache). It cancels in-flight queries and empties the query and
 * mutation caches, so nothing one user loaded (jobs, remotes, contacts, typed
 * passwords) can be shown to the next. Live streams are tied to mounted
 * components and stop when the router leaves the page.
 */
export function endSession(client: QueryClient): void {
  void client.cancelQueries();
  client.clear();
}

/** displayName is the name to show for a user. */
export function displayName(user: User | undefined): string {
  if (!user) return "";
  return user.displayName || user.username;
}
