import { ArrowDownToLine, Check, Film } from "lucide-react";
import { Link } from "react-router-dom";
import { useMemo, type ReactNode } from "react";

import type { TitleOut } from "../api/client";
import { useLiveJobs } from "../api/liveJobs";
import { posterUrl, titlePath } from "../lib/format";

interface PosterArtworkProps {
  title: TitleOut;
  className?: string;
}

/** Poster image, or a token-surface placeholder with Film icon + initial. */
export function PosterArtwork({ title, className = "" }: PosterArtworkProps) {
  const src = posterUrl(title);
  const initial = title.name.trim().charAt(0).toUpperCase() || "?";
  if (src) {
    return (
      <img
        src={src}
        alt=""
        loading="lazy"
        className={`object-cover ${className}`}
      />
    );
  }
  return (
    <div
      aria-hidden="true"
      className={`flex flex-col items-center justify-center gap-2 bg-surface2 text-muted ${className}`}
    >
      <Film className="size-8" />
      <span className="text-2xl font-semibold text-text">{initial}</span>
    </div>
  );
}

interface PosterCardProps {
  title: TitleOut;
  to?: string;
  /** Extra line under the year/kind line (episode label, started state...). */
  children?: ReactNode;
  className?: string;
}

export function PosterCard({ title, to, children, className = "" }: PosterCardProps) {
  const href = to ?? titlePath(title);
  const kindLabel = title.kind === "tv" ? "TV" : "Movie";
  const { jobsByTitle } = useLiveJobs();

  // Aggregate download progress for this title: fraction over active jobs
  // with known totals; null fraction (indeterminate) when queued-only or no
  // totals are known. Outer null means no strip at all.
  const downloadProgress = useMemo<{ fraction: number | null } | null>(() => {
    const activeJobs = (jobsByTitle.get(title.id) ?? []).filter(
      (job) => job.status === "queued" || job.status === "active",
    );
    if (activeJobs.length === 0) return null;
    const hasActive = activeJobs.some((job) => job.status === "active");
    const knownJobs = activeJobs.filter(
      (job) => job.total_bytes != null && job.total_bytes > 0,
    );
    if (!hasActive || knownJobs.length === 0) return { fraction: null };
    const total = knownJobs.reduce((sum, job) => sum + (job.total_bytes ?? 0), 0);
    const done = knownJobs.reduce((sum, job) => sum + job.bytes_downloaded, 0);
    return { fraction: total > 0 ? Math.min(1, done / total) : null };
  }, [jobsByTitle, title.id]);

  // Library state indicators (single source: backend watch_progress_fraction;
  // absent pre-integration -> 0). Untouched series show no badge — deliberate
  // anti-noise rule: the unwatched pill only appears once watching/downloading
  // has begun.
  const rawFraction = title.watch_progress_fraction ?? 0;
  const fraction = Number.isFinite(rawFraction)
    ? Math.max(0, Math.min(1, rawFraction))
    : 0;
  const watched = title.watched_episodes ?? 0;
  const total = title.total_episodes ?? 0;
  const downloaded = title.downloaded_episodes ?? 0;
  const unwatched = Math.max(0, total - watched);
  const fullyWatched = fraction >= 1 && total > 0;
  const showWatchStrip = fraction > 0 && fraction < 1;
  const showWatchedCheck = fullyWatched;
  const showUnwatchedPill =
    !fullyWatched &&
    title.kind === "tv" &&
    unwatched > 0 &&
    (watched > 0 || downloaded > 0);
  const showDownloadedDisc = downloaded > 0;

  let stateText = "";
  if (fullyWatched) {
    stateText = "fully watched";
  } else if (fraction > 0) {
    stateText =
      title.kind === "movie"
        ? `${Math.round(fraction * 100)}% watched`
        : `${watched} of ${total} episodes watched${downloaded > 0 ? `, ${downloaded} downloaded` : ""}`;
  } else if (downloaded > 0) {
    stateText =
      title.kind === "movie"
        ? "downloaded"
        : total > 0
          ? `${downloaded} of ${total} episodes downloaded`
          : `${downloaded} downloaded`;
  }
  const ariaLabel = stateText ? `${title.name}, ${stateText}` : title.name;

  return (
    <Link
      to={href}
      aria-label={ariaLabel}
      className={`group block rounded-lg border border-border bg-surface p-2 transition-[border-color,background-color,box-shadow,transform] duration-200 ease-out hover:-translate-y-0.5 hover:border-accent/60 hover:bg-surface2 hover:ring-1 hover:ring-accent/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent motion-reduce:transition-none motion-reduce:hover:translate-y-0 ${className}`}
    >
      <div className="relative aspect-[2/3] w-full overflow-hidden rounded-md">
        <PosterArtwork
          title={title}
          className="h-full w-full transition-transform duration-200 ease-out group-hover:scale-[1.03] motion-reduce:transition-none motion-reduce:group-hover:scale-100"
        />
        {showWatchStrip ? (
          <div
            aria-hidden="true"
            className="pointer-events-none absolute inset-x-0 bottom-0 h-1 bg-black/45"
          >
            <div
              className="h-full bg-accent"
              style={{ width: `${fraction * 100}%` }}
            />
          </div>
        ) : null}
        {downloadProgress ? (
          <div
            aria-hidden="true"
            className={`pointer-events-none absolute inset-x-0 h-1 bg-black/40 ${
              showWatchStrip ? "bottom-1" : "bottom-0"
            }`}
          >
            <div
              className={
                downloadProgress.fraction == null
                  ? "h-full w-full bg-accent/40"
                  : "h-full bg-accent"
              }
              style={
                downloadProgress.fraction == null
                  ? undefined
                  : { width: `${downloadProgress.fraction * 100}%` }
              }
            />
          </div>
        ) : null}
        {showWatchedCheck ? (
          <span
            aria-hidden="true"
            className="pointer-events-none absolute top-2 right-2 flex size-6 items-center justify-center rounded-full bg-success text-bg shadow"
          >
            <Check aria-hidden="true" className="size-3.5" strokeWidth={3} />
          </span>
        ) : showUnwatchedPill ? (
          <span
            aria-hidden="true"
            className="pointer-events-none absolute top-2 right-2 flex h-6 min-w-6 items-center justify-center rounded-full bg-accent px-1.5 text-[11px] font-semibold text-bg"
          >
            {unwatched > 99 ? "99+" : unwatched}
          </span>
        ) : null}
        {showDownloadedDisc ? (
          <span
            aria-hidden="true"
            className="pointer-events-none absolute top-2 left-2 flex size-5 items-center justify-center rounded-full bg-black/60 text-accent"
          >
            <ArrowDownToLine aria-hidden="true" className="size-3.5" />
          </span>
        ) : null}
      </div>
      <div className="space-y-1 px-1 pt-2 pb-1">
        <p className="truncate text-sm font-medium text-text group-hover:text-accent">
          {title.name}
        </p>
        <p className="truncate text-xs text-muted">
          {kindLabel}
          {title.year ? ` · ${title.year}` : ""}
        </p>
        {children}
      </div>
    </Link>
  );
}
