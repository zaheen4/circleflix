import {
  Check,
  ChevronDown,
  Clock,
  Copy,
  Download,
  Film,
  History,
  ListVideo,
  MonitorPlay,
  Pause,
  Play,
  RotateCcw,
} from "lucide-react";
import { motion, useMotionValue, useTransform } from "motion/react";
import { DropdownMenu as DropdownMenuPrimitive } from "radix-ui";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { Link } from "react-router-dom";

import {
  ApiError,
  type EpisodeOut,
  type TitleKind,
  type TitleOut,
} from "../api/client";
import {
  playlistPlaySuccessMessage,
  playSuccessMessage,
  resumeSuccessMessage,
  usePauseJob,
  usePlaybackActive,
  usePlayEpisode,
  useMakePrimaryEpisode,
  usePlayPlaylist,
  useExternalPlayerLabel,
  usePlaybackTracks,
  useResumeJob,
  useRetryJob,
  useSetProgress,
  useSetWatched,
} from "../api/hooks";
import { useLiveJobs } from "../api/liveJobs";
import {
  artworkUrl,
  episodeCode,
  episodeCleanName,
  episodeDisplayName,
  formatBytes,
  formatDuration,
  formatResumeAt,
  formatRuntime,
  formatSpeed,
  playPath,
} from "../lib/format";
import { DUR, EASE, staggerDelay } from "../lib/motion";
import { formatEpisodeTrackSummary } from "../pages/playerTimeline";
import { useDialogHistoryGuard } from "../lib/useDialogHistoryGuard";
import { Button } from "./Button";
import { DialogShell } from "./dialog";
import { DownloadButton } from "./DownloadButton";
import { ProgressBar } from "./ProgressBar";
import { useToast } from "./Toast";

