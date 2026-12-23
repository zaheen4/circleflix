import { AnimatePresence } from "motion/react";
import {
  ArrowLeft,
  Captions,
  Loader2,
  Play,
  RotateCcw,
} from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ChangeEvent,
  type CSSProperties,
  type PointerEvent,
} from "react";
import { useNavigate, useParams, useSearchParams } from "react-router-dom";

import {
  ApiError,
  api,
  type EpisodeOut,
  type PlaybackTrackOut,
  type PlaybackTracksOut,
  type PrepareStatusOut,
  type TitleDetailOut,
} from "../api/client";
import {
  playSuccessMessage,
  useEpisode,
  usePlaybackTracks,
  usePlayEpisode,
  useSetWatched,
  useTitle,
} from "../api/hooks";
import { Button } from "../components/Button";
import { EmptyState } from "../components/EmptyState";
import { useToast } from "../components/Toast";
import {
  episodeCleanName,
  episodeCode,
  episodeDisplayName,
  formatResumeAt,
  formatDuration,
  posterUrl,
  playPath,
  titlePath,
} from "../lib/format";
import {
  attachHlsSource,
  hlsPlaybackSupported,
  type HlsAttachResult,
} from "./hlsPlayback";
import {
  doubleTapSeekDelta,
  tapRegion,
  type TapRegion,
} from "./playerGestures";
import {
  cueAtTime,
  frameSlot,
  frameUrl,
  parseStoryboard,
  previewStyle,
  type StoryboardCue,
} from "./trickplay";
import { PLAYBACK_RATES } from "./playerKeyboard";
import { usePlayerShortcuts } from "./usePlayerShortcuts";
import { useHlsAttach, type ActiveHlsAttach } from "./useHlsAttach";
import { usePreparePolling } from "./usePreparePolling";
import { useProgressSaver } from "./useProgressSaver";
import { useUpNextCountdown } from "./useUpNextCountdown";
import {
  CenterPlayButton,
  ChaptersPanel,
  FatalErrorPanel,
  LoadingPlayer,
  MissingToolPanel,
  PrepareOverlay,
  PrepareProgress,
  PreparingChip,
  ResumePrompt,
  SUBTITLE_SIZES,
  SeekFeedback,
  type SeekFeedbackState,
  Seekbar,
  SettingsPopover,
  TransportBar,
  UpNextBar,
  formatPlayerTime,
  trackLabel,
} from "./player-panels";

export {
  formatPlayerTime,
  PrepareProgress,
  SUBTITLE_SIZES,
} from "./player-panels";
import {
  fullDurationSeconds,
  hlsPlaylistUrl,
  persistPlaybackRate,
  persistVolume,
  playbackQuery,
  preferredAudioIndex,
  storedAudioLangPrefs,
  storedPlaybackRate,
  storedVolume,
  type HlsActivation,
  type PendingRestore,
  type PlayerStreamState,
  persistAutoplayNext,
  persistSubtitlePref,
  preferredSubtitleFromLangPrefs,
  preferredSubtitleValue,
  storedSubtitleLangPrefs,
  storedAutoplayNext,
  storedSubtitlePref,
  subtitlePrefKey,
  trackDisplayLabel,
  type PrepareRequest,
} from "./playerTimeline";
import { scheduleUserPrefsSync } from "../api/prefsSync";

export {
  formatEpisodeTrackSummary,
  fullDurationSeconds,
  languageName,
  preferredSubtitleFromLangPrefs,
  preferredSubtitleValue,
  persistAudioLangPrefs,
  persistSubtitleLangPrefs,
  preferredAudioIndex,
  storedAudioLangPrefs,
  storedPlaybackRate,
  storedSubtitleLangPrefs,
  storedVolume,
  trackDisplayLabel,
  trackQualifier,
} from "./playerTimeline";

// AUTO_SAVE_MS now lives in useProgressSaver.ts.

// Keep-next-ready prepare fires once playback enters its final
// stretch (or ends, whichever first) so the next episode's remux
// is warm by the time it is opened.
const KEEP_NEXT_REMAINING_SEC = 300;

// PendingRestore now lives in playerTimeline.ts.

interface ResolvedEpisode {
  title: TitleDetailOut;
  episode: EpisodeOut;
}

// PrepareRequest / HlsActivation now live in playerTimeline.ts.

// ActiveHlsAttach now lives in useHlsAttach.ts.

// MAX_PREPARE_POLLS / PREPARE_* errors now live in playerTimeline.ts.

/** Client mirror of the backend's browser-native test. */
export function isBrowserNativeTracks(tracks: PlaybackTracksOut): boolean {
  return (
    tracks.container === "mp4" &&
    tracks.video_codec === "h264" &&
    tracks.audio.every((track) => track.codec === "aac")
  );
}

/**
 * First downloaded episode after `currentId` in (season, number)
 * order, or null when there is none (series finale, movie).
 * A missing season counts as season 1 and a missing number sorts
 * last, mirroring the backend download-next ordering
 * (downloads.nextEpisodeLess) so both keep-next paths agree.
 * Powers the on-ended/near-end background prepare and the
 * ended-state "Play next episode" affordance.
 */
export function findNextDownloadedEpisode<
  T extends Pick<EpisodeOut, "id" | "season_number" | "number" | "status">,
>(episodes: T[], currentId: number | null): T | null {
  if (currentId == null) return null;
  const ordered = [...episodes].sort((a, b) => {
    const season = (a.season_number ?? 1) - (b.season_number ?? 1);
    if (season !== 0) return season;
    const number = (a.number ?? Infinity) - (b.number ?? Infinity);
    if (number !== 0) return number;
    return a.id - b.id;
  });
  const index = ordered.findIndex((entry) => entry.id === currentId);
  if (index < 0) return null;
  return ordered.slice(index + 1).find((entry) => entry.status === "downloaded") ?? null;
}

/**
 * Last downloaded episode before `currentId` in (season, number)
 * order, or null when there is none (series premiere, movie).
 * Mirrors {@link findNextDownloadedEpisode} ordering exactly.
 */
export function findPrevDownloadedEpisode<
  T extends Pick<EpisodeOut, "id" | "season_number" | "number" | "status">,
>(episodes: T[], currentId: number | null): T | null {
  if (currentId == null) return null;
  const ordered = [...episodes].sort((a, b) => {
    const season = (a.season_number ?? 1) - (b.season_number ?? 1);
    if (season !== 0) return season;
    const number = (a.number ?? Infinity) - (b.number ?? Infinity);
    if (number !== 0) return number;
    return a.id - b.id;
  });
  const index = ordered.findIndex((entry) => entry.id === currentId);
  if (index < 0) return null;
  return (
    ordered
      .slice(0, index)
      .reverse()
      .find((entry) => entry.status === "downloaded") ?? null
  );
}

/**
 * Label for the ended-state next-episode button: the next episode's
 * code and display name when known, else the generic text.
 */
export function nextEpisodeLabel(
  episode: Pick<EpisodeOut, "season_number" | "number" | "name" | "filename">,
): string {
  const displayName = episodeDisplayName(episode);
  const parts = [episodeCode(episode), displayName].filter(
    (part) => part && part !== "Untitled episode",
  );
  return parts.length > 0 ? `Play next: ${parts.join(" ")}` : "Play next episode";
}

export function formatPrepareEta(etaSeconds: number | null): string | null {
  if (etaSeconds == null || !Number.isFinite(etaSeconds)) return null;
  const seconds = Math.max(0, Math.round(etaSeconds));
  if (seconds < 60) return `about ${seconds}s left`;
  return `about ${Math.round(seconds / 60)}m left`;
}

// formatPlayerTime now lives in player-panels.tsx (re-exported
// below the imports so existing importers keep working).

/**
 * Timeline position (percent) of a chapter starting at absolute
 * `startAbs` within `duration`. Null when outside the timeline
 * (or when the duration/inputs are unusable).
 */
export function chapterMarkerPercent(
  startAbs: number,
  duration: number,
): number | null {
  if (
    !Number.isFinite(startAbs) ||
    !Number.isFinite(duration) ||
    duration <= 0
  ) {
    return null;
  }
  const pct = (startAbs / duration) * 100;
  if (pct < 0 || pct > 100) return null;
  return Math.min(100, Math.max(0, pct));
}

/**
 * Ordinal of a stream index within the ordered audio stream list —
 * the hls.js audioTrack index for rendition switches. The master
 * playlist's EXT-X-MEDIA order is the probe's audio order (the same
 * order as tracks.audio), so ordinals line up with manifest tracks.
 * -1 when the stream is absent.
 */
export function audioRenditionOrdinal(
  streamIndex: number,
  audioStreamIndices: number[],
): number {
  return audioStreamIndices.indexOf(streamIndex);
}

// fullDurationSeconds now lives in playerTimeline.ts (re-exported
// below the imports so existing importers keep working).

/**
 * Whether a saved position is far enough in to be worth an explicit
 * resume/start-over choice instead of a silent seek.
 */
export function shouldOfferResume(
  savedSeconds: number,
  runtimeSeconds?: number | null,
): boolean {
  if (!Number.isFinite(savedSeconds) || savedSeconds < 10) return false;
  // Seconds from the end: resuming lands straight on the ended
  // screen, so let playback finish naturally into Up Next instead.
  if (
    runtimeSeconds != null &&
    Number.isFinite(runtimeSeconds) &&
    runtimeSeconds - savedSeconds < 30
  ) {
    return false;
  }
  return true;
}

/**
 * Whether a pending restore seek must wait: the known duration
 * can lag the target before metadata settles, and seeking now
 * would clamp to the edge. NaN duration is not a deferral —
 * attempt the seek as usual.
 */
export function shouldDeferPendingSeek(target: number, duration: number): boolean {
  return Number.isFinite(target) && Number.isFinite(duration) && target > duration;
}

// SUBTITLE_SIZES now lives in player-panels.tsx (re-exported below
// the imports so existing importers keep working).

/** Cue font size for a subtitle-size value; unknown/null use Default. */
export function subtitleSizeCue(value: string | null): string {
  return (
    SUBTITLE_SIZES.find((size) => size.value === value)?.cue ??
    SUBTITLE_SIZES.find((size) => size.value === "default")!.cue
  );
}

const SUBTITLE_SIZE_STORAGE_KEY = "circleflix-player-subtitle-size";

// SPEED/VOLUME storage keys and the stored/persist helpers now
// live in playerTimeline.ts (re-exported below the imports).

// Audio-language preference helpers now live in playerTimeline.ts.

/**
 * Download filename for a saved frame, grouped for scanning:
 * ISO-style capture timestamp, slugified title (+ episode code),
 * and the absolute playback position (h-mm-ss) — e.g.
 * "2026-12-18T10-45-12_dune-part-two_s01e01_0-29.jpg". The
 * timestamp prefix keeps same-title/same-position captures
 * distinct and sorts Downloads chronologically; underscores
 * separate the groups (dashes stay inside them).
 */
export function frameSaveFilename(
  titleName: string,
  code: string,
  absSeconds: number,
  now: Date = new Date(),
): string {
  const slug = (text: string): string =>
    text
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-+|-+$/g, "");
  const pad = (n: number) => String(n).padStart(2, "0");
  const stampPart = `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}T${pad(now.getHours())}-${pad(now.getMinutes())}-${pad(now.getSeconds())}`;
  const parts = [stampPart, slug(titleName), slug(code), formatPlayerTime(absSeconds).replace(/:/g, "-")].filter(
    Boolean,
  );
  return `${parts.length > 0 ? parts.join("_") : "frame"}.jpg`;
}

function initialSubtitleSize(): string {
  try {
    const stored = localStorage.getItem(SUBTITLE_SIZE_STORAGE_KEY);
    const match = SUBTITLE_SIZES.find((size) => size.value === stored);
    return match ? match.value : "default";
  } catch {
    return "default";
  }
}

// PrepareProgress now lives in player-panels.tsx (re-exported
// below the imports so existing importers keep working).

function streamUrl(
  episodeId: number,
  audio: number | null,
  defaultAudio: number | null,
): string {
  const base = `/api/playback/${episodeId}/stream.mp4`;
  return audio != null && audio !== defaultAudio
    ? `${base}?audio=${audio}`
    : base;
}

/** `?audio=…&format=hls&start=…` query for prepare/prepare-status/cancel calls. */
// playbackQuery / hlsPlaylistUrl now live in playerTimeline.ts.

function mimeSupported(mime: string): boolean {
  try {
    if (
      typeof MediaSource !== "undefined" &&
      MediaSource.isTypeSupported?.(mime)
    ) {
      return true;
    }
  } catch {
    // Fall through to canPlayType.
  }
  try {
    return document.createElement("video").canPlayType(mime) !== "";
  } catch {
    return false;
  }
}

/**
 * Returns a display label when the reported video codec family is one
 * this browser cannot decode (probed before any stream is attached);
 * null means attempt playback (supported, or unknown/null codec —
 * the remux may still produce a playable file).
 */
