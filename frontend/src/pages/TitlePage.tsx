import { AlertCircle, Check, Film, Gauge, Search } from "lucide-react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { useParams, useSearchParams } from "react-router-dom";

import {
  ApiError,
  api,
  type EpisodeOut,
  type MetadataCandidateOut,
  type TitleDetailOut,
} from "../api/client";
import {
  titleQueryKey,
  useSetWatched,
  useTitle,
} from "../api/hooks";
import { DownloadButton } from "../components/DownloadButton";
import { EmptyState } from "../components/EmptyState";
import { EpisodeRow } from "../components/EpisodeRow";
import { ErrorState } from "../components/ErrorState";
import { PosterArtwork } from "../components/PosterCard";
import { SeasonTabs } from "../components/SeasonTabs";
import { Skeleton } from "../components/Skeleton";
import {
  backdropUrl,
  episodeDisplayName,
  formatBytes,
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
      <span>{message}</span>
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
          <h2 className="text-base font-semibold text-text">Match metadata</h2>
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

export function TitlePage() {
  const { id } = useParams<{ id: string }>();
  const [searchParams] = useSearchParams();
  const titleId = id ? Number(id) : null;
  const { data, isPending, isError, error, refetch } = useTitle(titleId);
  const setWatched = useSetWatched();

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
  const [markingWatched, setMarkingWatched] = useState(false);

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
  const backdrop = backdropUrl(data) ?? posterUrl(data);
  const needsMatch = data.tvmaze_id == null && data.tmdb_id == null;

  const handleDownloadSuccess = (jobCount: number) => {
    setActionError(null);
    setActionMessage(
      `Queued ${jobCount} ${jobCount === 1 ? "download" : "downloads"}. Track progress on the Downloads page.`,
    );
  };

  const markSeasonWatched = async () => {
    setActionError(null);
    setActionMessage(null);
    setMarkingWatched(true);
    try {
      for (const episode of seasonEpisodes) {
        if (episode.watched_at == null) {
          await setWatched.mutateAsync({
            episodeId: episode.id,
            watched: true,
          });
        }
      }
      setActionMessage(`Season ${activeSeason} marked as watched.`);
    } catch (err) {
      setActionError(
        err instanceof ApiError
          ? err.detail
          : err instanceof Error
            ? err.message
            : "Could not mark this season as watched.",
      );
    } finally {
      setMarkingWatched(false);
    }
  };

  return (
    <section className="space-y-6">
      {/* Hero */}
      <div className="relative overflow-hidden rounded-xl border border-border bg-surface">
        {backdrop ? (
          <img
            src={backdrop}
            alt=""
            className="absolute inset-0 h-full w-full object-cover opacity-40"
          />
        ) : null}
        <div className="absolute inset-0 bg-bg/60" aria-hidden="true" />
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
              {matchedEpisodes.length}{" "}
              {matchedEpisodes.length === 1 ? "episode" : "episodes"}
              {unmatchedEpisodes.length > 0
                ? ` · ${unmatchedEpisodes.length} unmatched`
                : ""}
            </p>
            {data.sources.length > 0 ? (
              <p className="text-xs text-muted">
                {data.sources
                  .map(
                    (s) =>
                      `${s.host ?? s.base_url}${s.quality ? ` · ${s.quality}` : ""}`,
                  )
                  .join("  ·  ")}
              </p>
            ) : null}
          </div>
        </div>
      </div>

      {needsMatch ? <MatchMetadataSection title={data} /> : null}

      {/* Header actions */}
      <div className="space-y-3">
        <div className="flex flex-wrap items-center gap-3">
          <div className="flex flex-col gap-1">
            <DownloadButton
              label={`Download season ${activeSeason}`}
              episodeIds={seasonDownloadable.map((e) => e.id)}
              disabled={seasonDownloadable.length === 0}
              variant="primary"
              onError={(detail) => {
                setActionMessage(null);
                setActionError(detail);
              }}
              onSuccess={handleDownloadSuccess}
            />
            <span className="text-xs text-muted">
              {seasonDownloadable.length} episodes · {seasonSize.label}
            </span>
          </div>
          <div className="flex flex-col gap-1">
            <DownloadButton
              label="Download missing"
              episodeIds={allDownloadable.map((e) => e.id)}
              disabled={allDownloadable.length === 0}
              onError={(detail) => {
                setActionMessage(null);
                setActionError(detail);
              }}
              onSuccess={handleDownloadSuccess}
            />
            <span className="text-xs text-muted">
              {allDownloadable.length} episodes · {missingSize.label}
            </span>
          </div>
          <button
            type="button"
            disabled={seasonEpisodes.length === 0 || markingWatched}
            onClick={() => void markSeasonWatched()}
            className="inline-flex items-center gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm font-medium text-text transition-colors hover:bg-surface focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
          >
            <Check aria-hidden="true" className="size-4" />
            {markingWatched
              ? "Marking watched..."
              : `Mark season ${activeSeason} watched`}
          </button>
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
              highlighted={episode.id === highlightedEpisodeId}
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
    </section>
  );
}
