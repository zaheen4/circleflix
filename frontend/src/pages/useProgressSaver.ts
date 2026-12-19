import { useCallback, useEffect, useRef, type RefObject } from "react";

import { saveProgressKeepalive, useSetProgress } from "../api/hooks";

const AUTO_SAVE_MS = 10_000;

export interface ProgressSaverDeps {
  episodeId: number | null;
  episodeIdValid: boolean;
  videoRef: RefObject<HTMLVideoElement | null>;
  endedRef: RefObject<boolean>;
}

/**
 * Progress persistence (DB stores absolute seconds; the element
 * timeline is absolute, so callers pass position directly). Saves
 * are suppressed until `resumeAppliedRef`
 * flips true — the page sets it after the mount's restore seek
 * (resume or audio-restore) has landed, otherwise a pause or
 * pagehide at currentTime=0 during load would overwrite the saved
 * progress with 0. The init effect flips it true when no restore
 * is needed, and seeked/canplay flip it after a restore.
 */
export function useProgressSaver({
  episodeId,
  episodeIdValid,
  videoRef,
  endedRef,
}: ProgressSaverDeps) {
  const resumeAppliedRef = useRef(false);
  const lastSavedRef = useRef(-1);
  const lastSaveAtRef = useRef(0);
  // Last position reported by timeupdate/seeked. The leave-time save
  // falls back to this when the element ref is already detached
  // (SPA unmount): reading `videoRef.current?.currentTime ?? 0`
  // there saved 0 and wiped the resume marker on Back navigation.
  const lastPositionRef = useRef(-1);
  const setProgress = useSetProgress();

  const saveProgress = useCallback(
    (position: number) => {
      if (!episodeIdValid || episodeId == null || endedRef.current) return;
      if (!resumeAppliedRef.current) return;
      if (!Number.isFinite(position)) return;
      const rounded = Math.floor(position);
      if (!Number.isFinite(rounded) || rounded < 0) return;
      lastPositionRef.current = rounded;
      if (rounded === lastSavedRef.current) return;
      lastSavedRef.current = rounded;
      lastSaveAtRef.current = performance.now();
      setProgress.mutate(
        { episodeId, progressSeconds: rounded },
        {
          onError: () => {
            if (lastSavedRef.current === rounded) lastSavedRef.current = -1;
          },
        },
      );
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps -- refs are stable
    [episodeId, episodeIdValid, setProgress],
  );

  /** Record the latest landed position for the leave-time fallback. */
  const trackPosition = useCallback((position: number) => {
    if (!Number.isFinite(position) || position < 0) return;
    lastPositionRef.current = Math.floor(position);
  }, []);

  /** Autosave gate used by timeupdate: save at most once per AUTO_SAVE_MS. */
  const maybeSaveProgress = useCallback(
    (position: number) => {
      if (performance.now() - lastSaveAtRef.current >= AUTO_SAVE_MS) {
        saveProgress(position);
      }
    },
    [saveProgress],
  );

  // Leave-time save: pagehide/beforeunload, visibilitychange to
  // hidden (mobile/background-tab discard paths may not fire
  // pagehide), plus unmount (SPA navigation shows neither event).
  // Same endpoint as useSetProgress, keepalive.
  useEffect(() => {
    if (!episodeIdValid) return;
    const save = () => {
      if (episodeId == null || endedRef.current) return;
      if (!resumeAppliedRef.current) return;
      const live = videoRef.current?.currentTime;
      // No element and nothing tracked: never invent position 0.
      if (live == null && lastPositionRef.current < 0) return;
      const position = Math.floor(live ?? lastPositionRef.current);
      if (!Number.isFinite(position) || position < 0) return;
      if (position === lastSavedRef.current) return;
      lastSavedRef.current = position;
      saveProgressKeepalive(episodeId, position);
    };
    const onHide = () => save();
    const onVisibilityChange = () => {
      if (document.visibilityState === "hidden") save();
    };
    window.addEventListener("pagehide", onHide);
    window.addEventListener("beforeunload", onHide);
    document.addEventListener("visibilitychange", onVisibilityChange);
    return () => {
      window.removeEventListener("pagehide", onHide);
      window.removeEventListener("beforeunload", onHide);
      document.removeEventListener("visibilitychange", onVisibilityChange);
      save();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- refs are stable
  }, [episodeId, episodeIdValid]);

  return { resumeAppliedRef, saveProgress, maybeSaveProgress, trackPosition };
}
