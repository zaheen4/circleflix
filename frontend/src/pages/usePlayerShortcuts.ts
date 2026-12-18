import { useEffect, type RefObject } from "react";
import type { NavigateFunction } from "react-router-dom";

import type { EpisodeOut, TitleOut } from "../api/client";
import { playPath } from "../lib/format";
import {
  nextPlaybackRate,
  playerKeyAction,
  type PlayerKeyEventLike,
} from "./playerKeyboard";
import {
  fullDurationSeconds,
  persistPlaybackRate,
  persistVolume,
  seekNeedsRestart,
  startOverNeedsBucketRestart,
} from "./playerTimeline";

export interface PlayerShortcutsDeps {
  videoRef: RefObject<HTMLVideoElement | null>;
  hlsOffsetRef: RefObject<number>;
  episode: EpisodeOut | null | undefined;
  nextEpisode: EpisodeOut | null;
  prevEpisode: EpisodeOut | null;
  title: Pick<TitleOut, "id" | "name" | "year"> | null | undefined;
  navigate: NavigateFunction;
  resumeChoice: { target: number } | null;
  onResumeChoice: () => void;
  onRestartAtResume: (seconds: number) => void;
  seekToAbsolute: (seconds: number) => void;
  bufferedEnd: number;
  duration: number;
  showHint: (text: string) => void;
  onToggleFullscreen: () => void;
  onToggleCaptions: () => void;
  onToggleShortcuts: () => void;
  onSaveFrame: () => void;
}

/**
 * Player keyboard shortcuts (see playerKeyboard.ts for the keymap).
 * The pure mapper guards modified combos, editable/select targets,
 * and Space/K on focused interactive elements (which keep native
 * handling, so playback never double-toggles).
 */
export function usePlayerShortcuts(deps: PlayerShortcutsDeps) {
  const {
    videoRef,
    hlsOffsetRef,
    episode,
    nextEpisode,
    prevEpisode,
    title,
    navigate,
    resumeChoice,
    onResumeChoice,
    onRestartAtResume,
    seekToAbsolute,
    bufferedEnd,
    duration,
    showHint,
    onToggleFullscreen,
    onToggleCaptions,
    onToggleShortcuts,
    onSaveFrame,
  } = deps;

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      const target = event.target as HTMLElement | null;
      let targetKind: PlayerKeyEventLike["targetKind"] = "other";
      if (target) {
        if (
          target.tagName === "INPUT" &&
          (target as HTMLInputElement).type === "range"
        ) {
          targetKind = "range";
        } else if (
          target.tagName === "INPUT" ||
          target.tagName === "TEXTAREA" ||
          target.isContentEditable
        ) {
          targetKind = "editable";
        } else if (target.tagName === "SELECT") {
          targetKind = "select";
        } else if (target.tagName === "BUTTON") {
          targetKind = "button";
        } else if (target.tagName === "A") {
          targetKind = "link";
        } else if (target === videoRef.current) {
          targetKind = "video";
        }
      }
      const action = playerKeyAction({
        key: event.key,
        repeat: event.repeat,
        ctrlKey: event.ctrlKey,
        metaKey: event.metaKey,
        altKey: event.altKey,
        targetKind,
      });
      if (!action) return;
      event.preventDefault();

      if (action.type === "toggle-help") {
        onToggleShortcuts();
        return;
      }
      if (action.type === "next-episode") {
        if (nextEpisode && title) {
          navigate(playPath(nextEpisode, title));
        }
        return;
      }
      if (action.type === "prev-episode") {
        if (prevEpisode && title) {
          navigate(playPath(prevEpisode, title));
        }
        return;
      }

      const video = videoRef.current;
      if (!video) return;

      switch (action.type) {
        case "toggle-play": {
          if (resumeChoice) {
            // Space/K while the resume choice is pending resumes,
            // via the same path as the Resume button.
            onResumeChoice();
          } else if (video.ended && startOverNeedsBucketRestart(hlsOffsetRef.current)) {
            // Replay in bucket mode restarts at the episode
            // beginning via a fresh bucket-0 activation.
            onRestartAtResume(0);
          } else if (video.paused || video.ended) {
            void video.play().catch(() => {});
          } else {
            video.pause();
          }
          break;
        }
        case "seek-by": {
          const absTarget =
            hlsOffsetRef.current + video.currentTime + action.seconds;
          const willRestart = seekNeedsRestart(
            absTarget,
            hlsOffsetRef.current,
            bufferedEnd,
            duration,
          );
          seekToAbsolute(absTarget);
          if (!willRestart && !resumeChoice) {
            showHint(
              `${action.seconds > 0 ? "+" : "-"}${Math.abs(action.seconds)}s`,
            );
          }
          break;
        }
        case "seek-percent": {
          if (Number.isFinite(video.duration) && video.duration > 0) {
            // Percent is of the true full runtime (probe runtime when
            // known, else offset + current element duration).
            const fullDuration = fullDurationSeconds(
              episode?.runtime_seconds,
              hlsOffsetRef.current,
              video.duration,
            );
            seekToAbsolute((action.percent / 100) * fullDuration);
            showHint(`${action.percent}%`);
          }
          break;
        }
        case "volume-step": {
          const nextVolume = Math.min(
            1,
            Math.max(0, Math.round((video.volume + action.delta) * 100) / 100),
          );
          video.volume = nextVolume;
          if (action.delta > 0 && video.muted) {
            video.muted = false;
          }
          persistVolume(video.volume);
          showHint(`Volume ${Math.round(video.volume * 100)}%`);
          break;
        }
        case "toggle-mute": {
          video.muted = !video.muted;
          persistVolume(video.volume);
          showHint(video.muted ? "Muted" : "Unmuted");
          break;
        }
        case "save-frame": {
          onSaveFrame();
          break;
        }
        case "toggle-fullscreen": {
          onToggleFullscreen();
          break;
        }
        case "toggle-captions": {
          onToggleCaptions();
          break;
        }
        case "toggle-pip": {
          if (document.pictureInPictureElement) {
            void document.exitPictureInPicture().catch(() => {});
          } else if (video.requestPictureInPicture) {
            void video
              .requestPictureInPicture()
              .then(() => {
                showHint("Picture in picture");
              })
              .catch(() => {});
          }
          break;
        }
        case "speed-step": {
          video.playbackRate = nextPlaybackRate(
            video.playbackRate,
            action.direction,
          );
          persistPlaybackRate(video.playbackRate);
          showHint(`${video.playbackRate}x`);
          break;
        }
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [
    episode,
    onResumeChoice,
    onToggleCaptions,
    onToggleFullscreen,
    navigate,
    nextEpisode,
    prevEpisode,
    onRestartAtResume,
    resumeChoice,
    seekToAbsolute,
    showHint,
    title,
    bufferedEnd,
    duration,
    onToggleShortcuts,
    onSaveFrame,
  ]);
}
