/**
 * Test helpers: providers around a component, the whole app on a memory
 * history, and Connect router transports that stand in for the API.
 */
import { createRouterTransport, type ConnectRouter, type Transport } from "@connectrpc/connect";
import { TransportProvider } from "@connectrpc/connect-query";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterContextProvider,
  RouterProvider,
} from "@tanstack/react-router";
import { render, type RenderResult } from "@testing-library/react";
import { onTestFinished } from "vitest";

import { TooltipProvider } from "@/components/ui/tooltip";
import { csrfHeader } from "@/lib/transport";
import { ThemeProvider } from "@/lib/theme";
import { App, createApp, type AppRouter } from "@/router";

/** mockTransport builds an in-memory transport from service handlers. */
export function mockTransport(routes: (router: ConnectRouter) => void): Transport {
  return createRouterTransport(routes, { transport: { interceptors: [csrfHeader] } });
}

/**
 * beforeUnary calls before ahead of every unary request of transport, with
 * the method's name and how many requests of it there were (1 for the
 * first): a test holds an answer back by returning a promise, or fails the
 * request by throwing.
 */
export function beforeUnary(
  transport: Transport,
  before: (method: string, n: number) => Promise<void> | void,
): Transport {
  const counts = new Map<string, number>();
  return {
    unary: async (method, ...rest) => {
      const n = (counts.get(method.name) ?? 0) + 1;
      counts.set(method.name, n);
      await before(method.name, n);
      return transport.unary(method, ...rest);
    },
    stream: (method, ...rest) => transport.stream(method, ...rest),
  };
}

/** testQueryClient never retries, so failures surface at once. */
export function testQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Infinity }, mutations: { retry: false } },
  });
}

/**
 * abandonLoads keeps a page that is still loading when the test ends from
 * being shown afterwards. Vitest removes the window after a file's last
 * test, and React throws ("window is not defined") when a load that ends
 * later than that updates it, which fails the whole run.
 */
function abandonLoads(router: { startTransition: AppRouter["startTransition"] }): void {
  onTestFinished(() => {
    router.startTransition = () => new Promise(() => {});
  });
}

/**
 * renderWithProviders renders a component with the app's providers. A
 * router context without routes lets it render links (such as help links)
 * at once; use renderInRouter to follow a navigation.
 */
export function renderWithProviders(
  ui: React.ReactElement,
  { transport = mockTransport(() => {}), queryClient = testQueryClient() } = {},
): RenderResult & { queryClient: QueryClient } {
  const router = createRouter({
    routeTree: createRootRoute(),
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  const result = render(
    <ThemeProvider>
      <TransportProvider transport={transport}>
        <QueryClientProvider client={queryClient}>
          <RouterContextProvider router={router as never}>
            <TooltipProvider>{ui}</TooltipProvider>
          </RouterContextProvider>
        </QueryClientProvider>
      </TransportProvider>
    </ThemeProvider>,
  );
  return { ...result, queryClient };
}

/** renderApp renders the whole app (router, guards) at a path. */
export function renderApp(
  path: string,
  transport: Transport,
): RenderResult & { router: AppRouter; queryClient: QueryClient } {
  const app = createApp(transport, createMemoryHistory({ initialEntries: [path] }));
  abandonLoads(app.router);
  const result = render(<App {...app} />);
  return { ...result, router: app.router, queryClient: app.queryClient };
}

/**
 * renderInRouter renders a component that uses links or navigation, without
 * the app's pages: a small router shows ui at every address, so a
 * navigation only moves location. The returned location() reads it.
 */
export function renderInRouter(
  ui: React.ReactElement,
  { transport = mockTransport(() => {}), queryClient = testQueryClient(), path = "/" } = {},
): RenderResult & { queryClient: QueryClient; location: () => { pathname: string; href: string } } {
  const root = createRootRoute({ component: () => ui });
  const any = createRoute({ getParentRoute: () => root, path: "$", component: () => null });
  const router = createRouter({
    routeTree: root.addChildren([any]),
    history: createMemoryHistory({ initialEntries: [path] }),
  });
  abandonLoads(router);
  const result = render(
    <ThemeProvider>
      <TransportProvider transport={transport}>
        <QueryClientProvider client={queryClient}>
          <TooltipProvider>
            <RouterProvider router={router as never} />
          </TooltipProvider>
        </QueryClientProvider>
      </TransportProvider>
    </ThemeProvider>,
  );
  return {
    ...result,
    queryClient,
    location: () => ({
      pathname: router.state.location.pathname,
      href: router.state.location.href,
    }),
  };
}
