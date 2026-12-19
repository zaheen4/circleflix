/**
 * Motion tokens — single source for animation timing across the app.
 * Mirrors the CSS vars in theme.css (§1.5 of the design spec);
 * components import from here, never inline numbers.
 */
export const EASE = {
  expoOut: [0.22, 1, 0.36, 1],
  exit: [0.55, 0, 1, 0.45],
  standard: [0.4, 0, 0.2, 1],
} as const;

/** Durations in seconds (Motion convention). */
export const DUR = {
  press: 0.1,
  hover: 0.16,
  enter: 0.22,
  exit: 0.14,
  shared: 0.38,
  /** Route crossfade (PageShell only): shorter than general enter/exit
   * so page swaps settle fast without a perceptible shrink/ghost. */
  pageEnter: 0.12,
  pageExit: 0.08,
} as const;

/** Named springs. `press` has no bounce (tactile), `toast` settles slightly. */
export const SPRING = {
  press: { type: "spring", stiffness: 600, damping: 32, mass: 0.5 },
  thumb: { type: "spring", stiffness: 420, damping: 34, mass: 0.7 },
  toast: { type: "spring", stiffness: 340, damping: 30, mass: 0.8 },
  layout: { type: "spring", stiffness: 380, damping: 36, mass: 0.9 },
  dialog: { type: "spring", stiffness: 380, damping: 34, mass: 0.8 },
} as const;

/** Mount stagger: index * step, capped (design spec §1.5). */
export function staggerDelay(index: number): number {
  return Math.min(index * 0.035, 0.21);
}
