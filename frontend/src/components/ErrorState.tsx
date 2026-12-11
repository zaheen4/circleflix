import { AlertCircle, RotateCcw } from "lucide-react";

interface ErrorStateProps {
  message: string;
  onRetry?: () => void;
}

export function ErrorState({ message, onRetry }: ErrorStateProps) {
  return (
    <div
      role="alert"
      className="flex flex-col items-center gap-3 px-6 py-12 text-center"
    >
      <AlertCircle aria-hidden="true" className="size-10 text-danger" />
      <p className="max-w-md text-sm text-text">{message}</p>
      {onRetry ? (
        <button
          type="button"
          onClick={onRetry}
          aria-label="Retry loading"
          className="inline-flex items-center gap-2 rounded-md border border-border bg-surface2 px-4 py-2 text-sm font-medium text-text transition-colors hover:bg-surface focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        >
          <RotateCcw aria-hidden="true" className="size-4" />
          Retry
        </button>
      ) : null}
    </div>
  );
}
