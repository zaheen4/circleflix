import { twMerge } from "tailwind-merge";

export type ProgressBarTone = "accent" | "success" | "danger";

interface ProgressBarProps {
  /**
   * Fraction 0–1, or null for indeterminate. The legacy `percent`
   * prop (0-100) is still accepted for compatibility; `value` wins
   * when both are supplied.
   */
  value?: number | null;
  /** Legacy 0-100 percent prop; prefer `value` (0-1). */
  percent?: number | null;
  tone?: ProgressBarTone;
  label?: string;
  className?: string;
}

const fillTones: Record<ProgressBarTone, string> = {
  accent: "bg-accent",
  success: "bg-success",
  danger: "bg-danger",
};

export function ProgressBar({
  value,
  percent,
  tone = "accent",
  label,
  className,
}: ProgressBarProps) {
  const rawFraction =
    value !== undefined ? value : percent != null ? percent / 100 : null;
  const clamped =
    rawFraction == null
      ? null
      : Math.max(0, Math.min(1, rawFraction));
  const indeterminate = clamped == null;
  const pct = indeterminate ? null : Math.round(clamped * 100);
  return (
    <div
      role="progressbar"
      aria-label={label ?? "Progress"}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={pct ?? undefined}
      aria-valuetext={
        indeterminate
          ? (label ?? "Unknown progress")
          : label
            ? `${label} ${pct}%`
            : `${pct}%`
      }
      className={twMerge(
        "h-1 w-full overflow-hidden rounded-full bg-surface2 ring-1 ring-border-strong ring-inset",
        className,
      )}
    >
      <div
        className={`${fillTones[tone]} h-full w-full origin-left rounded-full ${
          indeterminate
            ? "cf-skeleton opacity-60 motion-reduce:animate-none"
            : "transition-transform duration-200 ease-linear motion-reduce:transition-none"
        }`}
        style={indeterminate ? undefined : { transform: `scaleX(${clamped})` }}
      />
    </div>
  );
}
