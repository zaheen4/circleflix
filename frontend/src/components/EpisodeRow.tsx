import {
  Check,
  Clock,
  Copy,
  Download,
  Film,
  Pause,
  Play,
  RotateCcw,
} from "lucide-react";
import { useEffect, useState } from "react";

import { ApiError, api, type EpisodeOut, type TitleKind } from "../api/client";
import {
  usePauseJob,
  useResumeJob,
  useRetryJob,
  useSetWatched,
} from "../api/hooks";
import { useLiveJobs } from "../api/liveJobs";
import {
  artworkUrl,
  episodeCode,
  episodeDisplayName,
  formatBytes,
  formatDuration,
  formatRuntime,
  formatSpeed,
} from "../lib/format";
import { Button } from "./Button";
import { DownloadButton } from "./DownloadButton";
import { useToast } from "./Toast";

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
  const { byEpisodeId } = useLiveJobs();
  const pauseJob = usePauseJob();
  const resumeJob = useResumeJob();
  const retryJob = useRetryJob();
  const toast = useToast();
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

  // In-context download state from the shared live-jobs provider: the latest
  // job for this episode drives Pause/Resume/Retry + progress, while
  // downloaded/watched/available rendering stays exactly as before.
  const job = byEpisodeId.get(episode.id) ?? null;
  const episodeAriaLabel = code ? `${code} ${label}` : label;
  const jobPct =
    job && job.total_bytes != null && job.total_bytes > 0
      ? Math.min(100, Math.round((job.bytes_downloaded / job.total_bytes) * 100))
      : null;
  const isActiveJob = job?.status === "active";
  const isQueuedJob = job?.status === "queued";
  const isPausedJob = job?.status === "paused";
  const hasLiveJob = isActiveJob || isQueuedJob || isPausedJob;
  const showRetryJob =
    job?.status === "error" && episode.status === "available";

  let jobMeta: string | null = null;
  let jobMetaDanger = false;
  if (isActiveJob && job) {
    const parts = [
      jobPct != null ? `${jobPct}%` : null,
      job.download_speed_bps > 0 ? formatSpeed(job.download_speed_bps) : null,
    ].filter((part): part is string => Boolean(part));
    jobMeta = parts.length > 0 ? parts.join(" · ") : "Downloading";
  } else if (isQueuedJob) {
    jobMeta = "Queued";
  } else if (isPausedJob) {
    jobMeta = jobPct != null ? `Paused · ${jobPct}%` : "Paused";
  } else if (showRetryJob && job) {
    jobMeta = job.error || "Download failed";
    jobMetaDanger = true;
  }
  const metaTitle = [metaLine, jobMeta].filter(Boolean).join(" · ");
  const showJobBar = isActiveJob || isPausedJob;

  const handleJobControlError = (error: Error) => {
    const detail =
      error instanceof ApiError
        ? error.detail
        : error.message || "Download action failed.";
    onActionError?.(detail);
    toast.error(detail);
  };

  const handlePause = () => {
    if (!job) return;
    pauseJob.mutate(job.id, {
      onSuccess: () => toast.success(`Paused download of ${episodeAriaLabel}`),
      onError: handleJobControlError,
    });
  };

  const handleResume = () => {
    if (!job) return;
    resumeJob.mutate(job.id, {
      onSuccess: () => toast.success(`Resumed download of ${episodeAriaLabel}`),
      onError: handleJobControlError,
    });
  };

  const handleRetry = () => {
    if (!job) return;
    retryJob.mutate(job.id, {
      onSuccess: () => toast.success(`Retrying download of ${episodeAriaLabel}`),
      onError: handleJobControlError,
    });
  };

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
            : "Could not play this episode.",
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
      className={`grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-3 rounded-md border px-3 py-3 sm:grid-cols-[auto_auto_minmax(0,1fr)_auto] ${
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

      <Button
        variant="ghost"
        size="sm"
        role="switch"
        aria-checked={watched}
        aria-label={
          watched
            ? `Mark ${episodeAriaLabel} unwatched`
            : `Mark ${episodeAriaLabel} watched`
        }
        disabled={setWatched.isPending}
        onClick={() => handleWatched(!watched)}
        className="group col-3 row-1 min-h-11 min-w-11 shrink-0 justify-self-end self-center p-0 sm:col-2 sm:min-h-9 sm:min-w-9 sm:justify-self-center"
      >
        <span
          className={`inline-flex size-6 items-center justify-center rounded-full border transition duration-200 ease-out ${
            watched
              ? "border-accent bg-accent text-bg"
              : "border-muted bg-transparent text-muted group-hover:border-text"
          }`}
        >
          <Check
            aria-hidden="true"
            className={`size-3.5 ${watched ? "opacity-100" : "opacity-0"}`}
          />
        </span>
      </Button>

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
        <p className="truncate text-xs text-muted" title={metaTitle || undefined}>
          {hasLiveJob && jobMeta ? (
            <span className="sm:hidden">{jobMeta}</span>
          ) : null}
          {metaParts.map((part, index) => (
            <span
              key={index}
              className={hasLiveJob ? "hidden sm:inline" : undefined}
            >
              {index > 0 ? " · " : null}
              {part}
            </span>
          ))}
          {jobMeta ? (
            <span
              className={
                hasLiveJob
                  ? `hidden sm:inline${jobMetaDanger ? " text-danger" : ""}`
                  : jobMetaDanger
                    ? "text-danger"
                    : undefined
              }
            >
              {metaLine ? " · " : null}
              {jobMeta}
            </span>
          ) : null}
        </p>
        {showJobBar ? (
          <div
            role="progressbar"
            aria-label={`Download progress for ${episodeAriaLabel}`}
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={jobPct ?? undefined}
            aria-valuetext={
              jobPct != null ? `${jobPct}% downloaded` : "Download in progress"
            }
            className="mt-1.5 h-1 w-full overflow-hidden rounded-full bg-surface2"
          >
            <div
              className={
                jobPct != null
                  ? "h-full rounded-full bg-accent"
                  : isPausedJob
                    ? "h-full w-full rounded-full bg-accent/40"
                    : "h-full w-full animate-pulse rounded-full bg-accent opacity-60 motion-reduce:animate-none"
              }
              style={jobPct != null ? { width: `${jobPct}%` } : undefined}
            />
          </div>
        ) : null}
      </div>

      <div className="col-3 row-2 flex w-auto min-w-24 shrink-0 items-center justify-end gap-2 justify-self-end sm:col-4 sm:row-1 sm:justify-self-auto">
        {isActiveJob && job ? (
          <Button
            variant="secondary"
            size="sm"
            loading={pauseJob.isPending}
            disabled={pauseJob.isPending}
            onClick={handlePause}
            aria-label={`Pause download of ${episodeAriaLabel}`}
            icon={<Pause aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0 whitespace-nowrap"
          >
            Pause
          </Button>
        ) : isQueuedJob ? (
          <Button
            variant="ghost"
            size="sm"
            disabled
            icon={<Clock aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0 whitespace-nowrap"
          >
            Queued
          </Button>
        ) : isPausedJob && job ? (
          <Button
            variant="secondary"
            size="sm"
            loading={resumeJob.isPending}
            disabled={resumeJob.isPending}
            onClick={handleResume}
            aria-label={`Resume download of ${episodeAriaLabel}`}
            icon={<Play aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0 whitespace-nowrap"
          >
            Resume
          </Button>
        ) : showRetryJob && job ? (
          <Button
            variant="danger"
            size="sm"
            loading={retryJob.isPending}
            disabled={retryJob.isPending}
            onClick={handleRetry}
            aria-label={`Retry download of ${episodeAriaLabel}`}
            icon={<RotateCcw aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0 whitespace-nowrap"
          >
            Retry
          </Button>
        ) : isDownloaded ? (
          <>
            <Button
              variant="primary"
              size="sm"
              loading={openState === "opening"}
              icon={
                <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
              }
              onClick={() => void handleOpen()}
              aria-label={`Play ${episodeAriaLabel} in your player`}
              className="shrink-0 whitespace-nowrap"
            >
              {openState === "opening" ? "Starting…" : "Play"}
            </Button>
            {openPath ? (
              <Button
                variant="secondary"
                size="sm"
                icon={<Copy aria-hidden="true" className="size-4" />}
                onClick={() => void handleCopyPath()}
                aria-label={`Copy file path for ${episodeAriaLabel}`}
                title={openPath}
                className="min-w-11 shrink-0"
              />
            ) : null}
          </>
        ) : inProgress ? (
          <Button
            variant="secondary"
            size="sm"
            disabled
            icon={
              <Download aria-hidden="true" className="size-4 shrink-0 animate-pulse" />
            }
            className="shrink-0 whitespace-nowrap"
          >
            {episode.status === "downloading" ? "Downloading" : "Queued"}
          </Button>
        ) : episode.status === "available" ? (
          <DownloadButton
            label="Download"
            episodeIds={[episode.id]}
            onError={onActionError}
            compact
            className="w-full shrink-0 justify-center"
          />
        ) : null}
      </div>

      {openState === "opened" && openPath ? (
        <p className="col-span-full truncate text-xs text-muted" title={openPath}>
          Playing on the host machine · path copied when clipboard is available
        </p>
      ) : null}
    </li>
  );
}
