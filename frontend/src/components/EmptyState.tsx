import { Inbox, type LucideIcon } from "lucide-react";
import type { ReactNode } from "react";

interface EmptyStateProps {
  title: string;
  message?: string;
  action?: ReactNode;
  /** Leading glyph; defaults to the generic Inbox. */
  icon?: LucideIcon;
}

export function EmptyState({ title, message, action, icon }: EmptyStateProps) {
  const Icon = icon ?? Inbox;
  return (
    <div className="flex flex-col items-center gap-3 px-6 py-12 text-center">
      <Icon aria-hidden="true" className="size-10 text-muted" />
      <h2 className="text-lg font-semibold text-text">{title}</h2>
      {message ? (
        <p className="max-w-md text-sm text-muted">{message}</p>
      ) : null}
      {action ? <div className="mt-2">{action}</div> : null}
    </div>
  );
}