interface EpisodeRowProps {
  episode: EpisodeOut;
  kind: TitleKind;
  title: Pick<TitleOut, "id" | "name" | "year">;
  highlighted?: boolean;
  /** True when another visible copy of this episode/movie exists. */
  hasDuplicates?: boolean;
  /** 1-based copy position among same-code rows; 2+ render "Copy N". */
  copyNumber?: number | null;
  /** Mount-stagger position (season switch); capped at 210ms total. */
  staggerIndex?: number;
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

/** Parse a resume position: plain seconds, mm:ss, or h:mm:ss. Null when
 * invalid (empty, signed/decimal text, wrong field count, seconds >= 60,
 * or minutes >= 60 in the h:mm:ss form). */
function parseResumePosition(input: string): number | null {
  const trimmed = input.trim();
  if (!trimmed) return null;
  if (/^\d+$/.test(trimmed)) return Number(trimmed);
  const parts = trimmed.split(":");
  if (parts.length !== 2 && parts.length !== 3) return null;
  if (!parts.every((part) => /^\d+$/.test(part))) return null;
  const values = parts.map(Number);
  if (values[values.length - 1] >= 60) return null;
  if (values.length === 3 && values[1] >= 60) return null;
  return values.reduce((total, value) => total * 60 + value, 0);
}

/** Visual travel (px) past which a swipe toggles watched. The row's
 * drag elasticity caps visual travel at 40% of pointer travel, so this
 * matches the full reveal at 60px of pointer movement. */
const SWIPE_TRIGGER_PX = 24;

const episodeMenuItemClass =
  "flex min-h-11 w-full cursor-default items-center gap-2 rounded-md px-3 py-2 text-left text-sm font-medium text-text outline-none data-[highlighted]:bg-surface2 data-[disabled]:opacity-50 data-[disabled]:pointer-events-none";

export function EpisodeRow({
  episode,
  kind,
  title,
  highlighted = false,
  hasDuplicates = false,
  copyNumber = null,
  staggerIndex = 0,
  onActionError,
}: EpisodeRowProps) {
  // Swipe-to-toggle-watched on touch pointers only: mouse drag
  // would fight text selection and row buttons. The desktop
  // switch button remains the primary path there.
  const [coarsePointer, setCoarsePointer] = useState(false);
  const swipeX = useMotionValue(0);
  const swipeRevealOpacity = useTransform(
    swipeX,
    [0, SWIPE_TRIGGER_PX],
    [0, 1],
  );
  useEffect(() => {
    if (typeof window.matchMedia !== "function") return undefined;
    const query = window.matchMedia("(pointer: coarse)");
    const update = () => setCoarsePointer(query.matches);
    update();
    query.addEventListener("change", update);
    return () => query.removeEventListener("change", update);
  }, []);
  const setWatched = useSetWatched();
  const makePrimary = useMakePrimaryEpisode();
  const { byEpisodeId } = useLiveJobs();
  const pauseJob = usePauseJob();
  const resumeJob = useResumeJob();
  const retryJob = useRetryJob();
  const toast = useToast();
  const playEpisode = usePlayEpisode();
  const playPlaylist = usePlayPlaylist();
  const setProgress = useSetProgress();
  const playbackActive = usePlaybackActive();
  const externalPlayerLabel = useExternalPlayerLabel();
  // Pre-playback track summary (languages/dubs/subs) for downloaded
  // episodes; served from the probe cache shared with the player.
  const tracksQuery = usePlaybackTracks(
    episode.status === "downloaded" ? episode.id : null,
  );
  const [resumeOpen, setResumeOpen] = useState(false);
  // Back closes the resume dialog in place (guard entry) instead of
  // leaving the title page; see useDialogHistoryGuard.
  useDialogHistoryGuard(resumeOpen, () => setResumeOpen(false));
  const [resumeInput, setResumeInput] = useState("");
  const [resumeError, setResumeError] = useState<string | null>(null);
  const [resumeNotice, setResumeNotice] = useState<string | null>(null);
  const resumeTriggerId = `resume-trigger-${episode.id}`;
  const resumeInputId = `resume-position-${episode.id}`;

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
  const episodeCodeSuffix = code ? ` — ${code}` : "";
  const label = episodeDisplayName(episode);
  const cleanName = episodeCleanName(episode);
  // TV rows headline the clean title (or just the code prefix already
  // rendered beside it); the raw filename demotes to the meta line.
  const headlineLabel = cleanName ?? (kind === "tv" ? "" : label);
  const packedSuffix = packedEpisodeSuffix(episode.filename);
  const activeSession = playbackActive.data?.session ?? null;
  const isPlayingThis = activeSession?.episode_id === episode.id;
  const playingPlayerLabel =
    activeSession?.player === "vlc" ? "VLC" : activeSession?.player === "mpv" ? "mpv" : null;

  // Two-tier meta (decluttered): the filename gets its own
  // truncating slot so it can't starve the facts; primary facts
  // (quality/size/runtime) stay on the first line, everything
  // secondary (host, airdate, track summary, started) drops to a
  // quieter second line.
  const filenamePart =
    kind === "tv" && !cleanName ? episode.filename : null;
  const primaryParts = [
    episode.quality,
    formatBytes(episode.size_bytes),
    formatRuntime(episode.runtime_seconds),
  ].filter((part): part is string => Boolean(part));
  // Tracks before airdate: with separate copy files the audio/sub
  // summary is what chooses between copies; the date rarely changes
  // a decision and ellipsizes first when space runs out.
  const secondaryParts = [
    hasDuplicates && episode.host ? episode.host : null,
    tracksQuery.data
      ? formatEpisodeTrackSummary(
          tracksQuery.data.audio,
          tracksQuery.data.subtitles,
        )
      : null,
    episode.airdate,
    episode.progress_seconds > 0 &&
    !watched &&
    (episode.runtime_seconds == null || episode.runtime_seconds <= 0)
      ? `started (${formatDuration(episode.progress_seconds)} watched)`
      : null,
  ].filter((part): part is string => Boolean(part));
  const metaLine = [
    ...(filenamePart ? [filenamePart] : []),
    ...primaryParts,
    ...secondaryParts,
  ].join(" · ");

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
    jobMeta =
      job && job.queue_position != null && job.queue_position > 0
        ? `Queued · #${job.queue_position} in queue`
        : "Queued";
  } else if (isPausedJob) {
    jobMeta = jobPct != null ? `Paused · ${jobPct}%` : "Paused";
  } else if (showRetryJob && job) {
    jobMeta = job.error || "Download failed";
    jobMetaDanger = true;
  }
  const metaTitle = [metaLine, jobMeta].filter(Boolean).join(" · ");
  const showJobBar = isActiveJob || isPausedJob;
  // Watch-progress bar: only when runtime is known (else the "started"
  // meta text above carries the info) and never alongside a download bar.
  const watchFraction =
    !watched &&
    episode.progress_seconds > 0 &&
    episode.runtime_seconds != null &&
    episode.runtime_seconds > 0
      ? Math.max(
          0,
          Math.min(1, episode.progress_seconds / episode.runtime_seconds),
        )
      : null;
  const showWatchBar = !showJobBar && watchFraction != null;

