import { useEffect, useRef, type ReactNode } from "react";

import { useQueryClient } from "@tanstack/react-query";

import {
  subscribePlaybackActive,
  type EpisodeOut,
  type PlaybackActiveOut,
  type TitleDetailOut,
} from "./client";
import {
  episodeQueryKey,
  homeQueryKey,
  playbackActiveQueryKey,
} from "./hooks";

/**
 * Single shared SSE subscription for tracked external playback
 * (VLC/mpv), mounted once in App beside LiveJobsProvider. The
 * backend already polls the player and persists progress every
 * few seconds while a session is live; this provider pushes each
 * of those snapshots into the query cache so "Playing in VLC"
 * indicators clear and episode progress bars advance without a
 * page refresh (previously mount/focus refetch only).
 *
 * - Active snapshots replace the playback-active query wholesale.
 * - Position-bearing snapshots patch the episode's progress in
 *   cached title/episode queries (the DB write already happened
 *   server-side before the broadcast) and refresh Home, whose
 *   continue-watching fraction is derived server-side.
 * - Session end or playlist advance (previous episode gone or
 *   changed) invalidates title/home/titles/episode so watched
 *   state and final progress refetch from the DB.
 *
 * No polling: the EventSource is silent while nothing is playing.
 */
export function PlaybackLiveProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const prevRef = useRef<PlaybackActiveOut | null>(null);
  const prevRawRef = useRef<string | null>(null);

  useEffect(() => {
    const unsubscribe = subscribePlaybackActive((data) => {
      const raw = JSON.stringify(data);
      if (raw === prevRawRef.current) return;
      const prevEpisodeId = prevRef.current?.session?.episode_id ?? null;
      prevRef.current = data;
      prevRawRef.current = raw;

      queryClient.setQueryData(playbackActiveQueryKey, data);

      const session = data.session;
      const currentEpisodeId = session?.episode_id ?? null;

      if (
        session != null &&
        session.position_seconds != null &&
        Number.isFinite(session.position_seconds)
      ) {
        const episodeId = session.episode_id;
        const patchEpisode = (episode: EpisodeOut): EpisodeOut =>
          episode.id === episodeId
            ? {
                ...episode,
                progress_seconds: session.position_seconds,
                runtime_seconds:
                  session.runtime_seconds ?? episode.runtime_seconds,
              }
            : episode;
        queryClient.setQueriesData<TitleDetailOut>(
          { queryKey: ["title"] },
          (old) =>
            old == null || !old.episodes.some((ep) => ep.id === episodeId)
              ? old
              : { ...old, episodes: old.episodes.map(patchEpisode) },
        );
        queryClient.setQueryData<EpisodeOut>(
          episodeQueryKey(episodeId),
          (old) => (old == null ? old : patchEpisode(old)),
        );
        void queryClient.invalidateQueries({ queryKey: homeQueryKey });
      }

      if (prevEpisodeId != null && prevEpisodeId !== currentEpisodeId) {
        void queryClient.invalidateQueries({ queryKey: ["title"] });
        void queryClient.invalidateQueries({ queryKey: ["titles"] });
        void queryClient.invalidateQueries({ queryKey: homeQueryKey });
        void queryClient.invalidateQueries({
          queryKey: episodeQueryKey(prevEpisodeId),
        });
        if (currentEpisodeId != null) {
          void queryClient.invalidateQueries({
            queryKey: episodeQueryKey(currentEpisodeId),
          });
        }
      }
    });
    return unsubscribe;
  }, [queryClient]);

  return <>{children}</>;
}
