import { useCallback, useEffect, useRef, useState } from "react";

/**
 * Auto-advance countdown for the ended-state "Up Next" panel.
 *
 * When enabled with a non-null episodeKey, remaining starts at
 * `seconds` (default 10) and ticks down once per second; reaching
 * zero fires `onFire` exactly once and stops (remaining becomes
 * null). `cancel()` stops the current activation so `onFire` never
 * fires for it. Changing episodeKey, or flipping enabled from false
 * to true, restarts from the full count. While disabled (or with a
 * null episodeKey) remaining is null and no timer runs. The interval
 * is cleared on unmount and whenever the countdown ends.
 */
export function useUpNextCountdown(opts: {
  enabled: boolean;
  episodeKey: string | number | null;
  seconds?: number;
  onFire: () => void;
}): { remaining: number | null; cancel: () => void } {
  const { enabled, episodeKey, seconds = 10, onFire } = opts;
  const [remaining, setRemaining] = useState<number | null>(null);
  const remainingRef = useRef<number | null>(null);
  const intervalRef = useRef<ReturnType<typeof setInterval> | null>(null);
  const cancelledRef = useRef(false);
  const onFireRef = useRef(onFire);

  // Keep the callback current without restarting the countdown when
  // the caller passes a fresh closure on every render.
  useEffect(() => {
    onFireRef.current = onFire;
  }, [onFire]);

  const stop = useCallback(() => {
    if (intervalRef.current != null) {
      clearInterval(intervalRef.current);
      intervalRef.current = null;
    }
  }, []);

  const cancel = useCallback(() => {
    cancelledRef.current = true;
    stop();
    remainingRef.current = null;
    setRemaining(null);
  }, [stop]);

  useEffect(() => {
    if (!enabled || episodeKey == null) {
      remainingRef.current = null;
      setRemaining(null);
      return;
    }
    cancelledRef.current = false;
    if (seconds <= 0) {
      remainingRef.current = null;
      setRemaining(null);
      onFireRef.current();
      return;
    }
    remainingRef.current = seconds;
    setRemaining(seconds);
    intervalRef.current = setInterval(() => {
      if (cancelledRef.current) return;
      const prev = remainingRef.current;
      if (prev == null) return;
      const next = prev - 1;
      if (next <= 0) {
        remainingRef.current = null;
        setRemaining(null);
        stop();
        onFireRef.current();
      } else {
        remainingRef.current = next;
        setRemaining(next);
      }
    }, 1000);
    return () => {
      stop();
    };
  }, [enabled, episodeKey, seconds, stop]);

  return { remaining, cancel };
}
