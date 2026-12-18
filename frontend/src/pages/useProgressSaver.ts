import { useCallback, useEffect, useRef, type RefObject } from "react";

import { saveProgressKeepalive, useSetProgress } from "../api/hooks";
import { toAbsoluteTime } from "./playerTimeline";

const AUTO_SAVE_MS = 10_000;

export interface ProgressSaverDeps {
  episodeId: number | null;
  episodeIdValid: boolean;
  videoRef: RefObject<HTMLVideoElement | null>;
  hlsOffsetRef: RefObject<number>;
  endedRef: RefObject<boolean>;
}

/**
 * Progress persistence (DB stores absolute seconds; callers pass
 * element time). Saves are suppressed until `resumeAppliedRef`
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
  hlsOffsetRef,
  endedRef,
}: ProgressSaverDeps) {
  const resumeAppliedRef = useRef(false);
  const lastSavedRef = useRef(-1);
  const lastSaveAtRef = useRef(0);
  const setProgress = useSetProgress();

  const saveProgress = useCallback(
    (position: number) => {
      if (!episodeIdValid || episodeId == null || endedRef.current) return;
      if (!resumeAppliedRef.current) return;
      if (!Number.isFinite(position)) return;
      // Callers pass element time; the DB stores absolute seconds.
      const rounded = Math.floor(toAbsoluteTime(position, hlsOffsetRef.current));
      if (!Number.isFinite(rounded) || rounded < 0) return;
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
      const elementPosition = Math.floor(videoRef.current?.currentTime ?? 0);
      if (!Number.isFinite(elementPosition) || elementPosition < 0) return;
      // Element time -> absolute seconds for storage/dedupe.
      const position = Math.floor(
        toAbsoluteTime(elementPosition, hlsOffsetRef.current),
      );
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

  return { resumeAppliedRef, saveProgress, maybeSaveProgress };
}
