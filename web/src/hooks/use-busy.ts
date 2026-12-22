import { useCallback, useRef, useState } from "react";

/**
 * useBusy runs one action at a time, for the button that starts it: busy is
 * true from the click until the whole action has ended (its request and
 * whatever follows it, such as opening the new job's page), and a second
 * click meanwhile does nothing. A mutation's own isPending ends with the
 * request, which lets a click in between send it twice.
 */
export function useBusy(): { busy: boolean; run: (action: () => Promise<void>) => Promise<void> } {
  const [busy, setBusy] = useState(false);
  const running = useRef(false);
  const run = useCallback(async (action: () => Promise<void>) => {
    if (running.current) return;
    running.current = true;
    setBusy(true);
    try {
      await action();
    } finally {
      running.current = false;
      setBusy(false);
    }
  }, []);
  return { busy, run };
}
