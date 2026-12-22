import type { Backend, BackendSignIn } from "@/gen/syncr/v1/remotes_pb";

/**
 * SIGN_IN_CHANNEL is the BroadcastChannel the sign-in window's last page
 * (/oauth/done) reports on. A BroadcastChannel, unlike window.opener, still
 * works after the provider's pages cut the window off from its opener.
 */
export const SIGN_IN_CHANNEL = "syncr-remote-sign-in";

/** SignInMessage is what /oauth/done posts on SIGN_IN_CHANNEL. */
export interface SignInMessage {
  state: string;
  grant?: string;
  error?: string;
  /** ack: the form that started the sign-in got the outcome (posted back). */
  ack?: boolean;
}

/** parseSignInFragment reads the outcome the sign-in callback put in the
 * URL fragment of /oauth/done ("#state=…&grant=…" or "#state=…&error=…"). */
export function parseSignInFragment(hash: string): SignInMessage | undefined {
  const params = new URLSearchParams(hash.replace(/^#/, ""));
  const state = params.get("state");
  if (!state) return undefined;
  const grant = params.get("grant") ?? undefined;
  const error = params.get("error") ?? undefined;
  if (!grant && !error) return undefined;
  return grant ? { state, grant } : { state, error };
}

/** SignInGrant is a finished sign-in, waiting to be saved with the remote. */
export interface SignInGrant {
  id: string;
  /** scope is the scope choice it was made for. */
  scope: string;
}

const providerLabels: Record<string, string> = { google: "Google" };

/** providerLabel names a sign-in's provider ("Google"). */
export function providerLabel(signIn: BackendSignIn): string {
  return providerLabels[signIn.provider] ?? signIn.provider;
}

/** signInFormBackend returns backend as its form shows it: the secrets a
 * sign-in fills are optional and under Advanced options. A stored remote
 * keeps or replaces them but cannot clear them (DescriptorFields'
 * keptSecrets). */
export function signInFormBackend(backend: Backend): Backend {
  const signIn = backend.signIn;
  if (!signIn) return backend;
  const filled = new Set(signIn.secretFields);
  return {
    ...backend,
    fields: backend.fields.map((f) =>
      filled.has(f.name) ? { ...f, required: false, advanced: true } : f,
    ),
  };
}
