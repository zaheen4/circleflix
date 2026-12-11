import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import {
  api,
  type AddTitleRequest,
  type ClearFinishedOut,
  type ClearFinishedRequest,
  type DeleteTitleOut,
  type DownloadCreateOut,
  type DownloadJobOut,
  type DownloadLimitsOut,
  type DownloadLimitsUpdate,
  type EnrichResult,
  type EpisodeOut,
  type FolderListOut,
  type GlobalSearchOut,
  type HomeOut,
  type ImportCommitOut,
  type ImportCommitRequest,
  type ImportScanOut,
  type ImportScanRequest,
  type LibraryStatsOut,
  type PosterFallbackResult,
  type PostSearchOut,
  type ResolveOut,
  type ResolveRequest,
  type SeasonWatchedOut,
  type SourceRootsOut,
  type TitleDetailOut,
  type TitleKind,
  type TitleOut,
  type WatchedRequest,
} from "./client";

export type TitleFilter = "all" | "unwatched" | "downloaded";
export type TitleSort = "recent" | "az" | "year_desc" | "year_asc";

export interface TitlesParams {
  kind?: TitleKind;
  q?: string;
  filter?: TitleFilter;
  sort?: TitleSort;
}

export const homeQueryKey = ["home"] as const;
export const titlesQueryKey = (params?: TitlesParams) =>
  ["titles", params ?? {}] as const;
export const globalSearchQueryKey = (query: string) =>
  ["global-search", query.trim().toLowerCase()] as const;
export const titleQueryKey = (id: number) => ["title", id] as const;
export const downloadsQueryKey = ["downloads"] as const;
export const downloadLimitsQueryKey = ["download-limits"] as const;

export function useHome() {
  return useQuery<HomeOut>({
    queryKey: homeQueryKey,
    queryFn: () => api<HomeOut>("/api/home"),
  });
}

export function useTitles(params?: TitlesParams) {
  const search = new URLSearchParams();
  if (params?.kind) {
    search.set("kind", params.kind);
  }
  if (params?.q) {
    search.set("q", params.q);
  }
  // Defaults (all/recent) are omitted so pre-existing callers and the
  // pre-integration server keep their current behaviour.
  if (params?.filter && params.filter !== "all") {
    search.set("filter", params.filter);
  }
  if (params?.sort && params.sort !== "recent") {
    search.set("sort", params.sort);
  }
  const suffix = search.toString() ? `?${search.toString()}` : "";
  return useQuery<TitleOut[]>({
    queryKey: titlesQueryKey(params),
    queryFn: () => api<TitleOut[]>(`/api/titles${suffix}`),
  });
}

export function useTitle(id: number | null | undefined) {
  return useQuery<TitleDetailOut>({
    queryKey: titleQueryKey(id ?? -1),
    queryFn: () => api<TitleDetailOut>(`/api/titles/${id}`),
    enabled: id != null && Number.isFinite(id),
  });
}

export function useDownloads() {
  return useQuery<DownloadJobOut[]>({
    queryKey: downloadsQueryKey,
    queryFn: () => api<DownloadJobOut[]>("/api/downloads"),
  });
}

export const postSearchQueryKey = (query: string) =>
  ["post-search", query.trim().toLowerCase()] as const;

export function usePostSearch(query: string) {
  const trimmed = query.trim();
  return useQuery<PostSearchOut>({
    queryKey: postSearchQueryKey(trimmed),
    queryFn: () =>
      api<PostSearchOut>(`/api/sources/search?q=${encodeURIComponent(trimmed)}`),
    enabled: trimmed.length >= 2,
    staleTime: 5 * 60 * 1000,
  });
}

/** Unified search (Task 2): library + remote groups; remote failures ride
 * along as `remote_error` and never fail the whole query. */
export function useGlobalSearch(query: string) {
  const trimmed = query.trim();
  return useQuery<GlobalSearchOut>({
    queryKey: globalSearchQueryKey(trimmed),
    queryFn: () =>
      api<GlobalSearchOut>(`/api/search?q=${encodeURIComponent(trimmed)}`),
    enabled: trimmed.length >= 2,
    staleTime: 60 * 1000,
  });
}

