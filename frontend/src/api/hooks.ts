import {
  useIsMutating,
  useMutation,
  useQuery,
  useQueryClient,
  type UseMutationOptions,
  type UseMutationResult,
} from "@tanstack/react-query";
import { useCallback, useRef } from "react";

import { basenameOfPath } from "../lib/format";

import {
  api,
  type AddTitleRequest,
  type ClearFinishedOut,
  type CategoryOut,
  type ClearFinishedRequest,
  type DeleteTitleOut,
  type DeleteFilesOut,
  type DeleteFilesRequest,
  type DeleteFilesScope,
  type DownloadCreateOut,
  type DownloadJobOut,
  type DownloadLimitsOut,
  type DownloadLimitsUpdate,
  type EnrichResult,
  type EpisodeOut,
  type FolderListOut,
  type GlobalSearchOut,
  type HomeFeedOut,
  type HomeOut,
  type ImportCommitOut,
  type ImportCommitRequest,
  type ImportScanOut,
  type ImportScanRequest,
  type JobPriorityDirection,
  type LibraryPickOut,
  type LibrarySettingsPatchOut,
  type LibraryStatsOut,
  type PauseAllOut,
  type PlayResult,
  type PlaylistPlayOut,
  type PostSummaryOut,
  type PlaylistPlayRequest,
  type PlaybackActiveOut,
  type PlaybackTracksOut,
  type PlayerSettingsPatchOut,
  type PlayerSettingsUpdate,
  type PlayerTestOut,
  type PlayerTestRequest,
  type PosterFallbackResult,
  type PostSearchOut,
  type ProgressRequest,
  type ResumeAllOut,
  type ResolveOut,
  type ResolveRequest,
  type SeasonWatchedOut,
  type SettingsOut,
  type SetJobPriorityRequest,
  type SourceRootsOut,
  type TitleDetailOut,
  type TitleKind,
  type TitlePatchRequest,
  type TitleWatchedOut,
  type TitleOut,
  type TmdbSettingsPatchOut,
  type OnboardingPatchOut,
  type ToolsOut,
  type UpdateCheckOut,
  type UpdateCheckPatchOut,
  type UpdateInstallStatusOut,
  type WatchedRequest,
} from "./client";
import { useToast } from "../components/Toast";

export type TitleFilter = "all" | "unwatched" | "downloaded";
export type TitleSort = "recent" | "az" | "year_desc" | "year_asc" | "rating_desc";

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
export const playbackActiveQueryKey = ["playback-active"] as const;
/** Shared key for every external-player launch mutation so all Play
 * buttons observe one in-flight state and a second launch is ignored. */
export const externalPlaybackMutationKey = [
  "playback",
  "external-launch",
] as const;

/** Shared fetchers: route loaders (router.tsx) prefetch with these
 * so ScrollRestoration runs against a full-height document. */
export const fetchHome = () => api<HomeOut>("/api/home");
export const fetchTitle = (id: number) =>
  api<TitleDetailOut>(`/api/titles/${id}`);
export const fetchDownloads = () => api<DownloadJobOut[]>("/api/downloads");
export const fetchCategories = async (): Promise<CategoryOut[]> =>
  (await api<{ categories: CategoryOut[] }>("/api/sources/categories"))
    .categories;

export function useHome() {
  return useQuery<HomeOut>({
    queryKey: homeQueryKey,
    queryFn: fetchHome,
    // Stable list payload: mutations and SSE transitions
    // invalidate explicitly, so a short freshness window avoids
    // refetch storms on every mount without going stale.
    // Window-focus refetch stays "always": cross-tab changes to
    // titles/continue-watching are not SSE-covered.
    staleTime: 30_000,
    refetchOnWindowFocus: "always",
  });
}

export function fetchTitles(params?: TitlesParams) {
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
  return api<TitleOut[]>(`/api/titles${suffix}`);
}

export function useTitles(params?: TitlesParams) {
  return useQuery<TitleOut[]>({
    queryKey: titlesQueryKey(params),
    queryFn: () => fetchTitles(params),
    staleTime: 30_000,
    refetchOnWindowFocus: "always",
  });
}

