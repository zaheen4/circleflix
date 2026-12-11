import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import {
  api,
  type AddTitleRequest,
  type DownloadCreateOut,
  type DownloadJobOut,
  type DownloadLimitsOut,
  type DownloadLimitsUpdate,
  type EpisodeOut,
  type HomeOut,
  type ResolveOut,
  type ResolveRequest,
  type TitleDetailOut,
  type TitleKind,
  type TitleOut,
  type WatchedRequest,
} from "./client";

export const homeQueryKey = ["home"] as const;
export const titlesQueryKey = (params?: {
  kind?: TitleKind;
  q?: string;
}) => ["titles", params ?? {}] as const;
export const titleQueryKey = (id: number) => ["title", id] as const;
export const downloadsQueryKey = ["downloads"] as const;
export const downloadLimitsQueryKey = ["download-limits"] as const;

export function useHome() {
  return useQuery<HomeOut>({
    queryKey: homeQueryKey,
    queryFn: () => api<HomeOut>("/api/home"),
  });
}

export function useTitles(params?: { kind?: TitleKind; q?: string }) {
  const search = new URLSearchParams();
  if (params?.kind) {
    search.set("kind", params.kind);
  }
  if (params?.q) {
    search.set("q", params.q);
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

export function useDownloadLimits() {
  return useQuery<DownloadLimitsOut>({
    queryKey: downloadLimitsQueryKey,
    queryFn: () => api<DownloadLimitsOut>("/api/downloads/limits"),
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