function unsupportedVideoCodecLabel(videoCodec: string | null): string | null {
  const normalized = videoCodec?.trim().toLowerCase() ?? "";
  if (!normalized) return null;
  const candidates: Record<string, { label: string; mimes: string[] }> = {
    h264: {
      label: "H.264",
      mimes: [
        'video/mp4; codecs="avc1.640028"',
        'video/mp4; codecs="avc1.42E01E"',
        "video/mp4",
      ],
    },
    hevc: {
      label: "HEVC",
      mimes: [
        'video/mp4; codecs="hvc1.1.6.L153.B0"',
        'video/mp4; codecs="hev1.1.6.L153.B0"',
        'video/mp4; codecs="hvc1"',
        'video/mp4; codecs="hev1"',
      ],
    },
    av1: {
      label: "AV1",
      mimes: [
        'video/mp4; codecs="av01.0.05M.08"',
        'video/mp4; codecs="av01.0.04M.08"',
      ],
    },
    vp9: {
      label: "VP9",
      mimes: ['video/webm; codecs="vp9"', 'video/mp4; codecs="vp09.00.10.08"'],
    },
    vp8: { label: "VP8", mimes: ['video/webm; codecs="vp8"'] },
  };
  const family =
    normalized === "avc" || normalized === "h264"
      ? "h264"
      : normalized === "hevc" || normalized === "h265"
        ? "hevc"
        : normalized === "av1"
          ? "av1"
          : normalized === "vp9" || normalized === "vp09"
            ? "vp9"
            : normalized === "vp8" || normalized === "vp08"
              ? "vp8"
              : null;
  if (!family) return null;
  const { label, mimes } = candidates[family];
  return mimes.some(mimeSupported) ? null : label;
}

// LANGUAGE_NAMES/languageName/trackLabel now live in
// player-panels.tsx (trackLabel imported back for <track> labels).

function srclangFor(language: string | null): string {
  if (language && /^[A-Za-z]{2,3}([_-][A-Za-z0-9]+)*$/.test(language.trim())) {
    return language.trim().replace("_", "-");
  }
  return "und";
}

function videoErrorDetail(code: number, message: string): string {
  // MediaError.message is engine-specific: Firefox surfaces raw codes
  // like "NS_ERROR_DOM_MEDIA_METADATA_ERR (0x806e0006)", which mean
  // nothing to users next to the plain-language detail. Drop coded
  // messages; keep human-readable ones (e.g. Chrome's).
  const cleaned = message.trim();
  const isCoded =
    /(^|\s)(NS_ERROR|DOM_EXCEPTION|MEDIA_[A-Z_]+)/.test(cleaned) ||
    /\(0x[0-9a-f]+\)$/i.test(cleaned);
  const suffix = cleaned && !isCoded ? ` ${cleaned}` : "";
  switch (code) {
    case 2:
      return `The browser couldn't load the video stream.${suffix}`;
    case 3:
      return `This file's video or audio couldn't be decoded in the browser.${suffix}`;
    case 4:
      return `This file's format or codec isn't supported in the browser.${suffix}`;
    default:
      return `The video failed to load (error ${code}).${suffix}`;
  }
}

// selectClassName now lives in player-panels.tsx with the popover.

/**
 * Built-in browser player: custom transport controls over the
 * seekable stream (file-mode `/stream.mp4` or HLS segments),
 * subtitle/audio track
 * selectors, and reuse of the existing progress/watched/external-play
 * APIs. The served file's timeline is the content timeline, so the
 * element time is the position everywhere: native seeking needs no
 * reload, resume is a plain `currentTime` seek on loadedmetadata, and
 * an audio switch only re-requests the file with `?audio=` and
 * restores `currentTime` frame-accurately. Progress saves are
 * suppressed until each restore seek has landed, unsupported video
 * codecs are gated before a stream is attached, and only
 * server-convertible subtitle tracks are offered.
 */
