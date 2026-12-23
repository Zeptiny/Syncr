import { edgeSpaces } from "@/lib/paths";

const where = { start: "Starts", end: "Ends", both: "Starts and ends" } as const;

/**
 * PathSpaceHint says, under a field, that its path starts or ends with a
 * space: the path is used as typed, and the space cannot be seen. what
 * names the path where a field holds several.
 */
export function PathSpaceHint({ id, path, what }: { id?: string; path: string; what?: string }) {
  const at = edgeSpaces(path);
  if (at === undefined) return null;
  const spaces = at === "both" ? "They count" : "It counts";
  return (
    <p id={id} className="text-xs leading-5 text-muted-foreground">
      {what ? `${what} ${where[at].toLowerCase()}` : where[at]} with a space. {spaces} as part of
      the name.
    </p>
  );
}
