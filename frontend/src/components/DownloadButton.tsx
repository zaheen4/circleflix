import { Download } from "lucide-react";

import { ApiError } from "../api/client";
import { useEnqueueDownloads } from "../api/hooks";

interface DownloadButtonProps {
  label: string;
  episodeIds: number[];
  disabled?: boolean;
  /** Called with the API detail verbatim on failure (e.g. storage guardrail 409). */
  onError?: (detail: string) => void;
  /** Called after a successful enqueue with the created job count. */
  onSuccess?: (jobCount: number) => void;
  variant?: "primary" | "secondary";
  className?: string;
}

export function DownloadButton({
  label,
  episodeIds,
  disabled = false,
  onError,
  onSuccess,
  variant = "secondary",
  className = "",
}: DownloadButtonProps) {
  const enqueue = useEnqueueDownloads();
  const isDisabled = disabled || enqueue.isPending || episodeIds.length === 0;

  const handleClick = () => {
    if (isDisabled) return;
    enqueue.mutate(episodeIds, {
      onSuccess: (result) => onSuccess?.(result.jobs.length),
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
      className={`inline-flex items-center gap-2 rounded-md px-3 py-2 text-sm font-medium transition-opacity focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50 ${
        variant === "primary"
          ? "bg-accent text-bg hover:opacity-90"
          : "border border-border bg-surface2 text-text hover:bg-surface"
      } ${className}`}
    >
      <Download
        aria-hidden="true"
        className={`size-4 ${enqueue.isPending ? "animate-pulse" : ""}`}
      />
      {enqueue.isPending ? "Starting..." : label}
    </button>
  );
}