export function PlayerPage() {
  const { episodeId: episodeIdParam } = useParams<{ episodeId: string }>();
  const [searchParams] = useSearchParams();
  const navigate = useNavigate();
  const toast = useToast();
  const queryClient = useQueryClient();

  // Slugged segments ("10-s01e10", "1-mr-robot-2015") prefix-parse
  // to the numeric id; plain numeric forms parse identically. The
  // finite guards below reject non-numeric junk (parseInt -> NaN).
  const episodeId = episodeIdParam ? parseInt(episodeIdParam, 10) : null;
  const episodeIdValid = episodeId != null && Number.isFinite(episodeId);
  const titleParam = searchParams.get("title") ?? searchParams.get("title_id");
  const titleId = titleParam ? parseInt(titleParam, 10) : null;
  const titleIdValid = titleId != null && Number.isFinite(titleId);

  const episodeQuery = useEpisode(episodeIdValid ? episodeId : null);
  // Direct links carry no ?title=; fall back to the episode's own
  // title_id once the episode itself has resolved.
  const titleQuery = useTitle(
    titleIdValid ? titleId : (episodeQuery.data?.title_id ?? null),
  );
  const tracksQuery = usePlaybackTracks(episodeIdValid ? episodeId : null);
  const setWatched = useSetWatched();
  const playEpisode = usePlayEpisode();

  const resolved = useMemo<ResolvedEpisode | null>(() => {
    if (!episodeIdValid) return null;
    if (titleQuery.data) {
      const episode =
        titleQuery.data.episodes.find((entry) => entry.id === episodeId) ?? null;
      if (episode) return { title: titleQuery.data, episode };
    }
    const cached = queryClient.getQueriesData<TitleDetailOut>({
      queryKey: ["title"],
    });
    for (const [, title] of cached) {
      if (!title) continue;
      const episode = title.episodes.find((entry) => entry.id === episodeId);
      if (episode) return { title, episode };
    }
    return null;
  }, [episodeId, episodeIdValid, queryClient, titleQuery.data]);
  // Direct /play/:id loads (no ?title=, cold query cache) resolve the
  // episode through its own endpoint so resume state is never guessed.
  const episode = resolved?.episode ?? episodeQuery.data ?? null;
  const title = resolved?.title ?? null;
  const nextEpisode = useMemo(
    () => (title ? findNextDownloadedEpisode(title.episodes, episodeId) : null),
    [title, episodeId],
  );
  const prevEpisode = useMemo(
    () => (title ? findPrevDownloadedEpisode(title.episodes, episodeId) : null),
    [title, episodeId],
  );

  const tracks = tracksQuery.data;
  const chapters = tracks?.chapters ?? [];
  const [audioLangPrefs] = useState<string[]>(storedAudioLangPrefs);
  const defaultAudioIndex = tracks
    ? preferredAudioIndex(tracks.audio, audioLangPrefs)
    : null;

  // Capture the saved resume position once, before any of our own
  // periodic saves refetch the title and move progress_seconds.
  const resumeRef = useRef<number | null>(null);
  if (resumeRef.current == null && episode) {
    resumeRef.current = episode.progress_seconds > 0 ? episode.progress_seconds : 0;
  }

  const videoRef = useRef<HTMLVideoElement | null>(null);
  const pendingRestoreRef = useRef<PendingRestore | null>(null);
  const endedRef = useRef(false);
  const watchedSentRef = useRef(false);
  const streamInitForRef = useRef<number | null>(null);
  // Episode for which the resume/start-over choice was already made,
  // so the initial restore is offered at most once per mount.
  const resumeChoiceMadeRef = useRef<number | null>(null);

  // Current HLS attachment + the activation that started it; the
  // fallback guard keys the at-most-once mp4 fallback per episode/audio.
  const hlsAttachRef = useRef<ActiveHlsAttach | null>(null);
  const hlsActivationRef = useRef<HlsActivation | null>(null);
  const hlsFallbackRef = useRef<string | null>(null);
  const hlsPlayingRef = useRef(false);
  // Progress saving (incl. the resumeAppliedRef suppression latch
  // the init/seeked/canplay code flips) lives in useProgressSaver.
  const { resumeAppliedRef, saveProgress, maybeSaveProgress, trackPosition } =
    useProgressSaver({
      episodeId,
      episodeIdValid,
      videoRef,
      endedRef,
    });
  // Element key (episode+stream key) whose transport defaults
  // (persisted volume/rate) were already applied to the element.
  const transportDefaultsAppliedRef = useRef<string | null>(null);
  const rateAppliedRef = useRef<string | null>(null);
  // Episode whose storyboard fetch was already attempted (once per
  // episode; reset on episode change via the cleanup effect below).
  const storyboardTriedRef = useRef<number | null>(null);
  // On-demand frame fallback (used only while storyboardCues is
  // null): per-episode slot->URL cache, in-flight dedupe set, the
  // debounce timer, and the latest hover position.
  const frameCacheRef = useRef<Map<number, string>>(new Map());
  const frameInflightRef = useRef<Set<number>>(new Set());
  const frameDebounceRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const frameHoverRef = useRef<{ abs: number; pct: number } | null>(null);
  const frameEpisodeRef = useRef<number | null>(null);
  // Double-tap seek gesture tracking on the video wrapper.
  const tapDownRef = useRef<{ x: number; y: number; timeMs: number } | null>(
    null,
  );
  const lastTapRef = useRef<{ region: TapRegion; timeMs: number } | null>(
    null,
  );
  const selectedSubRef = useRef<string>("off");
  const savedCaptionsRef = useRef<string | null>(null);
  const keyHintTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const seekFeedbackTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(
    null,
  );
  // Touch edge-tap disambiguation: a single edge tap's play/pause is
  // delayed one double-tap window so the second tap can seek without
  // a pause/play flash (YouTube mobile pattern). Mouse/pen taps and
  // centre taps keep the instant stage-click toggle.
  const pendingEdgeTapTimerRef = useRef<ReturnType<typeof setTimeout> | null>(
    null,
  );
  const edgeTapSuppressUntilRef = useRef(0);
  // Long-press 2x (YouTube pattern) + fullscreen vertical-swipe
  // volume: one pointer-session record shared by both gestures.
  const longPressRef = useRef<{
    tracking: boolean;
    timer: ReturnType<typeof setTimeout> | null;
    active: boolean;
    prevRate: number;
    element: HTMLVideoElement | null;
    startX: number;
    startY: number;
    startVolume: number;
    swipeActive: boolean;
    scrubActive: boolean;
    scrubStartTime: number;
    scrubTarget: number;
  }>({
    tracking: false,
    timer: null,
    active: false,
    prevRate: 1,
    element: null,
    startX: 0,
    startY: 0,
    startVolume: 1,
    swipeActive: false,
    scrubActive: false,
    scrubStartTime: 0,
    scrubTarget: 0,
  });

  const [streamState, setStreamState] = useState<PlayerStreamState>({
    audio: null,
    key: 0,
  });
  // Audio chosen via an in-place HLS rendition switch. Kept apart
  // from streamState.audio on purpose: changing streamState.audio
  // re-runs the attach effect, whose cleanup destroys the live
  // hls.js attachment (legacy switches remount through a new key).
  const [renditionAudio, setRenditionAudio] = useState<number | null>(null);
  const [streamInitialized, setStreamInitialized] = useState(false);
  const [isPreparing, setIsPreparing] = useState(true);
  const [isPaused, setIsPaused] = useState(true);
  const [isEnded, setIsEnded] = useState(false);
  const [videoError, setVideoError] = useState<string | null>(null);
  const [codecError, setCodecError] = useState<string | null>(null);
  const [prepareError, setPrepareError] = useState<string | null>(null);
  const [prepareRequest, setPrepareRequest] = useState<PrepareRequest | null>(
    null,
  );
  const [prepareStatus, setPrepareStatus] = useState<PrepareStatusOut | null>(
    null,
  );
  const [actionError, setActionError] = useState<string | null>(null);
  const [selectedSub, setSelectedSub] = useState<string>("off");
  const [subtitleSize, setSubtitleSize] = useState<string>(initialSubtitleSize);
  const [resumeChoice, setResumeChoice] = useState<{ target: number } | null>(
    null,
  );
  const [keyHint, setKeyHint] = useState<string | null>(null);
  const [gestureHintDismissed, setGestureHintDismissed] = useState(false);
  const [seekFeedback, setSeekFeedback] = useState<SeekFeedbackState | null>(
    null,
  );
  const [isBuffering, setIsBuffering] = useState(false);
  const [longPressSpeed, setLongPressSpeed] = useState(false);
  const [showChapters, setShowChapters] = useState(false);
  const [showSettings, setShowSettings] = useState(false);
  const [isFullscreen, setIsFullscreen] = useState(false);
  useEffect(() => {
    const onFullscreenChange = () =>
      setIsFullscreen(Boolean(document.fullscreenElement));
    onFullscreenChange();
    document.addEventListener("fullscreenchange", onFullscreenChange);
    return () =>
      document.removeEventListener("fullscreenchange", onFullscreenChange);
  }, []);
  const [chromeVisible, setChromeVisible] = useState(true);
  const chromeTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const transportPinnedRef = useRef(false);
  const panelDismissedAtRef = useRef(0);
  const settingsPopoverRef = useRef<HTMLDivElement | null>(null);
  const stageRef = useRef<HTMLDivElement | null>(null);
  const [stageEl, setStageEl] = useState<HTMLDivElement | null>(null);
  const handleStageRef = useCallback((el: HTMLDivElement | null) => {
    stageRef.current = el;
    setStageEl(el);
  }, []);
  const chaptersTriggerRef = useRef<HTMLSpanElement | null>(null);
  const chaptersPanelRef = useRef<HTMLDivElement | null>(null);
  const settingsTriggerRef = useRef<HTMLSpanElement | null>(null);
  const [storyboardCues, setStoryboardCues] = useState<StoryboardCue[] | null>(
    null,
  );
  const [storyboardPreview, setStoryboardPreview] = useState<{
    cue: StoryboardCue;
    pct: number;
    abs: number;
  } | null>(null);
  // Parallel to storyboardPreview: shown only while cues are null
  // (sprite previews take precedence once cues load).
  const [framePreview, setFramePreview] = useState<{
    url: string;
    pct: number;
    abs: number;
  } | null>(null);
  // Custom transport state, synced from the <video> element by the
  // stream-key effect below (the element remounts per stream key).
  const [transport, setTransport] = useState(() => ({
    currentTime: 0,
    duration: 0,
    volume: storedVolume(),
    muted: false,
    playbackRate: storedPlaybackRate(),
    bufferedEnd: 0,
  }));
  const [pipAvailable, setPipAvailable] = useState(false);
  const [loop, setLoop] = useState(false);
  const [aspect, setAspect] = useState("auto");
  const [autoplayNext, setAutoplayNext] = useState(() => storedAutoplayNext());
  const [scrubPreview, setScrubPreview] = useState<{
    delta: number;
    target: number;
  } | null>(null);
  const [videoBox, setVideoBox] = useState<{ w: number; h: number } | null>(
    null,
  );
  const lastPointerTypeRef = useRef("");

  const showHint = useCallback((text: string) => {
    setKeyHint(text);
    if (keyHintTimeoutRef.current != null) {
      clearTimeout(keyHintTimeoutRef.current);
    }
    keyHintTimeoutRef.current = setTimeout(() => {
      setKeyHint(null);
      keyHintTimeoutRef.current = null;
    }, 1200);
  }, []);

  // Accumulated seek feedback: rapid same-direction seeks within
  // the visible window add up (+10s, +20s, …) like YouTube/Netflix.
  const seekFeedbackRef = useRef<SeekFeedbackState | null>(null);
  const showSeekFeedback = useCallback((deltaSeconds: number) => {
    setGestureHintDismissed(true);
    if (deltaSeconds === 0) return;
    const side = deltaSeconds > 0 ? "right" : "left";
    const prev = seekFeedbackRef.current;
    const totalSeconds =
      prev && prev.side === side
        ? prev.totalSeconds + deltaSeconds
        : deltaSeconds;
    const next: SeekFeedbackState = {
      side,
      totalSeconds,
      burst: (prev?.burst ?? 0) + 1,
    };
    seekFeedbackRef.current = next;
    setSeekFeedback(next);
    if (seekFeedbackTimeoutRef.current != null) {
      clearTimeout(seekFeedbackTimeoutRef.current);
    }
    // Accumulated totals get a longer read window (audit F21).
    const holdMs = Math.abs(totalSeconds) > 10 ? 1100 : 750;
    seekFeedbackTimeoutRef.current = setTimeout(() => {
      seekFeedbackRef.current = null;
      setSeekFeedback(null);
      seekFeedbackTimeoutRef.current = null;
    }, holdMs);
  }, []);

  const cancelPendingEdgeTap = useCallback(() => {
    if (pendingEdgeTapTimerRef.current != null) {
      clearTimeout(pendingEdgeTapTimerRef.current);
      pendingEdgeTapTimerRef.current = null;
    }
    edgeTapSuppressUntilRef.current = 0;
  }, []);

  // End a long-press/swipe pointer session: restore the pre-hold
  // rate on the same element, persist a swiped volume, and keep the
  // click that follows the release from toggling playback.
  const finishLongPress = useCallback(
    (restore: boolean) => {
      const lp = longPressRef.current;
      if (lp.timer != null) {
        clearTimeout(lp.timer);
        lp.timer = null;
      }
      lp.tracking = false;
      lp.scrubActive = false;
      if (lp.active) {
        lp.active = false;
        setLongPressSpeed(false);
        if (restore && lp.element && videoRef.current === lp.element) {
          lp.element.playbackRate = lp.prevRate;
        }
        edgeTapSuppressUntilRef.current = performance.now() + 400;
      }
      if (lp.swipeActive) {
        lp.swipeActive = false;
        const video = videoRef.current;
        if (restore && video) persistVolume(video.volume);
        edgeTapSuppressUntilRef.current = performance.now() + 400;
      }
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps -- refs stable
    [],
  );

  useEffect(() => {
    return () => {
      if (keyHintTimeoutRef.current != null) {
        clearTimeout(keyHintTimeoutRef.current);
        keyHintTimeoutRef.current = null;
      }
      if (seekFeedbackTimeoutRef.current != null) {
        clearTimeout(seekFeedbackTimeoutRef.current);
        seekFeedbackTimeoutRef.current = null;
      }
      if (pendingEdgeTapTimerRef.current != null) {
        clearTimeout(pendingEdgeTapTimerRef.current);
        pendingEdgeTapTimerRef.current = null;
      }
      if (longPressRef.current.timer != null) {
        clearTimeout(longPressRef.current.timer);
        longPressRef.current.timer = null;
      }
    };
  }, []);

  // Overlay chrome auto-hide: visible while paused/ended/preparing,
  // a panel is open, focus is inside the transport, or the pointer
  // moved over the stage within the last 2.5s while playing.
  const chromePinnedByState =
    isPaused ||
    isEnded ||
    isPreparing ||
    !!resumeChoice ||
    showSettings ||
    showChapters;
  const armChromeAutoHide = useCallback(() => {
    if (chromeTimeoutRef.current != null) {
      clearTimeout(chromeTimeoutRef.current);
    }
    chromeTimeoutRef.current = setTimeout(() => {
      chromeTimeoutRef.current = null;
      setChromeVisible(false);
    }, 2500);
  }, []);
  useEffect(() => {
    if (chromePinnedByState || transportPinnedRef.current) {
      if (chromeTimeoutRef.current != null) {
        clearTimeout(chromeTimeoutRef.current);
        chromeTimeoutRef.current = null;
      }
      setChromeVisible(true);
      return;
    }
    armChromeAutoHide();
    return () => {
      if (chromeTimeoutRef.current != null) {
        clearTimeout(chromeTimeoutRef.current);
        chromeTimeoutRef.current = null;
      }
    };
  }, [armChromeAutoHide, chromePinnedByState]);

  const handleStagePointerMove = (event: PointerEvent<HTMLDivElement>) => {
    setChromeVisible(true);
    if (!chromePinnedByState && !transportPinnedRef.current) {
      armChromeAutoHide();
    }
    const lp = longPressRef.current;
    if (!lp.tracking || lp.active) return;
    const dx = event.clientX - lp.startX;
    const dy = event.clientY - lp.startY;
    if (!lp.swipeActive && Math.hypot(dx, dy) >= 12) {
      // Movement abandons tap/long-press; in fullscreen a mostly
      // vertical touch drag becomes swipe-volume (inline, the same
      // drag must keep scrolling the page, so it stays inert).
      if (lp.timer != null) {
        clearTimeout(lp.timer);
        lp.timer = null;
      }
      if (
        isFullscreen &&
        event.pointerType !== "mouse" &&
        Math.abs(dy) >= 12 &&
        Math.abs(dy) > Math.abs(dx)
      ) {
        lp.swipeActive = true;
      } else if (
        !lp.scrubActive &&
        event.pointerType !== "mouse" &&
        resumeChoice == null &&
        Math.abs(dx) >= 12 &&
        Math.abs(dx) > Math.abs(dy)
      ) {
        const video = videoRef.current;
        if (video) {
          lp.scrubActive = true;
          lp.scrubStartTime = video.currentTime;
        }
      }
    }
    if (lp.scrubActive) {
      const video = videoRef.current;
      if (!video) return;
      const dur = video.duration;
      const rect = event.currentTarget.getBoundingClientRect();
      if (Number.isFinite(dur) && dur > 0 && rect.width > 0) {
        const delta = (dx / rect.width) * dur * 0.5;
        const target = Math.min(
          Math.max(0, lp.scrubStartTime + delta),
          dur,
        );
        lp.scrubTarget = target;
        setScrubPreview({ delta: target - lp.scrubStartTime, target });
      }
      return;
    }
    if (lp.swipeActive) {
      const video = videoRef.current;
      if (!video) return;
      const volume = Math.min(1, Math.max(0, lp.startVolume - dy / 180));
      video.volume = volume;
      if (volume > 0) video.muted = false;
      showHint(`Volume ${Math.round(volume * 100)}%`);
    }
  };

  // Player panels (settings/chapters/shortcuts): Escape closes the
  // topmost open panel (local handler; the keyboard map has no Esc
  // binding to conflict — this fixes the Chapters Esc defect where
  // the panel could only be dismissed by re-clicking its trigger).
  // Outside pointerdown closes the settings popover as before.
  useEffect(() => {
    if (!showSettings && !showChapters) return;
    const onPointerDown: (event: globalThis.PointerEvent) => void = (
      event,
    ) => {
      const target = event.target as Node;
      // Radix Select popups render in a body portal: pointerdowns
      // inside them are "outside" the panel DOM, and closing here
      // killed the panel mid-selection (the finicky settings bug).
      if (
        (event.target as Element).closest?.(
          "[data-radix-popper-content-wrapper]",
        )
      ) {
        return;
      }
      const closesSettings =
        !settingsPopoverRef.current?.contains(target) &&
        !settingsTriggerRef.current?.contains(target);
      const closesChapters =
        !chaptersPanelRef.current?.contains(target) &&
        !chaptersTriggerRef.current?.contains(target);
      if (
        (showSettings && closesSettings) ||
        (showChapters && closesChapters)
      ) {
        panelDismissedAtRef.current = Date.now();
      }
      if (closesSettings) setShowSettings(false);
      if (closesChapters) setShowChapters(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      if (showChapters) setShowChapters(false);
      else setShowSettings(false);
    };
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [showSettings, showChapters]);

  // Panel focus contract: on open, remember the invoking element and
  // move focus to the panel's first control; on close (any path),
  // return focus to the invoker, falling back to the trigger buttons
  // when the invoker unmounted (e.g. settings -> shortcuts handoff).
  const openPanelKey = showChapters
    ? "chapters"
    : showSettings
      ? "settings"
      : null;
  const prevOpenPanelKeyRef = useRef<string | null>(null);
  const panelReturnFocusRef = useRef<HTMLElement | null>(null);
  useEffect(() => {
    if (openPanelKey && prevOpenPanelKeyRef.current !== openPanelKey) {
      if (!prevOpenPanelKeyRef.current) {
        panelReturnFocusRef.current =
          document.activeElement instanceof HTMLElement
            ? document.activeElement
            : null;
      }
      const root =
        openPanelKey === "chapters"
          ? chaptersPanelRef.current
          : settingsPopoverRef.current;
      root
        ?.querySelector<HTMLElement>(
          'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])',
        )
        ?.focus({ preventScroll: true });
    }
    if (!openPanelKey && prevOpenPanelKeyRef.current) {
      const stored = panelReturnFocusRef.current;
      const triggerFor = (key: string | null) =>
        (key === "chapters"
          ? chaptersTriggerRef.current
          : settingsTriggerRef.current
        )?.querySelector<HTMLElement>("button");
      const fallbackButton = triggerFor(prevOpenPanelKeyRef.current);
      // body is never a valid return target (programmatic opens
      // capture it); fall through to the boolean trigger button.
      const target =
        stored && stored !== document.body && stored.isConnected
          ? stored
          : fallbackButton;
      target?.focus({ preventScroll: true });
    }
    prevOpenPanelKeyRef.current = openPanelKey;
  }, [openPanelKey]);

  // Auto-advance to the next episode when the player's own
  // autoplay-next setting is on (decoupled from the title's
  // auto-download-next, which only guarantees the file exists);
  // replay (handlePlay) clears isEnded below, which disables the
  // countdown through `enabled`.
  const upNext = useUpNextCountdown({
    enabled: isEnded && !!nextEpisode && autoplayNext,
    episodeKey: nextEpisode ? `${episodeId}->${nextEpisode.id}` : null,
    onFire: () => {
      if (nextEpisode && title)
        navigate(playPath(nextEpisode, title));
    },
  });

  // Stream init (and therefore any progress save) waits until the
  // episode — and with it the saved resume position — is resolved.
  // Initializing against resume 0 would overwrite saved progress.
  const episodeResolutionPending =
    episodeIdValid && !episode && episodeQuery.isPending;
  const episodeResolutionFailed =
    episodeIdValid && !episode && episodeQuery.isError;

  // Only server-convertible subtitle tracks can be offered/rendered;
  // pre-flag responses (convertible undefined) count as convertible.
  const selectableSubtitles = useMemo(
    () => tracks?.subtitles.filter((track) => track.convertible !== false) ?? [],
    [tracks],
  );

  useEffect(() => {
    if (!episodeIdValid || !tracks || episodeResolutionPending) return;
    if (episodeId == null) return;
    if (streamInitForRef.current === episodeId) return;
    // Never initialize (or mark resume applied) before the episode's
    // saved position has been captured.
    if (resumeRef.current == null) return;
    streamInitForRef.current = episodeId;
    const unsupportedCodec = unsupportedVideoCodecLabel(tracks.video_codec);
    if (unsupportedCodec) {
      setCodecError(
        `Your browser can't decode ${unsupportedCodec} video, so this file can't play in the browser.`,
      );
      return;
    }
    const resume = resumeRef.current ?? 0;
    const defaultSub = tracks.subtitles.find(
      (track) => track.default && track.convertible !== false,
    );
    // Preserve a user-enabled subtitle across remounts/episodes:
    // a stored preference (matched by language+title, never index)
    // wins, then the live session selection, then the ordered
    // Settings subtitle-language list, then the file default.
    const currentSub = selectedSubRef.current;
    const langPrefs = storedSubtitleLangPrefs();
    const prefValue =
      preferredSubtitleValue(
        selectableSubtitles,
        storedSubtitlePref(),
        langPrefs,
      ) ??
      preferredSubtitleFromLangPrefs(selectableSubtitles, langPrefs);
    const subValue =
      prefValue ??
      (currentSub !== "off" &&
      selectableSubtitles.some((track) => String(track.index) === currentSub)
        ? currentSub
        : defaultSub
          ? String(defaultSub.index)
          : "off");
    selectedSubRef.current = subValue;
    setSelectedSub(subValue);
    // The VOD timeline is absolute: the resume restore seeks the
    // element directly to the saved position (segments encode on
    // demand around it).
    const hlsProbe = videoRef.current ?? document.createElement("video");
    const useHls =
      !isBrowserNativeTracks(tracks) && hlsPlaybackSupported(hlsProbe);
    if (resume > 0) {
      pendingRestoreRef.current = {
        target: resume,
        wasPlaying: false,
        initial: true,
      };
      resumeAppliedRef.current = false;
    } else {
      resumeAppliedRef.current = true;
    }
    if (isBrowserNativeTracks(tracks)) {
      setStreamState({ audio: defaultAudioIndex, key: 0 });
      setIsPreparing(true);
      setStreamInitialized(true);
    } else {
      // Non-native files: request HLS segmenting for instant start
      // when this browser can play HLS (kind decided at attach
      // time); otherwise the existing remux-then-play flow. The
      // polling effect mounts the player once preparation is done
      // (mp4) or once segmenting has started (hls).
      setPrepareError(null);
      setPrepareStatus(null);
      setIsPreparing(true);
      setPrepareRequest({
        episodeId,
        audio: defaultAudioIndex,
        initial: true,
        format: useHls ? "hls" : undefined,
      });
    }
  }, [
    defaultAudioIndex,
    episodeResolutionPending,
    episodeId,
    episodeIdValid,
    tracks,
  ]);
  // Background preparation polling lives in usePreparePolling.
  usePreparePolling({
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
    hlsFallbackRef,
    hlsActivationRef,
    pendingRestoreRef,
    resumeAppliedRef,
  });
  // HLS attach lifecycle (attach effect + mp4 fallback) lives in
  // useHlsAttach; the fallback callback is also used by the
  // native-error path in handleVideoError below.
  const { fallbackHlsToMp4 } = useHlsAttach({
    episodeId,
    streamAudio: streamState.audio,
    streamFormat: streamState.format,
    streamKey: streamState.key,
    videoRef,
    hlsActivationRef,
    hlsFallbackRef,
    hlsAttachRef,
    hlsPlayingRef,
    pendingRestoreRef,
    setPrepareRequest,
    setVideoError,
    setRenditionAudio,
  });

  const currentPosition = useCallback((): number => {
    return videoRef.current?.currentTime ?? 0;
  }, []);

  // saveProgress + leave-time saving now live in useProgressSaver (above).

  /** Reload the file stream for a new audio track (or retry), restoring
   * the current position once the new source's metadata arrives. */
  const reloadStream = useCallback(
    (target: number, options: { audio?: number | null; wasPlaying?: boolean } = {}) => {
      if (!episodeIdValid) return;
      pendingRestoreRef.current = {
        target,
        wasPlaying: options.wasPlaying ?? false,
      };
      // Suppress saves until the restore seek lands on the new source.
      resumeAppliedRef.current = false;
      setVideoError(null);
      setPrepareError(null);
      setPrepareRequest(null);
      setPrepareStatus(null);
      setIsPreparing(true);
      setStreamState((prev) => ({
        audio: options.audio !== undefined ? options.audio : prev.audio,
        key: prev.key + 1,
      }));
    },
    [episodeIdValid],
  );

  const applySubtitleSelection = useCallback(() => {
    const video = videoRef.current;
    if (!video) return;
    const selected = selectedSubRef.current;
    Array.from(video.textTracks).forEach((textTrack, index) => {
      const subtitle = selectableSubtitles[index];
      if (!subtitle) return;
      textTrack.mode =
        selected === "off"
          ? "disabled"
          : String(subtitle.index) === selected
            ? "showing"
            : "hidden";
    });
  }, [selectableSubtitles]);

  useEffect(() => {
    selectedSubRef.current = selectedSub;
    applySubtitleSelection();
  }, [applySubtitleSelection, selectedSub]);

  // A pending resume choice belongs to the episode it was offered
  // for; navigating elsewhere discards it (the next episode's
  // initial restore decides afresh via resumeChoiceMadeRef).
  useEffect(() => {
    return () => {
      setResumeChoice(null);
      storyboardTriedRef.current = null;
      tapDownRef.current = null;
      lastTapRef.current = null;
      setStoryboardCues(null);
      setStoryboardPreview(null);
      frameCacheRef.current.clear();
      frameInflightRef.current.clear();
      frameHoverRef.current = null;
      frameEpisodeRef.current = null;
      if (frameDebounceRef.current != null) {
        clearTimeout(frameDebounceRef.current);
        frameDebounceRef.current = null;
      }
      setFramePreview(null);
    };
  }, [episodeId]);

  // Post-seek play with recovery: Firefox rejects the play() issued
  // right after a seek with AbortError ("interrupted by a call to
  // load()"), and swallowing it left Start Over/Resume paused at
  // the target with the gate gone — reading as a crash. Retry once
  // when the seek lands (canplay) or after a short delay, then hint.
  const playFromGate = useCallback(() => {
    const video = videoRef.current;
    if (!video) return;
    let retried = false;
    const cleanup = () => {
      video.removeEventListener("canplay", retry);
      window.clearTimeout(timer);
    };
    const retry = () => {
      if (retried) return;
      retried = true;
      cleanup();
      if (!video.paused) return;
      video.play().catch(() => {
        showHint("Couldn't start playback — press play");
      });
    };
    const timer = window.setTimeout(retry, 1200);
    video.addEventListener("canplay", retry);
    video.play().then(
      () => cleanup(),
      (error) => {
        if (error instanceof DOMException && error.name === "AbortError") {
          return; // retry above drives recovery
        }
        cleanup();
        showHint("Couldn't start playback — press play");
      },
    );
  }, [showHint]);

  const handleResumeChoice = useCallback(() => {
    const video = videoRef.current;
    if (!video || !resumeChoice) return;
    resumeChoiceMadeRef.current = episodeId;
    setResumeChoice(null);
    pendingRestoreRef.current = {
      target: resumeChoice.target,
      wasPlaying: true,
      initial: true,
    };
    try {
      video.currentTime = resumeChoice.target;
    } catch {
      // Seeking to the restore point is best-effort.
    }
    playFromGate();
  }, [episodeId, resumeChoice, playFromGate]);

  // Esc on the resume gate == Resume (safe default: dismissing a
  // prompt must never erase the saved position).
  useEffect(() => {
    if (!resumeChoice) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        handleResumeChoice();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [resumeChoice, handleResumeChoice]);


  // Seek to an absolute source position: the VOD timeline is
  // absolute, so every seek is a plain element seek (the server
  // encodes the target segment on demand; hls.js fetches it
  // transparently). Play state is preserved by the element.
  // While the resume choice is pending the overlay owns seeks.
  const seekToAbsolute = useCallback(
    (absTarget: number) => {
      if (resumeChoice) return;
      const video = videoRef.current;
      if (!video) return;
      const dur = video.duration;
      const target = Number.isFinite(dur) && dur > 0
        ? Math.min(Math.max(0, absTarget), dur)
        : Math.max(0, absTarget);
      try {
        video.currentTime = target;
      } catch {
        // Seeking is best-effort.
      }
      // Seek-away-from-end: leaving the last seconds clears the
      // ended state, which hides the Up Next card and stops its
      // countdown (the hook is enabled by isEnded). Seeks landing
      // near the end keep the ended state.
      if (
        endedRef.current &&
        Number.isFinite(dur) &&
        dur > 0 &&
        target < dur - 15
      ) {
        endedRef.current = false;
        setIsEnded(false);
      }
    },
    [resumeChoice],
  );

  const handleStartOverChoice = useCallback(() => {
    const video = videoRef.current;
    if (!video || !resumeChoice) return;
    resumeChoiceMadeRef.current = episodeId;
    setResumeChoice(null);
    pendingRestoreRef.current = { target: 0, wasPlaying: true, initial: true };
    try {
      video.currentTime = 0;
    } catch {
      // Seeking to the start is best-effort.
    }
    saveProgress(0);
    playFromGate();
  }, [episodeId, resumeChoice, saveProgress, playFromGate]);

  // Persist a user subtitle choice by language+title key (or the
  // "off" sentinel) so it survives episodes and sessions; tracks
  // with no language/title clear the preference instead.
  const persistSubtitleSelection = useCallback(
    (value: string) => {
      if (value === "off") {
        persistSubtitlePref("off");
        return;
      }
      const track = selectableSubtitles.find(
        (t) => String(t.index) === value,
      );
      persistSubtitlePref(track ? subtitlePrefKey(track) || null : null);
    },
    [selectableSubtitles],
  );

  // Shared by the keyboard handler and the transport bar buttons.
  const handleToggleCaptions = useCallback(() => {
    if (selectableSubtitles.length === 0) {
      showHint("No subtitles in this file");
      return;
    }
    if (selectedSub !== "off") {
      savedCaptionsRef.current = selectedSub;
      setSelectedSub("off");
      persistSubtitleSelection("off");
      showHint("Subtitles off");
    } else {
      const defaultSub = selectableSubtitles.find((track) => track.default);
      const langPrefValue = preferredSubtitleFromLangPrefs(
        selectableSubtitles,
        storedSubtitleLangPrefs(),
      );
      // Toggle-on intent: saved choice, then language prefs, then
      // file default, then first track — never a silent no-op.
      const restored =
        savedCaptionsRef.current ??
        (langPrefValue && langPrefValue !== "off"
          ? langPrefValue
          : defaultSub
            ? String(defaultSub.index)
            : selectableSubtitles[0]
              ? String(selectableSubtitles[0].index)
              : "off");
      setSelectedSub(restored);
      persistSubtitleSelection(restored);
      showHint(
        restored === "off"
          ? "Subtitles off"
          : `Subtitles: ${
              selectableSubtitles.find((t) => String(t.index) === restored)
                ? trackDisplayLabel(
                    selectableSubtitles.find(
                      (t) => String(t.index) === restored,
                    )!,
                    "Subtitle",
                    selectableSubtitles.findIndex(
                      (t) => String(t.index) === restored,
                    ) + 1,
                  )
                : "on"
            }`,
      );
    }
  }, [persistSubtitleSelection, selectableSubtitles, selectedSub, showHint]);

  const handleToggleFullscreen = useCallback(() => {
    if (document.fullscreenElement) {
      void Promise.resolve(document.exitFullscreen()).catch(() => {});
      return;
    }
    // Fullscreen the stage container, not the <video> element:
    // the custom chrome (seekbar, panels, transport) lives in the
    // stage, and video-only fullscreen leaves it outside the
    // fullscreen layer entirely (controls "disappear").
    const target = stageRef.current ?? videoRef.current;
    if (target?.requestFullscreen) {
      void Promise.resolve(target.requestFullscreen()).catch(() => {});
    }
  }, []);

  const handleToggleLoop = useCallback(() => {
    const next = !loop;
    setLoop(next);
    showHint(next ? "Loop on" : "Loop off");
  }, [loop, showHint]);

  const handleAutoplayNextChange = useCallback((value: boolean) => {
    setAutoplayNext(value);
    persistAutoplayNext(value);
  }, []);

  useEffect(() => {
    const video = videoRef.current;
    if (video) video.loop = loop;
  }, [loop, episodeId, streamState.key]);

  // Forced aspect: JS-sized video box centered in the stage
  // (ResizeObserver tracks stage/fullscreen resizes).
  useEffect(() => {
    if (aspect === "auto") {
      setVideoBox(null);
      return;
    }
    const stage = stageRef.current;
    if (!stage) return;
    const update = () => {
      const [aw, ah] = aspect.split(":").map(Number);
      if (!aw || !ah) return;
      const scale = Math.min(stage.clientWidth / aw, stage.clientHeight / ah);
      setVideoBox({
        w: Math.max(1, Math.round(aw * scale)),
        h: Math.max(1, Math.round(ah * scale)),
      });
    };
    update();
    const ro = new ResizeObserver(update);
    ro.observe(stage);
    return () => ro.disconnect();
  }, [aspect, episodeId]);

  // Mouse wheel over the bare stage = volume (YouTube parity);
  // chrome/panels keep the wheel, and the resume gate owns input
  // while it is up. Native non-passive listener so the page
  // does not scroll while adjusting.
  useEffect(() => {
    const stage = stageEl;
    if (!stage) return;
    const onWheel = (event: WheelEvent) => {
      if (resumeChoice) return;
      if (
        (event.target as HTMLElement).closest(
          'button, select, input, [role="dialog"], [data-player-chrome]',
        )
      ) {
        return;
      }
      const video = videoRef.current;
      if (!video) return;
      event.preventDefault();
      const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? 300 : 1;
      const volume = Math.min(
        1,
        Math.max(0, video.volume - (event.deltaY * unit) / 1000),
      );
      video.volume = volume;
      if (volume > 0) video.muted = false;
      persistVolume(volume);
      showHint(`Volume ${Math.round(volume * 100)}%`);
    };
    stage.addEventListener("wheel", onWheel, { passive: false });
    return () => stage.removeEventListener("wheel", onWheel);
    // stageEl flips when the stage actually mounts (showPlayer
    // gates it): without this dependency the effect runs once
    // against a null stage and the listener never attaches.
  }, [resumeChoice, showHint, stageEl]);

  // Keyboard shortcuts (see playerKeyboard.ts for the keymap);
  // the listener wiring lives in usePlayerShortcuts.
  const [savingFrame, setSavingFrame] = useState(false);
  // Save the exact current frame as a full-resolution JPEG via the
  // server's exact frame endpoint (absolute source time).
  const handleSaveFrame = useCallback(() => {
    const video = videoRef.current;
    if (!video || episodeId == null || savingFrame) return;
    setSavingFrame(true);
    const abs = video.currentTime;
    void (async () => {
      try {
        const response = await fetch(
          `/api/playback/${episodeId}/frame?at=${abs.toFixed(3)}&exact=1`,
        );
        if (!response.ok) throw new Error("frame request failed");
        const blob = await response.blob();
        const url = URL.createObjectURL(blob);
        const filename = frameSaveFilename(
          title?.name ?? "frame",
          episode ? episodeCode(episode) : "",
          abs,
        );
        const anchor = document.createElement("a");
        anchor.href = url;
        anchor.download = filename;
        document.body.appendChild(anchor);
        anchor.click();
        anchor.remove();
        setTimeout(() => URL.revokeObjectURL(url), 4000);
        toast.success(`Saved ${filename}`);
      } catch {
        toast.error("Could not save frame");
      } finally {
        setSavingFrame(false);
      }
    })();
  }, [episode, episodeId, savingFrame, toast, title]);

  // Player gear / "?" open the ONE global shortcuts dialog
  // (route-scoped sections); the old in-panel copy is gone.
  const handleToggleShortcutsPanel = useCallback(() => {
    window.dispatchEvent(new Event("circleflix:shortcuts"));
  }, []);
  usePlayerShortcuts({
    videoRef,
    episode,
    nextEpisode,
    prevEpisode,
    title,
    navigate,
    resumeChoice,
    onResumeChoice: handleResumeChoice,
    seekToAbsolute,
    showHint,
    onSeekFeedback: showSeekFeedback,
    onToggleFullscreen: handleToggleFullscreen,
    onToggleLoop: handleToggleLoop,
    onToggleCaptions: handleToggleCaptions,
    onToggleShortcuts: handleToggleShortcutsPanel,
    onSaveFrame: handleSaveFrame,
  });


  const handleExternalPlay = () => {
    if (!episodeIdValid) return;
    setActionError(null);
    playEpisode.mutate(episodeId, {
      onSuccess: (result) => toast.success(playSuccessMessage(result)),
      onError: (error) => {
        const detail =
          error instanceof ApiError
            ? error.detail
            : error.message ||
            (title?.kind === "movie"
              ? "Could not play this movie in your player."
              : "Could not play this episode in your player.");
        setActionError(detail);
        toast.error(detail);
      },
    });
  };

  const togglePlayback = () => {
    // Resume gate owns playback decisions while it is up: the
    // transport behind it is inert (see chrome wrapper) and this
    // guard covers programmatic/keyboard paths reaching here.
    if (resumeChoice) return;
    const video = videoRef.current;
    if (!video) return;
    if (video.paused || video.ended) {
      // Same post-seek recovery as the resume gate: a play() issued
      // while a seek/segment load is in flight rejects AbortError
      // in Firefox and was silently swallowed here.
      playFromGate();
    } else {
      video.pause();
    }
  };

  // Restore-driven play: a restart can outlast the browser's
  // transient-activation window (slow first segment under load),
  // leaving the element paused on a black frame with the error
  // swallowed. Fall back to muted autoplay and unmute as soon as
  // playback starts — the user sees the picture immediately
  // instead of a frozen black stage.
  const playWithMutedFallback = useCallback((video: HTMLVideoElement) => {
    void video.play().catch(() => {
      const wasMuted = video.muted;
      video.muted = true;
      void video
        .play()
        .then(() => {
          if (!wasMuted) video.muted = false;
        })
        .catch(() => {});
    });
  }, []);

  // Transport state sync: the <video> remounts per stream key, so
  // listeners are (re)registered per key/episode and cleaned up on
  // change/unmount. All reads are guarded (duration is NaN before
  // metadata; the element may be absent during prepare states).
  useEffect(() => {
    const video = videoRef.current;
    if (!video) return;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;
    const sync = (event?: Event) => {
      // First sync for this element: apply persisted volume/rate
      // from transport state before reading element values back.
      const elementKey = `${episodeId}:${streamState.key}`;
      if (transportDefaultsAppliedRef.current !== elementKey) {
        transportDefaultsAppliedRef.current = elementKey;
        video.playbackRate = transport.playbackRate;
        video.volume = transport.volume;
      }
      // Re-apply the stored rate once metadata lands: setting it
      // before load is reset by the load on some paths, and the
      // one-shot flag above would otherwise never retry (stored
      // 1.5x silently reloading as 1x).
      if (rateAppliedRef.current !== elementKey && video.readyState >= 1) {
        rateAppliedRef.current = elementKey;
        video.playbackRate = storedPlaybackRate();
      }
      const duration =
        Number.isFinite(video.duration) && video.duration > 0
          ? video.duration
          : 0;
      let bufferedEnd = 0;
      try {
        let maxEnd = 0;
        let containingEnd: number | null = null;
        for (let i = 0; i < video.buffered.length; i += 1) {
          const start = video.buffered.start(i);
          const end = video.buffered.end(i);
          if (end > maxEnd) maxEnd = end;
          if (video.currentTime >= start && video.currentTime <= end) {
            containingEnd = end;
          }
        }
        bufferedEnd = containingEnd ?? maxEnd;
      } catch {
        bufferedEnd = 0;
      }
      setTransport({
        currentTime: Number.isFinite(video.currentTime)
          ? video.currentTime
          : 0,
        duration,
        volume: video.volume,
        muted: video.muted,
        playbackRate: video.playbackRate,
        bufferedEnd,
      });
      // Deferred pending seek retry: once the (live-edge) duration
      // reaches the target, perform the seek handleLoadedMetadata
      // deferred. A finite duration is required so the mount-time
      // sync (duration still NaN) cannot seek blindly; a pending
      // whose seek is already in flight is left to seeked/canplay.
      const pending = pendingRestoreRef.current;
      // The resume-choice gate (React's loadedmetadata handler) owns
      // initial pendings it would claim; native listeners here can
      // run first, so stand down rather than consume the pending.
      const gateWouldClaim =
        pending?.initial &&
        resumeChoiceMadeRef.current !== episodeId &&
        shouldOfferResume(pending.target, episode?.runtime_seconds ?? null);
      if (
        pending &&
        !gateWouldClaim &&
        // While a prepare/switch is in flight the pending belongs
        // to the FUTURE element (e.g. audio-switch probe: the old
        // element keeps playing underneath). Consuming it here on
        // sync events would strand the new element at 0 paused.
        !prepareRequest &&
        !resumeAppliedRef.current &&
        !video.seeking &&
        // The loadedmetadata sync must not consume the pending:
        // React's handler owns that event (resume-choice gate,
        // seek, or defer) and native listeners run before it.
        event?.type !== "loadedmetadata" &&
        Number.isFinite(video.duration) &&
        !shouldDeferPendingSeek(pending.target, video.duration)
      ) {
        try {
          video.currentTime = pending.target;
        } catch {
          // Seeking to the restore point is best-effort.
        }
        // One-shot: clear the pending now instead of waiting for
        // seeked/canplay to mark it applied. Chromium can dispatch
        // those with `seeking` still true (blocking the marker),
        // which would make this retry re-seek every sync cycle and
        // loop playback at the target forever (seeked/canplay/
        // playing/seeking @target). Clearing here breaks the loop;
        // the seek itself lands via the normal seeking machinery.
        pendingRestoreRef.current = null;
        resumeAppliedRef.current = true;
        if (pending.wasPlaying) {
          playWithMutedFallback(video);
        }
        return;
      }
      // Deferred leg: the target is beyond the encoded window so
      // far. Start playing from wherever the element is (when the
      // user was playing) instead of sitting paused until the
      // encoder catches up, and poll until the exact seek lands —
      // element events alone cannot drive this while paused.
      if (
        pending &&
        !gateWouldClaim &&
        !prepareRequest &&
        !resumeAppliedRef.current &&
        Number.isFinite(video.duration) &&
        shouldDeferPendingSeek(pending.target, video.duration)
      ) {
        if (pending.wasPlaying && video.paused) {
          playWithMutedFallback(video);
        }
        if (retryTimer == null) {
          retryTimer = setTimeout(() => {
            retryTimer = null;
            sync();
          }, 250);
        }
      }
    };
    sync();
    setPipAvailable(
      document.pictureInPictureEnabled !== false &&
        typeof video.requestPictureInPicture === "function",
    );
    const events = [
      "timeupdate",
      // "seeked" refreshes transport position after a paused seek
      // (no timeupdate fires while paused) so the seekbar thumb
      // and time display follow the seek immediately.
      "seeked",
      "loadedmetadata",
      "durationchange",
      "volumechange",
      "ratechange",
      "play",
      "pause",
      "progress",
    ] as const;
    events.forEach((event) => video.addEventListener(event, sync));
    // Buffering indicator for mid-playback stalls (e.g. waiting on
    // an on-demand segment encode after a far seek), distinct from
    // the first-play Preparing overlay.
    const handleWaiting = () => setIsBuffering(true);
    const handlePlaying = () => setIsBuffering(false);
    video.addEventListener("waiting", handleWaiting);
    video.addEventListener("playing", handlePlaying);
    video.addEventListener("canplay", handlePlaying);
    return () => {
      if (retryTimer != null) clearTimeout(retryTimer);
      events.forEach((event) => video.removeEventListener(event, sync));
      video.removeEventListener("waiting", handleWaiting);
      video.removeEventListener("playing", handlePlaying);
      video.removeEventListener("canplay", handlePlaying);
      setIsBuffering(false);
    };
    // streamInitialized gates the element's mount on the direct-play
    // path (key stays 0 there), so it must re-run the effect when
    // the element first appears or listeners never attach.
    // prepareRequest is read by the sync retry guard above.
  }, [streamState.key, episodeId, streamInitialized, prepareRequest]);

  const seekBySeconds = (seconds: number) => {
    const video = videoRef.current;
    if (!video) return;
    let nextTime = Math.max(0, video.currentTime + seconds);
    if (Number.isFinite(video.duration)) {
      nextTime = Math.min(nextTime, Math.max(0, video.duration));
    }
    if (nextTime !== video.currentTime) {
      video.currentTime = nextTime;
      showSeekFeedback(seconds);
    }
  };

  // Slider seeks commit through seekToAbsolute on release (see
  // Seekbar); handleSeekInput is gone.

  // Double-tap edge thirds of the video seek ∓10s (Video.js pattern).
  // Taps starting on controls/dialogs inside the wrapper are ignored.
  // Touch/pen edge taps delay their toggle one window (320ms) so a
  // follow-up tap seeks instead of double-toggling play/pause; the
  // stage click that follows each such tap is suppressed meanwhile.
  // Mouse and centre taps toggle immediately via the stage click.
  const handleVideoPointerDown = (event: PointerEvent<HTMLDivElement>) => {
    lastPointerTypeRef.current = event.pointerType;
    if (
      (event.target as HTMLElement).closest(
        'button, select, input, [role="dialog"], [data-player-chrome]',
      )
    ) {
      tapDownRef.current = null;
      cancelPendingEdgeTap();
      return;
    }
    tapDownRef.current = {
      x: event.clientX,
      y: event.clientY,
      timeMs: performance.now(),
    };
    // Arm long-press 2x + fullscreen swipe-volume tracking, and
    // capture the pointer so move/up keep arriving on the stage.
    const lp = longPressRef.current;
    const video = videoRef.current;
    lp.tracking = true;
    lp.active = false;
    lp.swipeActive = false;
    lp.scrubActive = false;
    lp.element = video;
    lp.startX = event.clientX;
    lp.startY = event.clientY;
    lp.startVolume = video?.volume ?? 1;
    if (lp.timer != null) {
      clearTimeout(lp.timer);
      lp.timer = null;
    }
    if (event.pointerType !== "mouse" && video && !video.paused && !resumeChoice) {
      lp.prevRate = video.playbackRate;
      lp.timer = setTimeout(() => {
        lp.timer = null;
        const current = videoRef.current;
        if (!current || current !== lp.element || current.paused) return;
        lp.active = true;
        current.playbackRate = 2;
        setLongPressSpeed(true);
      }, 400);
    }
    try {
      event.currentTarget.setPointerCapture(event.pointerId);
    } catch {
      // Capture is best-effort; tap handling works without it.
    }
  };

  const handleVideoPointerCancel = () => {
    setScrubPreview(null);
    tapDownRef.current = null;
    cancelPendingEdgeTap();
    finishLongPress(true);
  };

  const handleVideoPointerUp = (event: PointerEvent<HTMLDivElement>) => {
    const lp = longPressRef.current;
    if (lp.scrubActive) {
      const target = lp.scrubTarget;
      lp.scrubActive = false;
      setScrubPreview(null);
      tapDownRef.current = null;
      finishLongPress(true);
      seekToAbsolute(target);
      return;
    }
    finishLongPress(true);
    const down = tapDownRef.current;
    tapDownRef.current = null;
    if (!down) return;
    if (
      (event.target as HTMLElement).closest(
        'button, select, input, [role="dialog"]',
      )
    ) {
      return;
    }
    const now = performance.now();
    const displacement = Math.hypot(
      event.clientX - down.x,
      event.clientY - down.y,
    );
    if (now - down.timeMs >= 300 || displacement >= 12) return;
    const rect = event.currentTarget.getBoundingClientRect();
    const region = tapRegion(event.clientX, rect.left, rect.width);
    const delta = doubleTapSeekDelta(lastTapRef.current, region, now);
    lastTapRef.current = { region, timeMs: now };
    const isEdgeTouchTap = event.pointerType !== "mouse" && region !== "center";
    if (delta !== 0) {
      cancelPendingEdgeTap();
      seekBySeconds(delta);
      if (isEdgeTouchTap) {
        edgeTapSuppressUntilRef.current = performance.now() + 400;
      }
    } else if (isEdgeTouchTap) {
      edgeTapSuppressUntilRef.current = performance.now() + 400;
      cancelPendingEdgeTap();
      edgeTapSuppressUntilRef.current = performance.now() + 400;
      pendingEdgeTapTimerRef.current = setTimeout(() => {
        pendingEdgeTapTimerRef.current = null;
        togglePlayback();
      }, 320);
    } else {
      // Centre/mouse tap: the stage click toggles right after this.
      cancelPendingEdgeTap();
    }
  };

  // Lazy storyboard fetch: at most once per episode, triggered by
  // the first timeline hover. Failures (not generated yet, offline)
  // simply leave previews unavailable for this episode.
  const ensureStoryboard = useCallback(() => {
    if (episodeId == null || storyboardTriedRef.current === episodeId) return;
    storyboardTriedRef.current = episodeId;
    const targetEpisodeId = episodeId;
    void (async () => {
      try {
        const response = await fetch(
          `/api/playback/${targetEpisodeId}/storyboard.vtt`,
        );
        if (!response.ok) {
          // 503 = still generating (lazy backend): allow the next
          // hover to retry instead of disabling previews for good.
          if (response.status === 503) storyboardTriedRef.current = null;
          return;
        }
        const text = await response.text();
        const cues = parseStoryboard(text).map((cue) => ({
          ...cue,
          image: `/api/playback/${targetEpisodeId}/trickplay/${cue.image}`,
        }));
        if (cues.length > 0 && storyboardTriedRef.current === targetEpisodeId) {
          setStoryboardCues(cues);
          setFramePreview(null);
        }
      } catch {
        // No storyboard available; previews stay off for this episode.
      }
    })();
  }, [episodeId]);

  // On-demand frame fallback: while no storyboard cues are loaded,
  // a settled hover fetches the single frame for that 10s slot
  // (debounced trailing, deduped in-flight, cached per episode).
  // Failures stay silent and uncached — the next hover may succeed.
  const fetchFramePreview = (slot: number, targetEpisodeId: number) => {
    if (frameInflightRef.current.has(slot)) return;
    frameInflightRef.current.add(slot);
    frameEpisodeRef.current = targetEpisodeId;
    void (async () => {
      try {
        const response = await fetch(frameUrl(targetEpisodeId, slot));
        if (!response.ok) return;
        if (frameEpisodeRef.current !== targetEpisodeId) return;
        const url = frameUrl(targetEpisodeId, slot);
        frameCacheRef.current.set(slot, url);
        const hover = frameHoverRef.current;
        if (
          frameEpisodeRef.current === targetEpisodeId &&
          hover &&
          frameSlot(hover.abs) === slot
        ) {
          setFramePreview({ url, pct: hover.pct, abs: hover.abs });
        }
      } catch {
        // No frame available; preview stays off for this hover.
      } finally {
        frameInflightRef.current.delete(slot);
      }
    })();
  };

  const scheduleFramePreview = (abs: number, pct: number) => {
    if (episodeId == null) return;
    const slot = frameSlot(abs);
    const cached = frameCacheRef.current.get(slot);
    if (cached) {
      setFramePreview({ url: cached, pct, abs });
      return;
    }
    if (frameDebounceRef.current != null) {
      clearTimeout(frameDebounceRef.current);
    }
    const targetEpisodeId = episodeId;
    frameDebounceRef.current = setTimeout(() => {
      frameDebounceRef.current = null;
      fetchFramePreview(slot, targetEpisodeId);
    }, 250);
  };

  const handleTimelinePointerMove = (
    event: PointerEvent<HTMLDivElement>,
  ) => {
    ensureStoryboard();
    const rect = event.currentTarget.getBoundingClientRect();
    if (rect.width <= 0) return;
    const fraction = Math.min(
      1,
      Math.max(0, (event.clientX - rect.left) / rect.width),
    );
    // The slider spans the full runtime (min 0), so the hover
    // fraction maps directly onto displayedDuration.
    const abs = fraction * displayedDuration;
    if (transport.duration <= 0) {
      setStoryboardPreview(null);
      setFramePreview(null);
      frameHoverRef.current = null;
      return;
    }
    if (storyboardCues) {
      const cue = cueAtTime(storyboardCues, abs);
      setStoryboardPreview(cue ? { cue, pct: fraction * 100, abs } : null);
      return;
    }
    frameHoverRef.current = { abs, pct: fraction * 100 };
    scheduleFramePreview(abs, fraction * 100);
  };

  const handleTimelinePointerLeave = () => {
    setStoryboardPreview(null);
    setFramePreview(null);
    frameHoverRef.current = null;
    if (frameDebounceRef.current != null) {
      clearTimeout(frameDebounceRef.current);
      frameDebounceRef.current = null;
    }
  };

  const handleVolumeInput = (event: ChangeEvent<HTMLInputElement>) => {
    const video = videoRef.current;
    if (!video) return;
    const value = Number(event.target.value);
    video.volume = value;
    if (value > 0) video.muted = false;
    persistVolume(value);
  };

  const handleToggleMute = () => {
    const video = videoRef.current;
    if (!video) return;
    video.muted = !video.muted;
    persistVolume(video.volume);
  };

  const speedHintSaidSavedRef = useRef(false);
  const handleSpeedChange = (value: string) => {
    const video = videoRef.current;
    if (!video) return;
    video.playbackRate = Number(value);
    persistPlaybackRate(video.playbackRate);
    if (!speedHintSaidSavedRef.current) {
      speedHintSaidSavedRef.current = true;
      showHint(`${video.playbackRate}x · saved for next play`);
    } else {
      showHint(`${video.playbackRate}x`);
    }
  };

  const handleTogglePip = () => {
    const video = videoRef.current;
    if (!video) return;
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
  };

  // A restore counts as applied only once its seek has landed (the
  // seeked event, or canplay with no seek still in flight); saves stay
  // suppressed until then so a pause at currentTime=0 during the seek
  // cannot overwrite the saved position.
  const markRestoreAppliedIfLanded = useCallback(() => {
    const video = videoRef.current;
    const pending = pendingRestoreRef.current;
    if (!pending || !video || video.seeking) return;
    // While a prepare/switch is in flight the pending belongs to
    // the future element; seeked/canplay on the current one must
    // not consume it (same guard as the sync retry).
    if (prepareRequest) return;
    // A deferred seek (target beyond the live-edge duration) must
    // not be marked applied by a stray canplay/seeked.
    if (shouldDeferPendingSeek(pending.target, video.duration)) return;
    pendingRestoreRef.current = null;
    resumeAppliedRef.current = true;
  }, [prepareRequest]);

  const handleLoadedMetadata = () => {
    const video = videoRef.current;
    if (!video) return;
    applySubtitleSelection();
    const pending = pendingRestoreRef.current;
    if (!pending) {
      resumeAppliedRef.current = true;
      return;
    }
    // Initial resume worth offering: hold playback (no seek, no
    // play) behind the resume/start-over choice. The pending restore
    // is cleared so markRestoreAppliedIfLanded cannot fire from a
    // stray canplay, and resumeAppliedRef stays false so progress
    // saves remain suppressed while the choice is pending; the
    // choice actions re-arm the pending restore. Audio-switch
    // restores never carry `initial`, so they never land here.
    // The choice target is the captured absolute resume position
    // (resumeRef); fall back to the pending target if unavailable.
    const capturedResume = resumeRef.current;
    const absolutePendingTarget =
      capturedResume != null && Number.isFinite(capturedResume)
        ? capturedResume
        : pending.target;
    if (
      pending.initial &&
      shouldOfferResume(
        absolutePendingTarget,
        episode?.runtime_seconds ?? video.duration,
      ) &&
      resumeChoiceMadeRef.current !== episodeId
    ) {
      setResumeChoice({ target: absolutePendingTarget });
      pendingRestoreRef.current = null;
      setIsPreparing(false);
      return;
    }
    // Live-edge deferral: seeking beyond the currently-known
    // duration would clamp to the edge and mark the restore
    // applied at the wrong position. Keep the pending (saves
    // stay suppressed) until durationchange reaches the target;
    // the transport sync performs the deferred seek.
    if (shouldDeferPendingSeek(pending.target, video.duration)) {
      return;
    }
    if (Math.abs(video.currentTime - pending.target) > 0.05) {
      try {
        video.currentTime = pending.target;
      } catch {
        // Seeking to the restore point is best-effort.
      }
      // Pending stays set until the seek lands (seeked/canplay).
    } else {
      pendingRestoreRef.current = null;
      resumeAppliedRef.current = true;
    }
    if (pending.wasPlaying) {
      playWithMutedFallback(video);
    }
  };

  const handleSeeked = () => {
    const video = videoRef.current;
    if (video) trackPosition(video.currentTime);
    markRestoreAppliedIfLanded();
    // Persist seek landings immediately: while paused no
    // timeupdate autosave ever fires, so a crash/wedge after a
    // paused seek would otherwise lose the seek entirely (F12).
    if (video) saveProgress(video.currentTime);
  };

  const handleCanPlay = () => {
    setIsPreparing(false);
    markRestoreAppliedIfLanded();
  };

  // Keep-next-ready (opt-in via the title's auto_download_next
  // toggle, the same opt-in that queues the next download): start
  // the browser prepare for the next downloaded episode in the
  // background exactly once. Fire-and-forget — failures are
  // swallowed; opening that episode runs the normal prepare flow.
  const nextPrepareFiredRef = useRef<number | null>(null);
  const fireNextPrepare = () => {
    if (!nextEpisode || !title?.auto_download_next) return;
    if (nextPrepareFiredRef.current === nextEpisode.id) return;
    nextPrepareFiredRef.current = nextEpisode.id;
    void api<PrepareStatusOut>(`/api/playback/${nextEpisode.id}/prepare`, {
      method: "POST",
    }).catch(() => undefined);
  };

  const handleTimeUpdate = () => {
    const video = videoRef.current;
    if (!video) return;
    trackPosition(video.currentTime);
    maybeSaveProgress(video.currentTime);
    const remaining = video.duration - video.currentTime;
    if (
      Number.isFinite(remaining) &&
      remaining > 0 &&
      remaining <= KEEP_NEXT_REMAINING_SEC
    ) {
      fireNextPrepare();
    }
  };

  const handlePause = () => {
    setIsPaused(true);
    if (!endedRef.current) {
      saveProgress(currentPosition());
    }
  };

  const handlePlay = () => {
    setIsPaused(false);
    setIsEnded(false);
    setIsPreparing(false);
    endedRef.current = false;
    // Playback has started: a later HLS fatal error surfaces
    // instead of triggering the pre-playback mp4 fallback.
    hlsPlayingRef.current = true;
  };

  // On-ended backstop for the near-end trigger in handleTimeUpdate:
  // short episodes (or seek-to-end) may never cross the remaining-
  // time threshold while playing.
  useEffect(() => {
    if (isEnded) fireNextPrepare();
  }, [isEnded]);

  const handleEnded = () => {
    // Stream ended while a pending seek was deferred beyond the
    // live edge: land near the end and clear the pending restore
    // instead of leaving it stranded past the duration.
    const video = videoRef.current;
    const pending = pendingRestoreRef.current;
    if (video && pending && shouldDeferPendingSeek(pending.target, video.duration)) {
      try {
        video.currentTime = Math.max(0, video.duration - 1);
      } catch {
        // Seeking near the end is best-effort.
      }
      // Clear with mark-applied semantics directly: the machinery
      // itself would defer again (target still beyond duration).
      pendingRestoreRef.current = null;
      resumeAppliedRef.current = true;
    }
    setIsEnded(true);
    setIsPaused(true);
    endedRef.current = true;
    if (!episodeIdValid || watchedSentRef.current) return;
    watchedSentRef.current = true;
    setWatched.mutate(
      { episodeId, watched: true },
      {
        onSuccess: () => toast.success("Finished — marked watched"),
        onError: (error) => {
          watchedSentRef.current = false;
          const detail =
            error instanceof ApiError
              ? error.detail
              : error.message ||
                  (title?.kind === "movie"
                    ? "Could not mark this movie watched."
                    : "Could not mark this episode watched.");
          setActionError(detail);
          toast.error(detail);
        },
      },
    );
  };

  const handleVideoError = () => {
    const video = videoRef.current;
    const mediaError = video?.error;
    if (!mediaError || mediaError.code === 1) return;
    // A stream that reached its end can still surface a late load
    // error; the ended/replay state is the correct surface then.
    if (endedRef.current) return;
    // Native-HLS load errors (e.g. playlist not ready) surface here
    // rather than via hls.js fatal events; before playback starts
    // they take the same one-shot mp4 fallback. The fallback guard
    // makes an MSE fatal + element error pair harmless.
    if (
      streamState.format === "hls" &&
      !hlsPlayingRef.current &&
      hlsActivationRef.current
    ) {
      fallbackHlsToMp4(hlsActivationRef.current);
      return;
    }
    setIsPreparing(false);
    setVideoError(videoErrorDetail(mediaError.code, mediaError.message));
  };

  const handleAudioChange = (value: string) => {
    const index = Number(value);
    if (!Number.isFinite(index)) return;
    if (!episodeIdValid || episodeId == null) return;
    // Close the settings popover: the switch re-prepares the stream
    // behind the overlay, and stale popover state over it misreads.
    setShowSettings(false);
    // Rendition fast path: a live MSE attachment of a multi-audio
    // master playlist switches audio in place (no re-encode, no
    // remount, position untouched). Rendition ordinals follow the
    // tracks.audio probe order, which the backend mirrors into the
    // master playlist's EXT-X-MEDIA order.
    const attach = hlsAttachRef.current;
    if (
      tracks &&
      attach?.kind === "hls" &&
      attach.setAudioTrack &&
      (attach.audioRenditions?.().length ?? 0) > 1
    ) {
      const ordinal = audioRenditionOrdinal(
        index,
        tracks.audio.map((track) => track.index),
      );
      if (ordinal >= 0 && attach.setAudioTrack(ordinal)) {
        setRenditionAudio(index);
        return;
      }
    }
    setRenditionAudio(null);
    // Cancel a still-preparing superseded request so its ffmpeg
    // child does not keep segmenting/remuxing in the background
    // after the user has moved on to a different audio.
    if (prepareRequest && episodeIdValid && episodeId != null) {
      void api<PrepareStatusOut>(
        `/api/playback/${episodeId}/prepare${playbackQuery(prepareRequest.audio, prepareRequest.format)}`,
        { method: "DELETE" },
      ).catch(() => {});
    }
    const video = videoRef.current;
    const targetPosition = video ? video.currentTime : 0;
    const wasPlaying = !!video && !video.paused && !video.ended;
    // Native files reload directly only for the default track; every
    // other switch goes through background preparation first.
    if (
      tracks &&
      isBrowserNativeTracks(tracks) &&
      index === defaultAudioIndex
    ) {
      reloadStream(targetPosition, { audio: index, wasPlaying });
      return;
    }
    const hlsProbe = video ?? document.createElement("video");
    const useHls = hlsPlaybackSupported(hlsProbe);
    pendingRestoreRef.current = { target: targetPosition, wasPlaying };
    resumeAppliedRef.current = false;
    setVideoError(null);
    setPrepareError(null);
    setPrepareStatus(null);
    setIsPreparing(true);
    // Same prepare cycle as initial playback, with HLS segmenting
    // when available; the attach effect destroys the previous
    // stream's attachment when the key bumps on start success.
    setPrepareRequest({
      episodeId,
      audio: index,
      initial: false,
      format: useHls ? "hls" : undefined,
    });
  };

  const handleSubtitleChange = (value: string) => {
    setSelectedSub(value);
    persistSubtitleSelection(value);
    if (value === "off") {
      showHint("Subtitles off");
    } else {
      const idx = selectableSubtitles.findIndex(
        (t) => String(t.index) === value,
      );
      const track = selectableSubtitles[idx];
      showHint(
        track
          ? `Subtitles: ${trackDisplayLabel(track, "Subtitle", idx + 1)}`
          : "Subtitles on",
      );
    }
  };

  const handleSubtitleSizeChange = (value: string) => {
    setSubtitleSize(value);
    try {
      localStorage.setItem(SUBTITLE_SIZE_STORAGE_KEY, value);
      scheduleUserPrefsSync();
    } catch {
      // Storage unavailable: the size still applies for this session.
    }
  };

  const handleRetry = () => {
    reloadStream(currentPosition(), { wasPlaying: false });
  };

  // Missing ffmpeg/ffprobe is a prerequisite problem, not a codec
  // problem: the backend names the tool in the 503 detail, and the UI
  // shows install guidance instead of a codec-style failure + Retry.
  const tracksErrorRawDetail =
    tracksQuery.isError && tracksQuery.error instanceof ApiError
      ? tracksQuery.error.detail
      : null;
  const missingTool = tracksErrorRawDetail?.includes("not available on this host")
    ? tracksErrorRawDetail.includes("ffprobe")
      ? "ffprobe"
      : "ffmpeg"
    : null;
  // Server fallback detail is already plain language; only map the
  // not-found status, and never surface raw HTTP status text.
  const tracksErrorDetail =
    tracksQuery.isError && !missingTool
      ? tracksQuery.error instanceof ApiError &&
        tracksQuery.error.status === 404
        ? title?.kind === "movie"
          ? "This movie couldn't be found."
          : "This episode couldn't be found."
        : tracksErrorRawDetail ||
          "The track list couldn't be loaded. Please try again."
      : null;
  const resolutionDetail = episodeResolutionFailed
    ? title?.kind === "movie"
      ? "This movie couldn't be found."
      : "This episode couldn't be found."
    : null;
  const fatalDetail =
    codecError ??
    prepareError ??
    resolutionDetail ??
    videoError ??
    tracksErrorDetail;
  const preparePercent =
    prepareStatus?.percent != null
      ? Math.min(100, Math.max(0, Math.round(prepareStatus.percent)))
      : null;
  const prepareEta = formatPrepareEta(prepareStatus?.eta_seconds ?? null);
  const switchTrackLabel = (() => {
    if (!prepareRequest || prepareRequest.initial || !tracks) return "audio";
    const idx = tracks.audio.findIndex(
      (track) => track.index === prepareRequest.audio,
    );
    const track = tracks.audio[idx];
    return track
      ? trackDisplayLabel(track, "Audio", idx + 1)
      : "audio";
  })();
  const showPlayer =
    streamInitialized && tracks && !fatalDetail && !missingTool;

  const code =
    episode && title?.kind === "tv" ? episodeCode(episode) : "";
  const episodeLabel = episode ? episodeDisplayName(episode) : "Now playing";
  const cleanEpisodeName = episode ? episodeCleanName(episode) : null;
  // Stable across load phases (episode-object derived only): clean
  // name when available, else code + display name with the file
  // extension stripped. Eyebrow carries the show title alone.
  const headingLabel =
    cleanEpisodeName ??
    (code && episodeLabel !== code
      ? `${code} · ${episodeLabel.replace(/\.[a-z0-9]{2,4}$/i, "")}`
      : code || title?.name || episodeLabel);
  const resume = resumeRef.current ?? 0;
  const backTo =
    title != null
      ? `${titlePath(title)}?episode=${episodeId}`
      : episode
        ? `/title/${episode.title_id}?episode=${episodeId}`
        : titleIdValid
          ? `/title/${titleId}?episode=${episodeId}`
          : null;

  const handleRetryPrepare = () => {
    if (!episodeIdValid || episodeId == null) return;
    setPrepareError(null);
    setPrepareStatus(null);
    setIsPreparing(true);
    setPrepareRequest({ episodeId, audio: defaultAudioIndex, initial: true });
  };

  const handleCancelPrepare = () => {
    // An active request's audio/format win (its format may be
    // undefined for mp4, e.g. mid-fallback); once an HLS stream has
    // mounted (request cleared) streamState still carries them, so
    // the DELETE targets the right server-side preparation.
    const targetAudio = prepareRequest
      ? prepareRequest.audio
      : streamState.audio;
    const targetFormat = prepareRequest
      ? prepareRequest.format
      : streamState.format;
    // Cancelling an already-mounted HLS stream (preparing overlay
    // still up) tears it down and leaves, like an initial cancel.
    const cancellingActiveHls =
      !prepareRequest && streamState.format === "hls";
    if (episodeIdValid && episodeId != null) {
      void api<PrepareStatusOut>(
        `/api/playback/${episodeId}/prepare${playbackQuery(targetAudio, targetFormat)}`,
        { method: "DELETE" },
      ).catch(() => {});
    }
    if (cancellingActiveHls) {
      hlsAttachRef.current?.destroy();
      hlsAttachRef.current = null;
    }
    const wasInitialized = streamInitialized;
    setPrepareRequest(null);
    setPrepareStatus(null);
    if (wasInitialized && !cancellingActiveHls) {
      // Audio switch while already playing: keep the current stream
      // and position untouched, just drop the pending switch.
      pendingRestoreRef.current = null;
      resumeAppliedRef.current = true;
      setIsPreparing(false);
    } else if (backTo) {
      navigate(backTo);
    } else {
      navigate(-1);
    }
  };

  const chromeVisibleEffective =
    chromePinnedByState || transportPinnedRef.current || chromeVisible;
  const chromeHidden = !chromeVisibleEffective;

  // Native cues lift clear of the transport chrome while it is
  // visible and settle back down when it auto-hides (critic P3-9:
  // on short stages the default cue position struck through the
  // seekbar). line is a percentage of the video height.
  useEffect(() => {
    const video = videoRef.current;
    if (!video) return;
    const apply = () => {
      const line = chromeVisibleEffective ? 80 : 90;
      for (const track of Array.from(video.textTracks)) {
        if (track.kind !== "subtitles" && track.kind !== "captions") continue;
        const cues = track.cues;
        if (!cues) continue;
        for (let i = 0; i < cues.length; i++) {
          const cue = cues[i] as VTTCue;
          cue.line = line;
          cue.lineAlign = "center";
        }
      }
    };
    apply();
    // Cues arrive asynchronously (HLS text tracks): reapplies on load.
    video.addEventListener("loadeddata", apply);
    return () => video.removeEventListener("loadeddata", apply);
  }, [chromeVisibleEffective]);

  // The element timeline is absolute (full-length VOD playlist):
  // display/slider times are element times directly. The total
  // comes from loaded metadata (see fullDurationSeconds), so the
  // slider span never shows a fabricated container value.
  const displayedCurrentTime = transport.currentTime;
  const displayedDuration = fullDurationSeconds(
    episode?.runtime_seconds,
    transport.duration,
  );
  // The slider always spans the full runtime (0..displayedDuration);
  // the buffered range is drawn from the start of the timeline.
  const bufferedSegment =
    displayedDuration > 0
      ? {
          leftPct: 0,
          widthPct: Math.min(
            100,
            (transport.bufferedEnd / displayedDuration) * 100,
          ),
        }
      : { leftPct: 0, widthPct: 0 };
  const transportMuted = transport.muted || transport.volume === 0;
  const currentRate = PLAYBACK_RATES.reduce(
    (best, rate) =>
      Math.abs(rate - transport.playbackRate) <
      Math.abs(best - transport.playbackRate)
        ? rate
        : best,
    PLAYBACK_RATES[0],
  );

  if (!episodeIdValid) {
    return (
      <section>
        <EmptyState
          title={title?.kind === "movie" ? "Movie not found" : "Episode not found"}
          message="This link is invalid."
          action={
            <Button variant="secondary" to="/">
              Go home
            </Button>
          }
        />
      </section>
    );
  }

  return (
    <section className="space-y-5">
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0 space-y-1">
          {title?.name ? (
            <p className="text-eyebrow truncate font-medium text-accent-text uppercase">
              {title.name}
            </p>
          ) : null}
          <h1 className="min-w-0 truncate text-title font-semibold text-text">
            {headingLabel}
          </h1>
        </div>
        {backTo ? (
          <Button
            variant="ghost"
            size="sm"
            to={backTo}
            icon={<ArrowLeft aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0"
          >
            Back to title
          </Button>
        ) : (
          <Button
            variant="ghost"
            size="sm"
            onClick={() => navigate(-1)}
            icon={<ArrowLeft aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0"
          >
            Back
          </Button>
        )}
      </div>

      {missingTool ? (
        <MissingToolPanel
          tool={missingTool}
          externalPending={playEpisode.isPending}
          onExternalPlay={handleExternalPlay}
          actionError={actionError}
        />
      ) : fatalDetail ? (
        <FatalErrorPanel
          message={
            resolutionDetail
              ? title?.kind === "movie"
                ? "Couldn't load this movie"
                : "Couldn't load this episode"
              : "Couldn't play this file in the browser"
          }
          detail={fatalDetail}
          onRetry={
            !codecError && videoError
              ? handleRetry
              : prepareError
                ? handleRetryPrepare
                : tracksErrorDetail
                  ? () => void tracksQuery.refetch()
                  : undefined
          }
          showExternal={!resolutionDetail}
          externalPending={playEpisode.isPending}
          onExternalPlay={handleExternalPlay}
          actionError={actionError}
        />
      ) : showPlayer ? (
        <div
          ref={handleStageRef}
          className={`player-stage cf-player-dark relative aspect-video w-full overflow-hidden rounded-xl border border-border bg-black max-sm:-mx-4 max-sm:w-[calc(100%+2rem)] max-sm:rounded-none max-sm:border-x-0 lg:mx-auto lg:max-w-5xl${chromeHidden ? " cursor-none" : ""}`}
          style={
            { "--subtitle-size": subtitleSizeCue(subtitleSize) } as CSSProperties
          }
          onPointerDown={handleVideoPointerDown}
          onPointerUp={handleVideoPointerUp}
          onPointerCancel={handleVideoPointerCancel}
          onPointerMove={handleStagePointerMove}
          onDoubleClick={(event) => {
            // Settings/chapters panels and other chrome keep their
            // own double-click behavior (mirrors the click guard).
            if (
              (event.target as HTMLElement).closest(
                '[data-player-chrome], button, [role="dialog"]',
              )
            ) {
              return;
            }
            if (lastPointerTypeRef.current === "mouse") {
              handleToggleFullscreen();
            }
          }}
          onPointerLeave={() => {
            if (!chromePinnedByState && !transportPinnedRef.current) {
              if (chromeTimeoutRef.current != null) {
                clearTimeout(chromeTimeoutRef.current);
                chromeTimeoutRef.current = null;
              }
              setChromeVisible(false);
            }
          }}
          onClick={(event) => {
            // Stage click toggles playback; chrome/dialog/button
            // clicks keep their own behavior.
            if (
              (event.target as HTMLElement).closest(
                '[data-player-chrome], button, [role="dialog"]',
              )
            ) {
              return;
            }
            // Touch edge taps toggle on a delay (see
            // handleVideoPointerUp); their immediate click is inert.
            if (performance.now() < edgeTapSuppressUntilRef.current) {
              return;
            }
            // The click that just dismissed a settings/chapters
            // panel must not also toggle playback.
            if (Date.now() - panelDismissedAtRef.current < 350) {
              return;
            }
            togglePlayback();
          }}
        >
          <video
            key={`${episodeId}:${streamState.key}`}
            ref={videoRef}
            aria-label={episodeLabel}
            className={
              videoBox ? "absolute inset-0 m-auto bg-black" : "h-full w-full bg-black"
            }
            style={
              videoBox
                ? { width: videoBox.w, height: videoBox.h }
                : undefined
            }
            src={
              streamState.format === "hls"
                ? undefined
                : streamUrl(episodeId, streamState.audio, defaultAudioIndex)
            }
            playsInline
            preload="metadata"
            onLoadedMetadata={handleLoadedMetadata}
            onCanPlay={handleCanPlay}
            onSeeked={handleSeeked}
            onTimeUpdate={handleTimeUpdate}
            onPause={handlePause}
            onPlay={handlePlay}
            onEnded={handleEnded}
            onError={handleVideoError}
          >
            {selectableSubtitles.map((subtitle, subtitleIdx) => (
              <track
                key={subtitle.index}
                kind="subtitles"
                label={trackLabel(subtitle, "Subtitle", subtitleIdx + 1)}
                src={`/api/playback/${episodeId}/subtitles/${subtitle.index}.vtt`}
                srcLang={srclangFor(subtitle.language)}
                default={String(subtitle.index) === selectedSub}
              />
            ))}
          </video>
          {keyHint ? (
            <div
              aria-live="polite"
              className="cf-badge-in pointer-events-none absolute top-3 left-1/2 z-10 w-max max-w-[calc(100%-2rem)] -translate-x-1/2 rounded-full bg-black/70 px-3 py-1 text-center text-sm text-white backdrop-blur-sm"
            >
              {keyHint}
            </div>
          ) : null}
          <SeekFeedback feedback={seekFeedback} />
          {longPressSpeed ? (
            <div
              aria-hidden="true"
              className="cf-badge-in pointer-events-none absolute top-3 left-1/2 z-20 -translate-x-1/2 rounded-full bg-black/60 px-3 py-1 text-sm font-semibold text-white ring-1 ring-white/25"
            >
              2x
            </div>
          ) : null}
          {isBuffering && !isPreparing && !isPaused ? (
            <div
              aria-hidden="true"
              className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center"
            >
              <Loader2 className="size-10 animate-spin text-white drop-shadow motion-reduce:animate-none" />
            </div>
          ) : null}
          {scrubPreview ? (
            <div
              aria-hidden="true"
              className="pointer-events-none absolute top-1/2 left-1/2 z-10 -translate-x-1/2 -translate-y-1/2 rounded-full bg-black/70 px-4 py-2 text-center text-white backdrop-blur-sm"
            >
              <span className="cf-numeric block text-lg leading-tight font-semibold">
                {formatDuration(scrubPreview.target)}
              </span>
              <span className="cf-numeric block text-xs text-white/80">
                {scrubPreview.delta >= 0 ? "+" : ""}
                {Math.round(scrubPreview.delta)}s
              </span>
            </div>
          ) : null}
          {isPaused && !resumeChoice && !gestureHintDismissed ? (
            <div
              aria-hidden="true"
              className="pointer-events-none absolute bottom-24 left-1/2 z-10 hidden -translate-x-1/2 rounded-full bg-black/70 px-3 py-1.5 text-xs whitespace-nowrap text-white backdrop-blur-sm max-sm:block"
            >
              Double-tap sides to seek · Hold for 2×
            </div>
          ) : null}
          {isPreparing ? (
            <PreparingChip
              percent={preparePercent}
              eta={prepareEta}
              showCancel={Boolean(prepareRequest || streamState.format === "hls")}
              onCancel={handleCancelPrepare}
              heading={
                prepareRequest && !prepareRequest.initial
                  ? `Switching to ${switchTrackLabel}…`
                  : "Preparing playback…"
              }
              detail={
                prepareRequest && !prepareRequest.initial
                  ? "Preparing the selected audio track. Your place is kept."
                  : undefined
              }
            />
          ) : isPaused && !resumeChoice ? (
            <CenterPlayButton isEnded={isEnded} onClick={togglePlayback} />
          ) : null}
          {resumeChoice ? (
            <ResumePrompt
              target={resumeChoice.target}
              onResume={handleResumeChoice}
              onStartOver={handleStartOverChoice}
              backdropSrc={title ? posterUrl(title) : null}
              remainingLabel={
                episode?.runtime_seconds != null &&
                episode.runtime_seconds > resumeChoice.target
                  ? `${formatDuration(episode.runtime_seconds - resumeChoice.target)} left`
                  : null
              }
            />
          ) : null}
          {tracks && streamInitialized && !fatalDetail ? (
            <>
              <div
                data-player-chrome=""
                inert={resumeChoice != null}
                onPointerLeave={() => {
                  // Pointer leaving the transport ends the focus pin
                  // (clicking Play focused it): re-arm auto-hide so
                  // the mouse path reaches the pure-video state.
                  // Keyboard users keep the pin until focus leaves.
                  transportPinnedRef.current = false;
                  if (!chromePinnedByState) armChromeAutoHide();
                }}
                className={`absolute inset-x-0 bottom-0 transition-opacity duration-[var(--dur-enter)] ease-[var(--ease-expo-out)] motion-safe:motion-reduce-none ${resumeChoice || isPreparing ? "invisible" : chromeVisibleEffective ? "opacity-100" : "pointer-events-none translate-y-1 opacity-0"}`}
                onFocus={() => {
                  transportPinnedRef.current = true;
                  setChromeVisible(true);
                  if (chromeTimeoutRef.current != null) {
                    clearTimeout(chromeTimeoutRef.current);
                    chromeTimeoutRef.current = null;
                  }
                }}
                onBlur={(event) => {
                  if (
                    !event.currentTarget.contains(
                      event.relatedTarget as Node | null,
                    )
                  ) {
                    transportPinnedRef.current = false;
                    if (!chromePinnedByState) armChromeAutoHide();
                  }
                }}
              >
                <div
                  aria-hidden="true"
                  className="pointer-events-none absolute inset-x-0 bottom-0 h-44 bg-gradient-to-t from-black/70 to-transparent"
                />
                <div
                  className={`relative space-y-2 px-3 pb-2 sm:px-4 ${
                    isFullscreen ? "px-5 pb-4 sm:px-6" : ""
                  }`}
                >
                  <UpNextBar
                    countdownRemaining={upNext.remaining}
                    countdownLabel={
                      nextEpisode ? nextEpisodeLabel(nextEpisode) : null
                    }
                    onCancelCountdown={upNext.cancel}
                    playNextLabel={
                      isEnded && nextEpisode && title
                        ? nextEpisodeLabel(nextEpisode)
                        : null
                    }
                    onPlayNext={() => {
                      if (nextEpisode && title)
                        navigate(playPath(nextEpisode, title));
                    }}
                  />
                  <Seekbar
                    onPointerMove={handleTimelinePointerMove}
                    onPointerLeave={handleTimelinePointerLeave}
                    bufferedSegment={bufferedSegment}
                    chapterMarkers={chapters.flatMap((chapter) => {
                      if (displayedDuration <= 0) return [];
                      const pct =
                        (chapter.start_seconds / displayedDuration) * 100;
                      return pct < 0 || pct > 100
                        ? []
                        : [{ index: chapter.index, pct }];
                    })}
                    seekMin={0}
                    seekMax={displayedDuration}
                    seekValue={Math.min(displayedCurrentTime, displayedDuration)}
                    seekValueText={formatPlayerTime(displayedCurrentTime)}
                    onSeekCommit={seekToAbsolute}
                    previews={{
                      storyboard: storyboardPreview,
                      frame: storyboardCues ? null : framePreview,
                    }}
                  />
                  <TransportBar
                    showPrevious={Boolean(prevEpisode && title)}
                    onPrevious={() => {
                      if (prevEpisode && title) navigate(playPath(prevEpisode, title));
                    }}
                    isPaused={isPaused}
                    onTogglePlayback={togglePlayback}
                    onSeekBy={seekBySeconds}
                    showNext={Boolean(nextEpisode && !isEnded && title)}
                    onNext={() => {
                      if (nextEpisode && title) navigate(playPath(nextEpisode, title));
                    }}
                    muted={transportMuted}
                    volumeValue={transportMuted ? 0 : transport.volume}
                    onToggleMute={handleToggleMute}
                    onVolumeInput={handleVolumeInput}
                    currentSeconds={displayedCurrentTime}
                    durationSeconds={displayedDuration}
                    chaptersDisabled={chapters.length === 0}
                    showChapters={showChapters}
                    onToggleChapters={() => {
                      if (!resumeChoice) setShowChapters((v) => !v);
                    }}
                    settingsTriggerRef={settingsTriggerRef}
                    chaptersTriggerRef={chaptersTriggerRef}
                    showSettings={showSettings}
                    onToggleSettings={() => {
                      if (!resumeChoice) setShowSettings((v) => !v);
                    }}
                    pipAvailable={pipAvailable}
                    onTogglePip={handleTogglePip}
                    onToggleFullscreen={handleToggleFullscreen}
                    isFullscreen={isFullscreen}
                    showSubtitlesToggle={selectableSubtitles.length > 0}
                    subtitlesOn={selectedSub !== "off"}
                    onToggleSubtitles={handleToggleCaptions}
                  />
                </div>
              </div>
              <AnimatePresence>
              {showSettings ? (
                <SettingsPopover
                  key="player-settings"
                  popoverRef={settingsPopoverRef}
                  audioTracks={tracks.audio}
                  audioValue={
                    renditionAudio ??
                    streamState.audio ??
                    defaultAudioIndex ??
                    tracks.audio[0].index
                  }
                  onAudioChange={handleAudioChange}
                  subtitles={selectableSubtitles}
                  selectedSub={selectedSub}
                  onSubtitleChange={handleSubtitleChange}
                  subtitleSize={subtitleSize}
                  onSubtitleSizeChange={handleSubtitleSizeChange}
                  currentRate={currentRate}
                  onSpeedChange={handleSpeedChange}
                  externalPending={playEpisode.isPending}
                  onExternalPlay={handleExternalPlay}
                  saveFramePending={savingFrame}
                  onSaveFrame={handleSaveFrame}
                  onToggleShortcuts={handleToggleShortcutsPanel}
                  onClose={() => setShowSettings(false)}
                  showPrevious={Boolean(prevEpisode && title)}
                  onPrevious={() => {
                    if (prevEpisode && title)
                      navigate(playPath(prevEpisode, title));
                  }}
                  showNext={Boolean(nextEpisode && !isEnded && title)}
                  onNext={() => {
                    if (nextEpisode && title)
                      navigate(playPath(nextEpisode, title));
                  }}
                  pipAvailable={pipAvailable}
                  onTogglePip={handleTogglePip}
                  loop={loop}
                  onToggleLoop={handleToggleLoop}
                  aspect={aspect}
                  onAspectChange={setAspect}
                  autoplayNext={autoplayNext}
                  onAutoplayNextChange={handleAutoplayNextChange}
                />
              ) : null}
              </AnimatePresence>
              <AnimatePresence>
              {showChapters && chapters.length > 0 ? (
                <ChaptersPanel
                  key="player-chapters"
                  panelRef={chaptersPanelRef}
                  chapters={chapters}
                  currentSeconds={displayedCurrentTime}
                  onSeek={seekToAbsolute}
                  onClose={() => setShowChapters(false)}
                />
              ) : null}
              </AnimatePresence>
              
            </>
          ) : null}
        </div>
      ) : prepareRequest ? (
        <PrepareOverlay
          percent={preparePercent}
          eta={prepareEta}
          onCancel={handleCancelPrepare}
          detail={
            resume > 0
              ? `Getting this file ready to play from ${formatResumeAt(resume)}.`
              : undefined
          }
        />
      ) : (
        <LoadingPlayer />
      )}

      {actionError && !fatalDetail && !missingTool ? (
        <p role="alert" className="text-xs text-danger">
          {actionError}
        </p>
      ) : null}

    </section>
  );
}
