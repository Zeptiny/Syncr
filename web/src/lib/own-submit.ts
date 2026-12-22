import type { ComponentProps } from "react";

type SubmitHandler = NonNullable<ComponentProps<"div">["onSubmit"]>;

/**
 * ownSubmit keeps the submit event of a form inside a dialog, a sheet or a
 * popover to that surface. React events bubble through portals along the
 * component tree, so without it such a form would also submit the form the
 * surface was opened from, half filled in. onSubmit is the surface's own
 * handler, if it has one.
 */
export function ownSubmit(onSubmit?: SubmitHandler): SubmitHandler {
  return (e) => {
    onSubmit?.(e);
    e.stopPropagation();
  };
}