export function useTitle(id: number | null | undefined) {
  return useQuery<TitleDetailOut>({
    queryKey: titleQueryKey(id ?? -1),
    queryFn: () => fetchTitle(id as number),
    enabled: id != null && Number.isFinite(id),
  });
}

export const episodeQueryKey = (id: number | null | undefined) =>
  ["episode", id ?? -1] as const;

/** Single-episode read so direct /play/:id links can resolve resume
 * state and title without relying on the ?title= parameter or
 * query-cache contents from earlier navigation. */
export function useEpisode(id: number | null | undefined) {
  return useQuery<EpisodeOut>({
    queryKey: episodeQueryKey(id ?? -1),
    queryFn: () => api<EpisodeOut>(`/api/episodes/${id}`),
    enabled: id != null && Number.isFinite(id),
  });
}

export function useDownloads() {
  return useQuery<DownloadJobOut[]>({
    queryKey: downloadsQueryKey,
    queryFn: fetchDownloads,
    // Live snapshots ride SSE; the query is the seed/fallback, so
    // a short freshness window keeps focus-refetch storms away.
    staleTime: 30_000,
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
    staleTime: 60 * 1000,
  });
}

/** Unified search: library + remote groups; remote failures ride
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
      void queryClient.invalidateQueries({ queryKey: ["global-search"] });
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
  // Mirrors the backend: watched state is watched_at only.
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

/** Promote one copy of a duplicated episode/movie to primary:
 * other copies are hidden server-side and progress/watched move
 * to the primary, so title/home queries must refetch. */
