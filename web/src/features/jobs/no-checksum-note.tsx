import { DocLink } from "@/features/docs/doc-link";

import { noChecksumNote } from "./checksums";

/**
 * NoChecksumNote says why checksum comparison is not offered (the remotes
 * named keep none) and links to the docs' explanation.
 */
export function NoChecksumNote({ names }: { names: string[] }) {
  return (
    <>
      <span>{noChecksumNote(names)}</span>{" "}
      <DocLink
        page="remotes"
        anchor="checksums"
        newTab
        className="font-medium text-primary hover:underline"
      >
        Which remotes keep none
      </DocLink>
    </>
  );
}

/**
 * ChecksumNote says what a comparison by checksum does where both sides
 * keep checksums: rclone compares them only when both files have one of
 * the same kind, so it is not exact. children is the sentence that says
 * so, for the editor's own fallback (a transfer compares other files by
 * size only; a two-way sync by what else it compares).
 */
export function ChecksumNote({ children }: { children: React.ReactNode }) {
  return (
    <>
      <span>{children}</span>{" "}
      <DocLink
        page="remotes"
        anchor="checksums"
        newTab
        className="font-medium text-primary hover:underline"
      >
        When files have none
      </DocLink>
    </>
  );
}