  const handleJobControlError = (error: Error) => {
    const detail =
      error instanceof ApiError
        ? error.detail
        : error.message || "Download action failed.";
    onActionError?.(detail);
    toast.error(detail);
  };

  const handleMakePrimary = () => {
    makePrimary.mutate(episode.id, {
      onSuccess: () => {
        toast.success(`Primary copy updated for ${episodeAriaLabel}`);
      },
      onError: (error) => {
        const detail =
          error instanceof ApiError
            ? error.detail
            : error.message || "Could not update the primary copy.";
        onActionError?.(detail);
        toast.error(detail);
      },
    });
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
      onSuccess: (result) =>
        toast.success(resumeSuccessMessage(result, episodeAriaLabel)),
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

  const handlePlay = () => {
    playEpisode.mutate(episode.id, {
      onSuccess: (result) => toast.success(playSuccessMessage(result)),
      onError: (error) =>
        onActionError?.(
          error instanceof ApiError
            ? error.detail
            : error.message || "Could not play this episode.",
        ),
    });
  };

  const handlePlaySeasonFromHere = () => {
    playPlaylist.mutate(
      { titleId: episode.title_id, fromEpisodeId: episode.id },
      {
        onSuccess: (result) =>
          toast.success(playlistPlaySuccessMessage(result)),
        onError: (error) =>
          onActionError?.(
            error instanceof ApiError
              ? error.detail
              : error.message || "Could not play the season from here.",
          ),
      },
    );
  };

  const closeResumeDialog = () => setResumeOpen(false);

  const openResumeDialog = () => {
    setResumeInput(
      episode.progress_seconds > 0
        ? formatResumeAt(episode.progress_seconds)
        : "",
    );
    setResumeError(null);
    setResumeOpen(true);
  };

  useEffect(() => {
    if (!resumeNotice) return;
    const timer = setTimeout(() => setResumeNotice(null), 2000);
    return () => clearTimeout(timer);
  }, [resumeNotice]);

  const saveResumeProgress = (progressSeconds: number, cleared: boolean) => {
    setProgress.mutate(
      { episodeId: episode.id, progressSeconds },
      {
        onSuccess: () => {
          setResumeOpen(false);
          // Inline-only feedback (critic MD-M1): the dialog closes
          // and the row notice confirms; no toast for a local edit.
          setResumeNotice(
            cleared ? "Resume position cleared" : "Resume position saved",
          );
        },
        onError: (error) =>
          setResumeError(
            error instanceof ApiError
              ? error.detail
              : error.message || "Could not save the resume position.",
          ),
      },
    );
  };

  const handleSaveResume = (event: FormEvent) => {
    event.preventDefault();
    const parsed = parseResumePosition(resumeInput);
    if (parsed == null) {
      setResumeError(
        "Enter a position like 12:30, 1:02:30, or plain seconds (e.g. 750).",
      );
      return;
    }
    setResumeError(null);
    saveResumeProgress(parsed, parsed === 0);
  };

  return (
    <motion.li
      id={`episode-${episode.id}`}
      data-episode-id={episode.id}
      initial={{ opacity: 0, y: 4 }}
      animate={{ opacity: 1, y: 0 }}
      transition={{ duration: DUR.enter, ease: EASE.expoOut, delay: staggerDelay(staggerIndex) }}
      style={{ x: swipeX }}
      drag={coarsePointer && !setWatched.isPending ? "x" : false}
      dragDirectionLock
      dragConstraints={{ left: 0, right: 0 }}
      dragElastic={{ left: 0, right: 0.4 }}
      onDragEnd={() => {
        if (setWatched.isPending || swipeX.get() < SWIPE_TRIGGER_PX) return;
        handleWatched(!watched);
      }}
      className={`relative grid min-h-[72px] grid-cols-[auto_minmax(0,1fr)] items-center gap-x-3 gap-y-3 overflow-hidden px-1 py-3 sm:grid-cols-[auto_auto_minmax(0,1fr)_auto] sm:gap-3 ${
        highlighted ? "bg-surface2" : ""
      }`}
    >
      {coarsePointer ? (
        <motion.div
          aria-hidden="true"
          style={{ opacity: swipeRevealOpacity }}
          className={`pointer-events-none absolute inset-0 z-10 flex items-center rounded-md pl-3 ${
            watched
              ? "bg-surface2/80 text-text"
              : "bg-success/20 text-success"
          }`}
        >
          <span
            className={`inline-flex size-8 shrink-0 items-center justify-center rounded-full ${
              watched
                ? "border border-border bg-surface text-text"
                : "bg-success text-bg"
            }`}
          >
            {watched ? (
              <RotateCcw className="size-4" strokeWidth={2.5} />
            ) : (
              <Check className="size-5" strokeWidth={3} />
            )}
          </span>
        </motion.div>
      ) : null}
      <div className="relative col-1 row-1 aspect-video w-20 shrink-0 self-center sm:w-24">
        <div
          aria-hidden="true"
          className={`absolute inset-0 overflow-hidden rounded-md bg-surface2 ${
            watched ? "opacity-55 saturate-50" : ""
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
        className="group hidden min-h-11 shrink-0 justify-self-center self-center px-2 sm:col-2 sm:row-1 sm:inline-flex"
      >
        <span
          className={`inline-flex size-7 items-center justify-center rounded-full border transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] ${
            watched
              ? "border-success bg-success text-bg"
              : "border-muted bg-transparent text-transparent group-hover:border-text group-hover:text-muted"
          }`}
        >
          <Check aria-hidden="true" className="size-4" strokeWidth={3} />
        </span>
      </Button>

      <div className="col-2 row-1 min-w-0 sm:col-3 sm:row-1">
        <div className="flex items-baseline gap-2">
          <p
            className={`min-w-0 flex-1 line-clamp-2 text-sm font-medium break-words sm:truncate ${
              watched ? "text-muted" : "text-text"
            }`}
            title={code ? `${code} · ${label}${packedSuffix}` : `${label}${packedSuffix}`}
          >
            {code ? <span className="text-muted">{code}{headlineLabel ? " · " : ""}</span> : null}
            {headlineLabel}
            {packedSuffix ? (
              <span className="font-normal text-muted">{packedSuffix}</span>
            ) : null}
          </p>
          {copyNumber != null && copyNumber > 1 ? (
            <span className="shrink-0 text-sm font-normal text-muted">
              Copy {copyNumber}
            </span>
          ) : null}
        </div>
        <div
          className="flex min-w-0 items-baseline gap-2"
          title={metaTitle || undefined}
        >
          {filenamePart ? (
            <span
              className={`cf-numeric min-w-0 flex-1 truncate text-xs text-muted ${
                hasLiveJob ? "hidden sm:block" : ""
              }`}
            >
              {filenamePart}
            </span>
          ) : null}
          <p className="cf-numeric shrink-0 text-xs text-muted sm:truncate">
            {hasLiveJob && jobMeta ? (
              <span className="sm:hidden">{jobMeta}</span>
            ) : null}
            {primaryParts.map((part, index) => (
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
                {primaryParts.length > 0 ? " · " : ""}
                {jobMeta}
              </span>
            ) : null}
            {isPlayingThis && playingPlayerLabel ? (
              <span className="ml-2 inline-flex items-center gap-1 align-middle text-[11px] text-text">
                <span
                  aria-hidden="true"
                  className="size-1.5 shrink-0 rounded-full bg-accent cf-skeleton motion-reduce:animate-none"
                />
                Playing in {playingPlayerLabel}
              </span>
            ) : null}
          </p>
        </div>
        {secondaryParts.length > 0 ? (
          <p
            className={`line-clamp-2 text-xs break-words text-muted sm:truncate ${
              hasLiveJob ? "hidden sm:block" : ""
            }`}
            title={secondaryParts.join(" · ")}
          >
            {secondaryParts.join(" · ")}
          </p>
        ) : null}
        {resumeNotice ? (
          <p role="status" className="text-xs text-success">
            {resumeNotice}
          </p>
        ) : null}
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
                  ? "h-full rounded-full bg-success"
                  : isPausedJob
                    ? "h-full w-full rounded-full bg-success/40"
                    : "h-full w-full cf-skeleton rounded-full bg-success opacity-60 motion-reduce:animate-none"
              }
              style={jobPct != null ? { width: `${jobPct}%` } : undefined}
            />
          </div>
        ) : showWatchBar && watchFraction != null ? (
          <ProgressBar
            value={watchFraction}
            tone="accent"
            label={`Watch progress for ${episodeAriaLabel}`}
            className="mt-1.5"
          />
        ) : null}
      </div>

      <div className="col-span-2 row-2 flex w-full items-center gap-2 sm:col-span-1 sm:col-start-4 sm:row-start-1 sm:w-auto sm:min-w-24 sm:shrink-0 sm:justify-end sm:justify-self-auto">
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
          className="group min-h-11 shrink-0 px-2 sm:hidden"
        >
          <span
            className={`inline-flex size-7 items-center justify-center rounded-full border ${
              watched
                ? "border-success bg-success text-bg"
                : "border-muted bg-transparent text-transparent"
            }`}
          >
            <Check aria-hidden="true" className="size-4" strokeWidth={3} />
          </span>
        </Button>
        {isActiveJob && job ? (
          <Button
            variant="secondary"
            size="sm"
            loading={pauseJob.isPending}
            disabled={pauseJob.isPending}
            onClick={handlePause}
            aria-label={`Pause download of ${episodeAriaLabel}`}
            icon={<Pause aria-hidden="true" className="size-4 shrink-0" />}
            className="whitespace-nowrap sm:flex-none sm:shrink-0"
          >
            Pause
          </Button>
        ) : isQueuedJob ? (
          <Button
            variant="ghost"
            size="sm"
            disabled
            icon={<Clock aria-hidden="true" className="size-4 shrink-0" />}
            className="whitespace-nowrap sm:flex-none sm:shrink-0"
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
            className="whitespace-nowrap sm:flex-none sm:shrink-0"
          >
            Resume download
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
            className="whitespace-nowrap sm:flex-none sm:shrink-0"
          >
            Retry
          </Button>
        ) : isDownloaded ? (
          <>
            <DropdownMenuPrimitive.Root>
              <DropdownMenuPrimitive.Trigger asChild>
                <Button
                  id={resumeTriggerId}
                  variant="secondary"
                  size="sm"
                  aria-label={`More actions for ${episodeAriaLabel}`}
                  title="More actions"
                  className="min-h-11 min-w-11 px-2 sm:min-h-11"
                >
                  More
                  <ChevronDown aria-hidden="true" className="size-4 shrink-0" />
                </Button>
              </DropdownMenuPrimitive.Trigger>
              <DropdownMenuPrimitive.Portal>
                <DropdownMenuPrimitive.Content
                  align="end"
                  sideOffset={6}
                  collisionPadding={12}
                  aria-label={`More actions for ${episodeAriaLabel}`}
                  className="cf-menu-content z-[var(--z-menu)] min-w-56 rounded-lg border border-border bg-surface p-1 shadow-menu"
                >
                  <DropdownMenuPrimitive.Item
                    aria-label={`Set resume position for ${episodeAriaLabel}`}
                    onSelect={openResumeDialog}
                    className={episodeMenuItemClass}
                  >
                    <History aria-hidden="true" className="size-4 shrink-0" />
                    Set start position…
                  </DropdownMenuPrimitive.Item>
                  <DropdownMenuPrimitive.Item asChild>
                    <Link
                      to={playPath(episode, title)}
                      aria-label={`Play in the browser — ${episodeAriaLabel}`}
                      className={episodeMenuItemClass}
                    >
                      <MonitorPlay aria-hidden="true" className="size-4 shrink-0" />
                      Play in browser
                    </Link>
                  </DropdownMenuPrimitive.Item>
                  {kind === "tv" ? (
                    <DropdownMenuPrimitive.Item
                      disabled={playPlaylist.isPending}
                      aria-label={`Play season from here starting at ${episodeAriaLabel}`}
                      onSelect={handlePlaySeasonFromHere}
                      className={episodeMenuItemClass}
                    >
                      <ListVideo aria-hidden="true" className="size-4 shrink-0" />
                      {playPlaylist.isPending
                        ? "Starting…"
                        : `Play from ${code || "here"} in ${externalPlayerLabel}`}
                    </DropdownMenuPrimitive.Item>
                  ) : null}
                  {hasDuplicates ? (
                    <DropdownMenuPrimitive.Item
                      disabled={makePrimary.isPending}
                      aria-label={`Make ${episodeAriaLabel} the primary copy`}
                      onSelect={handleMakePrimary}
                      className={episodeMenuItemClass}
                    >
                      <Copy aria-hidden="true" className="size-4 shrink-0" />
                      {makePrimary.isPending
                        ? "Making primary…"
                        : episode.quality
                          ? `Make this copy primary (${episode.quality})`
                          : episode.host
                            ? `Make this copy primary (${episode.host})`
                            : "Make this copy primary"}
                    </DropdownMenuPrimitive.Item>
                  ) : null}
                </DropdownMenuPrimitive.Content>
              </DropdownMenuPrimitive.Portal>
            </DropdownMenuPrimitive.Root>
            <Button
              variant="secondary"
              size="sm"
              loading={playEpisode.isPending}
              icon={
                <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
              }
              onClick={handlePlay}
              aria-label={`Play in ${externalPlayerLabel} — ${episodeAriaLabel}`}
              className="order-first whitespace-nowrap sm:order-none sm:flex-none sm:shrink-0"
            >
              {playEpisode.isPending ? "Starting…" : `Play in ${externalPlayerLabel}`}
            </Button>
            <DialogShell
              open={resumeOpen}
              onClose={closeResumeDialog}
              triggerId={resumeTriggerId}
              title={`Set start position${episodeCodeSuffix}`}
              description={
                <>
                  {episode.progress_seconds > 0 && episode.runtime_seconds
                    ? `${formatResumeAt(episode.progress_seconds)} of ${formatDuration(episode.runtime_seconds)} · ${Math.round(
                        (episode.progress_seconds / episode.runtime_seconds) * 100,
                      )}% through. `
                    : episode.progress_seconds > 0
                      ? `Current progress: ${formatResumeAt(episode.progress_seconds)}. `
                      : ""}
                  Enter where playback should resume — mm:ss, h:mm:ss, or
                  plain seconds.
                </>
              }
              onOpenAutoFocus={(event) => {
                event.preventDefault();
                document.getElementById(resumeInputId)?.focus();
              }}
            >
              <form onSubmit={handleSaveResume} className="space-y-4">
                <div className="space-y-1.5">
                  <label htmlFor={resumeInputId} className="text-xs text-muted">
                    Start position
                  </label>
                  <input
                    id={resumeInputId}
                    type="text"
                    inputMode="text"
                    value={resumeInput}
                    onChange={(event) => {
                      setResumeInput(event.target.value);
                      setResumeError(null);
                    }}
                    placeholder="12:30, 1:02:30, or 750"
                    className="min-h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text"
                  />
                </div>
                {resumeError ? (
                  <p role="alert" className="text-xs text-danger">
                    {resumeError}
                  </p>
                ) : null}
                <div className="flex flex-wrap items-center gap-2">
                  {episode.progress_seconds > 0 ? (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      disabled={setProgress.isPending}
                      onClick={() => {
                        setResumeError(null);
                        saveResumeProgress(0, true);
                      }}
                      className="shrink-0"
                    >
                      Restart from beginning
                    </Button>
                  ) : null}
                  <span className="ml-auto flex gap-2">
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      onClick={closeResumeDialog}
                    >
                      Cancel
                    </Button>
                    <Button
                      type="submit"
                      variant="primary"
                      size="sm"
                      loading={setProgress.isPending}
                    >
                      {setProgress.isPending ? "Saving…" : "Save"}
                    </Button>
                  </span>
                </div>
              </form>
            </DialogShell>
          </>
        ) : inProgress ? (
          <Button
            variant="secondary"
            size="sm"
            disabled
            icon={
              <Download aria-hidden="true" className="size-4 shrink-0 cf-skeleton" />
            }
            className="whitespace-nowrap sm:flex-none sm:shrink-0"
          >
            {episode.status === "downloading" ? "Downloading" : "Queued"}
          </Button>
        ) : episode.status === "available" && kind !== "movie" ? (
          <DownloadButton
            label="Download"
            episodeIds={[episode.id]}
            onError={onActionError}
            compact
            className="sm:flex-none sm:shrink-0"
          />
        ) : null}
      </div>
    </motion.li>
  );
}
