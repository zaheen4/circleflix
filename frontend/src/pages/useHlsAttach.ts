import { useCallback, useEffect, type Dispatch, type RefObject, type SetStateAction } from "react";

import {
  attachHlsSource,
  type HlsAttachResult,
} from "./hlsPlayback";
import { api, type PrepareStatusOut } from "../api/client";
import {
  hlsPlaylistUrl,
  playbackQuery,
  toAbsoluteTime,
  type HlsActivation,
  type PendingRestore,
  type PrepareRequest,
} from "./playerTimeline";

export type ActiveHlsAttach = Exclude<HlsAttachResult, { kind: "unsupported" }>;

export interface HlsAttachDeps {
  episodeId: number | null;
  streamAudio: number | null;
  streamFormat: "hls" | undefined;
  streamKey: number;
  videoRef: RefObject<HTMLVideoElement | null>;
  hlsOffsetRef: RefObject<number>;
  hlsActivationRef: RefObject<HlsActivation | null>;
  hlsFallbackRef: RefObject<string | null>;
  hlsAttachRef: RefObject<ActiveHlsAttach | null>;
  hlsPlayingRef: RefObject<boolean>;
  pendingRestoreRef: RefObject<PendingRestore | null>;
  setPrepareRequest: Dispatch<SetStateAction<PrepareRequest | null>>;
  setVideoError: Dispatch<SetStateAction<string | null>>;
  setRenditionAudio: Dispatch<SetStateAction<number | null>>;
}

/**
 * HLS attach lifecycle: attaches the live playlist to the <video>
 * element for hls-mode streams and owns the one-shot mp4 fallback
 * (`fallbackHlsToMp4`, returned for the native-error path). The
 * effect is keyed by stream key (the element remounts per key), so
 * cleanup destroys the previous attachment on audio switch,
 * episode change, fallback remount, and unmount. The
 * pending-restore seek in handleLoadedMetadata operates on this
 * same element.
 */
export function useHlsAttach(deps: HlsAttachDeps) {
  const {
    episodeId,
    streamAudio,
    streamFormat,
    streamKey,
    videoRef,
    hlsOffsetRef,
    hlsActivationRef,
    hlsFallbackRef,
    hlsAttachRef,
    hlsPlayingRef,
    pendingRestoreRef,
    setPrepareRequest,
    setVideoError,
    setRenditionAudio,
  } = deps;

  // HLS attach failed (unsupported at attach time, or a fatal error
  // before playback started): tear down and run the existing mp4
  // prepare flow for this activation, at most once per episode/audio.
  const fallbackHlsToMp4 = useCallback((activation: HlsActivation) => {
    const key = `${activation.episodeId}:${activation.audio}`;
    if (hlsFallbackRef.current === key) return;
    hlsFallbackRef.current = key;
    hlsAttachRef.current?.destroy();
    hlsAttachRef.current = null;
    setRenditionAudio(null);
    hlsPlayingRef.current = false;
    // The mp4 timeline is absolute: convert any pending restore
    // (window-relative while the bucket was active) back before
    // dropping the offset, so the remounted element seeks right.
    if (pendingRestoreRef.current) {
      pendingRestoreRef.current = {
        ...pendingRestoreRef.current,
        target: toAbsoluteTime(
          pendingRestoreRef.current.target,
          hlsOffsetRef.current,
        ),
      };
    }
    hlsOffsetRef.current = 0;
    // Stop the now-useless HLS encode instead of letting it run to
    // EOF in the background while the mp4 remux takes over.
    void api<PrepareStatusOut>(
      `/api/playback/${activation.episodeId}/prepare${playbackQuery(activation.audio, "hls", activation.start)}`,
      { method: "DELETE" },
    ).catch(() => {});
    setPrepareRequest({
      episodeId: activation.episodeId,
      audio: activation.audio,
      initial: activation.initial,
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps -- refs/setters are stable
  }, []);

  useEffect(() => {
    if (streamFormat !== "hls" || episodeId == null) return;
    const activation = hlsActivationRef.current;
    // Stale activation from a previous episode/audio: the new
    // activation's start will bump the key and re-run this effect.
    if (
      !activation ||
      activation.episodeId !== episodeId ||
      activation.audio !== streamAudio
    ) {
      return;
    }
    const video = videoRef.current;
    if (!video) return;
    hlsPlayingRef.current = false;
    // Pre-seek to the pending restore target before attach so
    // hls.js loads that fragment natively (see startPosition in
    // attachHlsSource) instead of seeking mid-load afterwards.
    const pendingTarget = pendingRestoreRef.current?.target;
    if (pendingTarget != null && pendingTarget > 0) {
      try {
        video.currentTime = pendingTarget;
      } catch {
        // Seeking before attach is best-effort.
      }
    }
    const resultHolder: { current: HlsAttachResult | null } = { current: null };
    let cancelled = false;
    let activeResult: ActiveHlsAttach | null = null;
    void attachHlsSource(
      video,
      hlsPlaylistUrl(activation.episodeId, activation.audio, activation.start),
      {
        onFatalError: () => {
          // Stale attach from a superseded activation (e.g. its
          // fatal lands during a restart gap): ignore entirely —
          // acting on current global state would destroy the new
          // attach and poison the player with a sticky error.
          if (hlsAttachRef.current !== resultHolder.current) return;
          if (!hlsPlayingRef.current) {
            fallbackHlsToMp4(activation);
          } else {
            // Already playing: surface the failure instead of
            // yanking the current stream into a remux restart.
            hlsAttachRef.current?.destroy();
            hlsAttachRef.current = null;
            setVideoError("Playback stopped unexpectedly. Please try again.");
          }
        },
      },
    )
      .then((result) => {
        if (result.kind === "unsupported") {
          if (!cancelled) fallbackHlsToMp4(activation);
          return;
        }
        if (cancelled) {
          // Cleanup won the race while the library was loading:
          // tear the late attach down immediately.
          result.destroy();
          return;
        }
        resultHolder.current = result;
        activeResult = result;
        hlsAttachRef.current = result;
      })
      .catch(() => {
        if (!cancelled) fallbackHlsToMp4(activation);
      });
    return () => {
      cancelled = true;
      activeResult?.destroy();
      if (activeResult && hlsAttachRef.current === activeResult) {
        hlsAttachRef.current = null;
      }
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- refs are stable
  }, [
    episodeId,
    fallbackHlsToMp4,
    streamAudio,
    streamFormat,
    streamKey,
  ]);

  return { fallbackHlsToMp4 };
}
