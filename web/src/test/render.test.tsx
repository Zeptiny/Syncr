import { afterEach, describe, expect, it, vi } from "vitest";

import * as fx from "./fixtures";
import { m5Api } from "./m5-api";
import { renderApp } from "./render";

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

describe("a page that still loads when its test ends", () => {
  let load: Promise<unknown>;
  let finishLoading = () => {};

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("is left behind", async () => {
    const { router } = renderApp("/", m5Api(Date.UTC(2026, 10, 10, 12)).transport);
    await vi.waitFor(() => expect(router.state.status).toBe("idle"));
    // The router shows a loaded page through startViewTransition.
    const show = router.startViewTransition;
    const held = new Promise<void>((resolve) => (finishLoading = resolve));
    router.startViewTransition = async (fn) => {
      await held;
      await show(fn);
    };
    load = router.navigate({ to: "/workers/$workerId", params: { workerId: fx.ids.nas } });
    expect(router.state.status).toBe("pending");
  });

  // Vitest removes the window once a file's last test has ended, and React
  // throws without it. The router reports that as an unhandled rejection,
  // which fails the run although every test passed.
  it("is not shown once it has loaded", async () => {
    await wait(50); // React finishes unmounting the page of the last test
    vi.stubGlobal("window", undefined);
    finishLoading();
    await expect(Promise.race([load.then(() => "shown"), wait(100)])).resolves.toBeUndefined();
  });
});
