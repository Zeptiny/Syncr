import { Check, Copy, X } from "lucide-react";
import { useEffect, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { copyText } from "@/lib/clipboard";
import { cn } from "@/lib/utils";

/** How long the outcome shows before the button reads as before. */
const COPIED_MS = 1800;
const FAILED_MS = 6000;

/**
 * CopyButton copies a value and confirms with a check mark, or says that
 * the browser did not copy it. onResult is told which.
 */
export function CopyButton({
  value,
  label = "Copy",
  className,
  variant = "outline",
  onResult,
}: {
  value: string;
  label?: string;
  className?: string;
  variant?: "outline" | "ghost" | "secondary";
  onResult?: (copied: boolean) => void;
}) {
  const [outcome, setOutcome] = useState<"copied" | "failed">();
  useEffect(() => {
    if (!outcome) return;
    const id = window.setTimeout(
      () => setOutcome(undefined),
      outcome === "copied" ? COPIED_MS : FAILED_MS,
    );
    return () => window.clearTimeout(id);
  }, [outcome]);
  const done = (copied: boolean) => {
    setOutcome(copied ? "copied" : "failed");
    onResult?.(copied);
  };
  return (
    <Button
      type="button"
      size="sm"
      variant={variant}
      className={cn("font-sans", className)}
      onClick={() => {
        copyText(value).then(
          () => done(true),
          () => done(false),
        );
      }}
    >
      {outcome === "copied" ? (
        <Check aria-hidden />
      ) : outcome === "failed" ? (
        <X aria-hidden />
      ) : (
        <Copy aria-hidden />
      )}
      <span aria-live="polite">
        {outcome === "copied" ? "Copied" : outcome === "failed" ? "Couldn't copy" : label}
      </span>
    </Button>
  );
}

/**
 * CodeBlock shows a command or secret in the monospace face with a copy
 * button. When the browser refuses to copy, it selects the text and says
 * how to copy it by hand: a one-time token is not shown again.
 */
export function CodeBlock({
  value,
  label,
  className,
  copyLabel,
}: {
  value: string;
  /** label names the content, e.g. the shell ("Shell", "PowerShell"). */
  label?: string;
  className?: string;
  copyLabel?: string;
}) {
  const text = useRef<HTMLPreElement>(null);
  const [failed, setFailed] = useState(false);
  const onResult = (copied: boolean) => {
    setFailed(!copied);
    if (!copied && text.current) window.getSelection()?.selectAllChildren(text.current);
  };
  return (
    <div
      className={cn(
        "overflow-hidden rounded-lg border border-sidebar-border bg-sidebar",
        className,
      )}
    >
      <div className="flex h-10 items-center justify-between border-b border-sidebar-border pr-1.5 pl-4 text-xs text-sidebar-foreground">
        <span>{label}</span>
        <CopyButton
          value={value}
          label={copyLabel}
          variant="ghost"
          onResult={onResult}
          className="h-7 font-sans text-sidebar-foreground hover:bg-sidebar-accent hover:text-sidebar-accent-foreground"
        />
      </div>
      <pre
        ref={text}
        className="overflow-x-auto px-4 py-3.5 font-mono text-[12.5px] leading-[1.7] break-all whitespace-pre-wrap text-sidebar-accent-foreground select-text"
      >
        {value}
      </pre>
      {failed && (
        <p
          role="status"
          className="border-t border-sidebar-border px-4 py-2.5 text-xs leading-5 text-sidebar-accent-foreground"
        >
          Your browser did not allow copying. Press Ctrl+C (⌘C on a Mac) to copy the selected text.
        </p>
      )}
    </div>
  );
}
