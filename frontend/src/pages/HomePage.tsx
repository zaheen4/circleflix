import { Pause, Play, Plus, Search } from "lucide-react";
import { useEffect, useState } from "react";
import { Link } from "react-router-dom";

import {
  ApiError,
  api,
  type ContinueWatchingOut,
  type DownloadJobOut,
  type TitleKind,
} from "../api/client";
import {
  useHome,
  useLibraryStats,
  usePauseJob,
  useResumeJob,
  useTitles,
  type TitleFilter,
  type TitleSort,
} from "../api/hooks";
import { useLiveJobs } from "../api/liveJobs";
import { Button } from "../components/Button";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { PosterArtwork, PosterCard } from "../components/PosterCard";
import { SegmentedControl } from "../components/SegmentedControl";
import { Skeleton } from "../components/Skeleton";
import { useToast } from "../components/Toast";
import {
  backdropUrl,
  episodeCode,
  episodeDisplayName,
  formatBytes,
  formatResumeAt,
  formatSpeed,
} from "../lib/format";

type KindFilter = "all" | TitleKind;

const LIBRARY_FILTER_OPTIONS: Array<{ value: TitleFilter; label: string }> = [
  { value: "all", label: "All" },
  { value: "unwatched", label: "Unwatched" },
  { value: "downloaded", label: "Downloaded" },
];

const SORT_OPTIONS: Array<{ value: TitleSort; label: string }> = [
  { value: "recent", label: "Recently added" },
  { value: "az", label: "A–Z" },
  { value: "year_desc", label: "Year ↓" },
  { value: "year_asc", label: "Year ↑" },
];

const KIND_OPTIONS: Array<{ value: KindFilter; label: string }> = [
  { value: "all", label: "All" },
  { value: "tv", label: "TV" },
  { value: "movie", label: "Movies" },
];

function PosterGridSkeleton({ count = 6 }: { count?: number }) {
  return (
    <div
      aria-hidden="true"
      className="grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-5"
    >
      {Array.from({ length: count }).map((_, i) => (
        <div key={i} className="space-y-2">
          <Skeleton className="aspect-[2/3] w-full" />
          <Skeleton className="h-4 w-3/4" />
          <Skeleton className="h-3 w-1/2" />
        </div>
      ))}
    </div>
  );
}

/** Shared POST /open flow for the billboard and banner rows: pending state,
 * inline error, and toast on error (existing behaviour, unchanged). */
function useOpenEpisode(entry: ContinueWatchingOut) {
  const ep = entry.episode;
  const [opening, setOpening] = useState(false);
  const [openError, setOpenError] = useState<string | null>(null);
  const toast = useToast();

  const handleOpen = async () => {
    setOpening(true);
    setOpenError(null);
    try {
      const result = await api<{ opened: boolean; path: string }>(
        `/api/episodes/${ep.id}/open`,
        { method: "POST" },
      );
      try {
        await navigator.clipboard.writeText(result.path);
      } catch {
        // Clipboard may be unavailable; playback on the host still succeeded.
      }
      toast.success(`Playing ${entry.title.name} in your player`);
    } catch (error) {
      const message =
        error instanceof ApiError
          ? error.detail
          : error instanceof Error
            ? error.message
            : "Could not play this episode.";
      setOpenError(message);
      toast.error(message);
    } finally {
      setOpening(false);
    }
  };

  return { opening, openError, handleOpen };
}

/** Latest queued/active/paused job for an entry's episode (live-jobs SSE),
 * plus pause/resume handlers with toasts for billboard + banner rows. */
function useEpisodeDownloadJob(entry: ContinueWatchingOut) {
  const { byEpisodeId } = useLiveJobs();
  const pauseJob = usePauseJob();
  const resumeJob = useResumeJob();
  const toast = useToast();
  const job = byEpisodeId.get(entry.episode.id) ?? null;
  const dlJob =
    job &&
    (job.status === "active" || job.status === "queued" || job.status === "paused")
      ? job
      : null;

  const handleControlError = (error: Error) =>
    toast.error(
      error instanceof ApiError
        ? error.detail
        : error.message || "Download action failed.",
    );

  const handlePause = () => {
    if (!dlJob) return;
    pauseJob.mutate(dlJob.id, {
      onSuccess: () => toast.success(`Paused download of ${entry.title.name}`),
      onError: handleControlError,
    });
  };

  const handleResume = () => {
    if (!dlJob) return;
    resumeJob.mutate(dlJob.id, {
      onSuccess: () => toast.success(`Resumed download of ${entry.title.name}`),
      onError: handleControlError,
    });
  };

  return { dlJob, pauseJob, resumeJob, handlePause, handleResume };
}

