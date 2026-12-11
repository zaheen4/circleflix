import { Film } from "lucide-react";
import { Link } from "react-router-dom";
import { useMemo, type ReactNode } from "react";

import type { TitleOut } from "../api/client";
import { useLiveJobs } from "../api/liveJobs";
import { posterUrl } from "../lib/format";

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
  const href = to ?? `/title/${title.id}`;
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

  return (
    <Link
      to={href}
      className={`group block rounded-lg border border-border bg-surface p-2 transition-[border-color,background-color,box-shadow,transform] duration-200 ease-out hover:-translate-y-0.5 hover:border-accent/60 hover:bg-surface2 hover:ring-1 hover:ring-accent/40 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent motion-reduce:transition-none motion-reduce:hover:translate-y-0 ${className}`}
    >
      <div className="relative aspect-[2/3] w-full overflow-hidden rounded-md">
        <PosterArtwork
          title={title}
          className="h-full w-full transition-transform duration-200 ease-out group-hover:scale-[1.03] motion-reduce:transition-none motion-reduce:group-hover:scale-100"
        />
        {downloadProgress ? (
          <div
            aria-hidden="true"
            className="absolute inset-x-0 bottom-0 h-1 bg-black/40"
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
