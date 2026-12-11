import {
  AlertCircle,
  Check,
  Clock,
  Copy,
  Download,
  FolderOpen,
  Play,
} from "lucide-react";
import { useState } from "react";

import { ApiError, api, type EpisodeOut, type TitleKind } from "../api/client";
import { useSetWatched } from "../api/hooks";
import {
  episodeCode,
  episodeDisplayName,
  formatBytes,
  formatDuration,
} from "../lib/format";
import { DownloadButton } from "./DownloadButton";

interface OpenResponse {
  opened: boolean;
  path: string;
}

function StatusIcon({ episode }: { episode: EpisodeOut }) {
  switch (episode.status) {
    case "downloaded":
      return (
        <span
          title="Downloaded"
          className="inline-flex size-6 items-center justify-center rounded-full bg-surface2 text-success"
        >
          <Check aria-hidden="true" className="size-4" />
        </span>
      );
    case "watched":
      return (
        <span
          title="Watched"
          className="inline-flex size-6 items-center justify-center rounded-full bg-surface2 text-accent"
        >
          <Check aria-hidden="true" className="size-4" />
        </span>
      );
    case "downloading":
      return (
        <span
          title="Downloading"
          className="inline-flex size-6 items-center justify-center rounded-full bg-surface2 text-accent"
        >
          <Download aria-hidden="true" className="size-4 animate-pulse" />
        </span>
      );
    case "queued":
      return (
        <span
          title="Queued"
          className="inline-flex size-6 items-center justify-center rounded-full bg-surface2 text-muted"
        >
          <Clock aria-hidden="true" className="size-4" />
        </span>
      );
    case "unmatched":
      return (
        <span
          title="Unmatched"
          className="inline-flex size-6 items-center justify-center rounded-full bg-surface2 text-danger"
        >
          <AlertCircle aria-hidden="true" className="size-4" />
        </span>
      );
    default:
      // Watched-ness is watched_at, independent of status (fix round 1):
      // an available+watched episode shows the watched check, not Play.
      if (episode.watched_at != null) {
        return (
          <span
            title="Watched"
            className="inline-flex size-6 items-center justify-center rounded-full bg-surface2 text-accent"
          >
            <Check aria-hidden="true" className="size-4" />
          </span>
        );
      }
      return (
        <span
          title="Available"
          className="inline-flex size-6 items-center justify-center rounded-full bg-surface2 text-muted"
        >
          <Play aria-hidden="true" className="size-4" />
        </span>
      );
  }
}

interface EpisodeRowProps {
  episode: EpisodeOut;
  kind: TitleKind;
  highlighted?: boolean;
  onActionError?: (detail: string) => void;
}

export function EpisodeRow({
  episode,
  kind,
  highlighted = false,
  onActionError,
}: EpisodeRowProps) {
  const setWatched = useSetWatched();
  const [openState, setOpenState] = useState<"idle" | "opening" | "opened">("idle");
  const [openPath, setOpenPath] = useState<string | null>(null);

  // Fix round 1: watched-ness is watched_at, never status.
  const watched = episode.watched_at != null;
  const inProgress =
    episode.status === "queued" || episode.status === "downloading";
  const isDownloaded = episode.status === "downloaded";
  const code = kind === "tv" ? episodeCode(episode) : "";
  const label = episodeDisplayName(episode);

  const handleWatched = (next: boolean) => {
    setWatched.mutate(
      { episodeId: episode.id, watched: next },
      {
        onError: (error) =>
          onActionError?.(
            error instanceof ApiError
              ? error.detail
              : error.message || "Could not update watched state.",
          ),
      },
    );
  };

  const handleOpen = async () => {
    setOpenState("opening");
    try {
      const result = await api<OpenResponse>(`/api/episodes/${episode.id}/open`, {
        method: "POST",
      });
      setOpenPath(result.path);
      setOpenState("opened");
      // Brief: Open also copies the absolute path (resolved server-side).
      try {
        await navigator.clipboard.writeText(result.path);
      } catch {
        // Clipboard may be unavailable; the on-screen path note remains.
      }
    } catch (error) {
      setOpenState("idle");
      onActionError?.(
        error instanceof ApiError
          ? error.detail
          : error instanceof Error
            ? error.message
            : "Could not open this episode.",
      );
    }
  };

  const handleCopyPath = async () => {
    if (!openPath) return;
    try {
      await navigator.clipboard.writeText(openPath);
    } catch {
      // No clipboard access in this context; path is shown in the note.
    }
  };

  return (
    <li
      id={`episode-${episode.id}`}
      data-episode-id={episode.id}
      className={`flex flex-wrap items-center gap-3 rounded-md border px-3 py-3 ${
        highlighted
          ? "border-accent bg-surface2"
          : "border-border bg-surface"
      }`}
    >
      <label className="inline-flex items-center gap-2 text-sm text-muted">
        <input
          type="checkbox"
          checked={watched}
          disabled={setWatched.isPending}
          onChange={(event) => handleWatched(event.target.checked)}
          aria-label={`Mark ${code ? `${code} ` : ""}${label} as watched`}
          className="size-4 accent-accent disabled:opacity-50"
        />
        <span className="sr-only">Watched</span>
      </label>

      <StatusIcon episode={episode} />

      <div className="min-w-0 flex-1 basis-48">
        <p className="truncate text-sm font-medium text-text">
          {code ? <span className="text-muted">{code} · </span> : null}
          {label}
        </p>
        <p className="truncate text-xs text-muted">
          {episode.quality ? `${episode.quality} · ` : ""}
          {formatBytes(episode.size_bytes)}
          {episode.airdate ? ` · ${episode.airdate}` : ""}
          {episode.progress_seconds > 0 && !watched
            ? ` · started (${formatDuration(episode.progress_seconds)} watched)`
            : ""}
        </p>
        {episode.quality ? (
          <span className="mt-1 inline-block rounded-full border border-border bg-surface2 px-2 py-0.5 text-xs text-muted">
            {episode.quality}
          </span>
        ) : null}
      </div>

      <div className="ml-auto flex items-center gap-2">
        {isDownloaded ? (
          <>
            <button
              type="button"
              onClick={() => void handleOpen()}
              disabled={openState === "opening"}
              className="inline-flex items-center gap-2 rounded-md bg-accent px-3 py-2 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
            >
              <FolderOpen aria-hidden="true" className="size-4" />
              {openState === "opening" ? "Opening..." : "Open"}
            </button>
            {openPath ? (
              <button
                type="button"
                onClick={() => void handleCopyPath()}
                aria-label="Copy file path"
                title={openPath}
                className="inline-flex items-center justify-center rounded-md border border-border bg-surface2 p-2 text-muted transition-colors hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
              >
                <Copy aria-hidden="true" className="size-4" />
              </button>
            ) : null}
          </>
        ) : inProgress ? (
          <button
            type="button"
            disabled
            className="inline-flex cursor-not-allowed items-center gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm font-medium text-muted opacity-70"
          >
            <Download aria-hidden="true" className="size-4 animate-pulse" />
            {episode.status === "downloading" ? "Downloading" : "Queued"}
          </button>
        ) : episode.status === "available" ? (
          // Fix round 1: available+watched may still download; downloaded
          // (above, Open) and in-progress rows never offer Download.
          <DownloadButton
            label="Download"
            episodeIds={[episode.id]}
            onError={onActionError}
          />
        ) : null}
      </div>

      {openState === "opened" && openPath ? (
        <p className="w-full truncate text-xs text-muted" title={openPath}>
          Opened on the host machine · path copied when clipboard is available
        </p>
      ) : null}
    </li>
  );
}
