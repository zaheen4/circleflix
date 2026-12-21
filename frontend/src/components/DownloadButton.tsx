import { Download } from "lucide-react";

import { ApiError } from "../api/client";
import { useEnqueueDownloads } from "../api/hooks";
import { Button } from "./Button";
import { useToast } from "./Toast";

interface DownloadButtonProps {
  label: string;
  /** Shorter label under the sm breakpoint (full label stays in title/aria). */
  shortLabel?: string;
  episodeIds: number[];
  disabled?: boolean;
  /** Called with the API detail verbatim on failure (e.g. storage guardrail 409). */
  onError?: (detail: string) => void;
  /** Called after a successful enqueue with the created job count. */
  onSuccess?: (jobCount: number) => void;
  variant?: "primary" | "secondary";
  /** Smaller padding/text/gap for dense rows. */
  compact?: boolean;
  /** Button size when not compact (hero actions use lg). */
  size?: "md" | "lg";
  className?: string;
}

export function DownloadButton({
  label,
  shortLabel,
  episodeIds,
  disabled = false,
  onError,
  onSuccess,
  variant = "secondary",
  compact = false,
  size = "md",
  className = "",
}: DownloadButtonProps) {
  const enqueue = useEnqueueDownloads();
  const toast = useToast();
  const isDisabled = disabled || enqueue.isPending || episodeIds.length === 0;

  const handleClick = () => {
    if (isDisabled) return;
    enqueue.mutate(episodeIds, {
      onSuccess: (result) => {
        if (result.jobs.length > 0) {
          toast.success(
            `Queued ${result.jobs.length} ${result.jobs.length === 1 ? "download" : "downloads"}`,
          );
        }
        onSuccess?.(result.jobs.length);
      },
      onError: (error) =>
        onError?.(
          error instanceof ApiError
            ? error.detail
            : error.message || "Could not start download.",
        ),
    });
  };

  return (
    <Button
      variant={variant}
      size={compact ? "sm" : size}
      loading={enqueue.isPending}
      onClick={handleClick}
      disabled={isDisabled}
      title={label}
      icon={<Download aria-hidden="true" className="size-4 shrink-0" />}
      className={`max-w-full ${className}`}
    >
      <span className="min-w-0 text-center whitespace-nowrap">
        {enqueue.isPending ? (
          "Starting..."
        ) : shortLabel ? (
          <>
            <span className="min-[30rem]:hidden">{shortLabel}</span>
            <span className="hidden min-[30rem]:inline">{label}</span>
          </>
        ) : (
          label
        )}
      </span>
    </Button>
  );
}
