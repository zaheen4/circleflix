import { Plus, Search } from "lucide-react";
import { useEffect, useState } from "react";
import { Link } from "react-router-dom";

import type { TitleKind } from "../api/client";
import { useHome, useTitles } from "../api/hooks";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { PosterCard } from "../components/PosterCard";
import { Skeleton } from "../components/Skeleton";
import {
  episodeCode,
  episodeDisplayName,
  formatResumeAt,
} from "../lib/format";

type KindFilter = "all" | TitleKind;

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

export function HomePage() {
  const home = useHome();
  const [query, setQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [kindFilter, setKindFilter] = useState<KindFilter>("all");

  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedQuery(query.trim()), 300);
    return () => window.clearTimeout(timer);
  }, [query]);

  const titles = useTitles({
    kind: kindFilter === "all" ? undefined : kindFilter,
    q: debouncedQuery || undefined,
  });

  const libraryEmpty =
    !titles.isPending &&
    !titles.isError &&
    (titles.data?.length ?? 0) === 0;
  const libraryUnfiltered =
    kindFilter === "all" && debouncedQuery === "";
  const showLibraryEmptyState =
    libraryEmpty &&
    libraryUnfiltered &&
    (home.data?.recently_added.length ?? 0) === 0 &&
    (home.data?.continue_watching.length ?? 0) === 0;

  if (home.isPending) {
    return (
      <section aria-busy="true" aria-label="Loading home" className="space-y-10">
        <div className="space-y-3">
          <Skeleton className="h-6 w-48" />
          <div className="flex gap-4 overflow-hidden">
            <Skeleton className="aspect-[2/3] w-40 shrink-0" />
            <Skeleton className="aspect-[2/3] w-40 shrink-0" />
            <Skeleton className="aspect-[2/3] w-40 shrink-0" />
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
        onRetry={() => void home.refetch()}
      />
    );
  }

  const homeData = home.data;

  return (
    <section className="space-y-10">
      {homeData && homeData.continue_watching.length > 0 ? (
        <div className="space-y-4">
          <h1 className="text-xl font-semibold text-text">Continue watching</h1>
          <ul className="flex gap-4 overflow-x-auto pb-2">
            {homeData.continue_watching.map((entry) => {
              const ep = entry.episode;
              const code = episodeCode(ep);
              const params = new URLSearchParams();
              if (ep.season_number != null) params.set("season", String(ep.season_number));
              params.set("episode", String(ep.id));
              const hasProgress = ep.progress_seconds > 0;
              return (
                <li key={ep.id} className="w-40 shrink-0 sm:w-44">
                  <PosterCard
                    title={entry.title}
                    to={`/title/${entry.title.id}?${params.toString()}`}
                  >
                    <p className="truncate text-xs font-medium text-accent">
                      {code ? `${code} · ` : ""}
                      {episodeDisplayName(ep)}
                    </p>
                    <p className="truncate text-xs text-muted">
                      {hasProgress
                        ? `Resume at ${formatResumeAt(ep.progress_seconds)}`
                        : ep.status === "downloaded"
                          ? "Downloaded"
                          : "Up next"}
                    </p>
                  </PosterCard>
                </li>
              );
            })}
          </ul>
        </div>
      ) : null}

      {homeData && homeData.recently_added.length > 0 ? (
        <div className="space-y-4">
          <h2 className="text-xl font-semibold text-text">Recently added</h2>
          <div className="grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-5">
            {homeData.recently_added.slice(0, 5).map((title) => (
              <PosterCard key={title.id} title={title} />
            ))}
          </div>
        </div>
      ) : null}

      <div className="space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <h2 className="text-xl font-semibold text-text">Library</h2>
          <div
            role="group"
            aria-label="Filter by kind"
            className="inline-flex rounded-md border border-border bg-surface p-1"
          >
            {KIND_OPTIONS.map((option) => {
              const active = kindFilter === option.value;
              return (
                <button
                  key={option.value}
                  type="button"
                  aria-pressed={active}
                  onClick={() => setKindFilter(option.value)}
                  className={`rounded-md px-3 py-1.5 text-sm font-medium transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
                    active
                      ? "bg-accent text-bg"
                      : "text-muted hover:bg-surface2 hover:text-text"
                  }`}
                >
                  {option.label}
                </button>
              );
            })}
          </div>
        </div>

        <div className="relative max-w-md">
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
            className="w-full rounded-md border border-border bg-surface py-2 pr-3 pl-9 text-sm text-text placeholder:text-muted focus-visible:outline-2 focus-visible:outline-accent"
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
              <Link
                to="/add"
                className="inline-flex items-center gap-2 rounded-md bg-accent px-4 py-2 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
              >
                <Plus aria-hidden="true" className="size-4" />
                Add a title
              </Link>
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
