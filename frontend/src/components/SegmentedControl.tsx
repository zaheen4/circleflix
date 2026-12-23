import { useId, type ReactNode } from "react";
import { motion } from "motion/react";
import { twMerge } from "tailwind-merge";

import { SPRING } from "../lib/motion";
import { useSpatialGrid } from "../lib/useSpatialGrid";

/** One selectable option in a {@link SegmentedControl}. */
export interface SegmentedControlOption<T extends string> {
  value: T;
  label: ReactNode;
}

/** Props for {@link SegmentedControl}. */
export interface SegmentedControlProps<T extends string> {
  options: SegmentedControlOption<T>[];
  value: T;
  onChange: (value: T) => void;
  ariaLabel: string;
  className?: string;
  /**
   * Ghost variant for navigation-style controls (e.g. season tabs):
   * transparent track, no accent fill — the thumb is a quiet
   * surface2 fill so the control reads as context, not a primary
   * action (design spec §2.3/§3: season = ghost, filter = filled).
   */
  ghost?: boolean;
  /**
   * Inset the track by 3px so the active thumb never touches the
   * track border (speed-limit presets). Track grows 6px taller.
   */
  padded?: boolean;
  /** Smaller option text/padding (13px) for dense rows like the Downloads state tabs. */
  compact?: boolean;
}

/**
 * Segmented control: a single options track where the active option
 * carries a sliding accent thumb (`aria-pressed` on every option).
 */
export function SegmentedControl<T extends string>({
  options,
  value,
  onChange,
  ariaLabel,
  className,
  ghost = false,
  padded = false,
  compact = false,
}: SegmentedControlProps<T>) {
  const thumbId = useId();
  // Roving tabindex + arrow navigation (APG): one Tab stop for the
  // whole control, arrows move between options. Selection still
  // follows Enter/Space/click, matching the toggle semantics.
  const grid = useSpatialGrid<HTMLDivElement>();
  return (
    <div
      ref={grid.ref}
      onKeyDown={grid.onKeyDown}
      onFocus={grid.onFocus}
      role="group"
      aria-label={ariaLabel}
      className={twMerge(
        ghost
          ? "inline-flex rounded-lg border border-transparent bg-transparent p-0 gap-1"
          : `inline-flex rounded-lg border border-border bg-surface gap-1 ${
              padded ? "p-[3px]" : "p-0"
            }`,
        className,
      )}
    >
      {options.map((option) => {
        const active = option.value === value;
        return (
          <button
            key={option.value}
            type="button"
            tabIndex={active ? 0 : -1}
            aria-pressed={active}
            onClick={() => onChange(option.value)}
            className={`relative inline-flex min-h-11 items-center justify-center rounded-md ${compact ? "px-2.5 text-[13px]" : "px-3 text-sm"} font-medium whitespace-nowrap transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] ${
              active
                ? ghost
                  ? "font-medium text-text focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-text"
                  : "cf-focus-primary font-medium text-on-accent"
                : "text-muted hover:bg-surface2 hover:text-text focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-text"
            }`}
          >
            {active ? (
              <motion.span
                aria-hidden="true"
                layoutId={`seg-thumb-${thumbId}`}
                className={`absolute inset-0 rounded-md ${ghost ? "bg-surface2" : "bg-accent"}`}
                transition={SPRING.thumb}
                initial={false}
              />
            ) : null}
            <span className="relative z-10">{option.label}</span>
          </button>
        );
      })}
    </div>
  );
}
