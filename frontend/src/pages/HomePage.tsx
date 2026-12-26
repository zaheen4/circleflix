import { Check, Pause, Play, Plus, Search, SlidersHorizontal, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { motion } from "motion/react";
import { Link, useSearchParams } from "react-router-dom";

import {
  ApiError,
  apiErrorDetail,
  type ContinueWatchingOut,
  type DownloadJobOut,
  type TitleKind,
  type TitleOut,
} from "../api/client";
import {
  playSuccessMessage,
  resumeSuccessMessage,
  useHome,
  useLibraryStats,
  usePauseJob,
  usePlayEpisode,
  useExternalPlayerLabel,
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
import { ProgressBar } from "../components/ProgressBar";
import { RollingNumber } from "../components/RollingNumber";
import { SegmentedControl } from "../components/SegmentedControl";
import { RadixSelect } from "../components/select";
import { DialogShell } from "../components/dialog";
import { Skeleton } from "../components/Skeleton";
import { useToast } from "../components/Toast";
import {
  backdropUrl,
  episodeCode,
  episodeCleanName,
  episodeDisplayName,
  formatBytes,
  formatResumeAt,
  formatSpeed,
  posterUrl,
  titlePath,
} from "../lib/format";
import { SPRING } from "../lib/motion";
import { useSpatialGrid } from "../lib/useSpatialGrid";

type KindFilter = "all" | TitleKind;

// Library view state lives in the URL (?q=&kind=&filter=&sort=) so Back /
// Forward / refresh / copied links reproduce the same filtered grid.
// Defaults are omitted from the URL; invalid values fall back to defaults.
function kindFromParam(value: string | null): KindFilter {
  return value === "tv" || value === "movie" ? value : "all";
}

function libraryFilterFromParam(value: string | null): TitleFilter {
  return value === "unwatched" || value === "downloaded" ? value : "all";
}

function sortFromParam(value: string | null): TitleSort {
  return value === "az" ||
    value === "year_desc" ||
    value === "year_asc" ||
    value === "rating_desc"
    ? value
    : "recent";
}

const LIBRARY_FILTER_OPTIONS: Array<{ value: TitleFilter; label: string }> = [
  { value: "all", label: "All" },
  { value: "unwatched", label: "Unwatched" },
  { value: "downloaded", label: "On disk" },
];

const SORT_OPTIONS: Array<{ value: TitleSort; label: string }> = [
  { value: "recent", label: "Recent" },
  { value: "rating_desc", label: "Top rated" },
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
      className="grid gap-4 [grid-template-columns:repeat(auto-fill,minmax(10rem,1fr))]"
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

function DiscoveryRow({
  heading,
  titles,
}: {
  heading: string;
  titles: TitleOut[];
}) {
  const rail = useSpatialGrid<HTMLDivElement>();
  if (titles.length === 0) return null;
  return (
    <section aria-label={heading} className="space-y-3">
      <h2 className="text-lg font-semibold text-text">{heading}</h2>
      <div
        ref={rail.ref}
        role="group"
        aria-label={heading}
        onKeyDown={rail.onKeyDown}
        onFocus={rail.onFocus}
        className="flex gap-4 overflow-x-auto snap-x px-1 pt-1 pb-2"
      >
        {titles.map((title) => (
          <PosterCard
            key={title.id}
            title={title}
            className="w-32 shrink-0 snap-start sm:w-36"
          />
        ))}
      </div>
    </section>
  );
}

/** Shared tracked-playback flow for the billboard and banner rows:
 * pending state, inline error, and toasts (existing behaviour, with the
 * by-mode success message for the /play handoff). */
function usePlayEntry(entry: ContinueWatchingOut) {
  const ep = entry.episode;
  const playEpisode = usePlayEpisode();
  const [playError, setPlayError] = useState<string | null>(null);
  const toast = useToast();

  const handlePlay = () => {
    setPlayError(null);
    playEpisode.mutate(ep.id, {
      onSuccess: (result) => toast.success(playSuccessMessage(result)),
      onError: (error) => {
        const message =
          error instanceof ApiError
            ? error.detail
            : error.message ||
                  (entry.title.kind === "movie"
                    ? "Could not play this movie."
                    : "Could not play this episode.");
        setPlayError(message);
        toast.error(message);
      },
    });
  };

  return { playing: playEpisode.isPending, playError, handlePlay };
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
      onSuccess: (result) =>
        toast.success(resumeSuccessMessage(result, entry.title.name)),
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
  return `${titlePath(entry.title)}?${params.toString()}`;
}

function ContinueWatchingBillboard({
  entry,
  className = "",
}: {
  entry: ContinueWatchingOut;
  className?: string;
}) {
  const ep = entry.episode;
  const code = episodeCode(ep);
  const href = billboardHref(entry);
  const hasProgress = ep.progress_seconds > 0;
  const isDownloaded = ep.status === "downloaded";
  const statusLine = hasProgress
    ? `Resume at ${formatResumeAt(ep.progress_seconds)}`
    : isDownloaded
      ? "Downloaded"
      : "Not downloaded";
  const cleanName = episodeCleanName(ep);
  const episodeLine = cleanName
    ? code
      ? `${code} · ${cleanName}`
      : cleanName
    : (code ?? episodeDisplayName(ep));
  const cover = backdropUrl(entry.title);
  // Backdrop presence only changes the card's ground (crisp cover
  // vs blurred poster fill); the layout below is identical for
  // every slide so the carousel does not jump between entries.
  const poster = posterUrl(entry.title);
  // Additive payload fields; absent on older servers.
  const fraction = entry.progress_fraction ?? null;
  const clampedFraction =
    fraction != null && Number.isFinite(fraction)
      ? Math.max(0, Math.min(1, fraction))
      : null;

  const { playing, playError, handlePlay } = usePlayEntry(entry);
  const externalPlayerLabel = useExternalPlayerLabel();
  const { dlJob, pauseJob, resumeJob, handlePause, handleResume } =
    useEpisodeDownloadJob(entry);
  const dlPct = dlJob ? downloadPercent(dlJob) : null;
  const dlStatus = dlJob ? downloadStatusLine(dlJob) : null;

  return (
    <div
      className={`group relative min-h-[16rem] overflow-hidden rounded-lg border border-border bg-surface sm:min-h-[15rem] ${className}`}
    >
      {cover ? (
        <img
          src={cover}
          alt=""
          className="absolute inset-0 h-full w-full object-cover"
        />
      ) : null}
      {cover ? (
        <>
          <div className="absolute inset-0" style={{ background: "var(--scrim-wash)" }} aria-hidden="true" />
          <div className="absolute inset-0" style={{ backgroundImage: "var(--scrim-hero)" }} aria-hidden="true" />
          <div className="absolute inset-0" style={{ backgroundImage: "var(--scrim-left)" }} aria-hidden="true" />
        </>
      ) : poster ? (
        // No backdrop: the poster itself, blurred and darkened, fills
        // the card instead of leaving a blank right field.
        <>
          <img
            src={poster}
            alt=""
            aria-hidden="true"
            className="absolute inset-0 h-full w-full scale-110 object-cover opacity-35 blur-xl"
          />
          <div className="absolute inset-0 bg-gradient-to-r from-bg/70 via-bg/45 to-bg/25" aria-hidden="true" />
        </>
      ) : null}
      <Link
        to={href}
        aria-label={`View ${entry.title.name}`}
        className="absolute inset-0 z-10 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent-text"
      />
      <div className="pointer-events-none relative z-20 flex min-h-[16rem] items-stretch gap-5 p-5 sm:min-h-[15rem] sm:p-6">
        {poster || !cover ? (
          <div className="w-20 shrink-0 self-center overflow-hidden rounded-poster sm:w-28 lg:w-32">
            <div className="aspect-[2/3] w-full">
              <PosterArtwork title={entry.title} className="h-full w-full" />
            </div>
          </div>
        ) : null}
        {/* Title pinned at the top, actions pinned at the bottom by
            the spacer: both stay at the same Y on every slide, and
            content variance is absorbed between progress and
            actions instead of above the title. */}
        <div className="flex min-w-0 flex-1 flex-col space-y-2">
          <h2
            className="cf-display line-clamp-2 text-[length:var(--text-display)] leading-[var(--text-display--line-height)] font-semibold tracking-[var(--text-display--letter-spacing)] text-text transition-colors group-hover:text-accent-text"
            title={entry.title.name}
          >
            {entry.title.name}
          </h2>
          {episodeLine && episodeLine !== code ? (
            <p className="truncate text-sm text-text/90" title={episodeLine}>
              {episodeLine}
            </p>
          ) : null}
          {/* Spacer sits above the resume/progress cluster so those
              lines group tightly with the actions at the bottom. */}
          <div aria-hidden="true" className="flex-1" />
          {dlJob ? (
            <p className="truncate text-xs text-text/80">{dlStatus}</p>
          ) : clampedFraction == null || clampedFraction === 0 ? (
            <p className="truncate text-xs text-text/80">{statusLine}</p>
          ) : (
            <p className="cf-numeric truncate text-xs text-text/80">
              Resume at {formatResumeAt(ep.progress_seconds)} ·{" "}
              {Math.round(clampedFraction * 100)}%
            </p>
          )}
          {dlJob ? (
            <ProgressBar
              percent={dlPct}
              tone="success"
              label={`Download progress for ${entry.title.name}`}
              className="h-1.5 w-full max-w-md"
            />
          ) : clampedFraction != null && clampedFraction > 0 ? (
            <ProgressBar
              percent={clampedFraction * 100}
              label={`Watched progress for ${entry.title.name}`}
              className="h-1.5 w-full max-w-md"
            />
          ) : null}
          {playError ? (
            <p role="alert" className="truncate text-xs text-danger" title={playError}>
              {playError}
            </p>
          ) : null}
          <div className="pointer-events-auto flex flex-wrap gap-2 pt-1">
            {dlJob?.status === "paused" ? (
              <>
                <Button variant="secondary" size="lg" to={href} className="shrink-0 whitespace-nowrap">
                  View title
                </Button>
                <Button
                  variant="primary"
                  size="lg"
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
                <Button variant="secondary" size="lg" to={href} className="shrink-0 whitespace-nowrap">
                  View title
                </Button>
                <Button
                  variant="primary"
                  size="lg"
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
                size="lg"
                loading={playing}
                icon={
                  <Play
                    aria-hidden="true"
                    className="size-4 shrink-0 fill-current"
                  />
                }
                onClick={handlePlay}
                aria-label={`Play in ${externalPlayerLabel} — ${episodeLine}`}
                className="shrink-0 whitespace-nowrap"
              >
                {playing ? "Starting…" : `Play in ${externalPlayerLabel}`}
              </Button>
            ) : (
              <Button variant="primary" size="lg" to={href} className="shrink-0 whitespace-nowrap">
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
  const href = `${titlePath(entry.title)}?${params.toString()}`;
  const hasProgress = ep.progress_seconds > 0;
  const isDownloaded = ep.status === "downloaded";
  const statusLine = hasProgress
    ? `Resume at ${formatResumeAt(ep.progress_seconds)}`
    : isDownloaded
      ? "Downloaded"
      : "Not downloaded";
  const cleanName = episodeCleanName(ep);
  const episodeLine = cleanName
    ? code
      ? `${code} · ${cleanName}`
      : cleanName
    : (code ?? episodeDisplayName(ep));

  const { playing, playError, handlePlay } = usePlayEntry(entry);
  const externalPlayerLabel = useExternalPlayerLabel();
  const { dlJob, pauseJob, resumeJob, handlePause, handleResume } =
    useEpisodeDownloadJob(entry);
  const dlPct = dlJob ? downloadPercent(dlJob) : null;
  const dlStatus = dlJob ? downloadStatusLine(dlJob) : null;
  // Watch progress only when there is some to show (billboard parity):
  // a 0% track would just be an empty line under "Not downloaded" rows.
  const rawFraction = entry.progress_fraction ?? null;
  const watchFraction =
    rawFraction != null && Number.isFinite(rawFraction)
      ? Math.max(0, Math.min(1, rawFraction))
      : null;

  return (
    <li className="group flex items-center gap-4 rounded-lg border border-border bg-surface p-3 transition-[border-color,background-color,transform] duration-[var(--dur-enter)] ease-[var(--ease-expo-out)] hover:-translate-y-0.5 hover:border-accent-text/60 hover:bg-surface2 motion-reduce:transition-none motion-reduce:hover:translate-y-0">
      <Link
        to={href}
        aria-label={`View ${entry.title.name}`}
        className="shrink-0 rounded-md focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
      >
        <div className="aspect-[2/3] h-28 overflow-hidden rounded-md">
          <PosterArtwork
            title={entry.title}
            className="h-full w-full transition-transform duration-[var(--dur-enter)] ease-[var(--ease-expo-out)] group-hover:scale-[1.03] motion-reduce:transition-none motion-reduce:group-hover:scale-100"
          />
        </div>
      </Link>
      <div className="min-w-0 flex-1 space-y-1">
        <p className="truncate text-sm font-medium text-text">
          <Link
            to={href}
            className="hover:text-accent-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
          >
            {entry.title.name}
          </Link>
        </p>
        <p className="truncate text-xs text-muted" title={episodeLine}>
          {episodeLine}
        </p>
        <p className="truncate text-xs text-muted">{dlJob ? dlStatus : statusLine}</p>
        {dlJob ? (
          <ProgressBar
            percent={dlPct}
            tone="success"
            label={`Download progress for ${entry.title.name}`}
            className="h-1"
          />
        ) : watchFraction != null && watchFraction > 0 ? (
          <ProgressBar
            percent={watchFraction * 100}
            label={`Watched progress for ${entry.title.name}`}
            className="h-1"
          />
        ) : null}
        {playError ? (
          <p role="alert" className="truncate text-xs text-danger" title={playError}>
            {playError}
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
            loading={playing}
            icon={
              <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
            }
            onClick={handlePlay}
            aria-label={`Play in ${externalPlayerLabel} — ${episodeLine}`}
            className="shrink-0 whitespace-nowrap"
          >
            {playing ? "Starting…" : `Play in ${externalPlayerLabel}`}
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
  const [searchParams, setSearchParams] = useSearchParams();
  const [query, setQuery] = useState(() => searchParams.get("q") ?? "");
  const [debouncedQuery, setDebouncedQuery] = useState(
    () => (searchParams.get("q") ?? "").trim(),
  );
  const [kindFilter, setKindFilter] = useState<KindFilter>(() =>
    kindFromParam(searchParams.get("kind")),
  );
  const [libraryFilter, setLibraryFilter] = useState<TitleFilter>(() =>
    libraryFilterFromParam(searchParams.get("filter")),
  );
  const [sort, setSort] = useState<TitleSort>(() =>
    sortFromParam(searchParams.get("sort")),
  );

  // Continue Watching highlights (first three entries): manual dot
  // selection only. No auto-advance — nothing moves unprompted at idle
  // (design spec §4 idle invariant); the entry changes when the user
  // picks a dot, and the hero settles with a fade/rise on switch.
  const rotatingEntries = (home.data?.continue_watching ?? []).slice(0, 3);
  const rotatingIdsKey = rotatingEntries.map((entry) => entry.episode.id).join(",");
  const [activeIndex, setActiveIndex] = useState(0);
  const [filtersOpen, setFiltersOpen] = useState(false);
  // Deliberately NO useDialogHistoryGuard here: the tray writes URL
  // params while open, and the guard's closing navigate(-1) would pop
  // back to the pre-tray entry and silently discard the selections.
  // Back simply reverts the params like any other URL-state change.
  // Reset only when the entry set actually changes: Activity
  // recreates effects on reveal, and an unconditional reset
  // would silently drop the user's carousel selection on
  // every return to Home.
  const rotatingKeyRef = useRef(rotatingIdsKey);
  useEffect(() => {
    if (rotatingKeyRef.current !== rotatingIdsKey) {
      rotatingKeyRef.current = rotatingIdsKey;
      setActiveIndex(0);
    }
  }, [rotatingIdsKey]);

  // Mirror view state into the URL with replace-mode writes (never one
  // history entry per keystroke or filter click). Defaults delete the
  // param so the bare "/" URL stays clean.
  const writeParams = (patch: Record<string, string | null>) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        for (const [key, value] of Object.entries(patch)) {
          if (value == null) next.delete(key);
          else next.set(key, value);
        }
        return next;
      },
      { replace: true, preventScrollReset: true },
    );
  };

  const updateKindFilter = (value: KindFilter) => {
    setKindFilter(value);
    writeParams({ kind: value === "all" ? null : value });
  };

  const updateLibraryFilter = (value: TitleFilter) => {
    setLibraryFilter(value);
    writeParams({ filter: value === "all" ? null : value });
  };

  const updateSort = (value: TitleSort) => {
    setSort(value);
    writeParams({ sort: value === "recent" ? null : value });
  };

  const qParam = searchParams.get("q") ?? "";
  useEffect(() => {
    const trimmed = query.trim();
    const timer = window.setTimeout(() => {
      setDebouncedQuery(trimmed);
      // Skip the write entirely when the URL already carries this value
      // (e.g. seeding from a Back/Forward entry on mount): even a
      // same-URL replace would churn the entry key and disturb scroll
      // restoration.
      if (qParam === trimmed) return;
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          if (trimmed === "") next.delete("q");
          else next.set("q", trimmed);
          return next;
        },
        { replace: true, preventScrollReset: true },
      );
    }, 300);
    return () => window.clearTimeout(timer);
  }, [query, qParam, setSearchParams]);

  // External URL changes (sidebar smart-view clicks, Back/Forward, deep
  // links) must re-derive view state from the params — the state above is
  // only seeded from the URL once at mount. Internal writes set the same
  // values back, so the functional updates bail out without a loop; the
  // query sync preserves in-progress typing (trailing spaces) when the
  // URL merely mirrors the current trimmed query.
  useEffect(() => {
    setKindFilter((prev) => {
      const next = kindFromParam(searchParams.get("kind"));
      return next === prev ? prev : next;
    });
    setLibraryFilter((prev) => {
      const next = libraryFilterFromParam(searchParams.get("filter"));
      return next === prev ? prev : next;
    });
    setSort((prev) => {
      const next = sortFromParam(searchParams.get("sort"));
      return next === prev ? prev : next;
    });
  }, [searchParams]);

  useEffect(() => {
    const next = qParam.trim();
    setQuery((prev) => (prev.trim() === next ? prev : qParam));
    setDebouncedQuery((prev) => (prev === next ? prev : next));
  }, [qParam]);

  const titles = useTitles({
    kind: kindFilter === "all" ? undefined : kindFilter,
    q: debouncedQuery || undefined,
    filter: libraryFilter,
    sort,
  });
  // Unfiltered library for discovery rows (independent of the Library
  // search/filter/sort state above).
  const allTitles = useTitles();

  const libraryGrid = useSpatialGrid<HTMLDivElement>();

  const recentlyWatched = useMemo(() => {
    const library = allTitles.data ?? [];
    // Titles already surfaced by Continue Watching are not repeated
    // here; the row is capped so it stays a shortcut, not a second
    // copy of the Library grid.
    const continueWatchingIDs = new Set(
      (home.data?.continue_watching ?? []).map((entry) => entry.title.id),
    );
    // Absent aggregates (pre-integration server) read as null, which
    // makes the row omit itself rather than render empty.
    return library
      .filter((title) => {
        if (continueWatchingIDs.has(title.id)) return false;
        if (!title.last_watched_at) return false;
        return Number.isFinite(Date.parse(title.last_watched_at));
      })
      .sort((a, b) => {
        const delta =
          Date.parse(b.last_watched_at ?? "") -
          Date.parse(a.last_watched_at ?? "");
        return delta !== 0 ? delta : a.name.localeCompare(b.name);
      })
      .slice(0, 12);
  }, [allTitles.data, home.data]);

  // Truly-empty library (unfiltered total == 0): the control bar is dead
  // there, so it hides entirely. Unknown while allTitles is pending, so
  // controls stay until the data arrives; a filtered-empty view of a
  // non-empty library keeps them (they are the way out of the filter).
  const libraryTotallyEmpty =
    allTitles.data !== undefined && allTitles.data.length === 0;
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
          <div
            aria-hidden="true"
            className="flex gap-5 rounded-xl border border-border bg-surface p-5 sm:p-6"
          >
            <Skeleton className="hidden aspect-[2/3] w-28 shrink-0 sm:block lg:w-32" />
            <div className="min-w-0 flex-1 space-y-3">
              <Skeleton className="h-8 w-1/2 sm:h-10" />
              <Skeleton className="h-4 w-1/3" />
              <Skeleton className="h-4 w-1/4" />
              <Skeleton className="h-11 w-28" />
            </div>
          </div>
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
        detail={apiErrorDetail(home.error)}
        onRetry={() => void home.refetch()}
      />
    );
  }

  const homeData = home.data;
  const activeRotatingIndex =
    rotatingEntries.length > 0
      ? Math.min(activeIndex, rotatingEntries.length - 1)
      : 0;
  const activeEntry = rotatingEntries[activeRotatingIndex];
  // Suppress Recently watched when it would repeat the Library grid's exact
  // visible set (same cards, zero added info); it reappears whenever the
  // grid is filtered/sorted to a different set or the row is a strict subset.
  const recentlyDuplicatesGrid =
    titles.data !== undefined &&
    recentlyWatched.length === titles.data.length &&
    recentlyWatched.every((title) =>
      titles.data?.some((gridTitle) => gridTitle.id === title.id),
    );
  // Below ~4 titles the rail is a dead zone beside the grid that
  // already shows the same cards (critic H-M4) — suppress it.
  // Active-filter chips (Baymard pattern): every non-default
  // dimension is removable in place, on desktop and in the mobile tray row.
  const activeChips: Array<{ key: string; label: string; onRemove: () => void }> = [];
  if (libraryFilter !== "all") {
    activeChips.push({
      key: "show",
      label: LIBRARY_FILTER_OPTIONS.find((o) => o.value === libraryFilter)?.label ?? libraryFilter,
      onRemove: () => updateLibraryFilter("all"),
    });
  }
  if (kindFilter !== "all") {
    activeChips.push({
      key: "kind",
      label: KIND_OPTIONS.find((o) => o.value === kindFilter)?.label ?? kindFilter,
      onRemove: () => updateKindFilter("all"),
    });
  }
  if (sort !== "recent") {
    activeChips.push({
      key: "sort",
      label: SORT_OPTIONS.find((o) => o.value === sort)?.label ?? sort,
      onRemove: () => updateSort("recent"),
    });
  }

const isFiltered =
    libraryFilter !== "all" ||
    kindFilter !== "all" ||
    sort !== "recent" ||
    debouncedQuery.trim() !== "";
  const clearAllFilters = () => {
    setLibraryFilter("all");
    setKindFilter("all");
    setSort("recent");
    setQuery("");
    setDebouncedQuery("");
    writeParams({ filter: null, kind: null, sort: null, q: null });
  };

  const showRecentlyWatched =
    recentlyWatched.length >= 4 && !recentlyDuplicatesGrid;

  return (
    <section className="space-y-10">
      {homeData && homeData.continue_watching.length > 0 && activeEntry ? (
        <div className="space-y-4">
          <h1 className="text-lg font-semibold text-text">Continue watching</h1>
          <div>
            <ContinueWatchingBillboard
              key={activeEntry.episode.id}
              entry={activeEntry}
              className="cf-page-enter"
            />
          </div>
          {rotatingEntries.length > 1 ? (
            <div
              className="mt-3 flex items-center gap-1 overflow-x-auto"
              role="group"
              aria-label="Continue watching highlights"
            >
              {rotatingEntries.map((entry, i) => {
                const active = i === activeRotatingIndex;
                return (
                  <button
                    key={entry.episode.id}
                    type="button"
                    onClick={() => setActiveIndex(i)}
                    aria-label={`Show ${entry.title.name}`}
                    aria-current={active ? "true" : undefined}
                    className={`flex min-h-11 shrink-0 items-center gap-2 rounded-full px-3 text-sm outline-none transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text ${
                      active
                        ? "font-medium text-text"
                        : "text-muted hover:bg-surface2 hover:text-text"
                    }`}
                  >
                    <span
                      aria-hidden="true"
                      className={`size-2 shrink-0 rounded-full ${
                        active ? "bg-accent" : "bg-muted"
                      }`}
                    />
                    <span className="max-w-44 truncate">{entry.title.name}</span>
                  </button>
                );
              })}
            </div>
          ) : null}
          {homeData.continue_watching.length > 3 ? (
            <ul className="space-y-3">
              {homeData.continue_watching.slice(3).map((entry) => (
                <ContinueWatchingBanner key={entry.episode.id} entry={entry} />
              ))}
            </ul>
          ) : null}
        </div>
      ) : null}

      {showRecentlyWatched ? (
        <DiscoveryRow heading="Recently watched" titles={recentlyWatched} />
      ) : null}

      <div className="@container space-y-4">
        <h2 className="text-lg font-semibold text-text">Library</h2>

        {stats.data ? (
          <div className="flex min-h-11 flex-wrap items-center gap-x-3 gap-y-1">
            <p className="cf-numeric flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted">
              <span>
                {isFiltered ? (
                  <>
                    <RollingNumber
                      value={titles.data?.length ?? 0}
                      format={(n) => String(Math.round(n))}
                    />{" "}
                    of {stats.data.title_count}{" "}
                    {stats.data.title_count === 1 ? "title" : "titles"}
                  </>
                ) : (
                  <>
                    <RollingNumber
                      value={stats.data.title_count}
                      format={(n) => String(Math.round(n))}
                    />{" "}
                    {stats.data.title_count === 1 ? "title" : "titles"}
                  </>
                )}
              </span>
              <span>
                <RollingNumber
                  value={stats.data.library_bytes}
                  format={(n) => formatBytes(Math.round(n))}
                />{" "}
                in library
              </span>
              <span>
                <RollingNumber
                  value={stats.data.free_bytes}
                  format={(n) => formatBytes(Math.round(n))}
                />{" "}
                free
              </span>
            </p>
            {isFiltered ? (
              <button
                type="button"
                onClick={clearAllFilters}
                className="inline-flex min-h-11 items-center text-xs font-medium text-accent-text outline-none hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
              >
                Clear all
              </button>
            ) : (
              // Invisible twin of the button above: reserves the exact
              // slot so toggling a filter never changes the row height
              // (and shoves the search row + poster grid up/down).
              <span
                aria-hidden="true"
                className="invisible inline-flex min-h-11 items-center text-xs font-medium"
              >
                Clear all
              </span>
            )}
          </div>
        ) : null}

        {!libraryTotallyEmpty ? (
        <>
        <div className="flex flex-col gap-3 sm:flex-row sm:flex-wrap sm:items-center">
          <div className="relative min-w-0 basis-full sm:min-w-44 sm:flex-1 @min-[55rem]:w-64 @min-[55rem]:flex-none">
            <Search
              aria-hidden="true"
              className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted"
            />
            <input
              type="search"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder={
                // Live grid count, not the library total: with a filter
                // active the hint names the set actually being filtered.
                titles.data && titles.data.length > 0
                  ? `Filter these ${titles.data.length} ${
                      titles.data.length === 1 ? "title" : "titles"
                    }…`
                  : "Filter titles…"
              }
              aria-label="Filter library"
              className="min-h-[2.875rem] w-full rounded-md border border-border bg-surface py-2 pr-3 pl-9 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent-text"
            />
          </div>

          <SegmentedControl
            options={LIBRARY_FILTER_OPTIONS}
            value={libraryFilter}
            onChange={(value) => updateLibraryFilter(value)}
            ariaLabel="Filter library"
            className="@max-[55rem]:hidden @min-[55rem]:shrink-0"
          />
          <SegmentedControl
            options={KIND_OPTIONS}
            value={kindFilter}
            onChange={(value) => updateKindFilter(value)}
            ariaLabel="Filter by kind"
            className="@max-[55rem]:hidden @min-[55rem]:shrink-0"
          />
          <div className="ml-auto hidden items-center gap-2 @min-[55rem]:flex @min-[55rem]:shrink-0">
            <span aria-hidden="true" className="text-xs font-medium text-muted">
              Sort
            </span>
            <RadixSelect
              value={sort}
              onValueChange={(value) => updateSort(value as TitleSort)}
              ariaLabel="Sort library"
              className="min-h-[2.875rem] bg-surface"
              options={SORT_OPTIONS.map((option) => ({
                value: option.value,
                label: option.label,
              }))}
            />
          </div>

          <div className="flex items-center gap-2 @min-[55rem]:hidden">
            <Button
              variant="secondary"
              className="min-h-[2.875rem]"
              onClick={() => setFiltersOpen(true)}
              icon={<SlidersHorizontal aria-hidden="true" className="size-4 shrink-0" />}
            >
              Filter &amp; sort{activeChips.length > 0 ? ` (${activeChips.length})` : ""}
            </Button>
            {activeChips.length > 0 ? (
              <div className="flex min-w-0 flex-1 items-center gap-1.5 overflow-x-auto">
                {activeChips.map((chip) => (
                  <button
                    key={chip.key}
                    type="button"
                    onClick={chip.onRemove}
                    aria-label={`Remove filter ${chip.label}`}
                    className="inline-flex min-h-[2.875rem] shrink-0 items-center gap-1.5 rounded-full border border-border bg-surface2 px-3 text-xs font-medium text-text outline-none focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
                  >
                    {chip.label}
                    <X aria-hidden="true" className="size-3.5 shrink-0" />
                  </button>
                ))}
              </div>
            ) : null}
          </div>
        </div>

        <DialogShell
          open={filtersOpen}
          onClose={() => setFiltersOpen(false)}
          title="Filter & sort"
          description="Filter by shown state and kind, and choose the sort order. Changes apply immediately."
        >
          <div className="space-y-4">
            <div>
              <span className="text-xs font-medium text-muted">Show</span>
              <SegmentedControl
                options={LIBRARY_FILTER_OPTIONS}
                value={libraryFilter}
                onChange={(value) => updateLibraryFilter(value)}
                ariaLabel="Filter library"
                className="mt-1.5 flex w-full [&>button]:flex-1"
              />
            </div>
            <div>
              <span className="text-xs font-medium text-muted">Kind</span>
              <SegmentedControl
                options={KIND_OPTIONS}
                value={kindFilter}
                onChange={(value) => updateKindFilter(value)}
                ariaLabel="Filter by kind"
                className="mt-1.5 flex w-full [&>button]:flex-1"
              />
            </div>
            <div>
              <span className="text-xs font-medium text-muted">Sort</span>
              <div
                role="radiogroup"
                aria-label="Sort library"
                className="mt-1.5 space-y-0.5"
              >
                {SORT_OPTIONS.map((option) => {
                  const active = sort === option.value;
                  return (
                    <button
                      key={option.value}
                      type="button"
                      role="radio"
                      aria-checked={active}
                      onClick={() => updateSort(option.value)}
                      className={`flex min-h-11 w-full items-center justify-between gap-2 rounded-md px-3 text-left text-sm outline-none transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text ${
                        active
                          ? "bg-accent-soft font-semibold text-text"
                          : "text-text hover:bg-surface2"
                      }`}
                    >
                      {option.label}
                      {active ? (
                        <Check
                          aria-hidden="true"
                          className="size-4 shrink-0 text-accent-text"
                        />
                      ) : null}
                    </button>
                  );
                })}
              </div>
            </div>
            <Button
              variant="primary"
              className="w-full justify-center"
              onClick={() => setFiltersOpen(false)}
            >
              {titles.isPending
                ? "Show titles"
                : `Show ${titles.data?.length ?? 0} ${
                    (titles.data?.length ?? 0) === 1 ? "title" : "titles"
                  }`}
            </Button>
          </div>
        </DialogShell>
        </>
        ) : null}

        {titles.isPending ? (
          <PosterGridSkeleton />
        ) : titles.isError ? (
          <ErrorState
            message={titles.error.message || "Could not load your library."}
            detail={apiErrorDetail(titles.error)}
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
          <div
            ref={libraryGrid.ref}
            role="group"
            aria-label="Library titles"
            onKeyDown={libraryGrid.onKeyDown}
            onFocus={libraryGrid.onFocus}
            className="grid gap-4 [grid-template-columns:repeat(auto-fill,minmax(10rem,1fr))]"
          >
            {(titles.data ?? []).map((title) => (
              <motion.div
                key={title.id}
                layout={(titles.data?.length ?? 0) <= 60}
                transition={SPRING.layout}
              >
                <PosterCard title={title} sharedPoster />
              </motion.div>
            ))}
          </div>
        )}
      </div>
    </section>
  );
}
