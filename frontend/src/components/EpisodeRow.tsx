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
  MoreHorizontal,
  Pause,
  Play,
  RotateCcw,
  X,
} from "lucide-react";
import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type FormEvent,
} from "react";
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
  useResumeJob,
  useRetryJob,
  useSetProgress,
  useSetWatched,
} from "../api/hooks";
import { useLiveJobs } from "../api/liveJobs";
import {
  artworkUrl,
  episodeCode,
  episodeDisplayName,
  formatBytes,
  formatDuration,
  formatResumeAt,
  formatRuntime,
  formatSpeed,
  playPath,
} from "../lib/format";
import { useDialogHistoryGuard } from "../lib/useDialogHistoryGuard";
import { Button } from "./Button";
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

export function EpisodeRow({
  episode,
  kind,
  title,
  highlighted = false,
  hasDuplicates = false,
  onActionError,
}: EpisodeRowProps) {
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
  const [resumeOpen, setResumeOpen] = useState(false);
  // Back closes the resume dialog in place (guard entry) instead of
  // leaving the title page; see useDialogHistoryGuard.
  useDialogHistoryGuard(resumeOpen, () => setResumeOpen(false));
  const [resumeInput, setResumeInput] = useState("");
  const [resumeError, setResumeError] = useState<string | null>(null);
  const resumeDialogRef = useRef<HTMLDialogElement>(null);
  const resumeTriggerId = `resume-trigger-${episode.id}`;
  const resumeHeadingId = `resume-heading-${episode.id}`;
  const resumeDescriptionId = `resume-description-${episode.id}`;
  const resumeInputId = `resume-position-${episode.id}`;
  const [rowMenuOpen, setRowMenuOpen] = useState(false);
  const [rowMenuFlipped, setRowMenuFlipped] = useState(false);
  const rowMenuRef = useRef<HTMLDivElement>(null);
  const toggleRowMenu = (event: {
    currentTarget: HTMLButtonElement;
  }) => {
    if (!rowMenuOpen) {
      // Flip upward when the menu would run under the fixed mobile
      // bottom nav / off the viewport bottom (common for last rows).
      const rect = event.currentTarget.getBoundingClientRect();
      setRowMenuFlipped(window.innerHeight - rect.bottom < 220);
    }
    setRowMenuOpen((open) => !open);
  };
  useEffect(() => {
    if (!rowMenuOpen) return;
    const focusTrigger = () =>
      document.getElementById(resumeTriggerId)?.focus();
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        setRowMenuOpen(false);
        focusTrigger();
      }
    };
    const onPointerDown = (event: PointerEvent) => {
      if (
        rowMenuRef.current &&
        !rowMenuRef.current.contains(event.target as Node)
      ) {
        setRowMenuOpen(false);
        focusTrigger();
      }
    };
    document.addEventListener("keydown", onKeyDown);
    document.addEventListener("pointerdown", onPointerDown);
    return () => {
      document.removeEventListener("keydown", onKeyDown);
      document.removeEventListener("pointerdown", onPointerDown);
    };
  }, [rowMenuOpen, resumeTriggerId]);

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
  const activeSession = playbackActive.data?.session ?? null;
  const isPlayingThis = activeSession?.episode_id === episode.id;
  const playingPlayerLabel =
    activeSession?.player === "vlc" ? "VLC" : activeSession?.player === "mpv" ? "mpv" : null;

  const metaParts = [
    // Watched rows whose file is gone (e.g. after Delete watched files)
    // read as available + Download: say so in words instead of leaving a
    // bare check + Download button to imply it can be played.
    watched && episode.status === "available"
      ? "Watched · not downloaded — download to rewatch"
      : null,
    episode.quality,
    formatBytes(episode.size_bytes),
    formatRuntime(episode.runtime_seconds),
    episode.airdate,
    episode.progress_seconds > 0 &&
    !watched &&
    (episode.runtime_seconds == null || episode.runtime_seconds <= 0)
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
        setRowMenuOpen(false);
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

  // Native resume-marker dialog sync (AddPage modal idiom): showModal()
  // traps focus and Esc fires cancel -> close; the close handler returns
  // focus to the marker trigger.
  useLayoutEffect(() => {
    const dialog = resumeDialogRef.current;
    if (!dialog) return;
    if (resumeOpen) {
      if (!dialog.open) dialog.showModal();
      document.getElementById(resumeInputId)?.focus();
    } else if (dialog.open) {
      dialog.close();
    }
  }, [resumeOpen]);

  const closeResumeDialog = () => {
    if (resumeDialogRef.current?.open) {
      resumeDialogRef.current.close();
    } else {
      setResumeOpen(false);
    }
  };

  const openResumeDialog = () => {
    setResumeInput(
      episode.progress_seconds > 0
        ? formatResumeAt(episode.progress_seconds)
        : "",
    );
    setResumeError(null);
    setResumeOpen(true);
  };

  const saveResumeProgress = (progressSeconds: number, cleared: boolean) => {
    setProgress.mutate(
      { episodeId: episode.id, progressSeconds },
      {
        onSuccess: () => {
          setResumeOpen(false);
          toast.success(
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
    <li
      id={`episode-${episode.id}`}
      data-episode-id={episode.id}
      className={`grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-3 gap-y-3 rounded-md border px-3 py-3 sm:grid-cols-[auto_auto_minmax(0,1fr)_auto] sm:gap-3 ${
        highlighted
          ? "border-accent bg-surface2"
          : "border-border bg-surface"
      }`}
    >
      <div className="relative col-1 row-1 aspect-video w-20 shrink-0 self-center sm:w-24">
        <div
          aria-hidden="true"
          className={`absolute inset-0 overflow-hidden rounded-md bg-surface2 ${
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
        {/* Mobile: watched switch overlaid on the thumb corner. Desktop
            keeps its own switch column below (hidden <sm). */}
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
          className="group absolute top-0 left-0 z-10 min-h-11 min-w-11 p-2 hover:bg-transparent sm:hidden"
        >
          <span
            className={`inline-flex size-6 items-center justify-center rounded-full border transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] ${
              watched
                ? "border-accent bg-accent text-bg"
                : "border-white/70 bg-black/50 text-white group-hover:border-white"
            }`}
          >
            <Check
              aria-hidden="true"
              className={`size-3.5 ${watched ? "opacity-100" : "opacity-0"}`}
            />
          </span>
        </Button>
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
        className="group hidden min-h-11 min-w-11 shrink-0 justify-self-center self-center p-0 sm:col-2 sm:row-1 sm:inline-flex sm:min-h-9 sm:min-w-9"
      >
        <span
          className={`inline-flex size-6 items-center justify-center rounded-full border transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] ${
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

      <div className="col-2 row-1 min-w-0 sm:col-3 sm:row-1">
        <p
          className={`line-clamp-2 text-sm font-medium break-words sm:truncate ${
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
        <p
          className="truncate text-xs text-muted"
          title={metaTitle || undefined}
        >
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
                    : "h-full w-full cf-skeleton rounded-full bg-accent opacity-60 motion-reduce:animate-none"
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
        {isActiveJob && job ? (
          <Button
            variant="secondary"
            size="sm"
            loading={pauseJob.isPending}
            disabled={pauseJob.isPending}
            onClick={handlePause}
            aria-label={`Pause download of ${episodeAriaLabel}`}
            icon={<Pause aria-hidden="true" className="size-4 shrink-0" />}
            className="flex-1 whitespace-nowrap sm:flex-none sm:shrink-0"
          >
            Pause
          </Button>
        ) : isQueuedJob ? (
          <Button
            variant="ghost"
            size="sm"
            disabled
            icon={<Clock aria-hidden="true" className="size-4 shrink-0" />}
            className="flex-1 whitespace-nowrap sm:flex-none sm:shrink-0"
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
            className="flex-1 whitespace-nowrap sm:flex-none sm:shrink-0"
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
            className="flex-1 whitespace-nowrap sm:flex-none sm:shrink-0"
          >
            Retry
          </Button>
        ) : isDownloaded ? (
          <>
            <div ref={rowMenuRef} className="relative shrink-0">
              <Button
                id={resumeTriggerId}
                variant="secondary"
                size="sm"
                onClick={toggleRowMenu}
                aria-label={`More actions for ${episodeAriaLabel}`}
                aria-haspopup="menu"
                aria-expanded={rowMenuOpen}
                title="More actions"
                className="min-h-11 min-w-11 px-2 sm:min-h-11"
              >
                <MoreHorizontal aria-hidden="true" className="size-3.5 shrink-0" />
                More
                <ChevronDown aria-hidden="true" className="size-4 shrink-0" />
              </Button>
              {rowMenuOpen ? (
                <div
                  role="menu"
                  aria-label={`More actions for ${episodeAriaLabel}`}
                  className={`absolute right-0 z-50 w-56 rounded-md border border-border bg-surface p-1 shadow-xl ${
                    rowMenuFlipped ? "bottom-full mb-1" : "top-full mt-1"
                  }`}
                >
                  <button
                    type="button"
                    role="menuitem"
                    aria-label={`Set resume position for ${episodeAriaLabel}`}
                    onClick={() => {
                      setRowMenuOpen(false);
                      openResumeDialog();
                    }}
                    className="flex min-h-11 w-full items-center gap-2 rounded-md px-3 py-2 text-left text-sm font-medium text-text hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent"
                  >
                    <History aria-hidden="true" className="size-4 shrink-0" />
                    Resume at…
                  </button>
                  <Link
                    role="menuitem"
                    to={playPath(episode, title)}
                    aria-label={`Play ${episodeAriaLabel} in the browser`}
                    onClick={() => setRowMenuOpen(false)}
                    className="flex min-h-11 w-full items-center gap-2 rounded-md px-3 py-2 text-left text-sm font-medium text-text hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent"
                  >
                    <MonitorPlay aria-hidden="true" className="size-4 shrink-0" />
                    Play in browser
                  </Link>
                  <button
                    type="button"
                    role="menuitem"
                    disabled={playPlaylist.isPending}
                    aria-label={`Play season from here starting at ${episodeAriaLabel}`}
                    onClick={() => {
                      setRowMenuOpen(false);
                      handlePlaySeasonFromHere();
                    }}
                    className="flex min-h-11 w-full items-center gap-2 rounded-md px-3 py-2 text-left text-sm font-medium text-text hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    <ListVideo aria-hidden="true" className="size-4 shrink-0" />
                    {playPlaylist.isPending ? "Starting…" : "Play from here"}
                  </button>
                  {hasDuplicates ? (
                    <button
                      type="button"
                      role="menuitem"
                      disabled={makePrimary.isPending}
                      aria-label={`Make ${episodeAriaLabel} the primary copy`}
                      onClick={handleMakePrimary}
                      className="flex min-h-11 w-full items-center gap-2 rounded-md px-3 py-2 text-left text-sm font-medium text-text hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
                    >
                      <Copy aria-hidden="true" className="size-4 shrink-0" />
                      {makePrimary.isPending
                        ? "Making primary…"
                        : episode.host
                          ? `Make primary copy (${episode.host})`
                          : "Make primary copy"}
                    </button>
                  ) : null}
                </div>
              ) : null}
            </div>
            <Button
              variant="primary"
              size="sm"
              loading={playEpisode.isPending}
              icon={
                <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
              }
              onClick={handlePlay}
              aria-label={`Play ${episodeAriaLabel} in your player`}
              className="order-first flex-1 whitespace-nowrap sm:order-none sm:flex-none sm:shrink-0"
            >
              {playEpisode.isPending ? "Starting…" : "Play"}
            </Button>
            <dialog
              ref={resumeDialogRef}
              aria-labelledby={resumeHeadingId}
              aria-describedby={resumeDescriptionId}
              onClose={() => {
                setResumeOpen(false);
                document.getElementById(resumeTriggerId)?.focus();
              }}
              onClick={(event) => {
                if (event.target === event.currentTarget) closeResumeDialog();
              }}
              className="m-auto w-[calc(100vw-2rem)] max-w-md rounded-lg border border-border bg-surface p-0 text-text shadow-2xl backdrop:bg-bg/80"
            >
              <form onSubmit={handleSaveResume} className="space-y-4 p-5">
                <div className="flex items-start justify-between gap-3">
                  <h3
                    id={resumeHeadingId}
                    className="text-base font-semibold text-text"
                  >
                    Resume position
                  </h3>
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    onClick={closeResumeDialog}
                    aria-label="Close"
                    className="min-w-11 px-2"
                  >
                    <X aria-hidden="true" className="size-4" />
                  </Button>
                </div>
                <p id={resumeDescriptionId} className="text-sm text-muted">
                  {episode.progress_seconds > 0
                    ? `Current progress: ${formatResumeAt(episode.progress_seconds)}. `
                    : ""}
                  Enter where playback should resume — mm:ss, h:mm:ss, or
                  plain seconds.
                </p>
                <div className="space-y-1.5">
                  <label htmlFor={resumeInputId} className="text-xs text-muted">
                    Resume at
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
                    className="min-h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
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
                      Clear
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
            </dialog>
          </>
        ) : inProgress ? (
          <Button
            variant="secondary"
            size="sm"
            disabled
            icon={
              <Download aria-hidden="true" className="size-4 shrink-0 cf-skeleton" />
            }
            className="flex-1 whitespace-nowrap sm:flex-none sm:shrink-0"
          >
            {episode.status === "downloading" ? "Downloading" : "Queued"}
          </Button>
        ) : episode.status === "available" && kind !== "movie" ? (
          <DownloadButton
            label="Download"
            episodeIds={[episode.id]}
            onError={onActionError}
            compact
            className="flex-1 justify-center sm:flex-none sm:shrink-0 sm:justify-start"
          />
        ) : null}
      </div>
    </li>
  );
}
