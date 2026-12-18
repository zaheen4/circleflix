import {
  useEffect,
  type Dispatch,
  type RefObject,
  type SetStateAction,
} from "react";

import { ApiError, api, type PrepareStatusOut } from "../api/client";
import {
  MAX_PREPARE_POLLS,
  PREPARE_GENERIC_ERROR,
  PREPARE_TIMEOUT_ERROR,
  activationOffset,
  hlsPlaylistUrl,
  playbackQuery,
  type HlsActivation,
  type PendingRestore,
  type PlayerStreamState,
  type PrepareRequest,
} from "./playerTimeline";

export interface PreparePollingDeps {
  prepareRequest: PrepareRequest | null;
  setPrepareRequest: Dispatch<SetStateAction<PrepareRequest | null>>;
  setPrepareStatus: Dispatch<SetStateAction<PrepareStatusOut | null>>;
  setIsPreparing: Dispatch<SetStateAction<boolean>>;
  setStreamState: Dispatch<SetStateAction<PlayerStreamState>>;
  setStreamInitialized: Dispatch<SetStateAction<boolean>>;
  setVideoError: Dispatch<SetStateAction<string | null>>;
  setPrepareError: Dispatch<SetStateAction<string | null>>;
  setActionError: Dispatch<SetStateAction<string | null>>;
  setRenditionAudio: Dispatch<SetStateAction<number | null>>;
  hlsOffsetRef: RefObject<number>;
  hlsFallbackRef: RefObject<string | null>;
  hlsActivationRef: RefObject<HlsActivation | null>;
  pendingRestoreRef: RefObject<PendingRestore | null>;
  resumeAppliedRef: RefObject<boolean>;
}

/**
 * Background preparation: POST starts (or reuses) the server
 * remux (mp4) or HLS segmenting (format=hls). Mp4 polls status on
 * a setTimeout chain; done mounts (first play) or remounts the
 * stream (audio switch) so the usual loadedmetadata restore
 * applies. HLS instead mounts in hls mode as soon as segmenting
 * starts (the attach effect owns the playlist). Errors surface
 * through prepareError. Transient poll failures keep polling.
 */
