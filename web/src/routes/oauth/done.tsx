import { createFileRoute } from "@tanstack/react-router";

import { SignInDonePage } from "@/features/remotes/sign-in-done-page";

// The last page of a remote sign-in window; needs no session (it only
// passes the outcome to the window that started the sign-in).
export const Route = createFileRoute("/oauth/done")({
  component: SignInDonePage,
});
