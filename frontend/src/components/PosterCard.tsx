import { Film } from "lucide-react";
import { Link } from "react-router-dom";
import type { ReactNode } from "react";

import type { TitleOut } from "../api/client";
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
  return (
    <Link
      to={href}
      className={`group block rounded-lg border border-border bg-surface p-2 transition-colors hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${className}`}
    >
      <div className="aspect-[2/3] w-full overflow-hidden rounded-md">
        <PosterArtwork title={title} className="h-full w-full" />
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
