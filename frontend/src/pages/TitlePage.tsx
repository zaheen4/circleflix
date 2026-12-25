import {
  AlertCircle,
  Check,
  ChevronDown,
  Eye,
  EyeOff,
  FileX,
  Film,
  ImageDown,
  Info,
  ListVideo,
  Pause,
  Play,
  Upload,
  Search,
  Star,
  Trash2,
} from "lucide-react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { DropdownMenu as DropdownMenuPrimitive } from "radix-ui";
import { AnimatePresence, motion } from "motion/react";
import { useEffect, useMemo, useRef, useState } from "react";
import {
  Link,
  useNavigate,
  useNavigationType,
  useParams,
  useSearchParams,
} from "react-router-dom";

import {
  ApiError,
  api,
  apiErrorDetail,
  type DeleteFilesScope,
  type EpisodeOut,
  type MetadataCandidateOut,
  type TitleDetailOut,
} from "../api/client";
import {
  playlistPlaySuccessMessage,
  playSuccessMessage,
  resumeSuccessMessage,
  titleQueryKey,
  useDeleteTitle,
  useDeleteFiles,
  useEnrichTitle,
  useExternalPlayerLabel,
  useLibraryStats,
  usePauseJob,
  usePlaybackActive,
  usePlayEpisode,
  usePlayPlaylist,
  homeQueryKey,
  usePosterFallback,
  useResumeJob,
  useSetAutoDownloadNext,
  useSetSeasonWatched,
  useSetTitleWatched,
  useSettings,
  useTitle,
} from "../api/hooks";
import { useLiveJobs } from "../api/liveJobs";
import { useToast } from "../components/Toast";
import { Button } from "../components/Button";
import { DeleteFilesDialog } from "../components/DeleteFilesDialog";
import { DialogShell } from "../components/dialog";
import { DownloadButton } from "../components/DownloadButton";
import { EmptyState } from "../components/EmptyState";
import { EpisodeRow } from "../components/EpisodeRow";
import { ErrorState } from "../components/ErrorState";
import { PosterArtwork } from "../components/PosterCard";
import { SeasonTabs } from "../components/SeasonTabs";
import { SegmentedControl } from "../components/SegmentedControl";
import { Skeleton } from "../components/Skeleton";
import {
  artworkUrl,
  backdropUrl,
  episodeCode,
  episodeCleanName,
  episodeDisplayName,
  formatBytes,
  formatResumeAt,
  formatRuntime,
  humanizeByteCounts,
  posterUrl,
  summarizeSizes,
} from "../lib/format";
import { useDialogHistoryGuard } from "../lib/useDialogHistoryGuard";
import { DUR, EASE } from "../lib/motion";
import { useSpatialGrid } from "../lib/useSpatialGrid";

function isDownloadable(episode: EpisodeOut): boolean {
  // Bulk season/missing downloads queue only episodes that are both
  // not yet downloaded/in-progress AND unwatched. Watched-but-deleted
  // episodes are deliberately excluded here; they stay re-downloadable
  // one at a time from their episode row.
  return episode.status === "available" && episode.watched_at == null;
}

function InlineAlert({ message }: { message: string }) {
  return (
    <div
      role="alert"
      className="flex items-start gap-2 rounded-md border border-danger bg-surface px-3 py-2 text-sm text-danger"
    >
      <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
      <span>{humanizeByteCounts(message)}</span>
    </div>
  );
}

function UnmatchedRemapRow({
  episode,
  onError,
}: {
  episode: EpisodeOut;
  onError: (detail: string) => void;
}) {
  const queryClient = useQueryClient();
  const [season, setSeason] = useState(
    episode.season_number != null ? String(episode.season_number) : "",
  );
  const [number, setNumber] = useState(
    episode.number != null ? String(episode.number) : "",
  );
  const patch = useMutation({
    mutationFn: () =>
      api<EpisodeOut>(`/api/episodes/${episode.id}`, {
        method: "PATCH",
        body: JSON.stringify({
          season_number: Number(season),
          number: Number(number),
        }),
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["title"] });
      void queryClient.invalidateQueries({ queryKey: ["home"] });
    },
    onError: (error) =>
      onError(
        error instanceof ApiError
          ? error.detail
          : error instanceof Error
            ? error.message
            : "Could not remap this episode.",
      ),
  });
  const valid =
    season.trim() !== "" &&
    number.trim() !== "" &&
    Number.isInteger(Number(season)) &&
    Number.isInteger(Number(number)) &&
    Number(season) >= 0 &&
    Number(number) >= 0;

  return (
    <li className="flex flex-wrap items-center gap-3 rounded-md border border-border bg-surface px-3 py-3">
      <div className="min-w-0 flex-1 basis-48">
        <p className="truncate text-sm font-medium text-text">
          {episodeDisplayName(episode)}
        </p>
        <p className="text-xs text-muted">
          {episode.quality ? `${episode.quality} · ` : ""}
          {formatBytes(episode.size_bytes)}
        </p>
      </div>
      <label className="text-xs text-muted">
        Season{" "}
        <input
          type="number"
          min={0}
          value={season}
          onChange={(event) => setSeason(event.target.value)}
          aria-label={`Season for ${episodeDisplayName(episode)}`}
          className="mt-1 min-h-11 w-20 rounded-md border border-border bg-surface2 px-2 py-1.5 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent-text"
        />
      </label>
      <label className="text-xs text-muted">
        Episode{" "}
        <input
          type="number"
          min={0}
          value={number}
          onChange={(event) => setNumber(event.target.value)}
          aria-label={`Episode number for ${episodeDisplayName(episode)}`}
          className="mt-1 min-h-11 w-20 rounded-md border border-border bg-surface2 px-2 py-1.5 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent-text"
        />
      </label>
      <Button
        variant="secondary"
        size="sm"
        loading={patch.isPending}
        disabled={!valid}
        onClick={() => patch.mutate()}
      >
        {patch.isPending ? "Saving..." : "Save"}
      </Button>
    </li>
  );
}

/**
 * Candidate poster with local error fallback: remote poster URLs
 * (TMDB/TVmaze image hosts) can fail or stall, and a broken <img>
 * leaves a blank gutter that reads differently per candidate. On
 * error (or no URL) render the same muted placeholder box instead.
 */
function CandidatePoster({
  candidate,
}: {
  candidate: MetadataCandidateOut;
}) {
  const [imgError, setImgError] = useState(false);
  if (!candidate.poster_url || imgError) {
    return (
      <div
        aria-hidden="true"
        className="flex h-24 w-16 shrink-0 items-center justify-center rounded bg-surface text-muted"
      >
        <Film className="size-6" />
      </div>
    );
  }
  return (
    <img
      src={candidate.poster_url}
      alt=""
      loading="lazy"
      onError={() => setImgError(true)}
      className="h-24 w-16 shrink-0 rounded bg-surface object-cover"
    />
  );
}