export function useMakePrimaryEpisode() {
  const queryClient = useQueryClient();
  return useMutation<EpisodeOut, Error, number>({
    mutationFn: (episodeId) =>
      api<EpisodeOut>(`/api/episodes/${episodeId}/make-primary`, {
        method: "POST",
      }),
    onSuccess: () => {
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

export interface SetJobPriorityVariables {
  jobId: number;
  direction: JobPriorityDirection;
}

/**
 * Move a queued/paused job one step in scheduler order
 * (POST /api/downloads/{id}/priority). Server answers 409 for
 * non-queued/paused jobs; callers toast that detail.
 */
export function useSetJobPriority() {
  const queryClient = useQueryClient();
  return useMutation<DownloadJobOut, Error, SetJobPriorityVariables>({
    mutationFn: ({ jobId, direction }) =>
      api<DownloadJobOut>(`/api/downloads/${jobId}/priority`, {
        method: "POST",
        body: JSON.stringify({ direction } satisfies SetJobPriorityRequest),
      }),
    onSuccess: () => invalidateJobQueries(queryClient),
  });
}

export interface MoveJobToPositionVariables {
  jobId: number;
  /** 1-based position in the unified queued+paused queue. */
  position: number;
}

/**
 * Drag-to-reorder (POST /api/downloads/{id}/move-position, runtime
 * route): one transaction renumbers the whole queue server-side and
 * broadcasts a single SSE snapshot (vs N adjacent priority swaps).
 */
export function useMoveJobToPosition() {
  const queryClient = useQueryClient();
  return useMutation<DownloadJobOut, Error, MoveJobToPositionVariables>({
    mutationFn: ({ jobId, position }) =>
      api<DownloadJobOut>(`/api/downloads/${jobId}/move-position`, {
        method: "POST",
        body: JSON.stringify({ position }),
      }),
    onSuccess: () => invalidateJobQueries(queryClient),
  });
}

/**
 * Pause the whole queue (POST /api/downloads/pause-all): sets the
 * persisted queue_paused flag so the scheduler starts nothing new.
 */
export function usePauseAll() {
  const queryClient = useQueryClient();
  return useMutation<PauseAllOut, Error, void>({
    mutationFn: () =>
      api<PauseAllOut>("/api/downloads/pause-all", { method: "POST" }),
    onSuccess: () => {
      invalidateJobQueries(queryClient);
      void queryClient.invalidateQueries({
        queryKey: downloadLimitsQueryKey,
      });
    },
  });
}

/**
 * Resume the whole queue (POST /api/downloads/resume-all): clears
 * queue_paused; paused jobs become resumable via the scheduler.
 */
export function useResumeAll() {
  const queryClient = useQueryClient();
  return useMutation<ResumeAllOut, Error, void>({
    mutationFn: () =>
      api<ResumeAllOut>("/api/downloads/resume-all", { method: "POST" }),
    onSuccess: () => {
      invalidateJobQueries(queryClient);
      void queryClient.invalidateQueries({
        queryKey: downloadLimitsQueryKey,
      });
    },
  });
}

type ExternalPlayMutationResult<TData, TVariables> = Omit<
  UseMutationResult<TData, Error, TVariables>,
  "isPending" | "variables"
> & {
  isPending: boolean;
  variables: TVariables | undefined;
};

function useExternalPlayMutation<TData, TVariables>(
  options: UseMutationOptions<TData, Error, TVariables>,
): ExternalPlayMutationResult<TData, TVariables> {
  const queryClient = useQueryClient();
  const mutation = useMutation<TData, Error, TVariables>({
    ...options,
    mutationKey: externalPlaybackMutationKey,
  });
  const sharedPending =
    useIsMutating({ mutationKey: externalPlaybackMutationKey }) > 0;
  const mutationRef = useRef(mutation);
  mutationRef.current = mutation;
  const mutate = useCallback<typeof mutation.mutate>(
    (...args) => {
      if (queryClient.isMutating({ mutationKey: externalPlaybackMutationKey }) > 0) {
        return;
      }
      mutationRef.current.mutate(...args);
    },
    [queryClient],
  );
  const mutateAsync = useCallback<typeof mutation.mutateAsync>(
    async (...args) => {
      if (queryClient.isMutating({ mutationKey: externalPlaybackMutationKey }) > 0) {
        throw new Error("An external player launch is already in progress");
      }
      return mutationRef.current.mutateAsync(...args);
    },
    [queryClient],
  );
  return {
    ...mutation,
    mutate,
    mutateAsync,
    isPending: mutation.isPending || sharedPending,
    // Only expose variables while this hook owns the pending launch;
    // callers use them to match a surface-specific pending row.
    variables: mutation.isPending ? mutation.variables : undefined,
  };
}

/** Success toast for a tracked-playback launch, by handed-off mode. */
export function playSuccessMessage(result: PlayResult): string {
  if (result.mode === "vlc") {
    return result.already_playing
      ? "Already playing in VLC"
      : "Playing in VLC · progress tracked";
  }
  if (result.mode === "mpv") {
    return result.already_playing
      ? "Already playing in mpv"
      : "Playing in mpv · progress tracked";
  }
  return "Opening in your default player";
}

/** Success toast for a resume, by the status the server landed on: a
 * "queued" result means no concurrency slot was free, so say that (with
 * the queue position when known) instead of claiming it resumed. */
export function resumeSuccessMessage(
  result: DownloadJobOut,
  label: string,
): string {
  if (result.status === "queued") {
    return result.queue_position != null
      ? `Queued #${result.queue_position} — will start when a slot frees`
      : "Queued — will start when a slot frees";
  }
  return `Resumed download of ${label}`;
}

/** Success toast for a playlist launch, by handed-off mode. */
export function playlistPlaySuccessMessage(result: PlaylistPlayOut): string {
  if (result.mode === "vlc") return "Playing season in VLC · progress tracked";
  if (result.mode === "mpv") return "Playing season in mpv · progress tracked";
  return "Opening in your default player";
}

export interface PlayPlaylistVariables {
  titleId: number;
  fromEpisodeId: number;
}

/**
 * Start tracked playlist playback from an episode
 * (POST /api/playlists/play). Callers toast by mode via
 * {@link playlistPlaySuccessMessage}.
 */
export function usePlayPlaylist() {
  const queryClient = useQueryClient();
  return useExternalPlayMutation<PlaylistPlayOut, PlayPlaylistVariables>({
    mutationFn: ({ titleId, fromEpisodeId }) =>
      api<PlaylistPlayOut>("/api/playlists/play", {
        method: "POST",
        body: JSON.stringify({
          title_id: titleId,
          from_episode_id: fromEpisodeId,
        } satisfies PlaylistPlayRequest),
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({
        queryKey: playbackActiveQueryKey,
      });
    },
  });
}

export interface SetAutoDownloadNextVariables {
  titleId: number;
  autoDownloadNext: boolean;
}

/**
 * Toggle keep-next-episode-ready for a title (PATCH /api/titles/{id}).
 * Invalidates the title detail (plus home/titles lists) on success.
 */
export function useSetAutoDownloadNext() {
  const queryClient = useQueryClient();
  return useMutation<TitleOut, Error, SetAutoDownloadNextVariables>({
    mutationFn: ({ titleId, autoDownloadNext }) =>
      api<TitleOut>(`/api/titles/${titleId}`, {
        method: "PATCH",
        body: JSON.stringify({
          auto_download_next: autoDownloadNext,
        } satisfies TitlePatchRequest),
      }),
    onSuccess: (_data, variables) => {
      void queryClient.invalidateQueries({
        queryKey: titleQueryKey(variables.titleId),
      });
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
    },
  });
}

/**
 * Start tracked playback of a downloaded episode
 * (POST /api/episodes/{id}/play). Callers toast by mode via
 * {@link playSuccessMessage}; success invalidates the active-playback
 * query so "Playing" pills appear without a page reload.
 */
export function usePlayEpisode() {
  const queryClient = useQueryClient();
  return useExternalPlayMutation<PlayResult, number>({
    mutationFn: (episodeId) =>
      api<PlayResult>(`/api/episodes/${episodeId}/play`, {
        method: "POST",
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({
        queryKey: playbackActiveQueryKey,
      });
    },
  });
}

/**
 * Currently tracked playback session (GET /api/playback/active), or null
 * when nothing is playing. Shared cache across every row; freshness
 * comes from the /api/playback/stream SSE provider (livePlayback.tsx)
 * plus mount/focus refetch — no polling interval.
 */
export function usePlaybackActive() {
  return useQuery<PlaybackActiveOut>({
    queryKey: playbackActiveQueryKey,
    queryFn: () => api<PlaybackActiveOut>("/api/playback/active"),
  });
}

export const playbackTracksQueryKey = (episodeId: number) =>
  ["playback-tracks", episodeId] as const;

/** Embedded audio/subtitle tracks for the browser player
 * (GET /api/playback/{id}/tracks). */
export function usePlaybackTracks(episodeId: number | null | undefined) {
  return useQuery<PlaybackTracksOut>({
    queryKey: playbackTracksQueryKey(episodeId ?? -1),
    queryFn: () => api<PlaybackTracksOut>(`/api/playback/${episodeId}/tracks`),
    enabled: episodeId != null && Number.isFinite(episodeId),
  });
}

/**
 * Best-effort progress save for pagehide/unmount, reusing the same
 * POST /api/episodes/{id}/progress endpoint as {@link useSetProgress}
 * with fetch keepalive so the browser finishes the request.
 */
export function saveProgressKeepalive(
  episodeId: number,
  progressSeconds: number,
): void {
  try {
    void fetch(`/api/episodes/${episodeId}/progress`, {
      method: "POST",
      keepalive: true,
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        progress_seconds: progressSeconds,
      } satisfies ProgressRequest),
    }).catch(() => {
      // Best-effort only; the last periodic save stands.
    });
  } catch {
    // Best-effort only.
  }
}

export interface SetProgressVariables {
  episodeId: number;
  progressSeconds: number;
}

/** Write a manual resume marker (POST .../progress) and refresh title/home. */
export function useSetProgress() {
  const queryClient = useQueryClient();
  return useMutation<EpisodeOut, Error, SetProgressVariables>({
    mutationFn: ({ episodeId, progressSeconds }) =>
      api<EpisodeOut>(`/api/episodes/${episodeId}/progress`, {
        method: "POST",
        body: JSON.stringify({
          progress_seconds: progressSeconds,
        } satisfies ProgressRequest),
      }),
    onSuccess: (result, variables) => {
      queryClient.setQueryData(episodeQueryKey(variables.episodeId), result);
      void queryClient.invalidateQueries({ queryKey: ["title"] });
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
    },
  });
}

/**
 * Downloads-page complete-job Play action (legacy name kept for that
 * page's import). Runs the same tracked /play launch and owns the
 * by-mode success toast for that surface, whose caller only handles
 * errors.
 */
export function useOpenEpisodeJob() {
  const queryClient = useQueryClient();
  const toast = useToast();
  return useExternalPlayMutation<PlayResult, number>({
    mutationFn: (episodeId) =>
      api<PlayResult>(`/api/episodes/${episodeId}/play`, {
        method: "POST",
      }),
    onSuccess: (result) => {
      toast.success(playSuccessMessage(result));
      void queryClient.invalidateQueries({
        queryKey: playbackActiveQueryKey,
      });
    },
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

export function useHomeFeed() {
  return useQuery<HomeFeedOut>({
    queryKey: ["home-feed"],
    queryFn: () => api<HomeFeedOut>("/api/sources/home-feed"),
    staleTime: 5 * 60_000,
  });
}

export const categoriesQueryKey = ["circleftp-categories"] as const;

export function useCategories() {
  return useQuery<CategoryOut[]>({
    queryKey: categoriesQueryKey,
    queryFn: fetchCategories,
    staleTime: 30 * 60_000,
  });
}

export function useCategoryPosts(categoryId: number | null) {
  return useQuery<PostSummaryOut[]>({
    queryKey: ["category-posts", categoryId],
    queryFn: async () =>
      (
        await api<{ results: PostSummaryOut[] }>(
          `/api/sources/category-posts?category_id=${categoryId}`,
        )
      ).results,
    enabled: categoryId != null,
    staleTime: 5 * 60_000,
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
      void queryClient.invalidateQueries({ queryKey: ["global-search"] });
      void queryClient.invalidateQueries({ queryKey: ["move-journals"] });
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
      void queryClient.invalidateQueries({ queryKey: ["global-search"] });
      void queryClient.removeQueries({
        queryKey: titleQueryKey(variables.titleId),
      });
    },
  });
}

export interface DeleteFilesVariables {
  scope: DeleteFilesScope;
  titleId?: number | null;
  season?: number | null;
}

/**
 * Delete watched or unwatched episodes' library files
 * (POST /api/library/delete-files; entries and watched_at are kept).
 * Invalidates downloads, library stats, titles lists, and title detail
 * on success — episodes flip back to available server-side. Caller
 * toasts the outcome.
 */
export function useDeleteFiles() {
  const queryClient = useQueryClient();
  return useMutation<DeleteFilesOut, Error, DeleteFilesVariables>({
    mutationFn: (variables) =>
      api<DeleteFilesOut>("/api/library/delete-files", {
        method: "POST",
        body: JSON.stringify({
          scope: variables.scope,
          title_id: variables.titleId ?? null,
          season: variables.season ?? null,
        } satisfies DeleteFilesRequest),
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: downloadsQueryKey });
      void queryClient.invalidateQueries({ queryKey: libraryStatsQueryKey });
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
      void queryClient.invalidateQueries({ queryKey: ["title"] });
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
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
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
    },
  });
}

export interface SetTitleWatchedVariables {
  titleId: number;
  watched: boolean;
}

/** Bulk watched toggle for a whole title (POST /api/titles/{id}/watched),
 * mirroring useSetSeasonWatched invalidations; caller toasts `updated`. */
export function useSetTitleWatched() {
  const queryClient = useQueryClient();
  return useMutation<TitleWatchedOut, Error, SetTitleWatchedVariables>({
    mutationFn: ({ titleId, watched }) =>
      api<TitleWatchedOut>(`/api/titles/${titleId}/watched`, {
        method: "POST",
        body: JSON.stringify({ watched } satisfies WatchedRequest),
      }),
    onSettled: (_data, _error, variables) => {
      if (variables) {
        void queryClient.invalidateQueries({
          queryKey: titleQueryKey(variables.titleId),
        });
      }
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
    },
  });
}

/**
 * CircleFTP poster fallback for a title with no poster.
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
 * Lazy enrichment. Fire-and-forget from TitlePage's mount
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

export const settingsQueryKey = ["settings"] as const;
export const updateCheckQueryKey = ["update-check"] as const;

export function useSettings() {
  return useQuery<SettingsOut>({
    queryKey: settingsQueryKey,
    queryFn: () => api<SettingsOut>("/api/settings"),
  });
}

const DETECTED_PLAYER_LABELS: Record<string, string> = {
  vlc: "VLC",
  mpv: "mpv",
  mpc: "MPC",
  potplayer: "PotPlayer",
  smplayer: "SMPlayer",
  wmplayer: "Windows Media Player",
  other: "Other player",
};

/**
 * Human label for the external player a Play action will launch
 * ("VLC", or "your player" for the OS-default fallback), from the
 * shared settings detection. Play buttons must name their
 * destination visibly — never a bare "Play" that opens an app.
 */
export function useExternalPlayerLabel(): string {
  const settingsQuery = useSettings();
  const detected = settingsQuery.data?.detected;
  if (detected?.tracked && detected.binary) {
    const base = basenameOfPath(detected.binary)
      .replace(/\.[a-z0-9]+$/i, "")
      .toLowerCase();
    if (base.includes("vlc")) return "VLC";
    if (base.includes("mpv")) return "mpv";
    if (base.includes("potplayer")) return "PotPlayer";
    return base || "your player";
  }
  if (detected?.default_player) {
    return DETECTED_PLAYER_LABELS[detected.default_player] ?? detected.default_player;
  }
  return "your player";
}

export function useUpdateCheck() {
  return useQuery<UpdateCheckOut>({
    queryKey: updateCheckQueryKey,
    queryFn: () => api<UpdateCheckOut>("/api/settings/update-check"),
  });
}

/**
 * Settings PATCHes persist for the next restart (server reads its startup
 * singleton), so a refetch would snap the UI back to pre-save values.
 * Merge the returned fields into the settings cache instead (same pattern
 * as useUpdateDownloadLimits); `detected` refreshes on restart.
 */
export function useUpdatePlayer() {
  const queryClient = useQueryClient();
  return useMutation<PlayerSettingsPatchOut, Error, PlayerSettingsUpdate>({
    mutationFn: (update) =>
      api<PlayerSettingsPatchOut>("/api/settings/player", {
        method: "PATCH",
        body: JSON.stringify(update),
      }),
    onSuccess: (result, variables) => {
      queryClient.setQueryData<SettingsOut>(settingsQueryKey, (old) =>
        old
          ? {
              ...old,
              player_mode:
                variables.mode != null ? result.player_mode ?? old.player_mode : old.player_mode,
              player_path:
                "player_path" in variables ? result.player_path : old.player_path,
            }
          : old,
      );
      void queryClient.invalidateQueries({ queryKey: ["system-status"] });
    },
  });
}

export interface PlayerCandidateOut {
  mode: string;
  found: boolean;
  binary: string | null;
  source: string | null;
}

/** Live probe of every tracked player mode (VLC, mpv) on
 * this OS: PATH lookup everywhere, Windows install-location
 * probes on Windows, bundled mpv beside the executable. */
export function usePlayerDetections() {
  return useQuery<PlayerCandidateOut[]>({
    // Matches the server's 60s probe cache; Re-detect bypasses both
    // with ?fresh=1 (see PlayerPanel).
    staleTime: 60 * 1000,
    queryKey: ["player-detections"],
    queryFn: async () => {
      const data = await api<{ candidates: PlayerCandidateOut[] }>(
        "/api/settings/player/detections",
      );
      return data.candidates ?? [];
    },
  });
}

export function useTestPlayer() {
  return useMutation<PlayerTestOut, Error, PlayerTestRequest>({
    mutationFn: (request) =>
      api<PlayerTestOut>("/api/settings/player/test", {
        method: "POST",
        body: JSON.stringify(request),
      }),
  });
}

export interface LibraryMigrationStatus {
  state: "idle" | "pending" | "running" | "done" | "canceled" | "error";
  from_path: string;
  to_path: string;
  total: number;
  done: number;
  current: string;
  failures: Array<{ filename: string; error: string }>;
}

/** Library-move status. Polls only while a move is running (a
 * user-triggered job, not idle), so there is no idle-cost loop. */
export function useLibraryMigration() {
  return useQuery<LibraryMigrationStatus>({
    queryKey: ["library-migration"],
    queryFn: () => api<LibraryMigrationStatus>("/api/library/migration"),
    refetchInterval: (query) =>
      query.state.data?.state === "running" ? 2000 : false,
  });
}

export interface MoveJournalOut {
  id: number;
  kind: string;
  created_at: string;
  move_count: number;
  undone_at: string | null;
}

export interface UndoMoveOut {
  journal_id: number;
  kind: string;
  moved_back: number;
  titles_removed: number;
  errors: string[];
}

/** Recent file-move batches (imports and library migrations)
 * that can still be undone. */
export function useMoveJournals() {
  return useQuery<MoveJournalOut[]>({
    queryKey: ["move-journals"],
    queryFn: async () =>
      (await api<{ journals: MoveJournalOut[] }>("/api/imports/journal"))
        .journals,
  });
}

/** Reverse one journal batch: files move back, and (for imports)
 * untouched created titles are removed. */
export function useUndoMoveJournal() {
  const queryClient = useQueryClient();
  return useMutation<UndoMoveOut, Error, { id?: number }>({
    mutationFn: (request) =>
      api<UndoMoveOut>("/api/imports/undo", {
        method: "POST",
        body: JSON.stringify(request.id != null ? { id: request.id } : {}),
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["move-journals"] });
      void queryClient.invalidateQueries({ queryKey: ["titles"] });
      void queryClient.invalidateQueries({ queryKey: ["title"] });
      void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      void queryClient.invalidateQueries({ queryKey: downloadsQueryKey });
      void queryClient.invalidateQueries({ queryKey: libraryStatsQueryKey });
      void queryClient.invalidateQueries({ queryKey: settingsQueryKey });
      void queryClient.invalidateQueries({ queryKey: ["library-migration"] });
      void queryClient.invalidateQueries({ queryKey: ["global-search"] });
    },
  });
}

/** Queue a library move to run after the restart that applies the
 * new library path. */
export function usePlanLibraryMigration() {
  const queryClient = useQueryClient();
  return useMutation<
    { state: string; from_path: string; to_path: string },
    Error,
    { fromPath: string; toPath: string }
  >({
    mutationFn: (plan) =>
      api("/api/library/migration", {
        method: "POST",
        body: JSON.stringify({ from_path: plan.fromPath, to_path: plan.toPath }),
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["library-migration"] });
    },
  });
}

export interface SystemStatus {
  restart_required: boolean;
  restart_available: boolean;
  db_read_only?: boolean;
  db_schema_version?: number;
  db_latest_known?: number;
  legacy_config_ignored?: string[];
}

/** Whether saved settings are waiting on a process restart. */
export function useSystemStatus() {
  return useQuery<SystemStatus>({
    queryKey: ["system-status"],
    queryFn: () => api<SystemStatus>("/api/system/status"),
  });
}

/** Ask the server to relaunch itself (same path as the tray Restart
 * item), so restart-required settings apply without the terminal. */
export function useRestartServer() {
  return useMutation<{ state: string }, Error, void>({
    mutationFn: () =>
      api<{ state: string }>("/api/system/restart", {
        method: "POST",
        body: "{}",
      }),
  });
}

export function useUpdateLibrary() {
  const queryClient = useQueryClient();
  return useMutation<LibrarySettingsPatchOut, Error, { path: string }>({
    mutationFn: (update) =>
      api<LibrarySettingsPatchOut>("/api/settings/library", {
        method: "PATCH",
        body: JSON.stringify(update),
      }),
    onSuccess: (result) => {
      queryClient.setQueryData<SettingsOut>(settingsQueryKey, (old) =>
        old ? { ...old, library_path: result.library_path } : old,
      );
      void queryClient.invalidateQueries({ queryKey: ["system-status"] });
    },
  });
}

/** Server-side folder picker (POST /api/settings/library/pick): returns
 * the chosen path for the caller to fill its input (never auto-saves);
 * cancelled=true means the user closed the dialog. Failures (501 when no
 * picker is available headless, 502 on launcher error) surface as
 * ApiError details for inline display. */
export function usePickLibraryFolder() {
  return useMutation<LibraryPickOut, Error, { start?: string }>({
    mutationFn: (vars) =>
      api<LibraryPickOut>("/api/settings/library/pick", {
        method: "POST",
        body: JSON.stringify(vars?.start ? { start: vars.start } : {}),
        // The dialog waits on a human; the server caps it at 600s,
        // so budget just past that instead of the default 15s.
        timeoutMs: 610_000,
      }),
  });
}

export function useTmdbKey() {
  const queryClient = useQueryClient();
  return useMutation<TmdbSettingsPatchOut, Error, { api_key: string }>({
    mutationFn: (update) =>
      api<TmdbSettingsPatchOut>("/api/settings/tmdb", {
        method: "PATCH",
        body: JSON.stringify(update),
      }),
    onSuccess: (result) => {
      queryClient.setQueryData<SettingsOut>(settingsQueryKey, (old) =>
        old ? { ...old, tmdb_configured: result.configured } : old,
      );
      void queryClient.invalidateQueries({ queryKey: ["system-status"] });
    },
  });
}

/** Manual update check; the result becomes the update-check cache (the
 * banner and settings row share it). Fetch failures arrive as a 200 with
 * an `error` field — callers surface it inline. */
export function useUpdateCheckNow() {
  const queryClient = useQueryClient();
  return useMutation<UpdateCheckOut, Error, void>({
    mutationFn: () => api<UpdateCheckOut>("/api/settings/update-check/now", { method: "POST" }),
    onSuccess: (result) => {
      queryClient.setQueryData(updateCheckQueryKey, result);
    },
  });
}

/** Read-only tool probes for the welcome wizard's tools step. */
export function useToolsStatus() {
  return useQuery<ToolsOut>({
    queryKey: ["settings-tools"],
    queryFn: () => api<ToolsOut>("/api/settings/tools"),
  });
}

/** Persist the first-run completion flag (applies live, no restart). */
export function useSetOnboarded() {
  const queryClient = useQueryClient();
  return useMutation<OnboardingPatchOut, Error, boolean>({
    mutationFn: (onboarded) =>
      api<OnboardingPatchOut>("/api/settings/onboarding", {
        method: "PATCH",
        body: JSON.stringify({ onboarded }),
      }),
    onSuccess: (result) => {
      queryClient.setQueryData<SettingsOut>(settingsQueryKey, (old) =>
        old ? { ...old, onboarded: result.onboarded } : old,
      );
    },
  });
}

export const updateInstallStatusQueryKey = ["update-install-status"] as const;

/** Progress of the in-app update install the server accepted.
 * Polled only while an install is active (enabled by the caller);
 * refetching stops itself once a terminal state lands. */
export function useUpdateInstallStatus(enabled: boolean) {
  return useQuery<UpdateInstallStatusOut>({
    queryKey: updateInstallStatusQueryKey,
    queryFn: () => api<UpdateInstallStatusOut>("/api/settings/update-install/status"),
    enabled,
    refetchInterval: (query) => {
      const state = query.state.data?.state;
      return state === "downloading" || state === "installing" ? 1000 : false;
    },
  });
}

/** Prompt-to-install update: the server accepts the install and
 * runs it in the background (checksum-verified download, then the
 * Linux binary swap with backup + service restart, or the Windows
 * Setup installer launch). Track progress via
 * useUpdateInstallStatus. */
export function useInstallUpdate() {
  return useMutation<
    { state: string; from: string; to: string; backup_path: string },
    Error,
    void
  >({
    mutationFn: () =>
      api("/api/settings/update-install", { method: "POST", body: "{}" }),
  });
}

export function useSetUpdateCheckEnabled() {
  const queryClient = useQueryClient();
  return useMutation<UpdateCheckPatchOut, Error, { enabled: boolean }>({
    mutationFn: (update) =>
      api<UpdateCheckPatchOut>("/api/settings/update-check", {
        method: "PATCH",
        body: JSON.stringify(update),
      }),
    onSuccess: (result) => {
      queryClient.setQueryData<UpdateCheckOut>(updateCheckQueryKey, (old) =>
        old ? { ...old, enabled: result.enabled } : old,
      );
    },
  });
}
