import {
  AlertCircle,
  Check,
  Eye,
  Film,
  FolderOpen,
  Gauge,
  ImageDown,
  Loader2,
  Search,
  Trash2,
  X,
} from "lucide-react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState } from "react";
import { useNavigate, useParams, useSearchParams } from "react-router-dom";

import {
  ApiError,
  api,
  type EpisodeOut,
  type MetadataCandidateOut,
  type TitleDetailOut,
} from "../api/client";
import {
  titleQueryKey,
  useDeleteTitle,
  useDownloads,
  useEnrichTitle,
  usePosterFallback,
  useSetSeasonWatched,
  useTitle,
  useTitles,
} from "../api/hooks";
import { useToast } from "../components/Toast";
import { DownloadButton } from "../components/DownloadButton";
import { EmptyState } from "../components/EmptyState";
import { EpisodeRow } from "../components/EpisodeRow";
import { ErrorState } from "../components/ErrorState";
import { PosterArtwork, PosterCard } from "../components/PosterCard";
import { SeasonTabs } from "../components/SeasonTabs";
import { Skeleton } from "../components/Skeleton";
import {
  artworkUrl,
  backdropUrl,
  episodeCode,
  episodeDisplayName,
  formatBytes,
  formatRuntime,
  humanizeByteCounts,
  posterUrl,
  summarizeSizes,
} from "../lib/format";

function isDownloadable(episode: EpisodeOut): boolean {
  // Fix round 1: only "available" episodes are downloadable — regardless of
  // watched_at. Downloaded (even if watched) and in-progress rows are not,
  // so "Download missing" = every episode with status "available".
  return episode.status === "available";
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
          className="mt-1 w-20 rounded-md border border-border bg-surface2 px-2 py-1.5 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent"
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
          className="mt-1 w-20 rounded-md border border-border bg-surface2 px-2 py-1.5 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent"
        />
      </label>
      <button
        type="button"
        disabled={!valid || patch.isPending}
        onClick={() => patch.mutate()}
        className="rounded-md border border-border bg-surface2 px-3 py-2 text-sm font-medium text-text transition-colors hover:bg-surface focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
      >
        {patch.isPending ? "Saving..." : "Save"}
      </button>
    </li>
  );
}

function MatchMetadataSection({ title }: { title: TitleDetailOut }) {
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

  return (
    <section
      aria-label="Match metadata"
      className="space-y-3 rounded-lg border border-border bg-surface p-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-lg font-semibold text-text">Match metadata</h2>
          <p className="text-sm text-muted">
            This title has no TVmaze/TMDB match yet. Skipping is fine — you can
            match it later.
          </p>
        </div>
        <div className="flex gap-2">
          <button
            type="button"
            onClick={() => findCandidates.mutate()}
            disabled={findCandidates.isPending}
            className="inline-flex items-center gap-2 rounded-md bg-accent px-3 py-2 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-50"
          >
            <Search aria-hidden="true" className="size-4" />
            {findCandidates.isPending ? "Searching..." : "Find matches"}
          </button>
          <button
            type="button"
            onClick={() => setDismissed(true)}
            className="rounded-md border border-border bg-surface2 px-3 py-2 text-sm font-medium text-muted transition-colors hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            Skip metadata
          </button>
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
              className="flex gap-3 rounded-md border border-border bg-surface2 p-3"
            >
              {candidate.poster_url ? (
                <img
                  src={candidate.poster_url}
                  alt=""
                  loading="lazy"
                  className="h-24 w-16 shrink-0 rounded object-cover"
                />
              ) : (
                <div
                  aria-hidden="true"
                  className="flex h-24 w-16 shrink-0 items-center justify-center rounded bg-surface text-muted"
                >
                  <Film className="size-6" />
                </div>
              )}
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
                  <p className="line-clamp-3 text-xs text-muted">
                    {candidate.overview}
                  </p>
                ) : null}
                <button
                  type="button"
                  disabled={applyMatch.isPending}
                  onClick={() => applyMatch.mutate(candidate)}
                  className="mt-1 inline-flex items-center gap-2 rounded-md border border-border bg-surface px-3 py-1.5 text-sm font-medium text-text transition-colors hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-50"
                >
                  <Check aria-hidden="true" className="size-4" />
                  Use this match
                </button>
              </div>
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  );
}