function downloadPercent(job: DownloadJobOut): number | null {
  if (job.total_bytes == null || job.total_bytes <= 0) return null;
  return Math.min(100, Math.round((job.bytes_downloaded / job.total_bytes) * 100));
}

/** Status line for a queued/active/paused job on billboard + banner rows. */
function downloadStatusLine(job: DownloadJobOut): string {
  if (job.status === "queued") return "Queued for download";
  const pct = downloadPercent(job);
  if (job.status === "paused") {
    return pct != null ? `Paused · ${pct}%` : "Paused";
  }
  const parts = [
    pct != null ? `Downloading · ${pct}%` : "Downloading",
    job.download_speed_bps > 0 ? formatSpeed(job.download_speed_bps) : null,
  ].filter(Boolean);
  return parts.join(" · ");
}

function billboardHref(entry: ContinueWatchingOut): string {
  const ep = entry.episode;
  const params = new URLSearchParams();
  if (ep.season_number != null) params.set("season", String(ep.season_number));
  params.set("episode", String(ep.id));
  return `/title/${entry.title.id}?${params.toString()}`;
}

function ContinueWatchingBillboard({ entry }: { entry: ContinueWatchingOut }) {
  const ep = entry.episode;
  const code = episodeCode(ep);
  const href = billboardHref(entry);
  const hasProgress = ep.progress_seconds > 0;
  const isDownloaded = ep.status === "downloaded";
  const statusLine = hasProgress
    ? `Resume at ${formatResumeAt(ep.progress_seconds)}`
    : isDownloaded
      ? "Downloaded — ready to play"
      : "Up next";
  const episodeLine = code
    ? `${code} · ${episodeDisplayName(ep)}`
    : episodeDisplayName(ep);
  const cover = backdropUrl(entry.title);
  // Additive Task 2 payload fields; absent on the pre-integration server.
  const fraction = entry.progress_fraction ?? null;
  const clampedFraction =
    fraction != null && Number.isFinite(fraction)
      ? Math.max(0, Math.min(1, fraction))
      : null;

  const { opening, openError, handleOpen } = useOpenEpisode(entry);
  const { dlJob, pauseJob, resumeJob, handlePause, handleResume } =
    useEpisodeDownloadJob(entry);
  const dlPct = dlJob ? downloadPercent(dlJob) : null;
  const dlStatus = dlJob ? downloadStatusLine(dlJob) : null;

  return (
    <div className="group relative overflow-hidden rounded-xl border border-border bg-surface">
      {cover ? (
        <>
          <img
            src={cover}
            alt=""
            className="absolute inset-0 h-full w-full object-cover"
          />
          <div className="absolute inset-0 bg-black/55" aria-hidden="true" />
        </>
      ) : null}
      <Link
        to={href}
        aria-label={`View ${entry.title.name}`}
        className="absolute inset-0 z-10 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
      />
      <div className="pointer-events-none relative z-20 flex items-center gap-5 p-5 sm:p-6">
        <div className="hidden w-28 shrink-0 overflow-hidden rounded-md sm:block lg:w-32">
          <div className="aspect-[2/3] w-full">
            <PosterArtwork title={entry.title} className="h-full w-full" />
          </div>
        </div>
        <div className="min-w-0 flex-1 space-y-2">
          <p className="truncate text-3xl font-bold tracking-tight text-text transition-colors group-hover:text-accent sm:text-5xl">
            {entry.title.name}
          </p>
          <p className="truncate text-sm text-text/90" title={episodeLine}>
            {episodeLine}
          </p>
          {dlJob ? (
            <p className="truncate text-xs text-text/80">{dlStatus}</p>
          ) : clampedFraction == null ? (
            <p className="truncate text-xs text-text/80">{statusLine}</p>
          ) : null}
          {dlJob ? (
            <div
              role="progressbar"
              aria-label={`Download progress for ${entry.title.name}`}
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={dlPct ?? undefined}
              aria-valuetext={
                dlPct != null ? `${dlPct}% downloaded` : "Download in progress"
              }
              className="h-1.5 w-full max-w-md overflow-hidden rounded-full bg-surface2"
            >
              <div
                className={
                  dlPct != null
                    ? "h-full rounded-full bg-accent"
                    : dlJob.status === "paused"
                      ? "h-full w-full rounded-full bg-accent/40"
                      : "h-full w-full animate-pulse rounded-full bg-accent opacity-60 motion-reduce:animate-none"
                }
                style={dlPct != null ? { width: `${dlPct}%` } : undefined}
              />
            </div>
          ) : clampedFraction != null ? (
            <div
              role="progressbar"
              aria-label={`Watched progress for ${entry.title.name}`}
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={Math.round(clampedFraction * 100)}
              aria-valuetext={`${Math.round(clampedFraction * 100)}% watched`}
              className="h-1.5 w-full max-w-md overflow-hidden rounded-full bg-surface2"
            >
              <div
                className="h-full rounded-full bg-accent"
                style={{ width: `${clampedFraction * 100}%` }}
              />
            </div>
          ) : null}
          {openError ? (
            <p role="alert" className="truncate text-xs text-danger" title={openError}>
              {openError}
            </p>
          ) : null}
          <div className="pointer-events-auto flex flex-wrap gap-2 pt-1">
            {dlJob?.status === "paused" ? (
              <>
                <Button variant="primary" to={href} className="shrink-0 whitespace-nowrap">
                  View title
                </Button>
                <Button
                  variant="secondary"
                  loading={resumeJob.isPending}
                  icon={<Play aria-hidden="true" className="size-4 shrink-0" />}
                  onClick={handleResume}
                  aria-label={`Resume download of ${entry.title.name}`}
                  className="shrink-0 whitespace-nowrap"
                >
                  Resume
                </Button>
              </>
            ) : dlJob ? (
              <>
                <Button variant="primary" to={href} className="shrink-0 whitespace-nowrap">
                  View title
                </Button>
                <Button
                  variant="secondary"
                  loading={pauseJob.isPending}
                  icon={<Pause aria-hidden="true" className="size-4 shrink-0" />}
                  onClick={handlePause}
                  aria-label={`Pause download of ${entry.title.name}`}
                  className="shrink-0 whitespace-nowrap"
                >
                  Pause
                </Button>
              </>
            ) : isDownloaded ? (
              <Button
                variant="primary"
                loading={opening}
                icon={
                  <Play
                    aria-hidden="true"
                    className="size-4 shrink-0 fill-current"
                  />
                }
                onClick={() => void handleOpen()}
                aria-label={`Play ${episodeLine} in your player`}
                className="shrink-0 whitespace-nowrap"
              >
                {opening ? "Starting…" : "Play"}
              </Button>
            ) : (
              <Button variant="primary" to={href} className="shrink-0 whitespace-nowrap">
                View title
              </Button>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}

function ContinueWatchingBanner({ entry }: { entry: ContinueWatchingOut }) {
  const ep = entry.episode;
  const code = episodeCode(ep);
  const params = new URLSearchParams();
  if (ep.season_number != null) params.set("season", String(ep.season_number));
  params.set("episode", String(ep.id));
  const href = `/title/${entry.title.id}?${params.toString()}`;
  const hasProgress = ep.progress_seconds > 0;
  const isDownloaded = ep.status === "downloaded";
  const statusLine = hasProgress
    ? `Resume at ${formatResumeAt(ep.progress_seconds)}`
    : isDownloaded
      ? "Downloaded — ready to play"
      : "Up next";
  const episodeLine = code
    ? `${code} · ${episodeDisplayName(ep)}`
    : episodeDisplayName(ep);

  const { opening, openError, handleOpen } = useOpenEpisode(entry);
  const { dlJob, pauseJob, resumeJob, handlePause, handleResume } =
    useEpisodeDownloadJob(entry);
  const dlPct = dlJob ? downloadPercent(dlJob) : null;
  const dlStatus = dlJob ? downloadStatusLine(dlJob) : null;

  return (
    <li className="group flex items-center gap-4 rounded-lg border border-border bg-surface p-3 transition-[border-color,background-color,transform] duration-200 ease-out hover:-translate-y-0.5 hover:border-accent/60 hover:bg-surface2 motion-reduce:transition-none motion-reduce:hover:translate-y-0">
      <Link
        to={href}
        aria-label={`View ${entry.title.name}`}
        className="shrink-0 rounded-md focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
      >
        <div className="aspect-[2/3] h-28 overflow-hidden rounded-md">
          <PosterArtwork
            title={entry.title}
            className="h-full w-full transition-transform duration-200 ease-out group-hover:scale-[1.03] motion-reduce:transition-none motion-reduce:group-hover:scale-100"
          />
        </div>
      </Link>
      <div className="min-w-0 flex-1 space-y-1">
        <p className="truncate text-sm font-medium text-text">
          <Link
            to={href}
            className="hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            {entry.title.name}
          </Link>
        </p>
        <p className="truncate text-xs text-muted" title={episodeLine}>
          {episodeLine}
        </p>
        <p className="truncate text-xs text-muted">{dlJob ? dlStatus : statusLine}</p>
        {dlJob ? (
          <div
            role="progressbar"
            aria-label={`Download progress for ${entry.title.name}`}
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={dlPct ?? undefined}
            aria-valuetext={
              dlPct != null ? `${dlPct}% downloaded` : "Download in progress"
            }
            className="h-1 w-full overflow-hidden rounded-full bg-surface2"
          >
            <div
              className={
                dlPct != null
                  ? "h-full rounded-full bg-accent"
                  : dlJob.status === "paused"
                    ? "h-full w-full rounded-full bg-accent/40"
                    : "h-full w-full animate-pulse rounded-full bg-accent opacity-60 motion-reduce:animate-none"
              }
              style={dlPct != null ? { width: `${dlPct}%` } : undefined}
            />
          </div>
        ) : null}
        {openError ? (
          <p role="alert" className="truncate text-xs text-danger" title={openError}>
            {openError}
          </p>
        ) : null}
      </div>
      <div className="flex shrink-0 items-center gap-2">
        {dlJob?.status === "paused" ? (
          <Button
            variant="secondary"
            size="sm"
            loading={resumeJob.isPending}
            icon={<Play aria-hidden="true" className="size-4 shrink-0" />}
            onClick={handleResume}
            aria-label={`Resume download of ${entry.title.name}`}
            className="shrink-0 whitespace-nowrap"
          >
            Resume
          </Button>
        ) : dlJob ? (
          <Button
            variant="secondary"
            size="sm"
            loading={pauseJob.isPending}
            icon={<Pause aria-hidden="true" className="size-4 shrink-0" />}
            onClick={handlePause}
            aria-label={`Pause download of ${entry.title.name}`}
            className="shrink-0 whitespace-nowrap"
          >
            Pause
          </Button>
        ) : null}
        {isDownloaded ? (
          <Button
            variant="primary"
            loading={opening}
            icon={
              <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
            }
            onClick={() => void handleOpen()}
            aria-label={`Play ${episodeLine} in your player`}
            className="shrink-0 whitespace-nowrap"
          >
            {opening ? "Starting…" : "Play"}
          </Button>
        ) : (
          <Button variant="secondary" to={href} className="shrink-0 whitespace-nowrap">
            View title
          </Button>
        )}
      </div>
    </li>
  );
}

export function HomePage() {
  const home = useHome();
  const stats = useLibraryStats();
  const [query, setQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [kindFilter, setKindFilter] = useState<KindFilter>("all");
  const [libraryFilter, setLibraryFilter] = useState<TitleFilter>("all");
  const [sort, setSort] = useState<TitleSort>("recent");

  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedQuery(query.trim()), 300);
    return () => window.clearTimeout(timer);
  }, [query]);

  const titles = useTitles({
    kind: kindFilter === "all" ? undefined : kindFilter,
    q: debouncedQuery || undefined,
    filter: libraryFilter,
    sort,
  });

  const libraryEmpty =
    !titles.isPending &&
    !titles.isError &&
    (titles.data?.length ?? 0) === 0;
  const libraryUnfiltered =
    kindFilter === "all" && debouncedQuery === "" && libraryFilter === "all";
  const showLibraryEmptyState =
    libraryEmpty &&
    libraryUnfiltered &&
    (home.data?.continue_watching.length ?? 0) === 0;

  if (home.isPending) {
    return (
      <section aria-busy="true" aria-label="Loading home" className="space-y-10">
        <div className="space-y-3">
          <Skeleton className="h-6 w-48" />
          <Skeleton className="h-32 w-full" />
        </div>
        <div className="space-y-3">
          <Skeleton className="h-6 w-40" />
          <PosterGridSkeleton />
        </div>
      </section>
    );
  }

  if (home.isError) {
    return (
      <ErrorState
        message={home.error.message || "Could not load your library."}
        onRetry={() => void home.refetch()}
      />
    );
  }

  const homeData = home.data;

  return (
    <section className="space-y-10">
      {homeData && homeData.continue_watching.length > 0 ? (
        <div className="space-y-4">
          <h1 className="text-lg font-semibold text-text">Continue watching</h1>
          <ContinueWatchingBillboard entry={homeData.continue_watching[0]} />
          {homeData.continue_watching.length > 1 ? (
            <ul className="space-y-3">
              {homeData.continue_watching.slice(1).map((entry) => (
                <ContinueWatchingBanner key={entry.episode.id} entry={entry} />
              ))}
            </ul>
          ) : null}
        </div>
      ) : null}

      <div className="space-y-4">
        <h2 className="text-lg font-semibold text-text">Library</h2>

        {stats.data ? (
          <div className="space-y-1.5">
            <p className="text-xs text-muted">
              {stats.data.title_count}{" "}
              {stats.data.title_count === 1 ? "title" : "titles"} ·{" "}
              {formatBytes(stats.data.library_bytes)} in library ·{" "}
              {formatBytes(stats.data.free_bytes)} free
            </p>
            <div
              aria-hidden="true"
              className="h-1.5 w-full max-w-xs overflow-hidden rounded-full bg-surface2"
            >
              <div
                className="h-full rounded-full bg-accent"
                style={{
                  width: `${(() => {
                    const denom =
                      stats.data.total_bytes -
                      stats.data.free_bytes +
                      stats.data.library_bytes;
                    return denom > 0
                      ? Math.min(
                          100,
                          (stats.data.library_bytes / denom) * 100,
                        )
                      : 0;
                  })()}%`,
                }}
              />
            </div>
          </div>
        ) : null}

        <div className="flex flex-wrap items-center gap-3">
          <div className="relative min-w-0 flex-1 basis-full sm:basis-64">
            <Search
              aria-hidden="true"
              className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted"
            />
            <input
              type="search"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder="Search titles..."
              aria-label="Search titles"
              className="min-h-11 w-full rounded-md border border-border bg-surface py-2 pr-3 pl-9 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
            />
          </div>

          <SegmentedControl
            options={LIBRARY_FILTER_OPTIONS}
            value={libraryFilter}
            onChange={(value) => setLibraryFilter(value)}
            ariaLabel="Filter library"
            className="shrink-0"
          />

          <label className="inline-flex shrink-0 items-center gap-2 text-xs text-muted">
            Sort
            <select
              value={sort}
              onChange={(event) => setSort(event.target.value as TitleSort)}
              aria-label="Sort library"
              className="min-h-11 rounded-md border border-border bg-surface px-2 py-2 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent"
            >
              {SORT_OPTIONS.map((option) => (
                <option key={option.value} value={option.value}>
                  {option.label}
                </option>
              ))}
            </select>
          </label>

          <SegmentedControl
            options={KIND_OPTIONS}
            value={kindFilter}
            onChange={(value) => setKindFilter(value)}
            ariaLabel="Filter by kind"
            className="ml-auto shrink-0"
          />
        </div>

        {titles.isPending ? (
          <PosterGridSkeleton />
        ) : titles.isError ? (
          <ErrorState
            message={titles.error.message || "Could not load your library."}
            onRetry={() => void titles.refetch()}
          />
        ) : showLibraryEmptyState ? (
          <EmptyState
            title="No titles yet"
            message="Add a title by URL to start building your library."
            action={
              <Button
                variant="primary"
                to="/add"
                icon={<Plus aria-hidden="true" className="size-4 shrink-0" />}
              >
                Add a title
              </Button>
            }
          />
        ) : libraryEmpty ? (
          <EmptyState
            title="No titles match"
            message="Try a different search or filter."
          />
        ) : (
          <div className="grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-5">
            {(titles.data ?? []).map((title) => (
              <PosterCard key={title.id} title={title} />
            ))}
          </div>
        )}
      </div>
    </section>
  );
}
