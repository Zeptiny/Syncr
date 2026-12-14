import { act, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  parseSignInFragment,
  SIGN_IN_CHANNEL,
  type SignInMessage,
} from "@/components/app/descriptor-form/sign-in";

import { SignInDonePage } from "./sign-in-done-page";

describe("parseSignInFragment", () => {
  it.each([
    ["#state=s&grant=g&type=drive", { state: "s", grant: "g" }],
    ["state=s&error=Google%20said%3A%20no", { state: "s", error: "Google said: no" }],
    ["#state=s&grant=g&error=x", { state: "s", grant: "g" }],
    ["#grant=g", undefined],
    ["#state=s", undefined],
    ["", undefined],
  ])("reads %j", (hash, want) => {
    expect(parseSignInFragment(hash)).toEqual(want);
  });
});

/** tick lets Node deliver BroadcastChannel messages (a later turn). */
async function tick(ms = 30) {
  await act(() => new Promise((r) => setTimeout(r, ms)));
}

/**
 * form stands in for the remote form: it records what the page posts and,
 * with answer, acknowledges it as the form does.
 */
function form(answer: boolean) {
  const got: SignInMessage[] = [];
  const channel = new BroadcastChannel(SIGN_IN_CHANNEL);
  channel.onmessage = (e: MessageEvent<SignInMessage>) => {
    got.push(e.data);
    if (answer) channel.postMessage({ state: e.data.state, ack: true });
  };
  return { got, close: () => channel.close() };
}

describe("SignInDonePage", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    window.history.replaceState(null, "", "/");
  });

  it("hands the grant to the form, clears the address and closes", async () => {
    window.history.replaceState(null, "", "/oauth/done#state=s1&grant=g1&type=drive");
    const close = vi.spyOn(window, "close").mockImplementation(() => {});
    const f = form(true);
    render(<SignInDonePage />);
    expect(screen.getByRole("heading", { name: "Finishing the sign-in…" })).toBeInTheDocument();
    await tick();
    f.close();
    expect(f.got).toEqual([{ state: "s1", grant: "g1" }]);
    expect(window.location.hash).toBe("");
    expect(window.location.pathname).toBe("/oauth/done");
    expect(close).toHaveBeenCalled();
    expect(screen.getByRole("heading", { name: "Signed in" })).toBeInTheDocument();
  });

  it("passes an error on and stays open", async () => {
    window.history.replaceState(null, "", "/oauth/done#state=s1&error=Access%20denied.");
    const close = vi.spyOn(window, "close").mockImplementation(() => {});
    const f = form(true);
    render(<SignInDonePage />);
    await tick();
    f.close();
    expect(f.got).toEqual([{ state: "s1", error: "Access denied." }]);
    expect(close).not.toHaveBeenCalled();
    expect(screen.getByText("Access denied.")).toBeInTheDocument();
  });

  it("keeps the address for pasting when no form answers", async () => {
    window.history.replaceState(null, "", "/oauth/done#state=s1&grant=g1");
    const close = vi.spyOn(window, "close").mockImplementation(() => {});
    const f = form(false);
    render(<SignInDonePage />);
    // Real timers: Node's BroadcastChannel needs its own turns.
    await tick(3200);
    f.close();
    expect(f.got).toEqual([{ state: "s1", grant: "g1" }]);
    expect(screen.getByRole("heading", { name: "No Syncr page answered" })).toBeInTheDocument();
    expect(window.location.hash).toBe("#state=s1&grant=g1");
    expect(close).not.toHaveBeenCalled();
  });

  it("still takes a form's late answer after showing the paste instructions", async () => {
    window.history.replaceState(null, "", "/oauth/done#state=s1&grant=g1");
    const close = vi.spyOn(window, "close").mockImplementation(() => {});
    const f = form(false);
    render(<SignInDonePage />);
    await tick(3200);
    expect(screen.getByRole("heading", { name: "No Syncr page answered" })).toBeInTheDocument();
    const late = new BroadcastChannel(SIGN_IN_CHANNEL);
    late.postMessage({ state: "s1", ack: true } satisfies SignInMessage);
    await tick();
    late.close();
    f.close();
    expect(screen.getByRole("heading", { name: "Signed in" })).toBeInTheDocument();
    expect(window.location.hash).toBe("");
    expect(close).toHaveBeenCalled();
  });

  it("explains itself when opened without an outcome", () => {
    window.history.replaceState(null, "", "/oauth/done");
    render(<SignInDonePage />);
    expect(screen.getByText(/start the sign-in from the remote/)).toBeInTheDocument();
  });
});
