/**
 * copyText writes text to the clipboard and rejects when nothing was
 * copied. Browsers offer navigator.clipboard only on secure origins (https
 * and localhost); on a controller opened over http:// it copies the way
 * documents do.
 */
export async function copyText(text: string): Promise<void> {
  if (navigator.clipboard?.writeText) {
    await navigator.clipboard.writeText(text);
    return;
  }
  if (!copyFromDocument(text)) throw new Error("The browser did not allow copying.");
}

/**
 * copyFromDocument copies text with the document's copy command and reports
 * whether the browser did it. The text is selected as a range and set in
 * the copy event, never focused in a text field: a dialog or a menu takes
 * the focus back at once, and the command would then copy whatever is
 * selected there. The reader's own selection is put back afterwards.
 */
function copyFromDocument(text: string): boolean {
  const restore = saveSelection();
  const holder = document.createElement("span");
  holder.textContent = text;
  holder.setAttribute("aria-hidden", "true");
  // Selectable and as written wherever it is, but out of sight.
  holder.style.cssText =
    "position:fixed;top:0;left:0;opacity:0;pointer-events:none;white-space:pre;user-select:text;-webkit-user-select:text";
  const onCopy = (e: ClipboardEvent) => {
    if (!e.clipboardData) return;
    e.stopImmediatePropagation();
    e.preventDefault();
    e.clipboardData.setData("text/plain", text);
  };
  document.body.appendChild(holder);
  document.addEventListener("copy", onCopy, true);
  try {
    // Some browsers only run the command while something is selected.
    const range = document.createRange();
    range.selectNodeContents(holder);
    const selection = document.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    document.removeEventListener("copy", onCopy, true);
    holder.remove();
    restore();
  }
}

/** saveSelection returns a function that puts the current focus and selection back. */
function saveSelection(): () => void {
  const active = document.activeElement;
  const field =
    active instanceof HTMLInputElement || active instanceof HTMLTextAreaElement
      ? active
      : undefined;
  // Fields without a text selection (a date, a checkbox) report null.
  const start = field?.selectionStart ?? null;
  const end = field?.selectionEnd ?? null;
  const direction = field?.selectionDirection ?? undefined;
  const selection = document.getSelection();
  const ranges = selection
    ? Array.from({ length: selection.rangeCount }, (_, i) => selection.getRangeAt(i))
    : [];
  return () => {
    selection?.removeAllRanges();
    for (const r of ranges) selection?.addRange(r);
    if (active instanceof HTMLElement && document.activeElement !== active)
      active.focus({ preventScroll: true });
    if (field && start !== null && end !== null) field.setSelectionRange(start, end, direction);
  };
}
