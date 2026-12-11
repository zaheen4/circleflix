interface ProgressBarProps {
  /** 0-100, or null for indeterminate. */
  percent: number | null;
  label?: string;
  className?: string;
}

export function ProgressBar({ percent, label, className = "" }: ProgressBarProps) {
  const clamped =
    percent == null ? null : Math.max(0, Math.min(100, percent));
  const indeterminate = clamped == null;
  return (
    <div
      role="progressbar"
      aria-label={label ?? "Progress"}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={indeterminate ? undefined : Math.round(clamped)}
      aria-valuetext={indeterminate ? "Unknown progress" : `${Math.round(clamped)}%`}
      className={`h-2 w-full overflow-hidden rounded-full bg-surface2 ${className}`}
    >
      <div
        className={`h-full rounded-full bg-accent ${
          indeterminate ? "w-full animate-pulse opacity-60" : "transition-[width]"
        }`}
        style={indeterminate ? undefined : { width: `${clamped}%` }}
      />
    </div>
  );
}
