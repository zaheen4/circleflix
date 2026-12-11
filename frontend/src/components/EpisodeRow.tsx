import { Check, Copy, Download, Film, FolderOpen, Loader2 } from "lucide-react";
import { useEffect, useState } from "react";

import { ApiError, api, type EpisodeOut, type TitleKind } from "../api/client";
import { useSetWatched } from "../api/hooks";
import {
  artworkUrl,
  episodeCode,
  episodeDisplayName,
  formatBytes,
  formatDuration,
  formatRuntime,
} from "../lib/format";
import { DownloadButton } from "./DownloadButton";

interface OpenResponse {
  opened: boolean;
  path: string;
}

interface EpisodeRowProps {
  episode: EpisodeOut;
  kind: TitleKind;
  highlighted?: boolean;
  onActionError?: (detail: string) => void;
}

/** Packed double-episode suffix for filenames like `S02E01E02`: the file
 * imports as the first episode only, so explain the missing second one. */
function packedEpisodeSuffix(filename: string | null | undefined): string {
  if (!filename) return "";
  const match = filename.match(/s\d{1,3}e(\d{1,3})e(\d{1,3})(?!\d)/i);
  if (!match) return "";
  const fmt = (n: string) => `E${String(Number(n)).padStart(2, "0")}`;
  return ` (${fmt(match[1])}+${fmt(match[2])} combined file)`;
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

  const thumbSrc = artworkUrl(episode.thumb_relpath);
  const [thumbError, setThumbError] = useState(false);
  useEffect(() => {
    setThumbError(false);
  }, [thumbSrc]);

  const watched = episode.watched_at != null;
  const inProgress =
    episode.status === "queued" || episode.status === "downloading";
  const isDownloaded = episode.status === "downloaded";
  const code = kind === "tv" ? episodeCode(episode) : "";
  const label = episodeDisplayName(episode);
  const packedSuffix = packedEpisodeSuffix(episode.filename);

  const metaParts = [
    episode.quality,
    formatBytes(episode.size_bytes),
    formatRuntime(episode.runtime_seconds),
    episode.airdate,
    episode.progress_seconds > 0 && !watched
      ? `started (${formatDuration(episode.progress_seconds)} watched)`
      : null,
  ].filter((part): part is string => Boolean(part));
  const metaLine = metaParts.join(" · ");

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
      className={`grid grid-cols-[auto_minmax(0,1fr)_7rem] items-center gap-3 rounded-md border px-3 py-3 sm:grid-cols-[auto_auto_minmax(0,1fr)_7rem] ${
        highlighted
          ? "border-accent bg-surface2"
          : "border-border bg-surface"
      }`}
    >
      <div
        aria-hidden="true"
        className={`col-1 row-1 aspect-video w-24 shrink-0 self-center overflow-hidden rounded-md bg-surface2 sm:w-28 ${
          watched ? "opacity-70" : ""
        }`}
      >
        {thumbSrc && !thumbError ? (
          <img
            src={thumbSrc}
            alt=""
            loading="lazy"
            onError={() => setThumbError(true)}
            className="h-full w-full object-cover"
          />
        ) : (
          <span className="flex h-full w-full items-center justify-center text-muted">
            <Film className="size-5" />
          </span>
        )}
      </div>

      <button
        type="button"
        role="switch"
        aria-checked={watched}
        aria-label={watched ? "Mark unwatched" : "Mark watched"}
        disabled={setWatched.isPending}
        onClick={() => handleWatched(!watched)}
        className={`col-3 row-1 inline-flex size-6 shrink-0 items-center justify-center justify-self-end self-center rounded-full border transition duration-200 ease-out focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50 sm:col-2 sm:row-1 sm:justify-self-center ${
          watched
            ? "border-accent bg-accent text-bg"
            : "border-muted bg-transparent text-muted hover:border-text"
        }`}
      >
        <Check
          aria-hidden="true"
          className={`size-3.5 ${watched ? "opacity-100" : "opacity-0"}`}
        />
      </button>

      <div className="col-2 row-1 min-w-0 sm:col-3">
        <p
          className={`truncate text-sm font-medium ${
            watched ? "text-muted opacity-70" : "text-text"
          }`}
          title={code ? `${code} · ${label}${packedSuffix}` : `${label}${packedSuffix}`}
        >
          {code ? <span className="text-muted">{code} · </span> : null}
          {label}
          {packedSuffix ? (
            <span className="font-normal text-muted">{packedSuffix}</span>
          ) : null}
        </p>
        <p className="truncate text-xs text-muted" title={metaLine || undefined}>
          {metaLine}
        </p>
      </div>

      <div className="col-3 row-2 flex w-28 items-center justify-end gap-2 justify-self-end sm:col-4 sm:row-1 sm:justify-self-auto">
        {isDownloaded ? (
          <>
            <button
              type="button"
              onClick={() => void handleOpen()}
              disabled={openState === "opening"}
              className="inline-flex items-center gap-1.5 rounded-md bg-accent px-2.5 py-2 text-sm font-medium whitespace-nowrap text-bg transition duration-200 ease-out hover:opacity-90 active:translate-y-px focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent motion-reduce:active:translate-y-0 disabled:cursor-not-allowed disabled:opacity-50"
            >
              {openState === "opening" ? (
                <Loader2 aria-hidden="true" className="size-4 shrink-0 animate-spin" />
              ) : (
                <FolderOpen aria-hidden="true" className="size-4 shrink-0" />
              )}
              {openState === "opening" ? "Opening…" : "Open"}
            </button>
            {openPath ? (
              <button
                type="button"
                onClick={() => void handleCopyPath()}
                aria-label="Copy file path"
                title={openPath}
                className="inline-flex shrink-0 items-center justify-center rounded-md border border-border bg-surface2 p-2 text-muted transition-colors hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
              >
                <Copy aria-hidden="true" className="size-4" />
              </button>
            ) : null}
          </>
        ) : inProgress ? (
          <button
            type="button"
            disabled
            className="inline-flex cursor-not-allowed items-center gap-1.5 rounded-md border border-border bg-surface2 px-2 py-2 text-xs font-medium whitespace-nowrap text-muted opacity-70"
          >
            <Download aria-hidden="true" className="size-4 shrink-0 animate-pulse" />
            {episode.status === "downloading" ? "Downloading" : "Queued"}
          </button>
        ) : episode.status === "available" ? (
          <DownloadButton
            label="Download"
            episodeIds={[episode.id]}
            onError={onActionError}
            compact
            className="w-full justify-center"
          />
        ) : null}
      </div>

      {openState === "opened" && openPath ? (
        <p className="col-span-full truncate text-xs text-muted" title={openPath}>
          Opened on the host machine · path copied when clipboard is available
        </p>
      ) : null}
    </li>
  );
}
