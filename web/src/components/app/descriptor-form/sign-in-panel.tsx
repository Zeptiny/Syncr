import { useMutation } from "@connectrpc/connect-query";
import { ChevronRight, CircleCheck, LogIn, TriangleAlert } from "lucide-react";
import { useEffect, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { RemoteService, type Backend, type BackendSignIn } from "@/gen/syncr/v1/remotes_pb";
import { errorMessage } from "@/lib/errors";
import { cn } from "@/lib/utils";

import {
  parseSignInFragment,
  providerLabel,
  SIGN_IN_CHANNEL,
  type SignInGrant,
  type SignInMessage,
} from "./sign-in";

const popupFeatures = "popup,width=520,height=680";

export interface SignInPanelProps {
  backend: Backend;
  signIn: BackendSignIn;
  idPrefix: string;
  /** connected says whether the stored remote already has a sign-in. */
  connected: boolean;
  /** scope is the form's current scope choice. */
  scope: string;
  /** storedScope is the stored remote's scope choice, if any. */
  storedScope?: string;
  grant?: SignInGrant;
  onGrant: (grant: SignInGrant | undefined) => void;
  /** onStart is called when a new sign-in starts (a retry clears old errors). */
  onStart?: () => void;
  /** serverError is what the controller said about the sign-in on save. */
  serverError?: string;
}

/**
 * SignInPanel signs in to the account of a backend type with sign_in (such
 * as Google Drive): it opens the provider's page in a new window and waits
 * for the grant from /oauth/done, or takes the address the window ended on
 * when the browser could not come back to the controller.
 */
export function SignInPanel({
  backend,
  signIn,
  idPrefix,
  connected,
  scope,
  storedScope,
  grant,
  onGrant,
  onStart,
  serverError,
}: SignInPanelProps) {
  const start = useMutation(RemoteService.method.startRemoteSignIn);
  const complete = useMutation(RemoteService.method.completeRemoteSignIn);
  const [state, setState] = useState<string | undefined>();
  const [startedScope, setStartedScope] = useState("");
  const [authURL, setAuthURL] = useState<string | undefined>();
  // elsewhere is the origin the provider sends the window back to, when
  // it is not this page's: the window's last page cannot report here.
  const [elsewhere, setElsewhere] = useState<string | undefined>();
  const [error, setError] = useState<string | undefined>();
  const [pasteOpen, setPasteOpen] = useState(false);
  const [pasted, setPasted] = useState("");
  const onGrantRef = useRef(onGrant);
  useEffect(() => {
    onGrantRef.current = onGrant;
  });
  const provider = providerLabel(signIn);

  // The window's last page reports here, for the sign-in this form started.
  useEffect(() => {
    if (!state || typeof BroadcastChannel === "undefined") return;
    const channel = new BroadcastChannel(SIGN_IN_CHANNEL);
    channel.onmessage = (e: MessageEvent<SignInMessage>) => {
      if (e.data?.state !== state || e.data.ack) return;
      // Tell the window it can close: a form got its outcome.
      channel.postMessage({ state, ack: true } satisfies SignInMessage);
      setState(undefined);
      setAuthURL(undefined);
      if (e.data.grant) {
        setError(undefined);
        onGrantRef.current({ id: e.data.grant, scope: startedScope });
      } else {
        setError(e.data.error || "The sign-in failed.");
      }
    };
    return () => channel.close();
  }, [state, startedScope]);

  const begin = async () => {
    setError(undefined);
    onStart?.();
    // Open the window now, in the click, so that popup blockers allow it;
    // it goes to the provider once the controller answers.
    const win = window.open("", "syncr-sign-in", popupFeatures);
    // A sign-in window still open from before is reused by its name, and
    // stays behind this one unless brought forward.
    win?.focus();
    try {
      const res = await start.mutateAsync({ backendType: backend.id, scope });
      setState(res.state);
      setStartedScope(scope);
      setAuthURL(res.authorizationUrl);
      const back = originOf(res.redirectUrl);
      setElsewhere(back && back !== window.location.origin ? back : undefined);
      setPasteOpen(!!back && back !== window.location.origin);
      if (win) {
        win.location.href = res.authorizationUrl;
        win.focus();
      }
    } catch (err) {
      win?.close();
      setError(errorMessage(err));
    }
  };

  const done = (id: string) => {
    setState(undefined);
    setAuthURL(undefined);
    setElsewhere(undefined);
    setPasted("");
    setPasteOpen(false);
    onGrant({ id, scope: startedScope || scope });
  };

  const finish = async () => {
    setError(undefined);
    const address = pasted.trim();
    const otherSignIn =
      "This address is from another sign-in: paste the one of the window this form opened.";
    // The sign-in page's own address (/oauth/done#state=…&grant=…), when
    // it could not report here, carries the outcome already.
    const outcome = parseSignInFragment(hashOf(address));
    if (outcome) {
      if (outcome.state !== state) setError(otherSignIn);
      else if (outcome.grant) done(outcome.grant);
      else setError(outcome.error || "The sign-in failed.");
      return;
    }
    // Another sign-in's callback is refused before it reaches the server,
    // which would use it up.
    const pastedState = stateOf(address);
    if (pastedState && pastedState !== state) {
      setError(otherSignIn);
      return;
    }
    try {
      const res = await complete.mutateAsync({ callbackUrl: address });
      if (res.state !== state) {
        setError(otherSignIn);
        return;
      }
      done(res.oauthGrant);
    } catch (err) {
      setError(errorMessage(err));
    }
  };

  const scopeChanged = grant
    ? grant.scope !== scope
    : connected && storedScope !== undefined && storedScope !== scope;
  const pasteId = `${idPrefix}-sign-in-url`;

  return (
    <section
      aria-label={`${provider} account`}
      className="flex flex-col gap-3 rounded-lg border bg-muted/30 px-4 py-3.5"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-0">
          <div className="text-[13px] font-medium">{provider} account</div>
          <p
            className="mt-0.5 flex items-center gap-1.5 text-[13px] text-muted-foreground"
            data-testid="sign-in-status"
            role="status"
          >
            {grant ? (
              <>
                <CircleCheck className="size-3.5 text-success" aria-hidden />
                Signed in. Save the remote to keep this sign-in.
              </>
            ) : connected ? (
              <>
                <CircleCheck className="size-3.5 text-success" aria-hidden />
                Connected. Sign in again to use another account or after the access was removed.
              </>
            ) : state ? (
              <>Waiting for the {provider} window…</>
            ) : (
              <>Not signed in yet.</>
            )}
          </p>
        </div>
        <Button
          type="button"
          variant={grant || connected ? "outline" : "default"}
          // A new sign-in waits for a pasted address being finished.
          disabled={!signIn.available || start.isPending || complete.isPending}
          onClick={() => void begin()}
        >
          <LogIn aria-hidden />
          {grant || connected ? "Sign in again" : `Sign in with ${provider}`}
        </Button>
      </div>

      {!signIn.available && (
        <p role="note" className="text-[13px] leading-5 text-muted-foreground">
          Signing in with {provider} is not set up on this controller: an administrator adds an
          OAuth client to its configuration. You can still enter a client and token of your own
          under Advanced options.
        </p>
      )}

      {scopeChanged && (
        <p role="alert" className="flex items-start gap-2 text-[13px] leading-5 text-warning">
          <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          {grant
            ? "You changed the access after signing in: sign in again."
            : "Changing the access needs signing in again."}
        </p>
      )}

      {authURL && (
        <p className="text-[13px] leading-5 text-muted-foreground">
          No window opened?{" "}
          <a
            href={authURL}
            target="_blank"
            rel="noopener noreferrer"
            className="font-medium text-primary underline-offset-2 hover:underline"
          >
            Open the {provider} sign-in
          </a>
          .
        </p>
      )}

      {state && elsewhere && (
        <p role="note" className="text-[13px] leading-5 text-muted-foreground">
          {provider} sends the window back to {elsewhere}, not to this address, so it may not be
          able to tell this page. If it says that no Syncr page answered, copy its address and paste
          it below.
        </p>
      )}

      {(error ?? serverError) && (
        <p role="alert" className="rounded-md bg-danger-soft px-3 py-2 text-[13px] text-danger">
          {error ?? serverError}
        </p>
      )}

      {state && (
        <Collapsible open={pasteOpen} onOpenChange={setPasteOpen}>
          <CollapsibleTrigger asChild>
            <button
              type="button"
              className="flex items-center gap-1.5 text-[13px] font-medium text-muted-foreground hover:text-foreground"
            >
              <ChevronRight
                className={cn("size-3.5 transition-transform", pasteOpen && "rotate-90")}
                aria-hidden
              />
              The window did not close?
            </button>
          </CollapsibleTrigger>
          <CollapsibleContent>
            <div className="mt-2 flex flex-col gap-2">
              <Label htmlFor={pasteId} className="text-[13px] leading-5 font-normal">
                If it ended on an error page, or says that no Syncr page answered, copy that
                page&apos;s address from the window&apos;s address bar and paste it here.
              </Label>
              <div className="flex flex-wrap gap-2">
                <Input
                  id={pasteId}
                  className="min-w-0 flex-1 bg-card"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="https://…/oauth/callback?state=…&code=…"
                  value={pasted}
                  onChange={(e) => setPasted(e.target.value)}
                />
                <Button
                  type="button"
                  variant="outline"
                  disabled={!pasted.trim() || complete.isPending}
                  onClick={() => void finish()}
                >
                  Finish sign-in
                </Button>
              </div>
            </div>
          </CollapsibleContent>
        </Collapsible>
      )}
    </section>
  );
}

/** originOf returns the origin of address, or "" if it is not a URL. */
function originOf(address: string): string {
  try {
    return new URL(address).origin;
  } catch {
    return "";
  }
}

/** stateOf returns the state query parameter of address, or "". */
function stateOf(address: string): string {
  try {
    return new URL(address).searchParams.get("state") ?? "";
  } catch {
    return "";
  }
}

/** hashOf returns the fragment of address ("#…"), or "" if it is not a URL. */
function hashOf(address: string): string {
  try {
    return new URL(address).hash;
  } catch {
    return "";
  }
}
