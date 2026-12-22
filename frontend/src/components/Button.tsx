import type { AnchorHTMLAttributes, ButtonHTMLAttributes, ReactNode } from "react";
import { Loader2 } from "lucide-react";
import { Link } from "react-router-dom";
import { twMerge } from "tailwind-merge";

/** Visual variant of {@link Button}. */
export type ButtonVariant = "primary" | "secondary" | "ghost" | "danger";

/** Size of {@link Button}; all sizes floor at 44px tall (design spec §2.2). */
export type ButtonSize = "sm" | "md" | "lg";

/**
 * Props for {@link Button}: standard button attributes plus variant/size/loading/icon/`to`.
 * When `to` is set, renders a react-router `Link` with the same classes (`type`/`onClick` dropped).
 */
export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
  /** Shows a spinner (replacing `icon`), disables the button, and sets `aria-busy`. */
  loading?: boolean;
  /** Icon rendered before the label; replaced by the spinner while `loading`. */
  icon?: ReactNode;
  /** Router target; when set, renders a `Link` instead of a `<button>`. */
  to?: string;
  /** External URL; when set, renders an anchor instead of a button (target/rel pass through). */
  href?: string;
  target?: string;
  rel?: string;
}

const focusClasses =
  "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text";

const baseClasses =
  "inline-flex items-center justify-center gap-2 rounded-md text-sm font-medium transition-[transform,background-color,color,border-color,box-shadow,filter] duration-[var(--dur-press)] ease-[var(--ease-expo-out)] active:translate-y-px motion-safe:active:scale-[0.97] motion-reduce:active:translate-y-0 disabled:cursor-not-allowed disabled:opacity-50";

const variantClasses: Record<ButtonVariant, string> = {
  // Primary focus uses the two-layer ring (never accent-on-accent);
  // hover is luminance via brightness, never opacity (reads disabled).
  primary:
    "cf-focus-primary bg-accent text-bg hover:brightness-105 hover:shadow-[0_4px_14px_rgb(232_163_61/0.25)]",
  // aria-pressed tints the secondary button when toggled on, so
  // toggle rows (player settings) read as ON at a glance.
  secondary: `border border-border bg-surface2 text-text hover:bg-surface aria-pressed:border-accent/40 aria-pressed:bg-accent/15 aria-pressed:text-accent ${focusClasses}`,
  ghost: `text-muted hover:bg-surface2 hover:text-text ${focusClasses}`,
  danger: `border border-danger/60 text-danger hover:bg-danger/10 ${focusClasses}`,
};

const sizeClasses: Record<ButtonSize, string> = {
  lg: "min-h-12 px-6 py-2.5 text-[15px]",
  md: "min-h-11 px-4 py-2",
  sm: "min-h-11 px-3 py-1.5 text-[13px]",
};

/**
 * Shared button primitive: variant/size/loading states, optional leading icon,
 * and link mode via `to` (renders a react-router `Link` with the same classes).
 */
export function Button({
  variant = "secondary",
  size = "md",
  loading = false,
  icon,
  to,
  href,
  target,
  rel,
  className,
  type = "button",
  disabled,
  onClick,
  children,
  "aria-label": ariaLabel,
  "aria-busy": ariaBusy,
  "aria-current": ariaCurrent,
  title,
  ...rest
}: ButtonProps) {
  const classes = twMerge(
    baseClasses,
    variantClasses[variant],
    sizeClasses[size],
    className,
  );
  const content = (
    <>
      {loading ? (
        <Loader2
          aria-hidden="true"
          className="size-4 shrink-0 animate-spin motion-reduce:animate-none"
        />
      ) : (
        icon
      )}
      {children}
    </>
  );

  if (href) {
    if (disabled || loading) {
      return (
        <a
          aria-disabled="true"
          tabIndex={-1}
          className={classes}
          aria-label={ariaLabel}
          aria-busy={loading ? true : ariaBusy}
          aria-current={ariaCurrent}
          title={title}
        >
          {content}
        </a>
      );
    }
    return (
      <a
        href={href}
        target={target}
        rel={rel}
        className={twMerge(classes, "motion-safe:active:scale-[0.97]")}
        aria-label={ariaLabel}
        aria-busy={loading ? true : ariaBusy}
        aria-current={ariaCurrent}
        title={title}
        {...(rest as AnchorHTMLAttributes<HTMLAnchorElement>)}
      >
        {content}
      </a>
    );
  }

  if (to) {
    return (
      <Link
        to={to}
        className={twMerge(classes, "motion-safe:active:scale-[0.97]")}
        aria-label={ariaLabel}
        aria-busy={loading ? true : ariaBusy}
        aria-current={ariaCurrent}
        title={title}
        {...(rest as AnchorHTMLAttributes<HTMLAnchorElement>)}
      >
        {content}
      </Link>
    );
  }

  return (
    <button
      type={type}
      className={classes}
      disabled={disabled || loading}
      onClick={onClick}
      aria-label={ariaLabel}
      aria-busy={loading ? true : ariaBusy}
      aria-current={ariaCurrent}
      title={title}
      {...rest}
    >
      {content}
    </button>
  );
}
