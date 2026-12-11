import type { ReactNode } from "react";
import { twMerge } from "tailwind-merge";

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
}

/**
 * Segmented control: a single options track where the active option is
 * accent-filled (`aria-pressed` on every option button).
 */
export function SegmentedControl<T extends string>({
  options,
  value,
  onChange,
  ariaLabel,
  className,
}: SegmentedControlProps<T>) {
  return (
    <div
      role="group"
      aria-label={ariaLabel}
      className={twMerge(
        "inline-flex rounded-lg border border-border bg-surface p-1 gap-1",
        className,
      )}
    >
      {options.map((option) => {
        const active = option.value === value;
        return (
          <button
            key={option.value}
            type="button"
            aria-pressed={active}
            onClick={() => onChange(option.value)}
            className={`inline-flex min-h-11 sm:min-h-9 items-center justify-center rounded-md px-3 text-sm font-medium transition duration-200 ease-out focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
              active
                ? "bg-accent text-bg hover:opacity-90"
                : "text-muted hover:text-text hover:bg-surface2"
            }`}
          >
            {option.label}
          </button>
        );
      })}
    </div>
  );
}
