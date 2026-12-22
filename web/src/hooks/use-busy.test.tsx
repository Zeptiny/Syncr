import { act, renderHook } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import { useBusy } from "./use-busy";

describe("useBusy", () => {
  it("is busy until the whole action ended, and ignores a second one meanwhile", async () => {
    const { result } = renderHook(() => useBusy());
    let end = () => {};
    const action = vi.fn(() => new Promise<void>((resolve) => (end = resolve)));
    act(() => void result.current.run(action));
    expect(result.current.busy).toBe(true);
    await act(() => result.current.run(action));
    expect(action).toHaveBeenCalledTimes(1);
    await act(async () => {
      end();
      await Promise.resolve();
    });
    expect(result.current.busy).toBe(false);
    act(() => void result.current.run(action));
    expect(action).toHaveBeenCalledTimes(2);
  });

  it("is free again after a failure, which the caller gets", async () => {
    const { result } = renderHook(() => useBusy());
    await act(() =>
      expect(result.current.run(() => Promise.reject(new Error("no")))).rejects.toThrow("no"),
    );
    expect(result.current.busy).toBe(false);
  });
});
