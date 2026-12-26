import { FileX } from "lucide-react";

import type { DeleteFilesScope } from "../api/client";
import { Button } from "./Button";
import { DialogShell } from "./dialog";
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
   * menuitem unmounts). */
  triggerId?: string;
  pending?: boolean;
  error?: string | null;
  onConfirm: () => void;
}

/**
 * Shared confirm dialog for deleting watched or unwatched downloaded
 * files (Downloads storage card + Title overflow menu), on the Radix
 * DialogShell: focus trapped/returned, Esc/backdrop close refused
 * while a delete is pending, Back closes in place via history guard.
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
    <DialogShell
      open={open}
      onClose={onClose}
      pending={pending}
      triggerId={triggerId}
      title={heading}
      description={description}
    >
      {error ? (
        <p key={error} role="alert" className="cf-shake text-sm text-danger">
          {error}
        </p>
      ) : null}
      <div className="flex flex-wrap items-center justify-end gap-2">
        <Button variant="secondary" disabled={pending} onClick={onClose}>
          Cancel
        </Button>
        <Button
          variant="danger"
          loading={pending}
          disabled={pending}
          onClick={onConfirm}
          icon={<FileX aria-hidden="true" className="size-4" />}
        >
          {pending ? "Deleting..." : "Delete files"}
        </Button>
      </div>
    </DialogShell>
  );
}