function RemoveTitleButton({ title }: { title: TitleDetailOut }) {
  const navigate = useNavigate();
  const toast = useToast();
  const deleteTitle = useDeleteTitle();
  const downloadsQuery = useDownloads();
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [deleteFiles, setDeleteFiles] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  const completeJobs = (downloadsQuery.data ?? []).filter(
    (job) => job.title_id === title.id && job.status === "complete",
  );
  const completeBytes = completeJobs.reduce(
    (sum, job) => sum + (job.total_bytes ?? job.bytes_downloaded ?? 0),
    0,
  );

  const handleDelete = () => {
    setDeleteError(null);
    deleteTitle.mutate(
      { titleId: title.id, deleteFiles },
      {
        onSuccess: () => {
          toast.success(`Removed ${title.name} from your library`);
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
    <>
      <button
        type="button"
        aria-label={`Remove ${title.name} from library`}
        title="Remove from library"
        onClick={() => {
          setDeleteError(null);
          setConfirmOpen(true);
        }}
        className="order-last inline-flex w-full shrink-0 items-center justify-center gap-2 rounded-md border border-danger/60 px-3 py-2 text-sm font-medium text-danger transition duration-200 ease-out hover:bg-danger/10 active:translate-y-px focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent motion-reduce:active:translate-y-0 sm:order-none sm:ml-auto sm:w-auto sm:justify-start"
      >
        <Trash2 aria-hidden="true" className="size-4" />
        Remove
      </button>

      {confirmOpen ? (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-bg/80 px-4">
          <div
            role="dialog"
            aria-modal="true"
            aria-label={`Remove ${title.name}`}
            className="w-full max-w-md space-y-4 rounded-lg border border-border bg-surface p-5"
          >
            <div className="flex items-start justify-between gap-3">
              <h3 className="text-base font-semibold text-text">
                Remove {title.name}?
              </h3>
              <button
                type="button"
                onClick={() => setConfirmOpen(false)}
                aria-label="Close"
                className="rounded p-1 text-muted transition-colors hover:text-text focus-visible:outline-2 focus-visible:outline-accent"
              >
                <X aria-hidden="true" className="size-4" />
              </button>
            </div>
            <p className="text-sm text-muted">
              This removes the title, its episodes and download history from
              CircleFlix. This cannot be undone.
            </p>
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
            {deleteError ? <InlineAlert message={deleteError} /> : null}
            <div className="flex flex-wrap justify-end gap-2">
              <button
                type="button"
                onClick={() => setConfirmOpen(false)}
                className="rounded-md border border-border bg-surface2 px-3 py-2 text-sm font-medium text-muted transition-colors hover:text-text focus-visible:outline-2 focus-visible:outline-accent"
              >
                Cancel
              </button>
              <button
                type="button"
                onClick={handleDelete}
                disabled={deleteTitle.isPending}
                className="inline-flex items-center gap-2 rounded-md bg-danger px-3 py-2 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
              >
                <Trash2 aria-hidden="true" className="size-4" />
                {deleteTitle.isPending ? "Removing..." : "Remove"}
              </button>
            </div>
          </div>
        </div>
      ) : null}
    </>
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
}

function UpNextCard({
  title,
  episode,
  onView,
  onActionError,
  onDownloadSuccess,
}: UpNextCardProps) {
  const toast = useToast();
  const [opening, setOpening] = useState(false);
  const [openError, setOpenError] = useState<string | null>(null);
  const [thumbError, setThumbError] = useState(false);

  const code = title.kind === "tv" ? episodeCode(episode) : "";
  const name = episodeDisplayName(episode);
  const line = code ? `Up next · ${code} ${name}` : `Up next · ${name}`;
  const runtimeLabel = formatRuntime(episode.runtime_seconds);
  const thumbSrc =
    artworkUrl(episode.thumb_relpath) ?? posterUrl(title);
  const isDownloaded = episode.status === "downloaded";
  const isAvailable = episode.status === "available";

  const handleOpen = async () => {
    setOpening(true);
    setOpenError(null);
    try {
      const result = await api<{ opened: boolean; path: string }>(
        `/api/episodes/${episode.id}/open`,
        { method: "POST" },
      );
      try {
        await navigator.clipboard.writeText(result.path);
      } catch {
        // Clipboard may be unavailable; opening on the host still succeeded.
      }
      toast.success(`Opened ${title.name} on this machine`);
    } catch (error) {
      const message =
        error instanceof ApiError
          ? error.detail
          : error instanceof Error
            ? error.message
            : "Could not open this episode.";
      setOpenError(message);
      toast.error(message);
    } finally {
      setOpening(false);
    }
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
        {openError ? (
          <p role="alert" className="truncate text-xs text-danger" title={openError}>
            {openError}
          </p>
        ) : null}
      </div>
      <div className="flex shrink-0 flex-wrap items-center gap-2">
        {isDownloaded ? (
          <button
            type="button"
            onClick={() => void handleOpen()}
            disabled={opening}
            className="inline-flex items-center gap-2 rounded-md bg-accent px-3 py-2 text-sm font-medium whitespace-nowrap text-bg transition duration-200 ease-out hover:opacity-90 active:translate-y-px focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent motion-reduce:active:translate-y-0 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {opening ? (
              <Loader2 aria-hidden="true" className="size-4 shrink-0 animate-spin" />
            ) : (
              <FolderOpen aria-hidden="true" className="size-4 shrink-0" />
            )}
            {opening ? "Opening…" : "Open"}
          </button>
        ) : isAvailable ? (
          <DownloadButton
            label="Download"
            episodeIds={[episode.id]}
            variant="primary"
            onError={onActionError}
            onSuccess={onDownloadSuccess}
          />
        ) : null}
        <button
          type="button"
          onClick={onView}
          className="inline-flex items-center gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm font-medium text-text transition duration-200 ease-out hover:bg-surface active:translate-y-px focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent motion-reduce:active:translate-y-0"
        >
          <Eye aria-hidden="true" className="size-4 shrink-0" />
          View
        </button>
      </div>
    </section>
  );
}

export function TitlePage() {
  const { id } = useParams<{ id: string }>();
  const [searchParams] = useSearchParams();
  const titleId = id ? Number(id) : null;
  const { data, isPending, isError, error, refetch } = useTitle(titleId);
  const allTitles = useTitles();
  const setSeasonWatched = useSetSeasonWatched();
  const posterFallback = usePosterFallback();
  const enrichTitle = useEnrichTitle();
  const queryClient = useQueryClient();
  const toast = useToast();

  const requestedSeason = searchParams.get("season");
  const requestedEpisode = searchParams.get("episode");
  const highlightedEpisodeId = requestedEpisode ? Number(requestedEpisode) : null;

  const [selectedSeason, setSelectedSeason] = useState<number | null>(
    requestedSeason != null && requestedSeason !== ""
      ? Number(requestedSeason)
      : null,
  );
  const [actionError, setActionError] = useState<string | null>(null);
  const [actionMessage, setActionMessage] = useState<string | null>(null);
  const [viewedEpisodeId, setViewedEpisodeId] = useState<number | null>(null);

  // Keep the requested season applied once data arrives.
  useEffect(() => {
    if (requestedSeason != null && requestedSeason !== "") {
      const num = Number(requestedSeason);
      if (Number.isFinite(num)) setSelectedSeason(num);
    }
  }, [requestedSeason]);

  useEffect(() => {
    if (highlightedEpisodeId != null && Number.isFinite(highlightedEpisodeId)) {
      const timer = window.setTimeout(() => {
        document
          .getElementById(`episode-${highlightedEpisodeId}`)
          ?.scrollIntoView({ behavior: "smooth", block: "center" });
      }, 100);
      return () => window.clearTimeout(timer);
    }
  }, [highlightedEpisodeId, data]);

  // Taste Task 4b: lazy enrichment, exactly once per mount per title.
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
        onRetry={() => void refetch()}
      />
    );
  }

  if (!data) {
    return <EmptyState title="Title not found" />;
  }

  const matchedEpisodes = data.episodes.filter((e) => e.status !== "unmatched");
  const unmatchedEpisodes = data.episodes.filter((e) => e.status === "unmatched");
  const seasonEpisodes = matchedEpisodes.filter(
    (e) => (e.season_number ?? 1) === activeSeason,
  );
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
  const needsMatch = data.tvmaze_id == null && data.tmdb_id == null;
  const sourceLine = [
    ...new Set(
      data.sources.map(
        (s) => `${s.host ?? s.base_url}${s.quality ? ` · ${s.quality}` : ""}`,
      ),
    ),
  ].join(" · ");
  const seasonCount = seasons.length;
  const seasonButtonLabel =
    data.kind === "movie"
      ? `Download movie · ${seasonSize.label}`
      : `Download season ${activeSeason} · ${seasonSize.label}`;
  const missingButtonLabel = `Download missing · ${allDownloadable.length} ${
    allDownloadable.length === 1 ? "ep" : "eps"
  } · ${missingSize.label}`;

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

  const currentGenres = new Set(
    (data.genres ?? [])
      .map((genre) => genre.trim().toLowerCase())
      .filter(Boolean),
  );
  const moreLikeThis =
    currentGenres.size === 0
      ? []
      : (allTitles.data ?? []).filter(
          (title) =>
            title.id !== data.id &&
            (title.genres ?? []).some((genre) =>
              currentGenres.has(genre.trim().toLowerCase()),
            ),
        );

  const handleViewUpNext = () => {
    if (!upNextEpisode) return;
    setSelectedSeason(upNextEpisode.season_number ?? 1);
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
          toast.success(message);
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

  return (
    <section className="space-y-6">
      {/* Hero */}
      <div className="relative overflow-hidden rounded-xl border border-border bg-surface">
        {backdrop ? (
          <>
            <img
              src={backdrop}
              alt=""
              className="absolute inset-0 h-full w-full object-cover"
            />
            <div className="absolute inset-0 bg-bg/70 sm:bg-bg/60" aria-hidden="true" />
          </>
        ) : null}
        <div className="relative flex gap-5 p-5 sm:p-6">
          <div className="hidden w-32 shrink-0 overflow-hidden rounded-md sm:block lg:w-36">
            <div className="aspect-[2/3] w-full">
              <PosterArtwork title={data} className="h-full w-full" />
            </div>
          </div>
          <div className="min-w-0 space-y-2">
            <p className="text-xs font-medium tracking-wide text-accent uppercase">
              {data.kind === "tv" ? "TV series" : "Movie"}
              {data.year ? ` · ${data.year}` : ""}
            </p>
            <h1 className="text-2xl font-semibold text-text sm:text-3xl">
              {data.name}
            </h1>
            {data.synopsis ? (
              <p className="max-w-2xl text-sm text-text/90">{data.synopsis}</p>
            ) : null}
            <p className="text-sm text-muted">
              {data.kind === "tv"
                ? `${matchedEpisodes.length} ${matchedEpisodes.length === 1 ? "episode" : "episodes"} · ${seasonCount} ${seasonCount === 1 ? "season" : "seasons"}`
                : ""}
              {unmatchedEpisodes.length > 0
                ? `${data.kind === "tv" ? " · " : ""}${unmatchedEpisodes.length} unmatched`
                : ""}
            </p>
            {sourceLine ? (
              <p className="truncate text-xs text-muted" title={sourceLine}>
                {sourceLine}
              </p>
            ) : null}
          </div>
        </div>
      </div>

      {needsMatch ? <MatchMetadataSection title={data} /> : null}

      {/* Header actions */}
      <div className="space-y-3">
        <div className="flex flex-col items-stretch gap-3 sm:flex-row sm:flex-wrap sm:items-center">
          <DownloadButton
            label={seasonButtonLabel}
            episodeIds={seasonDownloadable.map((e) => e.id)}
            disabled={seasonDownloadable.length === 0}
            className="w-full justify-center sm:w-auto"
            variant="primary"
            onError={(detail) => {
              setActionMessage(null);
              setActionError(detail);
            }}
            onSuccess={handleDownloadSuccess}
          />
          <DownloadButton
            label={missingButtonLabel}
            episodeIds={allDownloadable.map((e) => e.id)}
            disabled={allDownloadable.length === 0}
            className="w-full justify-center sm:w-auto"
            onError={(detail) => {
              setActionMessage(null);
              setActionError(detail);
            }}
            onSuccess={handleDownloadSuccess}
          />
          <button
            type="button"
            disabled={
              seasonEpisodes.length === 0 || setSeasonWatched.isPending
            }
            onClick={() => markSeasonWatched()}
            className="inline-flex w-full items-center justify-center gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm font-medium text-text transition duration-200 ease-out hover:bg-surface active:translate-y-px focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent motion-reduce:active:translate-y-0 disabled:cursor-not-allowed disabled:opacity-50 sm:w-auto"
          >
            <Check aria-hidden="true" className="size-4 shrink-0" />
            {setSeasonWatched.isPending
              ? "Updating watched..."
              : data.kind === "movie"
                ? allSeasonWatched
                  ? "Mark unwatched"
                  : "Mark watched"
                : allSeasonWatched
                  ? `Mark season ${activeSeason} unwatched`
                  : `Mark season ${activeSeason} watched`}
          </button>
          {!data.poster_relpath ? (
            <button
              type="button"
              disabled={posterFallback.isPending}
              onClick={handleFetchPoster}
              className="inline-flex w-full items-center justify-center gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm font-medium text-text transition duration-200 ease-out hover:bg-surface active:translate-y-px focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent motion-reduce:active:translate-y-0 disabled:cursor-not-allowed disabled:opacity-50 sm:w-auto"
            >
              {posterFallback.isPending ? (
                <Loader2
                  aria-hidden="true"
                  className="size-4 shrink-0 animate-spin"
                />
              ) : (
                <ImageDown aria-hidden="true" className="size-4 shrink-0" />
              )}
              {posterFallback.isPending
                ? "Fetching poster…"
                : "Fetch poster from CircleFTP"}
            </button>
          ) : null}
          <RemoveTitleButton title={data} />
        </div>
        <p className="flex items-center gap-2 text-xs text-muted">
          <Gauge aria-hidden="true" className="size-4" />
          Downloads are checked against free space on the host before they
          start; if there is not enough room the server says so here.
        </p>
        {actionError ? <InlineAlert message={actionError} /> : null}
        {actionMessage ? (
          <p role="status" className="text-sm text-success">
            {actionMessage}
          </p>
        ) : null}
      </div>

      {data.kind === "tv" && upNextEpisode ? (
        <UpNextCard
          key={upNextEpisode.id}
          title={data}
          episode={upNextEpisode}
          onView={handleViewUpNext}
          onActionError={(detail) => {
            setActionMessage(null);
            setActionError(detail);
          }}
          onDownloadSuccess={handleDownloadSuccess}
        />
      ) : null}

      <SeasonTabs
        seasons={seasons}
        active={activeSeason}
        onChange={(season) => {
          setSelectedSeason(season);
          setActionError(null);
          setActionMessage(null);
        }}
        counts={seasonCounts}
      />

      {seasonEpisodes.length === 0 ? (
        <EmptyState
          title="No episodes in this season"
          message="Episodes for this season will appear here once added."
        />
      ) : (
        <ul className="space-y-2">
          {seasonEpisodes.map((episode) => (
            <EpisodeRow
              key={episode.id}
              episode={episode}
              kind={data.kind}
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

      {moreLikeThis.length >= 2 ? (
        <div className="space-y-3">
          <h2 className="text-lg font-semibold text-text">More like this</h2>
          <div className="flex gap-4 overflow-x-auto px-1 pt-1 pb-2">
            {moreLikeThis.map((title) => (
              <PosterCard
                key={title.id}
                title={title}
                className="w-32 shrink-0 sm:w-36"
              />
            ))}
          </div>
        </div>
      ) : null}
    </section>
  );
}
