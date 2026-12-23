import { useQuery } from "@tanstack/react-query";
import { act, renderHook, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";

import { renderWithProviders } from "@/test/render";

import { useKeysetPager } from "./use-keyset-pager";

describe("useKeysetPager", () => {
  it("walks forward and back, and starts over with other filters", () => {
    const { result, rerender } = renderHook(({ key }) => useKeysetPager(key), {
      initialProps: { key: "a" },
    });
    const at = () => [result.current.page, result.current.token];
    expect(at()).toEqual([1, ""]);
    act(() => result.current.next("t1"));
    act(() => result.current.next("t2"));
    expect(at()).toEqual([3, "t2"]);
    act(() => result.current.prev());
    expect(at()).toEqual([2, "t1"]);
    act(() => result.current.next("t2"));
    expect(at()).toEqual([3, "t2"]);
    act(() => result.current.next(""));
    expect(at()).toEqual([3, "t2"]);
    rerender({ key: "b" });
    expect(at()).toEqual([1, ""]);
    expect(result.current.canPrev).toBe(false);
  });

  it("moves one page on a double click, while the page before is still shown", async () => {
    // Page n's answer names page n+1; every page but the first waits.
    const release: (() => void)[] = [];
    const asked: string[] = [];
    function List() {
      const pager = useKeysetPager("");
      const q = useQuery({
        queryKey: ["list", pager.token],
        queryFn: async () => {
          asked.push(pager.token);
          if (pager.token) await new Promise<void>((resolve) => release.push(resolve));
          const n = Number(pager.token || "1");
          return { text: `Rows of page ${n}`, next: String(n + 1) };
        },
        placeholderData: (prev) => prev,
      });
      return (
        <>
          <p>{q.data?.text}</p>
          <p>Page {pager.page}</p>
          <button onClick={() => pager.next(q.data?.next ?? "")}>Older</button>
          <button onClick={pager.prev}>Newer</button>
        </>
      );
    }
    renderWithProviders(<List />);
    const user = userEvent.setup();
    await screen.findByText("Rows of page 1");
    await user.dblClick(screen.getByRole("button", { name: "Older" }));
    expect(screen.getByText("Rows of page 1")).toBeInTheDocument();
    expect(screen.getByText("Page 2")).toBeInTheDocument();
    act(() => release.forEach((r) => r()));
    await screen.findByText("Rows of page 2");
    expect(screen.getByText("Page 2")).toBeInTheDocument();
    // One step back is the first page again.
    await user.click(screen.getByRole("button", { name: "Newer" }));
    await screen.findByText("Rows of page 1");
    expect(screen.getByText("Page 1")).toBeInTheDocument();
    expect(asked.filter((t) => t === "2")).toHaveLength(1);
  });
});
