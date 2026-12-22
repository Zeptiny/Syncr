import { createFileRoute, Outlet } from "@tanstack/react-router";

import { AppShell } from "@/components/app/app-shell";
import { requireSession } from "@/features/auth/guard";
import { WhatsNewNotice } from "@/features/docs/whats-new";

export const Route = createFileRoute("/_app")({
  beforeLoad: async ({ context, location }) => ({
    session: await requireSession(context, location.href),
  }),
  component: Layout,
});

function Layout() {
  return (
    <AppShell notice={<WhatsNewNotice />}>
      <Outlet />
    </AppShell>
  );
}
