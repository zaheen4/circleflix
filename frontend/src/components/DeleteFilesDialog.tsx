import { useId, useLayoutEffect, useRef } from "react";
import { FileX, X } from "lucide-react";

import type { DeleteFilesScope } from "../api/client";
import { Button } from "./Button";
import { formatBytes } from "../lib/format";
import { useDialogHistoryGuard } from "../lib/useDialogHistoryGuard";

export interface DeleteFilesDialogProps {
  open: boolean;
  onClose: () => void;
  /** Which pool is being deleted; drives heading and body copy. */
  scope: DeleteFilesScope;
  /** Scoped episode count in scope (watched or unwatched downloaded). */
  count: number;
  /** Known bytes that will be freed (formatted via formatBytes). */
  bytes: number;
  /** Optional pre-formatted size label (e.g. summarizeSizes label with
   * unknown-size handling); overrides the formatted `bytes` when set. */
  sizeLabel?: string;
  /** Title name for the heading when scoped to one title. */
  titleLabel?: string | null;
  /** Element id to return focus to on close (the trigger; for the title
   * overflow menu pass the persistent More-actions button, since the
   * menuitem unmounts). Falls back to the pre-open active element. */
  triggerId?: string;
  pending?: boolean;
  error?: string | null;
  onConfirm: () => void;
}

/**
 * Shared confirm dialog for deleting watched or unwatched downloaded
 * files (Downloads storage card + Title overflow menu). Native <dialog>
 * showModal pattern: dialogRef sync effect, backdrop click close, Esc
 * native (cancel event), focus returned to the trigger on close.
 */
export function DeleteFilesDialog({
  open,
  onClose,
  scope,
  count,
  bytes,
  sizeLabel,
  titleLabel,
  triggerId,
  pending = false,
  error = null,
  onConfirm,
}: DeleteFilesDialogProps) {
  // Back closes this confirm in place (guard entry); while a delete is
  // pending the Back-close is swallowed (guard consumed, dialog stays).
  useDialogHistoryGuard(open, onClose, { disabled: pending });
  const dialogRef = useRef<HTMLDialogElement>(null);
  const lastFocusedRef = useRef<Element | null>(null);
  const uid = useId().replace(/[^a-zA-Z0-9_-]/g, "");
  const headingId = `delete-files-heading-${uid}`;
  const descriptionId = `delete-files-description-${uid}`;

  useLayoutEffect(() => {
    const dialog = dialogRef.current;
    if (!dialog) return;
    if (open) {
      lastFocusedRef.current = document.activeElement;
      if (!dialog.open) dialog.showModal();
    } else if (dialog.open) {
      dialog.close();
    }
  }, [open]);

  const focusTrigger = () => {
    const byId = triggerId ? document.getElementById(triggerId) : null;
    const target = byId ?? lastFocusedRef.current;
    if (target instanceof HTMLElement && target.isConnected) {
      target.focus();
    }
  };

  const handleDialogClose = () => {
    onClose();
    focusTrigger();
  };

  const handleRequestClose = () => {
    if (pending) return;
    if (dialogRef.current?.open) {
      dialogRef.current.close();
    } else {
      handleDialogClose();
    }
  };

  const sizeText = sizeLabel ?? formatBytes(bytes);
  const unwatched = scope === "unwatched";
  const heading = titleLabel
    ? unwatched
      ? `Delete unwatched files for ${titleLabel}?`
      : `Delete watched files for ${titleLabel}?`
    : unwatched
      ? "Delete unwatched files?"
      : "Delete watched files?";
  const description = unwatched
    ? `${count} unwatched downloaded file${count === 1 ? "" : "s"} · ${sizeText} will be deleted from your library. Your library entries stay — you can download them again any time.`
    : `${count} watched file${count === 1 ? "" : "s"} · ${sizeText} will be deleted from your library. Watched history stays — you can re-download anytime.`;

  return (
    <dialog
      ref={dialogRef}
      aria-labelledby={headingId}
      aria-describedby={descriptionId}
      onClose={handleDialogClose}
      onCancel={(event) => {
        if (pending) event.preventDefault();
      }}
      onClick={(event) => {
        if (event.target === event.currentTarget) handleRequestClose();
      }}
      className="m-auto w-[calc(100vw-2rem)] max-w-md rounded-lg border border-border bg-surface p-0 text-text shadow-2xl backdrop:bg-bg/80"
    >
      <div className="space-y-4 p-5">
        <div className="flex items-start justify-between gap-3">
          <h3 id={headingId} className="text-base font-semibold text-text">
            {heading}
          </h3>
          <Button
            variant="ghost"
            size="sm"
            disabled={pending}
            onClick={handleRequestClose}
            aria-label="Close"
            className="min-w-11 px-2"
          >
            <X aria-hidden="true" className="size-4" />
          </Button>
        </div>
        <p id={descriptionId} className="text-sm text-muted">
          {description}
        </p>
        {error ? (
          <p role="alert" className="text-sm text-danger">
            {error}
          </p>
        ) : null}
        <div className="flex flex-wrap justify-end gap-2">
          <Button
            variant="secondary"
            disabled={pending}
            onClick={handleRequestClose}
          >
            Cancel
          </Button>
          <Button
            variant="danger"
            loading={pending}
            onClick={onConfirm}
            icon={<FileX aria-hidden="true" className="size-4" />}
          >
            {pending ? "Deleting..." : "Delete files"}
          </Button>
        </div>
      </div>
    </dialog>
  );
}
