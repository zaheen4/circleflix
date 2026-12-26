import { animate, useReducedMotion } from "motion/react";
import { useEffect, useRef, useState } from "react";

/**
 * Number that rolls to its new value instead of snapping. For slow-
 * changing totals only (counts, byte totals) — never for per-second
 * rates, where rolling would churn constantly. Reduced-motion
 * renders the value directly.
 */
export function RollingNumber({
  value,
  format,
  className,
}: {
  value: number;
  format: (n: number) => string;
  className?: string;
}) {
  const reduce = useReducedMotion();
  const [display, setDisplay] = useState(value);
  const displayRef = useRef(value);

  useEffect(() => {
    const from = displayRef.current;
    if (reduce || from === value) {
      displayRef.current = value;
      setDisplay(value);
      return undefined;
    }
    const controls = animate(from, value, {
      duration: 0.45,
      ease: "easeOut",
      onUpdate: (v) => {
        displayRef.current = v;
        setDisplay(v);
      },
      onComplete: () => {
        displayRef.current = value;
        setDisplay(value);
      },
    });
    return () => controls.stop();
  }, [value, reduce]);

  return <span className={className}>{format(reduce ? value : display)}</span>;
}
