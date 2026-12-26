import { ArrowDownToLine, Check } from "lucide-react";
import { motion } from "motion/react";
import { Link } from "react-router-dom";
import { memo, useMemo, useState, type ReactNode } from "react";

import type { TitleOut } from "../api/client";
import { usePosterFallback } from "../api/hooks";
import { useLiveJobs } from "../api/liveJobs";
import { DUR, EASE } from "../lib/motion";
import { posterUrl, titlePath } from "../lib/format";

interface PosterArtworkProps {
  title: TitleOut;
  className?: string;
  /** Shared-element morph target (Title hero); grid art omits it. */
  layoutId?: string;
}

/** Poster heal attempts this session, keyed by title + failing src:
 * a grid full of posters whose files were lost must not fire one
 * fallback request per card instance. */
const posterHealAttempted = new Set<string>();

/** Poster image, or an editorial placeholder: oversized initial
 * bottom-left on surface2 (no stock icon). A stored relpath whose
 * file 404s triggers one server-side heal attempt per title per
 * session; the placeholder shows meanwhile and again if it fails. */
export const PosterArtwork = memo(function PosterArtwork({
  title,
  className = "",
  layoutId,
}: PosterArtworkProps) {
  const src = posterUrl(title);
  const initial = title.name.trim().charAt(0).toUpperCase() || "?";
  const [brokenSrc, setBrokenSrc] = useState<string | null>(null);
  const posterFallback = usePosterFallback();
  if (src && brokenSrc !== src) {
    return (
      <motion.img
        src={src}
        alt=""
        loading="lazy"
        layoutId={layoutId}
        layout={layoutId ? "position" : false}
        transition={{ layout: { duration: DUR.shared, ease: EASE.expoOut } }}
        className={`object-cover ${className}`}
        onError={() => {
          setBrokenSrc(src);
          const key = `${title.id}:${src}`;
          if (!posterHealAttempted.has(key)) {
            posterHealAttempted.add(key);
            posterFallback.mutate(title.id);
          }
        }}
      />
    );
  }
  return (
    <div
      aria-hidden="true"
      className={`relative overflow-hidden bg-surface2 ${className}`}
    >
      <span className="cf-display absolute bottom-2 left-3 text-[var(--text-display)] leading-none font-semibold text-text/40">
        {initial}
      </span>
    </div>
  );
});

interface PosterCardProps {
  title: TitleOut;
  to?: string;
  /**
   * Enables the shared-element poster transition (design spec §4):
   * the art wrapper carries layoutId="poster-{id}" so navigation to
   * the Title hero thumb morphs it. Opt-in per surface because the
   * same title can be mounted twice on one page (rail + grid) and
   * duplicate layoutIds are undefined behaviour.
   */
  sharedPoster?: boolean;
  /** Extra line under the year/kind line (episode label, started state...). */
  children?: ReactNode;
  className?: string;
}

export const PosterCard = memo(function PosterCard({
  title,
  to,
  children,
  className = "",
  sharedPoster = false,
}: PosterCardProps) {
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
      data-rove=""
      to={href}
      aria-label={ariaLabel}
      className={`group block transition-transform duration-[var(--dur-hover)] ease-[var(--ease-expo-out)] hover:-translate-y-0.5 motion-reduce:transition-none motion-reduce:hover:translate-y-0 focus-visible:outline-none ${className}`}
    >
      <motion.div
        layoutId={sharedPoster ? `poster-${title.id}` : undefined}
        transition={{ layout: { duration: DUR.shared, ease: EASE.expoOut } }}
        className="relative aspect-[2/3] w-full overflow-hidden rounded-poster bg-surface2 transition-[box-shadow,outline-color] duration-[var(--dur-hover)] ease-[var(--ease-expo-out)] outline-1 outline-transparent group-hover:shadow-poster-hover group-hover:outline-accent-text/55 group-focus-visible:shadow-[var(--focus-ring)]"
      >
        <PosterArtwork
          title={title}
          className="h-full w-full transition-transform duration-[var(--dur-hover)] ease-[var(--ease-expo-out)] group-hover:scale-[1.04] group-focus-visible:scale-[1.02] motion-reduce:transition-none motion-reduce:group-hover:scale-100"
        />
        {showWatchStrip ? (
          <div
            aria-hidden="true"
            className="pointer-events-none absolute inset-x-0 bottom-0 h-[3px] bg-strip-track"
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
            className={`pointer-events-none absolute inset-x-0 h-[3px] bg-strip-track ${
              showWatchStrip ? "bottom-[3px]" : "bottom-0"
            }`}
          >
            <div
              className={
                downloadProgress.fraction == null
                  ? "h-full w-full bg-success/40"
                  : "h-full bg-success"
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
            className="pointer-events-none absolute top-2 right-2 flex size-6 items-center justify-center rounded-full bg-success text-bg shadow-sm ring-1 ring-black/30"
          >
            <Check aria-hidden="true" className="size-3.5" strokeWidth={3} />
          </span>
        ) : showUnwatchedPill ? (
          <span
            aria-hidden="true"
            className="cf-numeric pointer-events-none absolute top-2 right-2 flex h-6 min-w-6 items-center justify-center rounded-full bg-accent px-1.5 text-[11px] font-semibold text-on-accent"
          >
            {unwatched > 99 ? "99+" : unwatched}
          </span>
        ) : null}
        {showDownloadedDisc ? (
          <span
            aria-hidden="true"
            className="pointer-events-none absolute top-2 left-2 flex size-5 items-center justify-center rounded-full bg-black/60 text-accent-text ring-1 ring-white/15"
          >
            <ArrowDownToLine aria-hidden="true" className="size-3.5" />
          </span>
        ) : null}
      </motion.div>
      <div className="px-0.5 pt-2">
        <p className="text-body-strong line-clamp-2 text-text">
          {title.name}
        </p>
        <p className="text-meta flex min-w-0 items-center gap-2 text-muted">
          <span className="truncate">{kindLabel}</span>
          {title.year ? <span className="shrink-0">{title.year}</span> : null}
        </p>
        {children}
      </div>
    </Link>
  );
});
