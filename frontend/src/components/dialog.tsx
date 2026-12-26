import { useEffect, useRef, useState, type ReactNode } from "react";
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

  // Radix keeps the content mounted through the exit animation, but
  // callers clear their state on close — rendering the title/body
  // from the last open values keeps the middle from going blank
  // (or swapping copy) while the shell animates out.
  const [settledTitle, setSettledTitle] = useState(title);
  const [settledDescription, setSettledDescription] = useState(description);
  useEffect(() => {
    if (open) {
      setSettledTitle(title);
      setSettledDescription(description);
    }
  }, [open, title, description]);
  const shownTitle = open ? title : settledTitle;
  const shownDescription = open ? description : settledDescription;
  const [settledChildren, setSettledChildren] = useState(children);
  useEffect(() => {
    if (open) setSettledChildren(children);
  }, [open, children]);

  useEffect(() => {
    if (!open) return;
    const active = document.activeElement;
    if (
      active instanceof HTMLElement &&
      contentRef.current &&
      !contentRef.current.contains(active)
    ) {
      lastFocusedRef.current = active;
    }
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
            const active = document.activeElement;
            if (
              active instanceof HTMLElement &&
              contentRef.current &&
              !contentRef.current.contains(active)
            ) {
              lastFocusedRef.current = active;
            }
            if (onOpenAutoFocus) {
              onOpenAutoFocus(event);
              return;
            }
            // Safe default for confirms (critic MD-m1): focus the
            // safe action instead of the header Close button, so an
            // errant Enter cannot confirm. preventScroll everywhere:
            // focusing the fixed container otherwise scroll-jumps
            // the page behind the dialog.
            const safeButton = [
              ...(contentRef.current?.querySelectorAll("button") ?? []),
            ].find(
              (button) =>
                !button.disabled &&
                ["Keep downloading", "Cancel", "Keep key"].includes(
                  button.textContent?.trim() ?? "",
                ),
            );
            if (safeButton) {
              event.preventDefault();
              safeButton.focus({ preventScroll: true });
            } else {
              // No safe action (read-only dialogs): focus the body
              // instead of the header Close X, so a reflexive Enter
              // cannot dismiss what the user just opened to read.
              event.preventDefault();
              contentRef.current?.focus({ preventScroll: true });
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
              target.focus({ preventScroll: true });
            }
          }}
          className={twMerge(
            "cf-dialog-content fixed top-1/2 left-1/2 z-[var(--z-dialog)] w-[calc(100vw-2rem)] max-w-md -translate-x-1/2 -translate-y-1/2 rounded-xl border border-border bg-surface p-0 text-text shadow-dialog outline-none",
            className,
          )}
        >
          <div className="max-h-[85dvh] space-y-4 overflow-y-auto p-5">
            <div className="flex items-start justify-between gap-3">
              <DialogPrimitive.Title className="text-base font-semibold text-text">
                {shownTitle}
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
            {shownDescription ? (
              <DialogPrimitive.Description className="text-sm text-muted">
                {shownDescription}
              </DialogPrimitive.Description>
            ) : (
              <DialogPrimitive.Description className="sr-only">
                Dialog
              </DialogPrimitive.Description>
            )}
            {open ? children : settledChildren}
          </div>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}
