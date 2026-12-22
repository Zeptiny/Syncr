import { CircleCheck, CircleX, LoaderCircle } from "lucide-react";
import { useEffect, useState } from "react";

import {
  parseSignInFragment,
  SIGN_IN_CHANNEL,
  type SignInMessage,
} from "@/components/app/descriptor-form/sign-in";

/** ACK_TIMEOUT_MS is how long the page waits for the form to answer. */
const ACK_TIMEOUT_MS = 3000;

type Delivery = "waiting" | "delivered" | "unanswered";

/**
 * SignInDonePage is the last page of a remote sign-in window
 * (GET /oauth/callback redirects here). It hands the outcome to the remote
 * form that opened the window, over SIGN_IN_CHANNEL, and waits for the
 * form's answer: then it removes the outcome from the address bar and, on
 * success, closes. When no form answers (the form is open at another
 * address, or the browser lacks BroadcastChannel), it keeps the address so
 * that the user can paste it into the form.
 */
export function SignInDonePage() {
  const [outcome] = useState(() => parseSignInFragment(window.location.hash));
  const canPost = typeof BroadcastChannel !== "undefined";
  const [delivery, setDelivery] = useState<Delivery>(() =>
    outcome && canPost ? "waiting" : "unanswered",
  );

  useEffect(() => {
    if (!outcome) {
      window.history.replaceState(null, "", window.location.pathname);
      return;
    }
    if (!canPost) return;
    const channel = new BroadcastChannel(SIGN_IN_CHANNEL);
    // The channel stays open after the timeout: a form that answers later
    // (it got the outcome) still clears the paste instructions.
    const timer = window.setTimeout(() => setDelivery("unanswered"), ACK_TIMEOUT_MS);
    channel.onmessage = (e: MessageEvent<SignInMessage>) => {
      if (!e.data?.ack || e.data.state !== outcome.state) return;
      window.clearTimeout(timer);
      channel.close();
      // Keep the grant out of the history and of anything copied from the bar.
      window.history.replaceState(null, "", window.location.pathname);
      setDelivery("delivered");
      if (outcome.grant) window.close();
    };
    channel.postMessage(outcome);
    return () => {
      window.clearTimeout(timer);
      channel.close();
    };
  }, [outcome, canPost]);

  return (
    <main className="grid min-h-svh place-items-center bg-background p-6">
      <div className="flex max-w-sm flex-col items-center gap-3 text-center">
        {!outcome ? (
          <>
            <CircleX className="size-8 text-danger" aria-hidden />
            <h1 className="text-lg font-semibold">The sign-in did not finish</h1>
            <p className="text-[13px] leading-5 text-muted-foreground">
              This page has nothing to show: start the sign-in from the remote.
            </p>
          </>
        ) : delivery === "waiting" ? (
          <>
            <LoaderCircle className="size-8 animate-spin text-muted-foreground" aria-hidden />
            <h1 className="text-lg font-semibold">Finishing the sign-in…</h1>
          </>
        ) : delivery === "unanswered" ? (
          <>
            <CircleX className="size-8 text-warning" aria-hidden />
            <h1 className="text-lg font-semibold">No Syncr page answered</h1>
            <p className="text-[13px] leading-5 text-muted-foreground">
              The remote form that started this sign-in did not get its outcome: it may be open at
              another address. Copy this window&apos;s whole address, paste it under &quot;The
              window did not close?&quot; in the form, then close this window.
            </p>
          </>
        ) : outcome.grant ? (
          <>
            <CircleCheck className="size-8 text-success" aria-hidden />
            <h1 className="text-lg font-semibold">Signed in</h1>
            <p className="text-[13px] leading-5 text-muted-foreground">
              Go back to the remote and save it. You can close this window.
            </p>
          </>
        ) : (
          <>
            <CircleX className="size-8 text-danger" aria-hidden />
            <h1 className="text-lg font-semibold">The sign-in did not finish</h1>
            <p className="text-[13px] leading-5 text-muted-foreground">{outcome.error}</p>
            <p className="text-[13px] leading-5 text-muted-foreground">
              Close this window and sign in again from the remote.
            </p>
          </>
        )}
      </div>
    </main>
  );
}
