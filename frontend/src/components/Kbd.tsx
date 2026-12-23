import type { ReactNode } from "react";

/** Key-cap chip for shortcut hints: one style for the search trigger,
 * the palette, and the shortcuts dialog. Text color is the caller's. */
export function Kbd({
  children,
  className = "",
}: {
  children: ReactNode;
  className?: string;
}) {
  return (
    <kbd
      className={`cf-numeric inline-flex items-center rounded border border-border bg-surface2 px-2 py-0.5 text-xs font-medium ${className}`}
    >
      {children}
    </kbd>
  );
}