export function useResolveSource() {
  return useMutation<ResolveOut, Error, ResolveRequest>({
    mutationFn: (request) =>
      api<ResolveOut>("/api/sources/resolve", {
        method: "POST",
        body: JSON.stringify(request),
      }),
  });
}

export function useAddTitle() {
  const queryClient = useQueryClient();
  return useMutation<TitleDetailOut, Error, AddTitleRequest>({
    mutationFn: (request) =>
      api<TitleDetailOut>("/api/titles", {
        method: "POST",
        body: JSON.stringify(request),
      }),
    onSuccess: (title) => {
      queryClient.setQueryData(titleQueryKey(title.id), title);
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
    },
  });
}

export interface SetWatchedVariables {
  episodeId: number;
  watched: boolean;
}

interface WatchedSnapshot {
  titleDetails: Array<[readonly unknown[], TitleDetailOut | undefined]>;
  homes: Array<[readonly unknown[], HomeOut | undefined]>;
  titlesLists: Array<[readonly unknown[], TitleOut[] | undefined]>;
}

function optimisticEpisode(
  episode: EpisodeOut,
  watched: boolean,
): EpisodeOut {
  // Mirrors the backend (fix round 1): watched state is watched_at only.
  // Status (e.g. downloaded) and progress_seconds are never overwritten.
  return {
    ...episode,
    watched_at: watched ? new Date().toISOString() : null,
  };
}

export function useSetWatched() {
  const queryClient = useQueryClient();

  return useMutation<EpisodeOut, Error, SetWatchedVariables, WatchedSnapshot>({
    mutationFn: ({ episodeId, watched }) =>
      api<EpisodeOut>(`/api/episodes/${episodeId}/watched`, {
        method: "POST",
        body: JSON.stringify({ watched } satisfies WatchedRequest),
      }),

    onMutate: async ({ episodeId, watched }) => {
      await queryClient.cancelQueries({ queryKey: ["title"] });
      await queryClient.cancelQueries({ queryKey: homeQueryKey });

      const titleDetails = queryClient.getQueriesData<TitleDetailOut>({
        queryKey: ["title"],
      });
      const homes = queryClient.getQueriesData<HomeOut>({
        queryKey: homeQueryKey,
      });
      const titlesLists = queryClient.getQueriesData<TitleOut[]>({
        queryKey: ["titles"],
      });

      for (const [key, title] of titleDetails) {
        if (!title) continue;
        queryClient.setQueryData<TitleDetailOut>(key, {
          ...title,
          episodes: title.episodes.map((episode) =>
            episode.id === episodeId
              ? optimisticEpisode(episode, watched)
              : episode,
          ),
        });
      }

      for (const [key, home] of homes) {
        if (!home) continue;
        const continueWatching = watched
          ? home.continue_watching.filter(
              (entry) => entry.episode.id !== episodeId,
            )
          : home.continue_watching.map((entry) =>
              entry.episode.id === episodeId
                ? { ...entry, episode: optimisticEpisode(entry.episode, watched) }
                : entry,
            );
        queryClient.setQueryData<HomeOut>(key, {
          ...home,
          continue_watching: continueWatching,
        });
      }

      // Title lists carry no episode state; snapshot them anyway so a
      // rollback restore is uniform if they were updated elsewhere.
      void titlesLists;

      return { titleDetails, homes, titlesLists };
    },

    onError: (_error, _variables, context) => {
      if (!context) return;
      for (const [key, value] of context.titleDetails) {
        queryClient.setQueryData(key, value);
      }
      for (const [key, value] of context.homes) {
        queryClient.setQueryData(key, value);
      }
      for (const [key, value] of context.titlesLists) {
        queryClient.setQueryData(key, value);
      }
    },

    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: ["title"] });
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
    },
  });
}