export function usePreparePolling(deps: PreparePollingDeps) {
  const {
    prepareRequest,
    setPrepareRequest,
    setPrepareStatus,
    setIsPreparing,
    setStreamState,
    setStreamInitialized,
    setVideoError,
    setPrepareError,
    setActionError,
    setRenditionAudio,
    hlsOffsetRef,
    hlsFallbackRef,
    hlsActivationRef,
    pendingRestoreRef,
    resumeAppliedRef,
  } = deps;

  useEffect(() => {
    if (!prepareRequest) return;
    const { episodeId: prepareEpisodeId, audio, initial, format, start } =
      prepareRequest;
    const isHlsRequest = format === "hls";
    let cancelled = false;
    let timeout: ReturnType<typeof setTimeout> | undefined;
    let polls = 0;

    const complete = () => {
      // Non-HLS activation landed: drop stale bucket tracking now
      // (a failed switch keeps the old bucket until this point).
      if (format === undefined) hlsOffsetRef.current = 0;
      // Fresh mount: drop any stale fatal error from a superseded
      // activation so it cannot block this stream from mounting.
      setVideoError(null);
      setPrepareStatus(null);
      setPrepareRequest(null);
      setIsPreparing(true);
      setStreamState((prev) => ({ audio, key: prev.key + 1 }));
      if (initial) setStreamInitialized(true);
    };

    const fail = (message: string) => {
      setPrepareStatus(null);
      setPrepareRequest(null);
      setIsPreparing(false);
      if (initial) {
        setPrepareError(message);
      } else {
        // Audio-switch preparation failed: keep the current stream
        // playing and surface the failure inline instead.
        pendingRestoreRef.current = null;
        resumeAppliedRef.current = true;
        setActionError(message);
      }
    };

    // Returns true when polling should continue.
    const handleStatus = (status: PrepareStatusOut): boolean => {
      if (status.state === "done") {
        complete();
        return false;
      }
      if (status.state === "error") {
        fail(status.error ?? PREPARE_GENERIC_ERROR);
        return false;
      }
      if (status.state === "cancelled") {
        fail(status.error ?? "Preparing this file was cancelled.");
        return false;
      }
      setPrepareStatus(status);
      return true;
    };

    const tick = async () => {
      if (cancelled) return;
      polls += 1;
      if (polls > MAX_PREPARE_POLLS) {
        fail(PREPARE_TIMEOUT_ERROR);
        return;
      }
      try {
        const status = await api<PrepareStatusOut>(
          `/api/playback/${prepareEpisodeId}/prepare-status${playbackQuery(audio, format, start)}`,
        );
        if (cancelled) return;
        if (!handleStatus(status)) return;
      } catch {
        if (cancelled) return;
        // Transient fetch failure: keep polling.
      }
      if (!cancelled) {
        timeout = setTimeout(() => void tick(), 1000);
      }
    };

    void (async () => {
      let started: PrepareStatusOut;
      try {
        started = await api<PrepareStatusOut>(
          `/api/playback/${prepareEpisodeId}/prepare${playbackQuery(audio, format, start)}`,
          { method: "POST" },
        );
      } catch (error) {
        if (cancelled) return;
        const detail = error instanceof ApiError ? error.detail : "";
        fail(
          detail && !/^Request failed with status \d+$/.test(detail)
            ? detail
            : PREPARE_GENERIC_ERROR,
        );
        return;
      }
      if (cancelled) return;
      if (isHlsRequest) {
        // HLS: do not wait for preparation to finish. Mount the
        // player in hls mode now; the attach effect attaches the
        // live playlist (503 until the first segment, retried by
        // hls.js/native playback) while segmenting continues.
        if (started.state === "error") {
          fail(started.error ?? PREPARE_GENERIC_ERROR);
          return;
        }
        if (started.state === "cancelled") {
          fail(started.error ?? "Preparing this file was cancelled.");
          return;
        }
        if (!initial) {
          // Audio switch: keep the old stream playing until the new
          // playlist actually serves; only then mount (which destroys
          // the old attach via cleanup). Probe timeout takes the
          // non-initial fail() path — old stream keeps playing.
          const playlistUrl = hlsPlaylistUrl(prepareEpisodeId, audio, start);
          const probeDeadline = Date.now() + 15000;
          let ready = false;
          while (!cancelled && Date.now() < probeDeadline) {
            try {
              const probe = await fetch(playlistUrl);
              if (probe.ok) {
                ready = true;
                break;
              }
            } catch {
              // Transient failure: retry until the deadline.
            }
            await new Promise((resolve) => setTimeout(resolve, 500));
          }
          if (cancelled) return;
          if (!ready) {
            fail(PREPARE_TIMEOUT_ERROR);
            return;
          }
        }
        hlsFallbackRef.current = null;
        // Fresh mount: drop any stale fatal error from a superseded
        // activation so it cannot block this stream from mounting.
        setVideoError(null);
        hlsOffsetRef.current = activationOffset(started, start ?? 0);
        hlsActivationRef.current = {
          episodeId: prepareEpisodeId,
          audio,
          initial,
          start: start ?? 0,
        };
        setPrepareStatus(null);
        setPrepareRequest(null);
        setStreamState((prev) => ({
          audio,
          key: prev.key + 1,
          format: "hls",
        }));
        setRenditionAudio(null);
        if (initial) setStreamInitialized(true);
        return;
      }
      if (!handleStatus(started)) return;
      timeout = setTimeout(() => void tick(), 1000);
    })();

    return () => {
      cancelled = true;
      if (timeout !== undefined) clearTimeout(timeout);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- setters/refs are stable
  }, [prepareRequest]);
}
