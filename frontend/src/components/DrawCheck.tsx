import { motion, useReducedMotion } from "motion/react";

/**
 * Success check whose stroke draws itself in on mount. Used where a
 * save/complete confirmation needs a visible beat (saved notes,
 * success toasts). Stroke animation is skipped under reduced motion.
 */
export function DrawCheck({
  className = "size-4 shrink-0",
}: {
  className?: string;
}) {
  const reduce = useReducedMotion();
  return (
    <motion.svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={2.5}
      strokeLinecap="round"
      strokeLinejoin="round"
      className={className}
    >
      <motion.path
        d="M4 12.5 L10 18.5 L20 5.5"
        initial={reduce ? false : { pathLength: 0 }}
        animate={{ pathLength: 1 }}
        transition={{ duration: 0.35, ease: "easeOut", delay: 0.05 }}
      />
    </motion.svg>
  );
}
