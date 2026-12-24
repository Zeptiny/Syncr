import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import {
  AlertDialog,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogTitle,
} from "./alert-dialog";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "./dialog";
import { Popover, PopoverContent } from "./popover";
import { Sheet, SheetContent, SheetDescription, SheetTitle } from "./sheet";

const inner = (onSubmit: (e: React.FormEvent) => void) => (
  <form onSubmit={onSubmit}>
    <button type="submit">Inner</button>
  </form>
);

type Surface = (p: { form: React.ReactNode; onSubmit: () => void }) => React.ReactNode;

const surfaces: Record<string, Surface> = {
  dialog: ({ form, onSubmit }) => (
    <Dialog open>
      <DialogContent onSubmit={onSubmit}>
        <DialogTitle>Title</DialogTitle>
        <DialogDescription>Text</DialogDescription>
        {form}
      </DialogContent>
    </Dialog>
  ),
  sheet: ({ form, onSubmit }) => (
    <Sheet open>
      <SheetContent onSubmit={onSubmit}>
        <SheetTitle>Title</SheetTitle>
        <SheetDescription>Text</SheetDescription>
        {form}
      </SheetContent>
    </Sheet>
  ),
  "alert dialog": ({ form, onSubmit }) => (
    <AlertDialog open>
      <AlertDialogContent onSubmit={onSubmit}>
        <AlertDialogTitle>Title</AlertDialogTitle>
        <AlertDialogDescription>Text</AlertDialogDescription>
        {form}
      </AlertDialogContent>
    </AlertDialog>
  ),
  popover: ({ form, onSubmit }) => (
    <Popover open>
      <PopoverContent onSubmit={onSubmit}>{form}</PopoverContent>
    </Popover>
  ),
};

describe("a form in a dialog opened from another form", () => {
  it.each(Object.entries(surfaces))("%s: submits only itself", async (_name, surface) => {
    const outer = vi.fn((e: React.FormEvent) => e.preventDefault());
    const own = vi.fn((e: React.FormEvent) => e.preventDefault());
    const onSubmit = vi.fn();
    render(<form onSubmit={outer}>{surface({ form: inner(own), onSubmit })}</form>);
    await userEvent.setup().click(screen.getByRole("button", { name: "Inner" }));
    expect(own).toHaveBeenCalledOnce();
    // The surface's own handler still runs.
    expect(onSubmit).toHaveBeenCalledOnce();
    expect(outer).not.toHaveBeenCalled();
  });
});
