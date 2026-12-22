import { create } from "@bufbuild/protobuf";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { toast } from "sonner";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { ProbeEntrySchema } from "@/gen/syncr/v1/link_pb";
import { copyText } from "@/lib/clipboard";

import { CodeBlock, CopyButton } from "../copy-button";
import { copyPathItem } from "../file-browser/helpers";

/**
 * browser stands in for the copy command, which jsdom lacks. Like a real
 * one it asks the page's copy handlers first, then takes the selection of
 * the focused field, else the document's.
 */
const browser = { allowed: true, clipboard: "old" };

function execCommand(command: string): boolean {
  if (command !== "copy" || !browser.allowed) return false;
  const data = new Map<string, string>();
  const event = new Event("copy", { bubbles: true, cancelable: true });
  Object.defineProperty(event, "clipboardData", {
    value: { setData: (type: string, v: string) => data.set(type, v) },
  });
  const active = document.activeElement;
  (active ?? document.body).dispatchEvent(event);
  if (event.defaultPrevented) browser.clipboard = data.get("text/plain") ?? "";
  else if (active instanceof HTMLTextAreaElement)
    browser.clipboard = active.value.slice(active.selectionStart, active.selectionEnd);
  else browser.clipboard = document.getSelection()?.toString() ?? "";
  return true;
}

/** onHttp removes navigator.clipboard, as browsers do on http:// origins. */
function onHttp(): void {
  Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true });
}

beforeEach(() => {
  Object.assign(browser, { allowed: true, clipboard: "old" });
  Object.defineProperty(document, "execCommand", { value: execCommand, configurable: true });
});

afterEach(() => {
  Reflect.deleteProperty(document, "execCommand");
  Reflect.deleteProperty(navigator, "clipboard");
});

const tokenDialog = (
  <Dialog open>
    <DialogContent>
      <DialogTitle>Copy your new token</DialogTitle>
      <DialogDescription>ci</DialogDescription>
      <CodeBlock value="syncr_pat_123" label="API token" copyLabel="Copy token" />
    </DialogContent>
  </Dialog>
);

describe("copying on an http:// origin", () => {
  it("copies from inside a dialog, which keeps the focus", async () => {
    const user = userEvent.setup();
    onHttp();
    render(tokenDialog);
    await user.click(screen.getByRole("button", { name: "Copy token" }));
    expect(await screen.findByRole("button", { name: "Copied" })).toHaveFocus();
    expect(browser.clipboard).toBe("syncr_pat_123");
  });

  it("says when the browser refused, and selects the text to copy it by hand", async () => {
    const user = userEvent.setup();
    onHttp();
    browser.allowed = false;
    render(tokenDialog);
    await user.click(screen.getByRole("button", { name: "Copy token" }));
    expect(await screen.findByRole("button", { name: "Couldn't copy" })).toBeInTheDocument();
    expect(screen.queryByText("Copied")).not.toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("Press Ctrl+C");
    expect(document.getSelection()?.toString()).toBe("syncr_pat_123");

    browser.allowed = true;
    await user.click(screen.getByRole("button", { name: "Couldn't copy" }));
    expect(await screen.findByRole("button", { name: "Copied" })).toBeInTheDocument();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("reports a refused path copy as an error", async () => {
    onHttp();
    browser.allowed = false;
    const success = vi.spyOn(toast, "success");
    const error = vi.spyOn(toast, "error");
    copyPathItem(create(ProbeEntrySchema, { name: "a", path: "/srv/a" })).onSelect();
    await vi.waitFor(() => expect(error).toHaveBeenCalledWith("Couldn't copy to the clipboard"));
    expect(success).not.toHaveBeenCalled();
  });

  it("puts the focus and the selection back", async () => {
    onHttp();
    render(<input aria-label="Field" defaultValue="abcdef" />);
    const field = screen.getByLabelText<HTMLInputElement>("Field");
    field.focus();
    field.setSelectionRange(1, 4);
    const before = document.body.childElementCount;
    await copyText("two\nlines");
    expect(browser.clipboard).toBe("two\nlines");
    expect(field).toHaveFocus();
    expect([field.selectionStart, field.selectionEnd]).toEqual([1, 4]);
    expect(document.body.childElementCount).toBe(before);
  });
});

describe("copying on a secure origin", () => {
  it("says when the browser refused", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn(() => Promise.reject(new DOMException("no", "NotAllowedError")));
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    render(<CopyButton value="x" />);
    await user.click(screen.getByRole("button", { name: "Copy" }));
    expect(await screen.findByRole("button", { name: "Couldn't copy" })).toBeInTheDocument();
  });
});