export function useEnqueueDownloads() {
  const queryClient = useQueryClient();
  return useMutation<
    DownloadCreateOut,
    Error,
    { episode_ids: number[] } | number[]
  >({
    mutationFn: (variables) => {
      const body = Array.isArray(variables)
        ? { episode_ids: variables }
        : variables;
      return api<DownloadCreateOut>("/api/downloads", {
        method: "POST",
        body: JSON.stringify(body),
      });
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: downloadsQueryKey });
      void queryClient.invalidateQueries({ queryKey: ["title"] });
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
    },
  });
}

function invalidateJobQueries(queryClient: ReturnType<typeof useQueryClient>) {
  void queryClient.invalidateQueries({ queryKey: downloadsQueryKey });
  void queryClient.invalidateQueries({ queryKey: ["title"] });
  void queryClient.invalidateQueries({ queryKey: homeQueryKey });
}

function useJobControl(action: "pause" | "resume" | "cancel" | "retry") {
  const queryClient = useQueryClient();
  return useMutation<DownloadJobOut, Error, number>({
    mutationFn: (jobId) =>
      api<DownloadJobOut>(`/api/downloads/${jobId}/${action}`, {
        method: "POST",
      }),
    onSuccess: () => invalidateJobQueries(queryClient),
  });
}

/** Pause a queued/active download job (shared by rows, billboard, Downloads). */
export function usePauseJob() {
  return useJobControl("pause");
}

/** Resume a paused download job (shared by rows, billboard, Downloads). */
export function useResumeJob() {
  return useJobControl("resume");
}

/** Cancel a queued/active/paused job (lands in error server-side). */
export function useCancelJob() {
  return useJobControl("cancel");
}

/** Retry an errored job (shared by rows and Downloads). */
export function useRetryJob() {
  return useJobControl("retry");
}

interface OpenEpisodeOut {
  opened: boolean;
  path: string;
}

/**
 * Launch a downloaded episode in the external player
 * (POST /api/episodes/{id}/open; endpoint name unchanged by the Play
 * rename). Shared by the Downloads page complete-job Play action.
 */
export function useOpenEpisodeJob() {
  return useMutation<OpenEpisodeOut, Error, number>({
    mutationFn: (episodeId) =>
      api<OpenEpisodeOut>(`/api/episodes/${episodeId}/open`, {
        method: "POST",
      }),
  });
}

/**
 * Clear finished (complete/error) job history rows only; files on disk
 * are never touched by the server. Caller toasts `deleted`.
 */
export function useClearFinished() {
  const queryClient = useQueryClient();
  return useMutation<ClearFinishedOut, Error, ClearFinishedRequest | void>({
    mutationFn: (variables) =>
      api<ClearFinishedOut>("/api/downloads/clear-finished", {
        method: "POST",
        body: JSON.stringify(
          variables ?? { statuses: ["complete", "error"] },
        ),
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: downloadsQueryKey });
      void queryClient.invalidateQueries({ queryKey: libraryStatsQueryKey });
    },
  });
}

export function useDownloadLimits() {
  return useQuery<DownloadLimitsOut>({
    queryKey: downloadLimitsQueryKey,
    queryFn: () => api<DownloadLimitsOut>("/api/downloads/limits"),
  });
}

export const libraryStatsQueryKey = ["library-stats"] as const;
export const indexRootsQueryKey = ["index-roots"] as const;
export const folderQueryKey = (url: string | null | undefined) =>
  ["folder", url ?? ""] as const;

export function useLibraryStats() {
  return useQuery<LibraryStatsOut>({
    queryKey: libraryStatsQueryKey,
    queryFn: () => api<LibraryStatsOut>("/api/library/stats"),
  });
}

export function useIndexRoots() {
  return useQuery<SourceRootsOut>({
    queryKey: indexRootsQueryKey,
    queryFn: () => api<SourceRootsOut>("/api/sources/roots"),
  });
}

export function useListFolder(url: string | null | undefined) {
  return useQuery<FolderListOut>({
    queryKey: folderQueryKey(url),
    queryFn: () =>
      api<FolderListOut>(`/api/sources/list?url=${encodeURIComponent(url ?? "")}`),
    enabled: url != null && url !== "",
  });
}

