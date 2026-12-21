import { useEffect, useRef, type ReactNode } from "react";
import { X } from "lucide-react";
import { Dialog as DialogPrimitive } from "radix-ui";

import { Button } from "./Button";
import { twMerge } from "tailwind-merge";

export interface DialogShellProps {
  open: boolean;
  /** Requested close (Esc, backdrop, close button). Ignored while pending. */
  onClose: () => void;
  /** Title rendered in the header row (Radix Title, for aria). */
  title: ReactNode;
  /** Optional description rendered under the header (Radix Description). */
  description?: ReactNode;
  /** Body + footer content below the header. */
  children?: ReactNode;
  /** While true, close requests are refused (Esc/backdrop/close). */
  pending?: boolean;
  /** Element id to return focus to on close; falls back to the
   * element focused before open, then leaves Radix's default. */
  triggerId?: string;
  className?: string;
  /** Override initial focus when content opens (e.g. focus a form input). */
  onOpenAutoFocus?: (event: Event) => void;
}

/**
 * Shared modal shell on Radix Dialog (design spec §2.6): blurred
 * overlay, dialog elevation token, enter/exit animation via
 * data-state keyframes, focus trapped and returned to the trigger
 * (or pre-open element). Back-button history guarding stays with
 * callers via useDialogHistoryGuard.
 */
export function DialogShell({
  open,
  onClose,
  title,
  description,
  children,
  pending = false,
  triggerId,
  className,
  onOpenAutoFocus,
}: DialogShellProps) {
  const lastFocusedRef = useRef<Element | null>(null);
  const contentRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (open) lastFocusedRef.current = document.activeElement;
  }, [open]);

  const requestClose = () => {
    if (!pending) onClose();
  };

  return (
    <DialogPrimitive.Root
      open={open}
      onOpenChange={(next) => {
        if (!next) requestClose();
      }}
    >
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="cf-dialog-overlay z-[var(--z-dialog)]" />
        <DialogPrimitive.Content
          ref={contentRef}
          tabIndex={-1}
          onOpenAutoFocus={(event) => {
            if (onOpenAutoFocus) {
              onOpenAutoFocus(event);
              return;
            }
            // Safe default for confirms (critic MD-m1): focus the
            // Cancel action instead of the header Close button, so
            // an errant Enter cancels rather than confirms.
            const cancel = [...(contentRef.current?.querySelectorAll("button") ?? [])].find(
              (button) =>
                !button.disabled && button.textContent?.trim() === "Cancel",
            );
            if (cancel) {
              event.preventDefault();
              cancel.focus();
            } else {
              // No Cancel action (read-only dialogs): focus the body
              // instead of the header Close X, so a reflexive Enter
              // cannot dismiss what the user just opened to read.
              event.preventDefault();
              contentRef.current?.focus();
            }
          }}
          onEscapeKeyDown={(event) => {
            if (pending) event.preventDefault();
          }}
          onPointerDownOutside={(event) => {
            if (pending) event.preventDefault();
          }}
          onCloseAutoFocus={(event) => {
            const byId = triggerId ? document.getElementById(triggerId) : null;
            const target = byId ?? lastFocusedRef.current;
            if (target instanceof HTMLElement && target.isConnected) {
              event.preventDefault();
              target.focus();
            }
          }}
          className={twMerge(
            "cf-dialog-content fixed top-1/2 left-1/2 z-[var(--z-dialog)] w-[calc(100vw-2rem)] max-w-md -translate-x-1/2 -translate-y-1/2 rounded-lg border border-border bg-surface p-0 text-text shadow-dialog",
            className,
          )}
        >
          <div className="max-h-[85dvh] space-y-4 overflow-y-auto p-5">
            <div className="flex items-start justify-between gap-3">
              <DialogPrimitive.Title className="text-base font-semibold text-text">
                {title}
              </DialogPrimitive.Title>
              <Button
                variant="ghost"
                size="sm"
                disabled={pending}
                onClick={requestClose}
                aria-label="Close"
                className="min-w-11 rounded-full px-2"
              >
                <X aria-hidden="true" className="size-4" />
              </Button>
            </div>
            {description ? (
              <DialogPrimitive.Description className="text-sm text-muted">
                {description}
              </DialogPrimitive.Description>
            ) : (
              <DialogPrimitive.Description className="sr-only">
                Dialog
              </DialogPrimitive.Description>
            )}
            {children}
          </div>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}
