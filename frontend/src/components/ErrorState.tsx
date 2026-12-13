import { AlertCircle, RotateCcw } from "lucide-react";

import { Button } from "./Button";

interface ErrorStateProps {
  message: string;
  /** Muted secondary line (e.g. raw HTTP status) under the heading. */
  detail?: string;
  onRetry?: () => void;
}

export function ErrorState({ message, detail, onRetry }: ErrorStateProps) {
  return (
    <div
      role="alert"
      className="flex flex-col items-center gap-3 px-6 py-12 text-center"
    >
      <AlertCircle aria-hidden="true" className="size-10 text-danger" />
      <p className="max-w-md text-sm text-text">{message}</p>
      {detail ? <p className="max-w-md text-xs text-muted">{detail}</p> : null}
      {onRetry ? (
        <Button
          variant="secondary"
          onClick={onRetry}
          aria-label="Retry loading"
          icon={<RotateCcw aria-hidden="true" className="size-4" />}
        >
          Retry
        </Button>
      ) : null}
    </div>
  );
}