export function useScanImport() {
  return useMutation<ImportScanOut, Error, ImportScanRequest>({
    mutationFn: (request) =>
      api<ImportScanOut>("/api/import/scan", {
        method: "POST",
        body: JSON.stringify(request),
      }),
  });
}

export function useImportCommit() {
  const queryClient = useQueryClient();
  return useMutation<ImportCommitOut, Error, ImportCommitRequest>({
    mutationFn: (request) =>
      api<ImportCommitOut>("/api/import/commit", {
        method: "POST",
        body: JSON.stringify(request),
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
      void queryClient.invalidateQueries({ queryKey: ["title"] });
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      void queryClient.invalidateQueries({ queryKey: downloadsQueryKey });
      void queryClient.invalidateQueries({ queryKey: libraryStatsQueryKey });
    },
  });
}

export interface DeleteTitleVariables {
  titleId: number;
  deleteFiles: boolean;
}

export function useDeleteTitle() {
  const queryClient = useQueryClient();
  return useMutation<DeleteTitleOut, Error, DeleteTitleVariables>({
    mutationFn: ({ titleId, deleteFiles }) =>
      api<DeleteTitleOut>(
        `/api/titles/${titleId}?delete_files=${deleteFiles ? "true" : "false"}`,
        { method: "DELETE" },
      ),
    onSuccess: (_data, variables) => {
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      void queryClient.invalidateQueries({ queryKey: downloadsQueryKey });
      void queryClient.invalidateQueries({ queryKey: libraryStatsQueryKey });
      void queryClient.removeQueries({
        queryKey: titleQueryKey(variables.titleId),
      });
    },
  });
}

export interface SetSeasonWatchedVariables {
  titleId: number;
  season: number;
  watched: boolean;
}

export function useSetSeasonWatched() {
  const queryClient = useQueryClient();
  return useMutation<SeasonWatchedOut, Error, SetSeasonWatchedVariables>({
    mutationFn: ({ titleId, season, watched }) =>
      api<SeasonWatchedOut>(
        `/api/titles/${titleId}/seasons/${season}/watched`,
        {
          method: "POST",
          body: JSON.stringify({ watched } satisfies WatchedRequest),
        },
      ),
    onSettled: (_data, _error, variables) => {
      if (variables) {
        void queryClient.invalidateQueries({
          queryKey: titleQueryKey(variables.titleId),
        });
      }
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
    },
  });
}

/**
 * Taste Task 4: CircleFTP poster fallback for a title with no poster.
 * A non-null result updates the stored poster server-side, so invalidate
 * the title (hero) plus home/titles (grid cards) to surface it. A null
 * result is a successful "no match" for the caller to toast — no
 * invalidation needed.
 */
export function usePosterFallback() {
  const queryClient = useQueryClient();
  return useMutation<PosterFallbackResult, Error, number>({
    mutationFn: (titleId) =>
      api<PosterFallbackResult>(`/api/titles/${titleId}/poster-fallback`, {
        method: "POST",
      }),
    onSuccess: (result, titleId) => {
      if (!result.poster_relpath) return;
      void queryClient.invalidateQueries({
        queryKey: titleQueryKey(titleId),
      });
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
    },
  });
}

/**
 * Taste Task 4b: lazy enrichment. Fire-and-forget from TitlePage's mount
 * effect; the caller decides on the one-shot refetch for "scheduled" and
 * stays silent for every other outcome (see TitlePage).
 */
export function useEnrichTitle() {
  return useMutation<EnrichResult, Error, number>({
    mutationFn: (titleId) =>
      api<EnrichResult>(`/api/titles/${titleId}/enrich`, { method: "POST" }),
  });
}

export function useUpdateDownloadLimits() {
  const queryClient = useQueryClient();
  return useMutation<DownloadLimitsOut, Error, DownloadLimitsUpdate>({
    mutationFn: (update) =>
      api<DownloadLimitsOut>("/api/downloads/limits", {
        method: "PUT",
        body: JSON.stringify(update),
      }),
    onSuccess: (limits) => {
      queryClient.setQueryData(downloadLimitsQueryKey, limits);
    },
  });
}
