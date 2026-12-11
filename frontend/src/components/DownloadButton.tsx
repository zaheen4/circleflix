import { Download } from "lucide-react";

import { ApiError } from "../api/client";
import { useEnqueueDownloads } from "../api/hooks";
import { useToast } from "./Toast";

interface DownloadButtonProps {
  label: string;
  episodeIds: number[];
  disabled?: boolean;
  /** Called with the API detail verbatim on failure (e.g. storage guardrail 409). */
  onError?: (detail: string) => void;
  /** Called after a successful enqueue with the created job count. */
  onSuccess?: (jobCount: number) => void;
  variant?: "primary" | "secondary";
  /** Smaller padding/text/gap so the label fits the fixed episode-row action slot. */
  compact?: boolean;
  className?: string;
}

export function DownloadButton({
  label,
  episodeIds,
  disabled = false,
  onError,
  onSuccess,
  variant = "secondary",
  compact = false,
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
    <button
      type="button"
      onClick={handleClick}
      disabled={isDisabled}
      title={label}
      className={`inline-flex max-w-full items-center rounded-md font-medium transition duration-200 ease-out active:translate-y-px focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent motion-reduce:active:translate-y-0 disabled:cursor-not-allowed disabled:opacity-50 ${
        compact ? "gap-1.5 px-2 py-2 text-xs" : "gap-2 px-3 py-2 text-sm"
      } ${
        variant === "primary"
          ? "bg-accent text-bg hover:opacity-90"
          : "border border-border bg-surface2 text-text hover:bg-surface"
      } ${className}`}
    >
      <Download
        aria-hidden="true"
        className={`size-4 shrink-0 ${enqueue.isPending ? "animate-pulse" : ""}`}
      />
      <span className="min-w-0 truncate">
        {enqueue.isPending ? "Starting..." : label}
      </span>
    </button>
  );
}
