import { useEffect, useRef, type RefObject } from "react";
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
} from "./playerTimeline";

export interface PlayerShortcutsDeps {
  videoRef: RefObject<HTMLVideoElement | null>;
  episode: EpisodeOut | null | undefined;
  nextEpisode: EpisodeOut | null;
  prevEpisode: EpisodeOut | null;
  title: Pick<TitleOut, "id" | "name" | "year"> | null | undefined;
  navigate: NavigateFunction;
  resumeChoice: { target: number } | null;
  onResumeChoice: () => void;
  seekToAbsolute: (seconds: number) => void;
  showHint: (text: string) => void;
  onSeekFeedback: (deltaSeconds: number) => void;
  onToggleFullscreen: () => void;
  onToggleLoop: () => void;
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
  const swallowRef = useRef<{ view: Window; handler: (e: KeyboardEvent) => void } | null>(null);
  const {
    videoRef,
    episode,
    nextEpisode,
    prevEpisode,
    title,
    navigate,
    resumeChoice,
    onResumeChoice,
    seekToAbsolute,
    showHint,
    onSeekFeedback,
    onToggleFullscreen,
    onToggleLoop,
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
        } else if (target.tagName === "BUTTON" && target.getAttribute("role") === "radio") {
          targetKind = "radio";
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
      if (event.key === " ") {
        // Button/link/video Space activation fires on keyup; swallow
        // it so the toggle-play above is the only effect. Tracked so
        // unmount cleanup can remove a never-fired swallow listener.
        const view = event.view ?? window;
        const onUp = (up: KeyboardEvent) => {
          if (up.key === " ") {
            up.preventDefault();
            up.stopImmediatePropagation();
          }
          view.removeEventListener("keyup", onUp, { capture: true });
          if (swallowRef.current?.handler === onUp) swallowRef.current = null;
        };
        swallowRef.current = { view, handler: onUp };
        view.addEventListener("keyup", onUp, { once: true, capture: true });
      }

      // The resume gate owns the stage: behind it only toggle-play
      // (resume), Esc (handled by the gate), and help may act. Every
      // other key is inert so mute/speed/captions cannot change state
      // invisibly behind the dialog (critic P3-2, verified live).
      if (
        resumeChoice &&
        action.type !== "toggle-play" &&
        action.type !== "toggle-help"
      ) {
        return;
      }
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
          } else if (video.paused || video.ended) {
            void video.play().catch(() => {});
          } else {
            video.pause();
          }
          break;
        }
        case "seek-by": {
          seekToAbsolute(video.currentTime + action.seconds);
          if (!resumeChoice) {
            onSeekFeedback(action.seconds);
          }
          break;
        }
        case "seek-percent": {
          if (Number.isFinite(video.duration) && video.duration > 0) {
            // Percent is of the true full runtime (probe runtime when
            // known, else the current element duration).
            const fullDuration = fullDurationSeconds(
              episode?.runtime_seconds,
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
        case "toggle-loop": {
          onToggleLoop();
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
    return () => {
      document.removeEventListener("keydown", onKeyDown);
      const swallow = swallowRef.current;
      if (swallow) {
        swallow.view.removeEventListener("keyup", swallow.handler, { capture: true });
        swallowRef.current = null;
      }
    };
  }, [
    episode,
    onResumeChoice,
    onToggleCaptions,
    onToggleFullscreen,
    onToggleLoop,
    navigate,
    nextEpisode,
    prevEpisode,
    resumeChoice,
    seekToAbsolute,
    showHint,
    onSeekFeedback,
    title,
    onToggleShortcuts,
    onSaveFrame,
  ]);
}