function MatchMetadataSection({
  title,
  mode = "initial",
  onClose,
}: {
  title: TitleDetailOut;
  mode?: "initial" | "rematch";
  onClose?: () => void;
}) {
  const isRematch = mode === "rematch";
  const queryClient = useQueryClient();
  const [dismissed, setDismissed] = useState(false);
  const [candidates, setCandidates] = useState<MetadataCandidateOut[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  const findCandidates = useMutation({
    mutationFn: () =>
      api<MetadataCandidateOut[]>(`/api/titles/${title.id}/candidates`),
    onSuccess: (data) => {
      setCandidates(data);
      setError(null);
    },
    onError: (err) =>
      setError(
        err instanceof ApiError
          ? err.detail
          : err instanceof Error
            ? err.message
            : "Could not find metadata matches.",
      ),
  });

  const applyMatch = useMutation({
    mutationFn: (candidate: MetadataCandidateOut) =>
      api<TitleDetailOut>(`/api/titles/${title.id}/match`, {
        method: "POST",
        body: JSON.stringify({ candidate }),
      }),
    onSuccess: (detail) => {
      queryClient.setQueryData(titleQueryKey(title.id), detail);
      void queryClient.invalidateQueries({ queryKey: ["home"] });
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
      void queryClient.invalidateQueries({ queryKey: ["global-search"] });
      if (isRematch) onClose?.();
    },
    onError: (err) =>
      setError(
        err instanceof ApiError
          ? err.detail
          : err instanceof Error
            ? err.message
            : "Could not apply this match.",
      ),
  });

  if (dismissed) return null;

  const filledLabels = [
    title.poster_relpath ? "poster" : null,
    title.synopsis ? "synopsis" : null,
  ]
    .filter(Boolean)
    .join(" and ");

  return (
    <section
      aria-label={isRematch ? "Re-match metadata" : "Match metadata"}
      className="space-y-3 rounded-lg border border-border bg-surface p-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-lg font-semibold text-text">
            {isRematch ? "Re-match metadata" : "Match metadata"}
          </h2>
          <p className="text-sm text-muted">
            {isRematch
              ? `Currently matched to ${title.name}${title.year ? ` (${title.year})` : ""}. Finding a different match keeps your episodes and history.`
              : filledLabels
                ? `This title has no TVmaze/TMDB match yet. Already filled from CircleFTP: ${filledLabels}. Matching adds genres, rating, and IDs.`
                : "This title has no TVmaze/TMDB match yet. Skipping is fine — you can match it later."}
          </p>
        </div>
        <div className="flex gap-2">
          <Button
            variant="primary"
            loading={findCandidates.isPending}
            onClick={() => findCandidates.mutate()}
            icon={<Search aria-hidden="true" className="size-4" />}
          >
            {findCandidates.isPending ? "Searching..." : "Find matches"}
          </Button>
          {isRematch ? (
            <Button variant="secondary" onClick={() => onClose?.()}>
              Done
            </Button>
          ) : (
            <Button variant="secondary" onClick={() => setDismissed(true)}>
              Skip metadata
            </Button>
          )}
        </div>
      </div>

      {error ? <InlineAlert message={error} /> : null}

      {candidates?.length === 0 ? (
        <p className="text-sm text-muted">No matches found for this title.</p>
      ) : null}

      {candidates && candidates.length > 0 ? (
        <ul className="grid gap-3 sm:grid-cols-2">
          {candidates.map((candidate) => (
            <li
              key={`${candidate.external_source}-${candidate.external_id}`}
              className="flex min-w-0 gap-3 rounded-md border border-border bg-surface2 p-3"
            >
              <CandidatePoster candidate={candidate} />
              <div className="min-w-0 flex-1 space-y-1">
                <p className="truncate text-sm font-medium text-text">
                  {candidate.name}
                  {candidate.year ? (
                    <span className="text-muted"> ({candidate.year})</span>
                  ) : null}
                </p>
                <p className="text-xs text-muted">
                  {candidate.external_source} #{candidate.external_id}
                </p>
                {candidate.overview ? (
                  <p className="line-clamp-3 text-xs break-words text-muted">
                    {candidate.overview}
                  </p>
                ) : null}
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={applyMatch.isPending}
                  onClick={() => applyMatch.mutate(candidate)}
                  icon={<Check aria-hidden="true" className="size-4" />}
                  className="mt-1"
                >
                  Use this match
                </Button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  );
}

/**
 * Remove-title confirm dialog. Mounted unconditionally by TitlePage
 * (outside the overflow menu): the previous shape rendered this dialog
 * inside the conditionally-mounted menu, so clicking the menu item
 * unmounted the component — and its open state — before the dialog
 * could ever appear. The menu item now only flips `open` here.
 * Focus returns to the persistent More-actions trigger on close.
 */
function RemoveTitleDialog({
  title,
  open,
  onClose,
  triggerId,
}: {
  title: TitleDetailOut;
  open: boolean;
  onClose: () => void;
  triggerId: string;
}) {
  const navigate = useNavigate();
  const toast = useToast();
  const deleteTitle = useDeleteTitle();
  const { jobs: liveJobs } = useLiveJobs();
  const [deleteFiles, setDeleteFiles] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  // Back closes the confirm in place (guard entry) instead of leaving
  // the title page.
  useDialogHistoryGuard(open, onClose);

  const completeJobs = liveJobs.filter(
    (job) => job.title_id === title.id && job.status === "complete",
  );
  // Dest-keyed unique sum: duplicate complete jobs pointing at the same
  // file (e.g. import + download) must not count its bytes twice.
  // Jobs without a dest_path have no file to dedupe on, so each counts.
  const seenDestPaths = new Set<string>();
  const uniqueCompleteJobs = completeJobs.filter((job) => {
    if (!job.dest_path) return true;
    if (seenDestPaths.has(job.dest_path)) return false;
    seenDestPaths.add(job.dest_path);
    return true;
  });
  const completeBytes = uniqueCompleteJobs.reduce(
    (sum, job) => sum + (job.total_bytes ?? job.bytes_downloaded ?? 0),
    0,
  );

  useEffect(() => {
    if (open) setDeleteError(null);
  }, [open]);

  const handleDelete = () => {
    setDeleteError(null);
    deleteTitle.mutate(
      { titleId: title.id, deleteFiles },
      {
        onSuccess: () => {
          toast.success(
            `Removed ${title.name} from your library${
              !deleteFiles && completeBytes > 0
                ? " — downloaded files kept in your library folder"
                : ""
            }`,
          );
          navigate("/");
        },
        onError: (error) =>
          setDeleteError(
            error instanceof ApiError
              ? error.detail
              : error instanceof Error
                ? error.message
                : "Could not remove this title.",
          ),
      },
    );
  };

  return (
    <DialogShell
      open={open}
      onClose={onClose}
      triggerId={triggerId}
      title={`Remove ${title.name}?`}
      description="This removes the title, its episodes and download history from CircleFlix. This cannot be undone."
    >
      <div className="space-y-4">
        {completeJobs.length > 0 ? (
          <label className="flex cursor-pointer items-center gap-3 text-sm text-text">
            <input
              type="checkbox"
              checked={deleteFiles}
              onChange={(event) => setDeleteFiles(event.target.checked)}
              className="size-4 accent-accent"
            />
            <span>
              Also delete downloaded files ({formatBytes(completeBytes)})
            </span>
          </label>
        ) : null}
        {completeJobs.length > 0 ? (
          <p className="text-xs text-muted">
            {deleteFiles
              ? `Deletes ${formatBytes(completeBytes)} of downloaded files from your library folder.`
              : "If left unchecked, downloaded files stay in your library folder, untracked by CircleFlix. Review or clean them anytime under Settings → Library files."}
          </p>
        ) : (
          <p className="text-xs text-muted">
            Downloaded files for this title stay in your library folder,
            untracked by CircleFlix.
          </p>
        )}
        {deleteError ? <InlineAlert message={deleteError} /> : null}
        <div className="flex flex-wrap justify-end gap-2">
          <Button variant="secondary" onClick={onClose}>
            Cancel
          </Button>
          <Button
            variant="danger"
            loading={deleteTitle.isPending}
            onClick={handleDelete}
            icon={<Trash2 aria-hidden="true" className="size-4" />}
          >
            {deleteTitle.isPending ? "Removing..." : "Remove"}
          </Button>
        </div>
      </div>
    </DialogShell>
  );
}

function scrollBehavior(): ScrollBehavior {
  return window.matchMedia("(prefers-reduced-motion: reduce)").matches
    ? "auto"
    : "smooth";
}

interface UpNextCardProps {
  title: TitleDetailOut;
  episode: EpisodeOut;
  onView: () => void;
  onActionError: (detail: string) => void;
  onDownloadSuccess: (jobCount: number) => void;
  /** Hero already offers Play for this exact episode — don't duplicate it. */
  hidePlay?: boolean;
}

function UpNextCard({
  title,
  episode,
  onView,
  onActionError,
  onDownloadSuccess,
  hidePlay = false,
}: UpNextCardProps) {
  const toast = useToast();
  const { byEpisodeId } = useLiveJobs();
  const pauseJob = usePauseJob();
  const resumeJob = useResumeJob();
  const playEpisode = usePlayEpisode();
  const externalPlayerLabel = useExternalPlayerLabel();
  const playbackActive = usePlaybackActive();
  const [playError, setPlayError] = useState<string | null>(null);
  const [thumbError, setThumbError] = useState(false);
  const activeSession = playbackActive.data?.session ?? null;
  const isPlayingThis = activeSession?.episode_id === episode.id;
  const playingPlayerLabel =
    activeSession?.player === "vlc"
      ? "VLC"
      : activeSession?.player === "mpv"
        ? "mpv"
        : null;

  const code = title.kind === "tv" ? episodeCode(episode) : "";
  const name = episodeDisplayName(episode);
  const cleanName = episodeCleanName(episode);
  const line = cleanName
    ? code
      ? `Up next · ${code} ${cleanName}`
      : `Up next · ${cleanName}`
    : code
      ? `Up next · ${code}`
      : `Up next · ${name}`;
  const runtimeLabel = formatRuntime(episode.runtime_seconds);
  const thumbSrc =
    artworkUrl(episode.thumb_relpath) ?? posterUrl(title);
  const isDownloaded = episode.status === "downloaded";
  const isAvailable = episode.status === "available";
  const episodeAriaLabel = code ? `${code} ${name}` : name;
  const job = byEpisodeId.get(episode.id) ?? null;
  const dlJob =
    job &&
    (job.status === "active" || job.status === "queued" || job.status === "paused")
      ? job
      : null;

  const handleJobControlError = (error: Error) => {
    const detail =
      error instanceof ApiError
        ? error.detail
        : error.message || "Download action failed.";
    onActionError(detail);
    toast.error(detail);
  };

  const handlePause = () => {
    if (!dlJob) return;
    pauseJob.mutate(dlJob.id, {
      onSuccess: () => toast.success(`Paused download of ${episodeAriaLabel}`),
      onError: handleJobControlError,
    });
  };

  const handleResume = () => {
    if (!dlJob) return;
    resumeJob.mutate(dlJob.id, {
      onSuccess: (result) =>
        toast.success(resumeSuccessMessage(result, episodeAriaLabel)),
      onError: handleJobControlError,
    });
  };

  const handlePlay = () => {
    setPlayError(null);
    playEpisode.mutate(episode.id, {
      onSuccess: (result) => toast.success(playSuccessMessage(result)),
      onError: (error) => {
        const message =
          error instanceof ApiError
            ? error.detail
            : error.message || "Could not play this episode.";
        setPlayError(message);
        toast.error(message);
      },
    });
  };

  return (
    <section
      aria-label="Up next"
      className="flex flex-wrap items-center gap-3 rounded-lg border border-border bg-surface p-3 sm:p-4"
    >
      <div
        aria-hidden="true"
        className="aspect-video w-24 shrink-0 overflow-hidden rounded-md bg-surface2 sm:w-28"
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
      <div className="min-w-0 flex-1 basis-48 space-y-1">
        <p className="truncate text-sm font-medium text-text" title={line}>
          {line}
        </p>
        {runtimeLabel ? (
          <p className="text-xs text-muted">{runtimeLabel}</p>
        ) : null}
        {isPlayingThis && playingPlayerLabel ? (
          <p className="flex items-center gap-1.5 text-[11px] text-muted">
            <span
              aria-hidden="true"
              className="size-1.5 shrink-0 rounded-full bg-accent cf-skeleton motion-reduce:animate-none"
            />
            <span className="text-text">Playing in {playingPlayerLabel}</span>
          </p>
        ) : null}
        {playError ? (
          <p role="alert" className="truncate text-xs text-danger" title={playError}>
            {playError}
          </p>
        ) : null}
      </div>
      <div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">
        {dlJob?.status === "paused" ? (
          <Button
            variant="secondary"
            loading={resumeJob.isPending}
            onClick={handleResume}
            aria-label={`Resume download of ${episodeAriaLabel}`}
            icon={<Play aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0 whitespace-nowrap"
          >
            Resume
          </Button>
        ) : dlJob ? (
          <Button
            variant="secondary"
            loading={pauseJob.isPending}
            onClick={handlePause}
            aria-label={`Pause download of ${episodeAriaLabel}`}
            icon={<Pause aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0 whitespace-nowrap"
          >
            Pause
          </Button>
        ) : isDownloaded && !hidePlay ? (
          <Button
            variant="primary"
            loading={playEpisode.isPending}
            onClick={handlePlay}
            icon={
              <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
            }
            aria-label={`Play in ${externalPlayerLabel} — ${episodeAriaLabel}`}
            className="shrink-0 whitespace-nowrap"
          >
            {playEpisode.isPending ? "Starting…" : `Play in ${externalPlayerLabel}`}
          </Button>
        ) : isAvailable && !isDownloaded ? (
          <DownloadButton
            label="Download"
            episodeIds={[episode.id]}
            variant="primary"
            onError={onActionError}
            onSuccess={onDownloadSuccess}
            className="shrink-0"
          />
        ) : null}
        <Button
          variant="secondary"
          onClick={onView}
          icon={<Eye aria-hidden="true" className="size-4 shrink-0" />}
          className="shrink-0 whitespace-nowrap"
        >
          View
        </Button>
      </div>
    </section>
  );
}

export function TitlePage() {
  const { id } = useParams<{ id: string }>();
  const [searchParams, setSearchParams] = useSearchParams();
  // Slugged segments ("1-mr-robot-2015") prefix-parse to the id;
  // plain numeric segments parse identically.
  const titleId = id ? parseInt(id, 10) : null;
  const { data, isPending, isError, error, refetch } = useTitle(titleId);
  const settingsQuery = useSettings();
  const externalPlayerLabel = useExternalPlayerLabel();
  const setSeasonWatched = useSetSeasonWatched();
  const setTitleWatched = useSetTitleWatched();
  const deleteFiles = useDeleteFiles();
  const [synopsisExpanded, setSynopsisExpanded] = useState(false);
  const [backdropOk, setBackdropOk] = useState(false);
  const [deleteFilesScope, setDeleteFilesScope] =
    useState<DeleteFilesScope | null>(null);
  const [removeTitleOpen, setRemoveTitleOpen] = useState(false);
  const playEpisode = usePlayEpisode();
  const playPlaylist = usePlayPlaylist();
  const setAutoDownloadNext = useSetAutoDownloadNext();
  const posterFallback = usePosterFallback();
  const enrichTitle = useEnrichTitle();
  const statsQuery = useLibraryStats();
  const { byEpisodeId } = useLiveJobs();
  const queryClient = useQueryClient();
  const toast = useToast();

  // Overflow ("More actions") menu for secondary title actions
  // (Radix DropdownMenu owns open state, focus, and Esc handling).
  const [showRematch, setShowRematch] = useState(false);
  const actionsMenuTriggerId = `title-actions-trigger-${titleId ?? "none"}`;

  useEffect(() => {
    setShowRematch(false);
  }, [titleId]);

  const requestedSeason = searchParams.get("season");
  const requestedEpisode = searchParams.get("episode");
  const highlightedEpisodeId = requestedEpisode ? Number(requestedEpisode) : null;
  // On Back/Forward arrival mount, scroll restoration owns the
  // position; the deep-link episode scroll below must not fight it.
  const mountNavType = useRef(useNavigationType());
  const episodeScrollAttempted = useRef<Set<number>>(new Set());

  const [selectedSeason, setSelectedSeason] = useState<number | null>(
    requestedSeason != null && requestedSeason !== ""
      ? Number(requestedSeason)
      : null,
  );
  const [episodeFilter, setEpisodeFilter] = useState<
    "all" | "downloaded" | "unwatched"
  >(() => {
    const value = searchParams.get("filter");
    return value === "downloaded" || value === "unwatched" ? value : "all";
  });
  const [actionError, setActionError] = useState<string | null>(null);
  const [actionMessage, setActionMessage] = useState<string | null>(null);
  const [viewedEpisodeId, setViewedEpisodeId] = useState<number | null>(null);
  const episodeGrid = useSpatialGrid<HTMLUListElement>();

  // Keep the requested season applied once data arrives. Absent or
  // garbage season params mean the default season (selectedSeason null
  // falls back to seasons[0]) — NOT "keep whatever tab is showing":
  // Back to a bare /title/<id> entry must return to Season 1 in the UI
  // exactly like a reload does, otherwise URL and UI disagree.
  useEffect(() => {
    if (requestedSeason == null || requestedSeason === "") {
      setSelectedSeason(null);
      return;
    }
    const num = Number(requestedSeason);
    setSelectedSeason(Number.isFinite(num) ? num : null);
  }, [requestedSeason]);

  // Episode-filter chips are URL-backed (?filter=) replace-mode: Back /
  // Forward across season entries restores the filter that entry carried.
  const requestedFilter = searchParams.get("filter");
  useEffect(() => {
    setEpisodeFilter(
      requestedFilter === "downloaded" || requestedFilter === "unwatched"
        ? requestedFilter
        : "all",
    );
  }, [requestedFilter]);

  // Season is a discrete choice: PUSH a new entry (Back returns to the
  // previous season) without scroll reset, and drop any stale episode
  // deep-link param that belonged to the season being left.
  const handleSeasonChange = (season: number) => {
    setSelectedSeason(season);
    setActionError(null);
    setActionMessage(null);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.set("season", String(season));
        next.delete("episode");
        return next;
      },
      { preventScrollReset: true },
    );
  };

  const handleEpisodeFilterChange = (
    value: "all" | "downloaded" | "unwatched",
  ) => {
    setEpisodeFilter(value);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (value === "all") next.delete("filter");
        else next.set("filter", value);
        return next;
      },
      { replace: true, preventScrollReset: true },
    );
  };

  // Episode deep links must not silently miss: when ?episode=<id> points
  // at an episode in a different season than ?season= says (or season is
  // absent/garbage), derive the season from the episode record itself —
  // switch the tab and rewrite the season param (replace) so the copied
  // URL is truthful. Unknown episode ids simply get no highlight.
  useEffect(() => {
    if (!data || highlightedEpisodeId == null || !Number.isFinite(highlightedEpisodeId)) {
      return;
    }
    const episode = data.episodes.find((e) => e.id === highlightedEpisodeId);
    if (!episode) return;
    const derivedSeason = episode.season_number ?? 1;
    setSelectedSeason(derivedSeason);
    if (searchParams.get("season") !== String(derivedSeason)) {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.set("season", String(derivedSeason));
          return next;
        },
        { replace: true, preventScrollReset: true },
      );
    }
    // searchParams intentionally read at effect time only; re-running on
    // param churn would fight manual season-tab clicks (those delete
    // ?episode=, after which highlightedEpisodeId is null anyway).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [data, highlightedEpisodeId]);

  useEffect(() => {
    if (highlightedEpisodeId != null && Number.isFinite(highlightedEpisodeId)) {
      const timer = window.setTimeout(() => {
        if (
          mountNavType.current === "POP" &&
          !episodeScrollAttempted.current.has(highlightedEpisodeId)
        ) {
          episodeScrollAttempted.current.add(highlightedEpisodeId);
          return;
        }
        episodeScrollAttempted.current.add(highlightedEpisodeId);
        document
          .getElementById(`episode-${highlightedEpisodeId}`)
          ?.scrollIntoView({ behavior: "smooth", block: "center" });
      }, 100);
      return () => window.clearTimeout(timer);
    }
    // selectedSeason in deps: after deep-link season derivation (or a
    // Back/Forward season change) the row mounts in its season list and
    // the scroll/highlight must be re-attempted against the new season.
  }, [highlightedEpisodeId, data, selectedSeason]);

  // Lazy enrichment, exactly once per mount per title.
  // Ref guard absorbs StrictMode's double effect; the backend also
  // dedupes ("already_running"). Only "scheduled" earns a single
  // one-shot refetch after 15s (no polling); every other outcome and
  // every error (409 no-match, network, ...) is silent — the next
  // mount retries naturally. `metadata_complete === false` (not `!`)
  // so stale-cached payloads predating the field never fire it.
  const enrichAttemptedFor = useRef<number | null>(null);
  const enrichRefetchTimer = useRef<number | null>(null);

  useEffect(() => {
    if (!data || data.metadata_complete !== false || data.tvmaze_id == null) {
      return;
    }
    if (enrichAttemptedFor.current === data.id) return;
    enrichAttemptedFor.current = data.id;
    const titleIdForEnrich = data.id;
    enrichTitle.mutate(titleIdForEnrich, {
      onSuccess: (result) => {
        if (result.status !== "scheduled" && result.status !== "already_running")
          return;
        if (enrichRefetchTimer.current != null) {
          window.clearTimeout(enrichRefetchTimer.current);
        }
        enrichRefetchTimer.current = window.setTimeout(() => {
          enrichRefetchTimer.current = null;
          void queryClient.invalidateQueries({
            queryKey: titleQueryKey(titleIdForEnrich),
          });
          void queryClient.invalidateQueries({ queryKey: homeQueryKey });
          void queryClient.invalidateQueries({ queryKey: ["titles"] });
        }, 15_000);
      },
      onError: () => {
        // Silent by design: enrichment is best-effort background polish.
      },
    });
    // Fire once per mount per title; the ref guard is the real gate, so
    // the data fields (not the unstable mutation object) are the deps.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [data, queryClient]);

  // Cancel the pending one-shot refetch on unmount or title change.
  useEffect(() => {
    return () => {
      if (enrichRefetchTimer.current != null) {
        window.clearTimeout(enrichRefetchTimer.current);
        enrichRefetchTimer.current = null;
      }
    };
  }, [titleId]);

  const seasons = useMemo(() => {
    if (!data) return [] as number[];
    const fromRows = data.seasons.map((s) => s.number);
    const fromEpisodes = data.episodes
      .map((e) => e.season_number)
      .filter((n): n is number => n != null);
    const all = [...new Set([...fromRows, ...fromEpisodes])].sort((a, b) => a - b);
    return all.length > 0 ? all : [1];
  }, [data]);

  const activeSeason =
    selectedSeason != null && seasons.includes(selectedSeason)
      ? selectedSeason
      : (seasons[0] ?? 1);

  if (titleId == null || !Number.isFinite(titleId)) {
    return <EmptyState title="Title not found" message="This link is invalid." />;
  }

  if (isPending) {
    return (
      <section aria-busy="true" aria-label="Loading title" className="space-y-6">
        <Skeleton className="h-56 w-full" />
        <Skeleton className="h-6 w-48" />
        <div className="flex gap-2">
          <Skeleton className="h-9 w-28" />
          <Skeleton className="h-9 w-28" />
          <Skeleton className="h-9 w-28" />
        </div>
        <div className="space-y-3">
          <Skeleton className="h-16" />
          <Skeleton className="h-16" />
          <Skeleton className="h-16" />
        </div>
      </section>
    );
  }

  if (isError) {
    return (
      <ErrorState
        message={error.message || "Could not load this title."}
        detail={apiErrorDetail(error)}
        onRetry={() => void refetch()}
      />
    );
  }

  if (!data) {
    return <EmptyState title="Title not found" />;
  }

  const titleWatchedDownloaded = data.episodes.filter(
    (e) => e.watched_at != null && e.status === "downloaded",
  );
  const titleWatchedSize = summarizeSizes(
    titleWatchedDownloaded.map((e) => e.size_bytes),
  );
  const titleUnwatchedDownloaded = data.episodes.filter(
    (e) => e.watched_at == null && e.status === "downloaded",
  );
  const titleUnwatchedSize = summarizeSizes(
    titleUnwatchedDownloaded.map((e) => e.size_bytes),
  );
  const matchedEpisodes = data.episodes.filter((e) => e.status !== "unmatched");
  const unmatchedEpisodes = data.episodes.filter((e) => e.status === "unmatched");
  const seasonEpisodes = matchedEpisodes.filter(
    (e) => (e.season_number ?? 1) === activeSeason,
  );
  const displayEpisodes =
    episodeFilter === "downloaded"
      ? seasonEpisodes.filter((e) => e.status === "downloaded")
      : episodeFilter === "unwatched"
        ? seasonEpisodes.filter((e) => e.watched_at == null)
        : seasonEpisodes;
  // Duplicate copies of the same episode/movie (backend hides
  // superseded copies, so any copy still listed counts): the row
  // menu offers "Make primary copy" only when a choice exists.
  const hasDuplicateCopies = (episode: EpisodeOut): boolean => {
    if (data.kind === "movie") return matchedEpisodes.length > 1;
    if (episode.number == null) return false;
    return (
      matchedEpisodes.filter(
        (other) =>
          other.number === episode.number &&
          (other.season_number ?? 1) === (episode.season_number ?? 1),
      ).length > 1
    );
  };
  // 1-based position among same-code copies (null when unique):
  // shown on the headline as "Copy 2" so duplicates are tellable apart.
  const copyOrdinal = (episode: EpisodeOut): number | null => {
    if (data.kind === "movie" || episode.number == null) return null;
    const group = matchedEpisodes.filter(
      (other) =>
        other.number === episode.number &&
        (other.season_number ?? 1) === (episode.season_number ?? 1),
    );
    if (group.length < 2) return null;
    const idx = group.findIndex((other) => other.id === episode.id);
    return idx >= 0 ? idx + 1 : null;
  };
  const seasonCounts: Record<number, number> = {};
  for (const ep of matchedEpisodes) {
    const season = ep.season_number ?? 1;
    seasonCounts[season] = (seasonCounts[season] ?? 0) + 1;
  }

  const seasonDownloadable = seasonEpisodes.filter(isDownloadable);
  const allDownloadable = matchedEpisodes.filter(isDownloadable);
  const seasonSize = summarizeSizes(seasonDownloadable.map((e) => e.size_bytes));
  const missingSize = summarizeSizes(allDownloadable.map((e) => e.size_bytes));
  const backdrop = backdropUrl(data);
  const heroPoster = posterUrl(data);
  const needsMatch = data.tvmaze_id == null && data.tmdb_id == null;
  // Movies can only match via TMDB; without a configured token the
  // initial panel's search is guaranteed empty, so hide it entirely
  // (series keep it — TVmaze needs no key).
  const hideInitialPanel =
    data.kind === "movie" &&
    settingsQuery.data != null &&
    !settingsQuery.data.tmdb_configured;
  const showInitialPanel = needsMatch && !hideInitialPanel;
  const seasonCount = seasons.length;
  // Status text for the zero-downloadable branch: derive from real
  // episode/job states instead of always claiming "downloaded".
  const seasonStatusText = ((): string | null => {
    if (seasonEpisodes.length === 0) return null;
    if (seasonEpisodes.every((e) => e.status === "downloaded")) {
      return data.kind === "movie"
        ? "Downloaded"
        : `Season ${activeSeason} downloaded`;
    }
    const jobs = seasonEpisodes.map((e) => byEpisodeId.get(e.id));
    if (jobs.some((j) => j?.status === "active"))
      return data.kind === "movie"
        ? "Downloading…"
        : `Season ${activeSeason} downloading…`;
    if (jobs.some((j) => j?.status === "queued" || j?.status === "paused"))
      return data.kind === "movie"
        ? "Download pending"
        : `Season ${activeSeason} download pending`;
    return null;
  })();
  const missingButtonLabel =
    data.kind === "movie" ? "Download movie" : "Download missing episodes";

  // Movie hero facts: runtime + size of the movie episode when known,
  // instead of episode/season counts.
  const movieRuntimeLabel =
    data.kind === "movie"
      ? formatRuntime(
          matchedEpisodes.find((e) => e.runtime_seconds != null)
            ?.runtime_seconds,
        )
      : null;
  const movieSizeSummary = summarizeSizes(
    matchedEpisodes.map((e) => e.size_bytes),
  );
  const movieFactsLine = [
    movieRuntimeLabel,
    data.kind === "movie" && movieSizeSummary.knownCount > 0
      ? formatBytes(movieSizeSummary.knownBytes)
      : null,
  ]
    .filter((part): part is string => Boolean(part))
    .join(" · ");
  const heroMetaLine = [
    data.kind === "tv"
      ? `${matchedEpisodes.length} ${matchedEpisodes.length === 1 ? "episode" : "episodes"} · ${seasonCount} ${seasonCount === 1 ? "season" : "seasons"}`
      : movieFactsLine || null,
    unmatchedEpisodes.length > 0
      ? `${unmatchedEpisodes.length} unmatched`
      : null,
  ]
    .filter((part): part is string => Boolean(part))
    .join(" · ");

  // Hero fact chips: deduped (case-insensitive) genres, original casing.
  const heroGenres: string[] = [];
  const seenGenreKeys = new Set<string>();
  for (const genre of data.genres ?? []) {
    const trimmed = genre.trim();
    const key = trimmed.toLowerCase();
    if (!trimmed || seenGenreKeys.has(key)) continue;
    seenGenreKeys.add(key);
    heroGenres.push(trimmed);
  }

  // Space preflight: largest known single-action total vs. free bytes.
  // Advisory only — the buttons stay clickable and the server guardrail
  // remains the final check.
  const freeBytes = statsQuery.data?.free_bytes ?? null;
  // Hero oversize judged on the fixed hero set only (T-8).
  const missingNoun =
    data.kind === "movie"
      ? "movie"
      : allDownloadable.length === 1
        ? "episode"
        : "episodes";
  const missingVerb = allDownloadable.length === 1 ? "needs" : "need";
  const missingSubject =
    data.kind === "movie"
      ? "This movie"
      : `${allDownloadable.length} ${missingNoun}`;
  const menuHasMetadata = !data.poster_relpath || !needsMatch;
  const menuHasFiles =
    titleWatchedDownloaded.length > 0 ||
    titleUnwatchedDownloaded.length > 0;
  const missingOversize =
    freeBytes != null &&
    missingSize.knownCount > 0 &&
    missingSize.knownBytes > freeBytes;

  // Up Next: first unwatched by season/episode, preferring a downloaded one.
  const sortedMatched = [...matchedEpisodes].sort((a, b) => {
    const seasonDelta =
      (a.season_number ?? 1) - (b.season_number ?? 1);
    if (seasonDelta !== 0) return seasonDelta;
    const numberDelta =
      (a.number ?? Number.MAX_SAFE_INTEGER) -
      (b.number ?? Number.MAX_SAFE_INTEGER);
    if (numberDelta !== 0) return numberDelta;
    return a.id - b.id;
  });
  const unwatchedEpisodes = sortedMatched.filter((e) => e.watched_at == null);
  const upNextEpisode =
    unwatchedEpisodes.find((e) => e.status === "downloaded") ??
    unwatchedEpisodes[0] ??
    null;

  // Play-first hero: first downloaded unwatched episode (title order).
  const playNextEpisode =
    unwatchedEpisodes.find((e) => e.status === "downloaded") ?? null;
  const playNextCode =
    playNextEpisode && data.kind === "tv"
      ? episodeCode(playNextEpisode)
      : "";
  const playNextLabel = playNextEpisode
    ? `${playNextEpisode.progress_seconds > 0 ? "Resume" : "Play"}${playNextCode ? ` ${playNextCode}` : ""} in ${externalPlayerLabel}`
    : "Play";

  // Play season: downloaded episodes of the active season, episode order.
  const seasonDownloadedSorted = [...seasonEpisodes]
    .filter((e) => e.status === "downloaded")
    .sort((a, b) => {
      const numberDelta =
        (a.number ?? Number.MAX_SAFE_INTEGER) -
        (b.number ?? Number.MAX_SAFE_INTEGER);
      return numberDelta !== 0 ? numberDelta : a.id - b.id;
    });
  const playlistStartEpisode =
    seasonDownloadedSorted.find((e) => e.watched_at == null) ??
    seasonDownloadedSorted[0] ??
    null;
  const playlistStartLabel = playlistStartEpisode
    ? data.kind === "tv"
      ? `${episodeCode(playlistStartEpisode)} ${episodeDisplayName(playlistStartEpisode)}`.trim()
      : episodeDisplayName(playlistStartEpisode)
    : "";
  const autoDownloadNext = data.auto_download_next ?? false;
  const menuItemClass =
    "flex min-h-11 w-full cursor-default items-center gap-2 rounded-md px-3 py-2 text-left text-sm font-medium text-text outline-none data-[highlighted]:bg-surface2 data-[disabled]:opacity-50 data-[disabled]:pointer-events-none";
  const dangerMenuItemClass = menuItemClass.replace("text-text", "text-danger");

  const handleViewUpNext = () => {
    if (!upNextEpisode) return;
    handleSeasonChange(upNextEpisode.season_number ?? 1);
    setViewedEpisodeId(upNextEpisode.id);
    const targetId = upNextEpisode.id;
    window.setTimeout(() => {
      document
        .getElementById(`episode-${targetId}`)
        ?.scrollIntoView({ behavior: scrollBehavior(), block: "center" });
    }, 100);
  };

  const handleDownloadSuccess = (jobCount: number) => {
    setActionError(null);
    setActionMessage(
      `Queued ${jobCount} ${jobCount === 1 ? "download" : "downloads"}. Track progress on the Downloads page.`,
    );
  };

  const allSeasonWatched =
    seasonEpisodes.length > 0 &&
    seasonEpisodes.every((episode) => episode.watched_at != null);
  const markWatchedLabel =
    data.kind === "movie"
      ? allSeasonWatched
        ? "Mark unwatched"
        : "Mark watched"
      : allSeasonWatched
        ? `Mark season ${activeSeason} unwatched (${seasonEpisodes.length} ${
            seasonEpisodes.length === 1 ? "episode" : "episodes"
          })`
        : `Mark season ${activeSeason} watched (${seasonEpisodes.length} ${
            seasonEpisodes.length === 1 ? "episode" : "episodes"
          })`;

  const markSeasonWatched = () => {
    setActionError(null);
    setActionMessage(null);
    const nextWatched = !allSeasonWatched;
    setSeasonWatched.mutate(
      { titleId: data.id, season: activeSeason, watched: nextWatched },
      {
        onSuccess: (result) => {
          const message = nextWatched
            ? `Season ${activeSeason} marked as watched.`
            : `Season ${activeSeason} marked as unwatched.`;
          setActionMessage(message);
          toast.info(message, {
            label: "Undo",
            onClick: () => {
              setSeasonWatched.mutate(
                { titleId: data.id, season: activeSeason, watched: !nextWatched },
                {
                  onSuccess: () => {
                    setActionMessage(
                      nextWatched
                        ? `Season ${activeSeason} marked as unwatched.`
                        : `Season ${activeSeason} marked as watched.`,
                    );
                  },
                },
              );
            },
          });
          void result;
        },
        onError: (err) =>
          setActionError(
            err instanceof ApiError
              ? err.detail
              : err instanceof Error
                ? err.message
                : "Could not update this season's watched state.",
          ),
      },
    );
  };

  const allTitleEpisodes = matchedEpisodes;
  const allTitleWatched =
    allTitleEpisodes.length > 0 &&
    allTitleEpisodes.every((episode) => episode.watched_at != null);
  const markTitleWatchedLabel =
    data.kind === "movie"
      ? allTitleWatched
        ? "Mark movie unwatched"
        : "Mark movie watched"
      : allTitleWatched
        ? `Mark entire series unwatched (${allTitleEpisodes.length} episodes)`
        : `Mark entire series watched (${allTitleEpisodes.length} episodes)`;

  const markTitleWatched = () => {
    setActionError(null);
    setActionMessage(null);
    const nextWatched = !allTitleWatched;
    setTitleWatched.mutate(
      { titleId: data.id, watched: nextWatched },
      {
        onSuccess: (result) => {
          const count = result.updated;
          const message =
            typeof count === "number"
              ? `Marked ${count} episode${count === 1 ? "" : "s"} ${nextWatched ? "watched" : "unwatched"}.`
              : nextWatched
                ? "Marked entire title as watched."
                : "Marked entire title as unwatched.";
          setActionMessage(message);
          toast.info(message, {
            label: "Undo",
            onClick: () => {
              setTitleWatched.mutate(
                { titleId: data.id, watched: !nextWatched },
                {
                  onSuccess: (undoResult) => {
                    const undoCount = undoResult.updated;
                    setActionMessage(
                      typeof undoCount === "number"
                        ? `Marked ${undoCount} episode${undoCount === 1 ? "" : "s"} ${nextWatched ? "unwatched" : "watched"}.`
                        : nextWatched
                          ? "Marked entire title as unwatched."
                          : "Marked entire title as watched.",
                    );
                  },
                },
              );
            },
          });
        },
        onError: (err) =>
          setActionError(
            err instanceof ApiError
              ? err.detail
              : err instanceof Error
                ? err.message
                : "Could not update this title's watched state.",
          ),
      },
    );
  };

  const handleFetchPoster = () => {
    posterFallback.mutate(data.id, {
      onSuccess: (result) => {
        if (result.poster_relpath) {
          toast.success("Poster fetched from CircleFTP");
        } else {
          toast.error("No poster found on CircleFTP for this title.");
        }
      },
      onError: (err) =>
        toast.error(
          err instanceof ApiError
            ? err.detail
            : err instanceof Error
              ? err.message
              : "Could not fetch a poster from CircleFTP.",
        ),
    });
  };

  const handlePlayError = (err: Error, fallback: string) => {
    const detail =
      err instanceof ApiError
        ? err.detail
        : err instanceof Error
          ? err.message
          : fallback;
    setActionMessage(null);
    setActionError(detail);
    toast.error(detail);
  };

  const handlePlayNext = () => {
    if (!playNextEpisode) return;
    setActionError(null);
    setActionMessage(null);
    playEpisode.mutate(playNextEpisode.id, {
      onSuccess: (result) => toast.success(playSuccessMessage(result)),
      onError: (err) => handlePlayError(err, "Could not play this episode."),
    });
  };

  const handlePlaySeason = () => {
    if (!playlistStartEpisode) return;
    setActionError(null);
    setActionMessage(null);
    playPlaylist.mutate(
      { titleId: data.id, fromEpisodeId: playlistStartEpisode.id },
      {
        onSuccess: (result) =>
          toast.success(playlistPlaySuccessMessage(result)),
        onError: (err) =>
          handlePlayError(err, "Could not play this season."),
      },
    );
  };

  const handleConfirmDeleteFiles = () => {
    if (!deleteFilesScope) return;
    const scope = deleteFilesScope;
    deleteFiles.mutate(
      { scope, titleId: data.id },
      {
        onSuccess: (result) => {
          setDeleteFilesScope(null);
          toast.success(
            `Deleted ${result.deleted_files} ${scope} file${
              result.deleted_files === 1 ? "" : "s"
            } · freed ${formatBytes(result.freed_bytes)}`,
          );
        },
        onError: (err) =>
          toast.error(
            err instanceof ApiError
              ? err.detail
              : err instanceof Error
                ? err.message
                : "Could not delete files.",
          ),
      },
    );
  };

  const deleteFilesError = deleteFiles.error
    ? deleteFiles.error instanceof ApiError
      ? deleteFiles.error.detail
      : deleteFiles.error.message
    : null;

  const handleToggleAutoDownload = () => {
    const next = !autoDownloadNext;
    setAutoDownloadNext.mutate(
      { titleId: data.id, autoDownloadNext: next },
      {
        onSuccess: () =>
          toast.success(
            next ? "Auto-download next episode is on" : "Auto-download off",
          ),
        onError: (err) =>
          toast.error(
            err instanceof ApiError
              ? err.detail
              : err instanceof Error
                ? err.message
                : "Could not update auto-download.",
          ),
      },
    );
  };

  return (
    <section className="space-y-6">
      {/* Hero */}
      <div className="relative overflow-hidden rounded-lg border border-border bg-surface">
        <div aria-hidden="true" className="absolute inset-0 overflow-hidden rounded-lg">
          {/* Poster wash base: visible until a landscape backdrop
              validates on load (portrait/low-res TMDB images are
              rejected instead of being sliced into close-ups). */}
          {heroPoster ? (
            <img
              src={heroPoster}
              alt=""
              className="absolute inset-0 h-full w-full scale-110 object-cover opacity-40 blur-xl"
            />
          ) : null}
          {backdrop ? (
            <img
              key={backdrop}
              src={backdrop}
              alt=""
              onLoad={(e) => {
                const img = e.currentTarget;
                setBackdropOk(
                  img.naturalWidth >= 1024 &&
                    img.naturalHeight > 0 &&
                    img.naturalWidth / img.naturalHeight >= 1.4,
                );
              }}
              onError={() => setBackdropOk(false)}
              className={`absolute inset-0 h-full w-full object-cover transition-opacity duration-[var(--dur-enter)] ${backdropOk ? "opacity-100" : "opacity-0"}`}
            />
          ) : null}
          <div className="absolute inset-0" style={{ background: "var(--scrim-wash)" }} />
          <div className="absolute inset-0" style={{ backgroundImage: "var(--scrim-hero)" }} />
          <div className="absolute inset-0" style={{ backgroundImage: "var(--scrim-left)" }} />
        </div>
        <div className="relative z-10 flex items-start gap-4 p-5 sm:gap-6 sm:p-8">
          {heroPoster ? (
            <motion.img
              src={heroPoster}
              alt=""
              width={144}
              height={216}
              layoutId={`poster-${data.id}`}
              transition={{ layout: { duration: DUR.shared, ease: EASE.expoOut } }}
              className="w-[clamp(5rem,14vw,9rem)] shrink-0 self-start rounded-md border border-border object-cover shadow-menu [aspect-ratio:2/3]"
            />
          ) : (
            <div
              aria-hidden="true"
              className="flex w-[clamp(5rem,14vw,9rem)] shrink-0 items-center justify-center rounded-md border border-border bg-surface2 text-muted [aspect-ratio:2/3]"
            >
              <Film className="size-6" />
            </div>
          )}
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            <p className="order-1 text-xs font-medium truncate text-accent-text">
              {data.kind === "tv" ? "TV series" : "Movie"}
              {data.year ? ` · ${data.year}` : ""}
            </p>
            <h1 className="order-2 cf-display line-clamp-2 text-[1.75rem] leading-[var(--text-display--line-height)] font-semibold tracking-[var(--text-display--letter-spacing)] text-text sm:text-4xl lg:text-[3rem]">
              {data.name}
            </h1>
        <div className="order-4 mt-1 flex flex-col items-stretch gap-3 sm:mt-3 sm:flex-row sm:flex-wrap sm:items-center">
          {playNextEpisode ? (
            <Button
              variant="primary"
              size="lg"
              loading={playEpisode.isPending}
              onClick={handlePlayNext}
              icon={
                <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
              }
              aria-label={`${playNextLabel} — ${episodeDisplayName(playNextEpisode)}`}
              className="w-full justify-center sm:w-auto"
            >
              {playEpisode.isPending ? (
                "Starting…"
              ) : playNextCode ? (
                <>
                  <span className="sm:hidden">Play {playNextCode}</span>
                  <span className="hidden sm:inline">{playNextLabel}</span>
                </>
              ) : (
                playNextLabel
              )}
            </Button>
          ) : null}
          <div className="flex flex-col gap-3 sm:contents">
          {data.kind === "movie" &&
          matchedEpisodes[0]?.watched_at != null &&
          matchedEpisodes[0]?.status !== "downloaded" ? (
            <Button
              variant="secondary"
              size="lg"
              to="/import"
              icon={<Upload aria-hidden="true" className="size-4 shrink-0" />}
              className="w-full justify-center whitespace-nowrap sm:w-auto"
            >
              Import from Downloads/Videos
            </Button>
          ) : null}
          {allDownloadable.length === 0 ? (
            seasonStatusText ? (
              <p className="flex min-h-11 items-center gap-1.5 text-sm text-muted">
                <Check aria-hidden="true" className="size-4 shrink-0" />
                {seasonStatusText}
              </p>
            ) : null
          ) : (
            <DownloadButton
              size="lg"
              label={missingButtonLabel}
              shortLabel="Download"
              episodeIds={allDownloadable.map((e) => e.id)}
              className="w-full justify-center sm:w-auto"
              variant={playNextEpisode ? "secondary" : "primary"}
              onError={(detail) => {
                setActionMessage(null);
                setActionError(detail);
              }}
              onSuccess={handleDownloadSuccess}
            />
          )}
          <div className="relative w-full shrink-0 sm:w-auto">
            <DropdownMenuPrimitive.Root>
              <DropdownMenuPrimitive.Trigger asChild>
                <Button
                  id={actionsMenuTriggerId}
                  variant="secondary"
                  size="lg"
                  aria-label={`More actions for ${data.name}`}
                  className="w-full justify-center sm:w-auto"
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
                  aria-label={`More actions for ${data.name}`}
                  className="cf-menu-content z-[var(--z-menu)] min-w-56 rounded-lg border border-border bg-surface p-1 shadow-menu"
                >
                  {data.kind === "tv" && seasonDownloadedSorted.length > 0 ? (
                    <DropdownMenuPrimitive.Item
                      disabled={playPlaylist.isPending}
                      onSelect={handlePlaySeason}
                      aria-label={
                        playlistStartLabel
                          ? `Play season starting at ${playlistStartLabel}`
                          : "Play season"
                      }
                      className={menuItemClass}
                    >
                      <ListVideo aria-hidden="true" className="size-4 shrink-0" />
                      {playPlaylist.isPending ? "Starting…" : "Play season"}
                    </DropdownMenuPrimitive.Item>
                  ) : null}
                  <DropdownMenuPrimitive.Label className="px-3 pt-2 pb-1 text-xs font-medium font-medium text-muted">Watched state</DropdownMenuPrimitive.Label>
                  <DropdownMenuPrimitive.Item
                    disabled={seasonEpisodes.length === 0 || setSeasonWatched.isPending}
                    onSelect={markSeasonWatched}
                    className={menuItemClass}
                  >
                    {allSeasonWatched ? (
                      <EyeOff aria-hidden="true" className="size-4 shrink-0" />
                    ) : (
                      <Check aria-hidden="true" className="size-4 shrink-0" />
                    )}
                    {setSeasonWatched.isPending ? "Updating watched..." : markWatchedLabel}
                  </DropdownMenuPrimitive.Item>
                  {data.kind !== "movie" ? (
                    <DropdownMenuPrimitive.Item
                      disabled={
                        allTitleEpisodes.length === 0 ||
                        setTitleWatched.isPending ||
                        setSeasonWatched.isPending
                      }
                      onSelect={markTitleWatched}
                      className={menuItemClass}
                    >
                      <Check aria-hidden="true" className="size-4 shrink-0" />
                      {setTitleWatched.isPending
                        ? "Updating watched..."
                        : markTitleWatchedLabel}
                    </DropdownMenuPrimitive.Item>
                  ) : null}
                  {menuHasMetadata ? (
                    <>
                  <DropdownMenuPrimitive.Label className="px-3 pt-2 pb-1 text-xs font-medium font-medium text-muted">Metadata</DropdownMenuPrimitive.Label>
                  {!data.poster_relpath ? (
                    <DropdownMenuPrimitive.Item
                      disabled={posterFallback.isPending}
                      onSelect={handleFetchPoster}
                      className={menuItemClass}
                    >
                      <ImageDown aria-hidden="true" className="size-4 shrink-0" />
                      {posterFallback.isPending
                        ? "Fetching poster…"
                        : "Fetch poster from CircleFTP"}
                    </DropdownMenuPrimitive.Item>
                  ) : null}
                  {!needsMatch ? (
                    <DropdownMenuPrimitive.Item
                      onSelect={() => setShowRematch(true)}
                      className={menuItemClass}
                    >
                      <Search aria-hidden="true" className="size-4 shrink-0" />
                      Re-match metadata
                    </DropdownMenuPrimitive.Item>
                  ) : null}
                    </>
                  ) : null}
                  {menuHasFiles ? (
                    <>
                  <DropdownMenuPrimitive.Separator className="my-1 border-t border-border" />
                  <DropdownMenuPrimitive.Label className="px-3 pt-2 pb-1 text-xs font-medium font-medium text-muted">Files</DropdownMenuPrimitive.Label>
                  {titleWatchedDownloaded.length > 0 ? (
                    <DropdownMenuPrimitive.Item
                      aria-label={`Delete watched files in ${data.name} (${titleWatchedDownloaded.length} · ${titleWatchedSize.label})`}
                      onSelect={() => {
                        deleteFiles.reset();
                        setDeleteFilesScope("watched");
                      }}
                      className={dangerMenuItemClass}
                    >
                      <FileX aria-hidden="true" className="size-4 shrink-0" />
                      Delete watched files ({titleWatchedDownloaded.length} ·{" "}
                      {titleWatchedSize.label})
                    </DropdownMenuPrimitive.Item>
                  ) : null}
                  {titleUnwatchedDownloaded.length > 0 ? (
                    <DropdownMenuPrimitive.Item
                      aria-label={`Delete unwatched files in ${data.name} (${titleUnwatchedDownloaded.length} · ${titleUnwatchedSize.label})`}
                      onSelect={() => {
                        deleteFiles.reset();
                        setDeleteFilesScope("unwatched");
                      }}
                      className={dangerMenuItemClass}
                    >
                      <FileX aria-hidden="true" className="size-4 shrink-0" />
                      Delete unwatched files ({titleUnwatchedDownloaded.length} ·{" "}
                      {titleUnwatchedSize.label})
                    </DropdownMenuPrimitive.Item>
                  ) : null}
                    </>
                  ) : null}
                  <DropdownMenuPrimitive.Separator className="my-1 border-t border-border" />
                  <DropdownMenuPrimitive.Label className="px-3 pt-2 pb-1 text-xs font-medium font-medium text-muted">Danger zone</DropdownMenuPrimitive.Label>
                  <DropdownMenuPrimitive.Item
                    aria-label={`Remove ${data.name} from library`}
                    onSelect={() => setRemoveTitleOpen(true)}
                    className={dangerMenuItemClass}
                  >
                    <Trash2 aria-hidden="true" className="size-4 shrink-0" />
                    Remove from library
                  </DropdownMenuPrimitive.Item>
                </DropdownMenuPrimitive.Content>
              </DropdownMenuPrimitive.Portal>
            </DropdownMenuPrimitive.Root>
          </div>
          </div>
          {allDownloadable.length > 0 ? (
            missingOversize && freeBytes != null ? (
              <p
                role="status"
                className="flex basis-full items-start gap-1.5 text-meta text-muted"
              >
                <Info aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
                <span className="cf-numeric">
                  {missingSubject} {missingVerb}{" "}
                  {formatBytes(missingSize.knownBytes)} — that&apos;s{" "}
                  {formatBytes(missingSize.knownBytes - freeBytes)} more than
                  the {formatBytes(freeBytes)} free
                </span>
              </p>
            ) : data.kind === "movie" && missingSize.knownCount > 0 ? null : (
              <p className="cf-numeric basis-full text-meta text-muted">
                {missingSize.knownCount === 0 ? (
                  <>
                    {data.kind === "movie"
                      ? "Size unknown for this movie"
                      : `${allDownloadable.length === 1 ? "Size" : "Sizes"} unknown for ${allDownloadable.length} ${missingNoun}`}
                  </>
                ) : (
                  <>
                    {missingSubject} {missingVerb}{" "}
                    {formatBytes(missingSize.knownBytes)}
                    {missingSize.unknownCount > 0
                      ? ` · size unknown for ${missingSize.unknownCount} more`
                      : ""}
                  </>
                )}
              </p>
            )
          ) : null}
        </div>
            {heroMetaLine || data.rating != null || heroGenres.length > 0 ? (
              <p className="cf-numeric order-3 flex flex-wrap items-center gap-x-1.5 text-meta text-muted sm:text-sm">
                {heroMetaLine ? <span className="min-w-0">{heroMetaLine}</span> : null}
                {data.rating != null ? (
                  <span className="inline-flex shrink-0 items-center gap-1 font-medium whitespace-nowrap text-text">
                    <Star
                      aria-hidden="true"
                      className="size-3.5 fill-accent text-accent-text"
                    />
                    {data.rating.toFixed(1)}/10
                  </span>
                ) : null}
                {heroGenres.length > 0 ? (
                  <span className="min-w-0 max-sm:basis-full">
                    {heroMetaLine || data.rating != null ? (
                      <span aria-hidden="true" className="max-sm:hidden">
                        ·{" "}
                      </span>
                    ) : null}
                    {heroGenres.slice(0, 3).join(" · ")}
                    {heroGenres.length > 3
                      ? ` · +${heroGenres.length - 3} more`
                      : ""}
                  </span>
                ) : null}
              </p>
            ) : null}
            {data.kind === "movie" &&
            matchedEpisodes[0]?.watched_at != null &&
            matchedEpisodes[0]?.status !== "downloaded" ? (
              <p className="order-5 mt-1 text-sm text-muted">
                Watched, but the file isn&apos;t in your library yet.
              </p>
            ) : null}
            {data.synopsis ? (
              <div className="order-6 mt-2 max-w-3xl">
                <p
                  className={`text-sm text-text/90 ${
                    synopsisExpanded || data.synopsis.length <= 220
                      ? ""
                      : "line-clamp-3"
                  }`}
                >
                  {data.synopsis}
                </p>
                {data.synopsis.length > 220 ? (
                  <button
                    type="button"
                    onClick={() => setSynopsisExpanded((v) => !v)}
                    aria-expanded={synopsisExpanded}
                    className="mt-1 inline-flex min-h-11 items-center text-xs font-medium text-accent-text outline-none hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
                  >
                    {synopsisExpanded ? "Show less" : "Show more"}
                  </button>
                ) : null}
              </div>
            ) : null}
          </div>
        </div>
      </div>

      {showInitialPanel || showRematch ? (
        <MatchMetadataSection
          title={data}
          mode={showInitialPanel ? "initial" : "rematch"}
          onClose={() => setShowRematch(false)}
        />
      ) : null}

      {/* Space warning + auto-download toggle (below the hero actions) */}
      <div className="space-y-3">
        {data.kind !== "movie" ? (
        <div className="flex items-center gap-3">
          <Button
            variant="ghost"
            size="sm"
            role="switch"
            aria-checked={autoDownloadNext}
            aria-label="Auto-download next episode"
            disabled={setAutoDownloadNext.isPending}
            onClick={handleToggleAutoDownload}
            className="min-h-11 min-w-11 shrink-0 px-2"
          >
            <span
              aria-hidden="true"
              className={`inline-flex h-6 w-11 items-center rounded-full border px-0.5 transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] motion-reduce:transition-none ${
                autoDownloadNext
                  ? "border-accent-text bg-accent"
                  : "border-border bg-surface2"
              }`}
            >
              <span
                className={`size-5 rounded-full transition-transform duration-[var(--dur-enter)] ease-[var(--ease-expo-out)] motion-reduce:transition-none ${
                  autoDownloadNext
                    ? "translate-x-5 bg-on-accent"
                    : "translate-x-0 bg-muted"
                }`}
              />
            </span>
          </Button>
          <div className="min-w-0">
            <p className="text-sm text-text">Auto-download next episode</p>
            <p className="text-xs text-muted">
              Keeps the next episode ready to watch.
            </p>
          </div>
        </div>
        ) : null}
        {actionError ? <InlineAlert message={actionError} /> : null}
        {actionMessage ? (
          <p role="status" className="text-sm text-success">
            {actionMessage}
          </p>
        ) : null}
      </div>

      {/* Up Next slot: height-animated mount/unmount and inner
          crossfade on episode change, so watched-state changes
          glide this block in/out instead of shoving the season
          tabs and episode list down in one frame. The min-height
          reserves the tallest card variant while content swaps. */}
      <AnimatePresence initial={false}>
        {data.kind === "tv" &&
        upNextEpisode &&
        // Duplication rule (critic T-M2): when the hero already offers
        // Play/Resume for this exact episode, the card would only
        // repeat it behind a View button — render nothing.
        playNextEpisode?.id !== upNextEpisode.id ? (
          <motion.div
            key="up-next-slot"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={{ duration: DUR.shared, ease: EASE.expoOut }}
            className="overflow-hidden"
          >
            <AnimatePresence mode="wait" initial={false}>
              <motion.div
                key={upNextEpisode.id}
                initial={{ opacity: 0, y: 4 }}
                animate={{ opacity: 1, y: 0 }}
                exit={{ opacity: 0, y: -4 }}
                transition={{ duration: DUR.enter, ease: EASE.standard }}
                className="min-h-[78px] sm:min-h-[95px]"
              >
                <UpNextCard
                  title={data}
                  episode={upNextEpisode}
                  hidePlay={playNextEpisode?.id === upNextEpisode.id}
                  onView={handleViewUpNext}
                  onActionError={(detail) => {
                    setActionMessage(null);
                    setActionError(detail);
                  }}
                  onDownloadSuccess={handleDownloadSuccess}
                />
              </motion.div>
            </AnimatePresence>
          </motion.div>
        ) : null}
      </AnimatePresence>

      <div className="flex flex-wrap items-center gap-3">
        <SeasonTabs
          seasons={seasons}
          active={activeSeason}
          onChange={handleSeasonChange}
          counts={seasonCounts}
        />
        {data.kind === "tv" && seasonDownloadable.length > 0 ? (
          <DownloadButton
            size="md"
            label={`Download season ${activeSeason} · ${seasonSize.label}`}
            episodeIds={seasonDownloadable.map((e) => e.id)}
            onError={(detail) => {
              setActionMessage(null);
              setActionError(detail);
            }}
            onSuccess={handleDownloadSuccess}
          />
        ) : null}
      </div>

      {seasonEpisodes.length === 0 ? (
        <EmptyState
          title="No episodes in this season"
          message="Episodes for this season will appear here once added."
        />
      ) : (
        <>
          {data.kind === "tv" ? (
            <SegmentedControl
              ariaLabel="Filter episodes"
              value={episodeFilter}
              onChange={handleEpisodeFilterChange}
              options={[
                { value: "all", label: "All" },
                {
                  value: "downloaded",
                  label: `Downloaded · ${
                    seasonEpisodes.filter((e) => e.status === "downloaded").length
                  }`,
                },
                {
                  value: "unwatched",
                  label: `Unwatched · ${
                    seasonEpisodes.filter((e) => e.watched_at == null).length
                  }`,
                },
              ]}
            />
          ) : null}
          {displayEpisodes.length === 0 ? (
            <p className="text-sm text-muted">
              {episodeFilter === "downloaded"
                ? "No downloaded episodes in this season."
                : "No unwatched episodes in this season."}
            </p>
          ) : (
            <ul
              ref={episodeGrid.ref}
              onKeyDown={episodeGrid.onKeyDown}
              onFocus={episodeGrid.onFocus}
              className="divide-y divide-border"
            >
              {displayEpisodes.map((episode, episodeIndex) => (
            <EpisodeRow
              key={episode.id}
              staggerIndex={episodeIndex}
              episode={episode}
              kind={data.kind}
              title={data}
              hasDuplicates={hasDuplicateCopies(episode)}
              copyNumber={copyOrdinal(episode)}
              highlighted={
                episode.id === highlightedEpisodeId ||
                episode.id === viewedEpisodeId
              }
              onActionError={(detail) => {
                setActionMessage(null);
                setActionError(detail);
              }}
            />
              ))}
            </ul>
          )}
        </>
      )}

      {unmatchedEpisodes.length > 0 ? (
        <div className="space-y-3">
          <div>
            <h2 className="text-lg font-semibold text-text">Unmatched episodes</h2>
            <p className="text-sm text-muted">
              These files did not parse to a season/episode. Set the season
              and episode number to remap them.
            </p>
          </div>
          <ul className="space-y-2">
            {unmatchedEpisodes.map((episode) => (
              <UnmatchedRemapRow
                key={episode.id}
                episode={episode}
                onError={(detail) => {
                  setActionMessage(null);
                  setActionError(detail);
                }}
              />
            ))}
          </ul>
        </div>
      ) : null}

      <RemoveTitleDialog
        title={data}
        open={removeTitleOpen}
        onClose={() => setRemoveTitleOpen(false)}
        triggerId={actionsMenuTriggerId}
      />

      <DeleteFilesDialog
        open={deleteFilesScope !== null}
        onClose={() => setDeleteFilesScope(null)}
        scope={deleteFilesScope ?? "watched"}
        count={
          deleteFilesScope === "unwatched"
            ? titleUnwatchedDownloaded.length
            : titleWatchedDownloaded.length
        }
        bytes={
          deleteFilesScope === "unwatched"
            ? titleUnwatchedSize.knownBytes
            : titleWatchedSize.knownBytes
        }
        sizeLabel={
          deleteFilesScope === "unwatched"
            ? titleUnwatchedSize.label
            : titleWatchedSize.label
        }
        titleLabel={data.name}
        triggerId={actionsMenuTriggerId}
        pending={deleteFiles.isPending}
        error={deleteFilesError}
        onConfirm={handleConfirmDeleteFiles}
      />
    </section>
  );
}
