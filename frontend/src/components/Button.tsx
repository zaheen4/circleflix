import type { AnchorHTMLAttributes, ButtonHTMLAttributes, ReactNode } from "react";
import { Loader2 } from "lucide-react";
import { Link } from "react-router-dom";
import { twMerge } from "tailwind-merge";

/** Visual variant of {@link Button}. */
export type ButtonVariant = "primary" | "secondary" | "ghost" | "danger";

/** Size of {@link Button}; `sm` is dense on desktop but 44px tall on small screens. */
export type ButtonSize = "sm" | "md";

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

const baseClasses =
  "inline-flex items-center justify-center gap-2 rounded-md text-sm font-medium transition duration-200 ease-out active:translate-y-px motion-safe:active:scale-[0.98] motion-reduce:active:translate-y-0 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50";

const variantClasses: Record<ButtonVariant, string> = {
  primary: "bg-accent text-bg hover:opacity-90",
  secondary: "border border-border bg-surface2 text-text hover:bg-surface",
  ghost: "text-muted hover:bg-surface2 hover:text-text",
  danger: "border border-danger/60 text-danger hover:bg-danger/10",
};

const sizeClasses: Record<ButtonSize, string> = {
  md: "min-h-11 px-4 py-2",
  sm: "min-h-11 px-3 py-1.5 text-[13px] sm:min-h-9",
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
    return (
      <a
        href={href}
        target={target}
        rel={rel}
        className={classes}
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
        className={classes}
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
