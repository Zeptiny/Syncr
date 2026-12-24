import { expect, it, onTestFinished, vi } from "vitest";

import * as fx from "./fixtures";
import { m5Api } from "./m5-api";
import { renderApp } from "./render";

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

/** signal returns a promise and the function that resolves it. */
function signal(): [Promise<void>, () => void] {
  let resolve = () => {};
  const promise = new Promise<void>((r) => (resolve = r));
  return [promise, resolve];
}

// Vitest removes the window once a file's last test has ended, and React
// throws without it. The router reports that as an unhandled rejection,
// which fails the run although every test passed.
it("does not show a page that is still loading when its test ends", async () => {
  const [loaded, finishLoading] = signal();
  const [holding, held] = signal();
  let afterwards = () => Promise.resolve();
  // Hooks run last in, first out: this one after those renderApp adds.
  onTestFinished(() => afterwards());

  const { router } = renderApp("/", m5Api(Date.UTC(2026, 10, 10, 12)).transport);
  await vi.waitFor(() => expect(router.state.status).toBe("idle"));
  // The router shows a loaded page through startViewTransition, which asks
  // startTransition to commit it.
  const show = router.startViewTransition;
  router.startViewTransition = async (fn) => {
    held();
    await loaded;
    await show(fn);
  };
  const load = router.navigate({ to: "/workers/$workerId", params: { workerId: fx.ids.nas } });
  await holding;

  afterwards = async () => {
    await wait(50); // React finishes unmounting the page
    vi.stubGlobal("window", undefined);
    try {
      const [asked, ask] = signal();
      const commit = router.startTransition;
      router.startTransition = (...args) => {
        ask();
        return commit(...args);
      };
      finishLoading();
      await asked;
      const end = load.then(
        () => "shown",
        () => "failed",
      );
      await expect(Promise.race([end, wait(50)])).resolves.toBeUndefined();
    } finally {
      vi.unstubAllGlobals();
    }
  };
});
