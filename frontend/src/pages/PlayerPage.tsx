import {
  ArrowLeft,
  Captions,
  List,
  Loader2,
  Maximize,
  MonitorPlay,
  Pause,
  PictureInPicture2,
  Play,
  RotateCcw,
  RotateCw,
  SkipBack,
  SkipForward,
  SlidersHorizontal,
  Volume2,
  VolumeX,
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
  saveProgressKeepalive,
  useEpisode,
  usePlaybackTracks,
  usePlayEpisode,
  useSetProgress,
  useSetWatched,
  useTitle,
} from "../api/hooks";
import { Button } from "../components/Button";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { useToast } from "../components/Toast";
import {
  episodeCode,
  episodeDisplayName,
  formatResumeAt,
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
import {
  PLAYBACK_RATES,
  SHORTCUT_HELP,
  nextPlaybackRate,
  playerKeyAction,
  type PlayerKeyEventLike,
} from "./playerKeyboard";
import { useUpNextCountdown } from "./useUpNextCountdown";

const AUTO_SAVE_MS = 10_000;

// Keep-next-ready prepare fires once playback enters its final
// stretch (or ends, whichever first) so the next episode's remux
// is warm by the time it is opened.
const KEEP_NEXT_REMAINING_SEC = 300;

interface PendingRestore {
  target: number;
  wasPlaying: boolean;
  // True only for the mount's initial resume restore (set by the
  // stream-init effect); audio-switch/retry restores never set it,
  // so they can never trigger the resume/start-over choice.
  initial?: boolean;
}

interface ResolvedEpisode {
  title: TitleDetailOut;
  episode: EpisodeOut;
}

interface PrepareRequest {
  episodeId: number;
  audio: number | null;
  initial: boolean;
  // "hls" requests background HLS segmenting for this activation
  // (instant start); absent means the existing remux-then-play flow.
  format?: "hls";
  // HLS seek bucket (absolute seconds) to start segmenting at;
  // only sent with format=hls when > 0. The element timeline is
  // window-relative to this offset while the bucket is active.
  start?: number;
}

interface HlsActivation {
  episodeId: number;
  audio: number | null;
  initial: boolean;
  start: number;
}

type ActiveHlsAttach = Exclude<HlsAttachResult, { kind: "unsupported" }>;

const MAX_PREPARE_POLLS = 1800;
const PREPARE_TIMEOUT_ERROR =
  "Preparing this file is taking too long. Please try again.";
const PREPARE_GENERIC_ERROR =
  "Could not prepare this file for browser playback.";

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

/** Transport clock: `m:ss` under an hour, `h:mm:ss` above. */
export function formatPlayerTime(totalSeconds: number): string {
  if (!Number.isFinite(totalSeconds) || totalSeconds < 0) return "0:00";
  const seconds = Math.floor(totalSeconds);
  const pad = (n: number) => String(n).padStart(2, "0");
  const secs = seconds % 60;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}:${pad(secs)}`;
  const hours = Math.floor(seconds / 3600);
  return `${hours}:${pad(Math.floor(seconds / 60) % 60)}:${pad(secs)}`;
}

/**
 * Timeline position (percent) of a chapter starting at absolute
 * `startAbs`, for a bucket window starting at `offset` with the
 * given element duration. Null when outside the window (or when
 * the duration/inputs are unusable).
 */
export function chapterMarkerPercent(
  startAbs: number,
  offset: number,
  windowDuration: number,
): number | null {
  if (
    !Number.isFinite(startAbs) ||
    !Number.isFinite(offset) ||
    !Number.isFinite(windowDuration) ||
    windowDuration <= 0
  ) {
    return null;
  }
  const pct = ((startAbs - offset) / windowDuration) * 100;
  if (pct < 0 || pct > 100) return null;
  return Math.min(100, Math.max(0, pct));
}

/**
 * HLS seek bucket for a resume position: the 300s floor the server
 * quantises `start` to, so segmenting can begin near the resume
 * point. Positions under 300s (and invalid ones) use bucket 0.
 */
export function bucketForResume(savedSeconds: number): number {
  return Number.isFinite(savedSeconds) && savedSeconds >= 300
    ? Math.floor(savedSeconds / 300) * 300
    : 0;
}

/**
 * Quantised bucket to SEND (prepare/playlist/subtitle/cancel URLs):
 * the backend expects an integer bucket and resolves the actual
 * PTS itself from it. The mapping offset is the actual PTS, which
 * is always <= its bucket (keyframe undershoot), so round to the
 * nearest bucket — floor would send the previous bucket, and a
 * >=300 gate would drop bucket-300 actuals like 298.173 to 0.
 */
export function subtitleStartParam(offset: number): number {
  return Number.isFinite(offset) && offset > 0
    ? Math.round(offset / 300) * 300
    : 0;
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

/**
 * True total duration for display/seek math: the probe runtime
 * when known, else the mapping offset plus the element's current
 * (live-edge) duration.
 */
export function fullDurationSeconds(
  runtimeSeconds: number | null | undefined,
  offset: number,
  elementDuration: number,
): number {
  if (
    runtimeSeconds != null &&
    Number.isFinite(runtimeSeconds) &&
    runtimeSeconds > 0
  ) {
    return runtimeSeconds;
  }
  return (
    offset +
    (Number.isFinite(elementDuration) && elementDuration > 0
      ? elementDuration
      : 0)
  );
}

/**
 * Mapping offset for a started HLS activation: the actual
 * first-segment PTS when the server reported one (exact, correcting
 * keyframe undershoot), else the requested quantised bucket.
 */
export function activationOffset(
  started: { start_pts?: number | null },
  requestedBucket: number,
): number {
  const pts = started.start_pts;
  return pts != null && Number.isFinite(pts) && pts >= 0
    ? pts
    : requestedBucket;
}

/**
 * Whether "Start over" must restart the activation at bucket 0:
 * in a bucketed window, element 0 is the bucket start, not the
 * episode beginning, so only a fresh bucket-0 activation can
 * honour restart-from-the-beginning.
 */
export function startOverNeedsBucketRestart(offset: number): boolean {
  return offset > 0;
}

/**
 * Whether an absolute seek target lies outside what the current
 * HLS window can serve directly (before the bucket, or beyond
 * the buffered edge + 60s grace), requiring a fresh activation
 * at that target's bucket instead of an element seek.
 */
export function seekNeedsRestart(
  absTarget: number,
  offset: number,
  bufferedEnd: number,
  windowDuration: number,
): boolean {
  if (!Number.isFinite(absTarget) || !Number.isFinite(offset)) return false;
  const edge = bufferedEnd > 0 ? bufferedEnd : windowDuration;
  if (!Number.isFinite(edge)) return false;
  return absTarget < offset || absTarget > offset + edge + 60;
}

/** Element (window-relative) time -> absolute source time. */
export function toAbsoluteTime(windowSeconds: number, offset: number): number {
  return Number.isFinite(windowSeconds) ? offset + windowSeconds : offset;
}

/** Absolute source time -> element (window-relative) time, clamped at 0. */
export function toWindowTime(absoluteSeconds: number, offset: number): number {
  return Math.max(0, absoluteSeconds - offset);
}

/**
 * Whether a saved position is far enough in to be worth an explicit
 * resume/start-over choice instead of a silent seek.
 */
export function shouldOfferResume(savedSeconds: number): boolean {
  return Number.isFinite(savedSeconds) && savedSeconds >= 10;
}

/**
 * Whether a pending restore seek must wait: on live-edge HLS the
 * known duration can lag the target (fresh bucket segmenting), and
 * seeking now would clamp to the edge. NaN duration is not a
 * deferral — attempt the seek as usual.
 */
export function shouldDeferPendingSeek(target: number, duration: number): boolean {
  return Number.isFinite(target) && Number.isFinite(duration) && target > duration;
}

export const SUBTITLE_SIZES = [
  { value: "small", label: "Small", cue: "0.85em" },
  { value: "default", label: "Default", cue: "1em" },
  { value: "large", label: "Large", cue: "1.3em" },
] as const;

/** Cue font size for a subtitle-size value; unknown/null use Default. */
export function subtitleSizeCue(value: string | null): string {
  return (
    SUBTITLE_SIZES.find((size) => size.value === value)?.cue ??
    SUBTITLE_SIZES.find((size) => size.value === "default")!.cue
  );
}

const SUBTITLE_SIZE_STORAGE_KEY = "circleflix-player-subtitle-size";
const SPEED_STORAGE_KEY = "circleflix-player-speed";
const VOLUME_STORAGE_KEY = "circleflix-player-volume";

/** Persisted playback rate (localStorage), validated against PLAYBACK_RATES. */
export function storedPlaybackRate(): number {
  try {
    const raw = localStorage.getItem(SPEED_STORAGE_KEY);
    if (raw == null) return 1;
    const value = Number(raw);
    return Number.isFinite(value) && PLAYBACK_RATES.includes(value)
      ? value
      : 1;
  } catch {
    return 1;
  }
}

/** Persisted volume 0..1 (localStorage), validated to range. */
export function storedVolume(): number {
  try {
    const raw = localStorage.getItem(VOLUME_STORAGE_KEY);
    if (raw == null) return 1;
    const value = Number(raw);
    return Number.isFinite(value) && value >= 0 && value <= 1 ? value : 1;
  } catch {
    return 1;
  }
}

function persistPlaybackRate(rate: number) {
  try {
    localStorage.setItem(SPEED_STORAGE_KEY, String(rate));
  } catch {
    // Storage unavailable: rate still applies for this session.
  }
}

function persistVolume(volume: number) {
  try {
    localStorage.setItem(VOLUME_STORAGE_KEY, String(volume));
  } catch {
    // Storage unavailable: volume still applies for this session.
  }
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

export function PrepareProgress({
  percent,
  eta,
}: {
  percent: number | null;
  eta: string | null;
}) {
  if (percent == null) return null;
  return (
    <div className="w-full max-w-sm space-y-1.5 px-6">
      <div
        role="progressbar"
        aria-label="Preparing playback"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={percent}
        className="h-2 w-full overflow-hidden rounded-full bg-surface2"
      >
        <div className="h-full bg-accent" style={{ width: `${percent}%` }} />
      </div>
      <p className="text-center text-xs">
        {percent}%{eta ? ` · ${eta}` : ""}
      </p>
    </div>
  );
}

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
function playbackQuery(
  audio: number | null,
  format?: string,
  start?: number,
): string {
  const params = new URLSearchParams();
  if (audio != null) params.set("audio", String(audio));
  if (format) params.set("format", format);
  if (start != null && start > 0) params.set("start", String(start));
  const query = params.toString();
  return query ? `?${query}` : "";
}

function hlsPlaylistUrl(
  episodeId: number,
  audio: number | null,
  start?: number,
): string {
  return `/api/playback/${episodeId}/hls/index.m3u8${playbackQuery(audio, undefined, start)}`;
}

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

const LANGUAGE_NAMES: Record<string, string> = {
  eng: "English",
  spa: "Spanish",
  fre: "French",
  fra: "French",
  ger: "German",
  deu: "German",
  ita: "Italian",
  por: "Portuguese",
  jpn: "Japanese",
  kor: "Korean",
  chi: "Chinese",
  zho: "Chinese",
  rus: "Russian",
  ara: "Arabic",
  hin: "Hindi",
  dut: "Dutch",
  nld: "Dutch",
  swe: "Swedish",
  nor: "Norwegian",
  dan: "Danish",
  fin: "Finnish",
  pol: "Polish",
  tur: "Turkish",
  ukr: "Ukrainian",
};

function languageName(language: string | null): string | null {
  if (!language) return null;
  const trimmed = language.trim();
  if (!trimmed) return null;
  return LANGUAGE_NAMES[trimmed.toLowerCase()] ?? trimmed;
}

function trackLabel(
  track: PlaybackTrackOut,
  kind: "Audio" | "Subtitle",
  ordinal: number,
): string {
  const parts = [track.title, languageName(track.language)]
    .map((part) => part?.trim())
    .filter((part): part is string => Boolean(part));
  const unique = [...new Set(parts)];
  return unique.length > 0 ? unique.join(" · ") : `${kind} ${ordinal}`;
}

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

const selectClassName =
  "mt-1 block min-h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent sm:w-auto";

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
  const setProgress = useSetProgress();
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
  const defaultAudioIndex =
    tracks?.audio.find((track) => track.default)?.index ??
    tracks?.audio[0]?.index ??
    null;

  // Capture the saved resume position once, before any of our own
  // periodic saves refetch the title and move progress_seconds.
  const resumeRef = useRef<number | null>(null);
  if (resumeRef.current == null && episode) {
    resumeRef.current = episode.progress_seconds > 0 ? episode.progress_seconds : 0;
  }

  const videoRef = useRef<HTMLVideoElement | null>(null);
  const pendingRestoreRef = useRef<PendingRestore | null>(null);
  // Saves are suppressed until the mount's restore seek (resume, or an
  // audio-switch restore) has actually landed; otherwise a pause or
  // pagehide at currentTime=0 during load would overwrite the saved
  // progress with 0. Starts false; the init effect flips it true when
  // no restore is needed, and seeked/canplay flip it after a restore.
  const resumeAppliedRef = useRef(false);
  const lastSavedRef = useRef(-1);
  const lastSaveAtRef = useRef(0);
  const endedRef = useRef(false);
  const watchedSentRef = useRef(false);
  const streamInitForRef = useRef<number | null>(null);
  // Episode for which the resume/start-over choice was already made,
  // so the initial restore is offered at most once per mount.
  const resumeChoiceMadeRef = useRef<number | null>(null);
  // One-shot resume override for the stream-init effect (start-over
  // bucket restart): when set, it replaces the captured resume
  // position for bucket + initial pending computation, then clears.
  const resumeOverrideRef = useRef<number | null>(null);
  // Play state captured when a restart is triggered, carried into
  // the re-armed initial pending restore of the new activation.
  const resumeOverrideWasPlayingRef = useRef(false);
  // Current HLS attachment + the activation that started it; the
  // fallback guard keys the at-most-once mp4 fallback per episode/audio.
  const hlsAttachRef = useRef<ActiveHlsAttach | null>(null);
  const hlsActivationRef = useRef<HlsActivation | null>(null);
  const hlsFallbackRef = useRef<string | null>(null);
  const hlsPlayingRef = useRef(false);
  // Absolute-time offset of the active HLS bucket (0 when the
  // element timeline is absolute: bucket 0, mp4, native). Set when
  // an HLS activation starts; reset on mp4 fallback/reload and on
  // episode change. All app-facing times are absolute; the element
  // time is window-relative while this is > 0.
  const hlsOffsetRef = useRef(0);
  // Element key (episode+stream key) whose transport defaults
  // (persisted volume/rate) were already applied to the element.
  const transportDefaultsAppliedRef = useRef<string | null>(null);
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

  const [streamState, setStreamState] = useState<{
    audio: number | null;
    key: number;
    format?: "hls";
  }>({ audio: null, key: 0 });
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
  const [showShortcuts, setShowShortcuts] = useState(false);
  const [showChapters, setShowChapters] = useState(false);
  const [showSettings, setShowSettings] = useState(false);
  const [chromeVisible, setChromeVisible] = useState(true);
  const chromeTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const transportPinnedRef = useRef(false);
  const settingsPopoverRef = useRef<HTMLDivElement | null>(null);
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
  // Incrementing this re-runs the stream-init effect for a fresh
  // initial activation (start-over bucket restart).
  const [streamRestartNonce, setStreamRestartNonce] = useState(0);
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

  useEffect(() => {
    return () => {
      if (keyHintTimeoutRef.current != null) {
        clearTimeout(keyHintTimeoutRef.current);
        keyHintTimeoutRef.current = null;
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
    showChapters ||
    showShortcuts;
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

  const handleStagePointerMove = () => {
    setChromeVisible(true);
    if (!chromePinnedByState && !transportPinnedRef.current) {
      armChromeAutoHide();
    }
  };

  // Settings popover: outside pointerdown / Escape closes (local
  // handlers; the keyboard map has no Esc binding to conflict).
  useEffect(() => {
    if (!showSettings) return;
    const onPointerDown: (event: globalThis.PointerEvent) => void = (
      event,
    ) => {
      const target = event.target as Node;
      if (settingsPopoverRef.current?.contains(target)) return;
      if (settingsTriggerRef.current?.contains(target)) return;
      setShowSettings(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setShowSettings(false);
    };
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [showSettings]);

  // Auto-advance to the next episode when the title opted in via
  // auto_download_next; replay (handlePlay) clears isEnded below,
  // which disables the countdown through `enabled`.
  const upNext = useUpNextCountdown({
    enabled: isEnded && !!nextEpisode && !!title?.auto_download_next,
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
    // A restart (start-over / replay / far seek) sets a one-shot
    // override that replaces the captured resume position for
    // this activation, carrying its pre-restart play state.
    const resumeOverride = resumeOverrideRef.current;
    resumeOverrideRef.current = null;
    const overrideWasPlaying = resumeOverrideWasPlayingRef.current;
    resumeOverrideWasPlayingRef.current = false;
    const resume = resumeOverride ?? resumeRef.current ?? 0;
    const defaultSub = tracks.subtitles.find(
      (track) => track.default && track.convertible !== false,
    );
    const subValue = defaultSub ? String(defaultSub.index) : "off";
    selectedSubRef.current = subValue;
    setSelectedSub(subValue);
    // HLS seek bucket for resuming viewers: segmenting starts at
    // the bucket so playback is instant at the resume point, and
    // the element timeline becomes window-relative to it. Bucket 0
    // (native/mp4/short resumes) leaves every time absolute.
    const hlsProbe = videoRef.current ?? document.createElement("video");
    const useHls =
      !isBrowserNativeTracks(tracks) && hlsPlaybackSupported(hlsProbe);
    const resumeBucket = useHls ? bucketForResume(resume) : 0;
    if (resume > 0) {
      pendingRestoreRef.current = {
        target: toWindowTime(resume, resumeBucket),
        wasPlaying: resumeOverride != null ? overrideWasPlaying : false,
        initial: true,
      };
      resumeAppliedRef.current = false;
    } else if (resumeOverride != null) {
      // Restart at absolute 0: pending at element 0 with saves
      // suppressed until the seek lands (existing machinery).
      pendingRestoreRef.current = {
        target: 0,
        wasPlaying: overrideWasPlaying,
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
        start: resumeBucket > 0 ? resumeBucket : undefined,
      });
    }
  }, [
    defaultAudioIndex,
    episodeResolutionPending,
    episodeId,
    episodeIdValid,
    streamRestartNonce,
    tracks,
  ]);

  // Background preparation: POST starts (or reuses) the server
  // remux (mp4) or HLS segmenting (format=hls). Mp4 polls status on
  // a setTimeout chain; done mounts (first play) or remounts the
  // stream (audio switch) so the usual loadedmetadata restore
  // applies. HLS instead mounts in hls mode as soon as segmenting
  // starts (the attach effect owns the playlist). Errors surface
  // through prepareError. Transient poll failures keep polling.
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
  }, [prepareRequest]);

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
    setPrepareRequest({
      episodeId: activation.episodeId,
      audio: activation.audio,
      initial: activation.initial,
    });
  }, []);

  // Attach/detach the HLS source for hls-mode streams. Keyed by
  // streamState.key (the <video> remounts per key), so cleanup
  // destroys the previous attachment on audio switch, episode
  // change, fallback remount, and unmount. The pending-restore
  // seek in handleLoadedMetadata operates on this same element.
  useEffect(() => {
    if (streamState.format !== "hls" || episodeId == null) return;
    const activation = hlsActivationRef.current;
    // Stale activation from a previous episode/audio: the new
    // activation's start will bump the key and re-run this effect.
    if (
      !activation ||
      activation.episodeId !== episodeId ||
      activation.audio !== streamState.audio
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
  }, [
    episodeId,
    fallbackHlsToMp4,
    streamState.audio,
    streamState.format,
    streamState.key,
  ]);

  const currentPosition = useCallback((): number => {
    return videoRef.current?.currentTime ?? 0;
  }, []);

  const saveProgress = useCallback(
    (position: number) => {
      if (!episodeIdValid || endedRef.current) return;
      // Never overwrite saved progress before this mount's resume (or
      // audio-restore) seek has landed — currentTime is still 0 then.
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
    [episodeId, episodeIdValid, setProgress],
  );

  // Leave-time save: pagehide/beforeunload, visibilitychange to
  // hidden (mobile/background-tab discard paths may not fire
  // pagehide), plus unmount (SPA navigation shows neither event).
  // Same endpoint as useSetProgress, keepalive.
  useEffect(() => {
    if (!episodeIdValid) return;
    const save = () => {
      if (endedRef.current) return;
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
  }, [episodeId, episodeIdValid]);

  /** Reload the file stream for a new audio track (or retry), restoring
   * the current position once the new source's metadata arrives. */
  const reloadStream = useCallback(
    (target: number, options: { audio?: number | null; wasPlaying?: boolean } = {}) => {
      if (!episodeIdValid) return;
      // Reloads always mount the absolute mp4 timeline: convert the
      // element-relative target (when an HLS bucket was active) and
      // drop the offset so saves/display follow the new stream.
      pendingRestoreRef.current = {
        target: toAbsoluteTime(target, hlsOffsetRef.current),
        wasPlaying: options.wasPlaying ?? false,
      };
      hlsOffsetRef.current = 0;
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
      hlsOffsetRef.current = 0;
      resumeOverrideRef.current = null;
      resumeOverrideWasPlayingRef.current = false;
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

  const handleResumeChoice = useCallback(() => {
    const video = videoRef.current;
    if (!video || !resumeChoice) return;
    // resumeChoice.target is absolute (for display); the element
    // seek and re-armed pending restore use window-relative time.
    const windowTarget = toWindowTime(
      resumeChoice.target,
      hlsOffsetRef.current,
    );
    resumeChoiceMadeRef.current = episodeId;
    setResumeChoice(null);
    pendingRestoreRef.current = {
      target: windowTarget,
      wasPlaying: true,
      initial: true,
    };
    try {
      video.currentTime = windowTarget;
    } catch {
      // Seeking to the restore point is best-effort.
    }
    void video.play().catch(() => {});
  }, [episodeId, resumeChoice]);

  // Restart the activation at an absolute target through the
  // stream-init effect with a resume override (bucket derived
  // from the target; mp4 initial flow when HLS is unavailable).
  // Shared by Start-over, replay-after-ended, and far seeks.
  // The initial-choice gate stays closed for the new activation:
  // every restart marks the choice made for this episode.
  const restartAtResume = useCallback(
    (absoluteTarget: number) => {
      const video = videoRef.current;
      resumeOverrideRef.current = absoluteTarget;
      resumeOverrideWasPlayingRef.current =
        !!video && !video.paused && !video.ended;
      resumeChoiceMadeRef.current = episodeId;
      // Tear the old attach down synchronously: its hls.js instance
      // must not outlive the restart gap and report a stale fatal
      // against the new activation's state.
      hlsAttachRef.current?.destroy();
      hlsAttachRef.current = null;
      hlsPlayingRef.current = false;
      hlsOffsetRef.current = 0;
      streamInitForRef.current = null;
      setVideoError(null);
      setStreamInitialized(false);
      setIsPreparing(true);
      setStreamRestartNonce((nonce) => nonce + 1);
    },
    [episodeId],
  );

  // Seek to an absolute source position: in-window targets seek
  // the element directly (play state preserved); targets outside
  // the served window restart the activation at their bucket.
  // While the resume choice is pending the overlay owns seeks.
  const seekToAbsolute = useCallback(
    (absTarget: number) => {
      if (resumeChoice) return;
      const video = videoRef.current;
      if (!video) return;
      if (
        seekNeedsRestart(
          absTarget,
          hlsOffsetRef.current,
          transport.bufferedEnd,
          transport.duration,
        )
      ) {
        restartAtResume(absTarget);
        return;
      }
      video.currentTime = toWindowTime(absTarget, hlsOffsetRef.current);
    },
    [
      restartAtResume,
      resumeChoice,
      transport.bufferedEnd,
      transport.duration,
    ],
  );

  const handleStartOverChoice = useCallback(() => {
    const video = videoRef.current;
    if (!video || !resumeChoice) return;
    resumeChoiceMadeRef.current = episodeId;
    setResumeChoice(null);
    if (startOverNeedsBucketRestart(hlsOffsetRef.current)) {
      // Element 0 in a bucketed window is the bucket start, not the
      // episode beginning: restart the activation at bucket 0.
      restartAtResume(0);
      return;
    }
    pendingRestoreRef.current = { target: 0, wasPlaying: true, initial: true };
    try {
      video.currentTime = 0;
    } catch {
      // Seeking to the start is best-effort.
    }
    saveProgress(0);
    void video.play().catch(() => {});
  }, [episodeId, restartAtResume, resumeChoice, saveProgress]);

  // Shared by the keyboard handler and the transport bar buttons.
  const handleToggleCaptions = useCallback(() => {
    if (selectedSub !== "off") {
      savedCaptionsRef.current = selectedSub;
      setSelectedSub("off");
      showHint("Subtitles off");
    } else {
      const defaultSub = selectableSubtitles.find((track) => track.default);
      const restored =
        savedCaptionsRef.current ??
        (defaultSub ? String(defaultSub.index) : "off");
      setSelectedSub(restored);
      showHint(restored === "off" ? "Subtitles off" : "Subtitles on");
    }
  }, [selectableSubtitles, selectedSub, showHint]);

  const handleToggleFullscreen = useCallback(() => {
    const video = videoRef.current;
    if (!video) return;
    if (document.fullscreenElement) {
      void Promise.resolve(document.exitFullscreen()).catch(() => {});
    } else if (video.requestFullscreen) {
      void Promise.resolve(video.requestFullscreen()).catch(() => {});
    }
  }, []);

  // Keyboard shortcuts (see playerKeyboard.ts for the keymap). The
  // pure mapper guards modified combos, editable/select targets, and
  // Space/K on focused interactive elements (which keep native
  // handling, so playback never double-toggles).
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      const target = event.target as HTMLElement | null;
      let targetKind: PlayerKeyEventLike["targetKind"] = "other";
      if (target) {
        if (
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
        setShowShortcuts((value) => !value);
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
            handleResumeChoice();
          } else if (video.ended && startOverNeedsBucketRestart(hlsOffsetRef.current)) {
            // Replay in bucket mode restarts at the episode
            // beginning via a fresh bucket-0 activation.
            restartAtResume(0);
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
            transport.bufferedEnd,
            transport.duration,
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
        case "toggle-fullscreen": {
          handleToggleFullscreen();
          break;
        }
        case "toggle-captions": {
          handleToggleCaptions();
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
    handleResumeChoice,
    handleToggleCaptions,
    handleToggleFullscreen,
    navigate,
    nextEpisode,
    prevEpisode,
    restartAtResume,
    resumeChoice,
    seekToAbsolute,
    showHint,
    title,
    transport.bufferedEnd,
    transport.duration,
  ]);

  const handleExternalPlay = () => {
    if (!episodeIdValid) return;
    setActionError(null);
    playEpisode.mutate(episodeId, {
      onSuccess: (result) => toast.success(playSuccessMessage(result)),
      onError: (error) => {
        const detail =
          error instanceof ApiError
            ? error.detail
            : error.message || "Could not play this episode in your player.";
        setActionError(detail);
        toast.error(detail);
      },
    });
  };

  const togglePlayback = () => {
    const video = videoRef.current;
    if (!video) return;
    if (video.ended && startOverNeedsBucketRestart(hlsOffsetRef.current)) {
      // Replay in bucket mode restarts at the episode beginning
      // via a fresh bucket-0 activation (as Start-over does).
      restartAtResume(0);
      return;
    }
    if (video.paused || video.ended) {
      void video.play().catch(() => {});
    } else {
      video.pause();
    }
  };

  // Transport state sync: the <video> remounts per stream key, so
  // listeners are (re)registered per key/episode and cleaned up on
  // change/unmount. All reads are guarded (duration is NaN before
  // metadata; the element may be absent during prepare states).
  useEffect(() => {
    const video = videoRef.current;
    if (!video) return;
    const sync = (event?: Event) => {
      // First sync for this element: apply persisted volume/rate
      // from transport state before reading element values back.
      const elementKey = `${episodeId}:${streamState.key}`;
      if (transportDefaultsAppliedRef.current !== elementKey) {
        transportDefaultsAppliedRef.current = elementKey;
        video.playbackRate = transport.playbackRate;
        video.volume = transport.volume;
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
        shouldOfferResume(
          toAbsoluteTime(pending.target, hlsOffsetRef.current),
        );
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
          void video.play().catch(() => {});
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
      "loadedmetadata",
      "durationchange",
      "volumechange",
      "ratechange",
      "play",
      "pause",
      "progress",
    ] as const;
    events.forEach((event) => video.addEventListener(event, sync));
    return () => {
      events.forEach((event) => video.removeEventListener(event, sync));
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
    video.currentTime = nextTime;
  };

  const handleSeekInput = (event: ChangeEvent<HTMLInputElement>) => {
    const video = videoRef.current;
    if (!video) return;
    // The slider speaks absolute seconds; the element is window-relative.
    video.currentTime = toWindowTime(
      Number(event.target.value),
      hlsOffsetRef.current,
    );
  };

  // Double-tap edge thirds of the video seek ∓10s (Video.js pattern).
  // Taps starting on controls/dialogs inside the wrapper are ignored;
  // single taps do nothing (no added delay).
  const handleVideoPointerDown = (event: PointerEvent<HTMLDivElement>) => {
    if (
      (event.target as HTMLElement).closest(
        'button, select, input, [role="dialog"]',
      )
    ) {
      tapDownRef.current = null;
      return;
    }
    tapDownRef.current = {
      x: event.clientX,
      y: event.clientY,
      timeMs: performance.now(),
    };
  };

  const handleVideoPointerUp = (event: PointerEvent<HTMLDivElement>) => {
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
    if (delta !== 0) {
      seekBySeconds(delta);
      showHint(delta > 0 ? "+10s" : "-10s");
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
    const abs = hlsOffset + fraction * (displayedDuration - hlsOffset);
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

  const handleSpeedChange = (event: ChangeEvent<HTMLSelectElement>) => {
    const video = videoRef.current;
    if (!video) return;
    video.playbackRate = Number(event.target.value);
    persistPlaybackRate(video.playbackRate);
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
    // (resumeRef) — reconverting the window-relative pending via
    // the ACTUAL PTS offset would drift it by the undershoot.
    // Fall back to conversion only if the capture is unavailable.
    const capturedResume = resumeRef.current;
    const absolutePendingTarget =
      capturedResume != null && Number.isFinite(capturedResume)
        ? capturedResume
        : toAbsoluteTime(pending.target, hlsOffsetRef.current);
    if (
      pending.initial &&
      shouldOfferResume(absolutePendingTarget) &&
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
      void video.play().catch(() => {});
    }
  };

  const handleSeeked = () => {
    markRestoreAppliedIfLanded();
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
    if (performance.now() - lastSaveAtRef.current >= AUTO_SAVE_MS) {
      saveProgress(video.currentTime);
    }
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
              : error.message || "Could not mark this episode watched.";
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

  const handleAudioChange = (event: ChangeEvent<HTMLSelectElement>) => {
    const index = Number(event.target.value);
    if (!Number.isFinite(index)) return;
    if (!episodeIdValid || episodeId == null) return;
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
    // Non-HLS switch while bucketed: absolutize pending target now; offset resets on activation (complete()).
    let pendingTarget = targetPosition;
    if (!useHls && hlsOffsetRef.current > 0) {
      pendingTarget = toAbsoluteTime(targetPosition, hlsOffsetRef.current);
    }
    pendingRestoreRef.current = { target: pendingTarget, wasPlaying };
    resumeAppliedRef.current = false;
    setVideoError(null);
    setPrepareError(null);
    setPrepareStatus(null);
    setIsPreparing(true);
    // Same prepare cycle as initial playback, with HLS segmenting
    // when available; the attach effect destroys the previous
    // stream's attachment when the key bumps on start success.
    // Audio switches reuse the current activation's bucket.
    const reusedBucket = subtitleStartParam(hlsOffsetRef.current);
    setPrepareRequest({
      episodeId,
      audio: index,
      initial: false,
      format: useHls ? "hls" : undefined,
      start: useHls && reusedBucket > 0 ? reusedBucket : undefined,
    });
  };

  const handleSubtitleChange = (event: ChangeEvent<HTMLSelectElement>) => {
    setSelectedSub(event.target.value);
  };

  const handleSubtitleSizeChange = (event: ChangeEvent<HTMLSelectElement>) => {
    const value = event.target.value;
    setSubtitleSize(value);
    try {
      localStorage.setItem(SUBTITLE_SIZE_STORAGE_KEY, value);
    } catch {
      // Storage unavailable: the size still applies for this session.
    }
  };

  const handleRetry = () => {
    reloadStream(currentPosition(), { wasPlaying: false });
  };

  if (!episodeIdValid) {
    return (
      <section>
        <EmptyState
          title="Episode not found"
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
        ? "This episode couldn't be found."
        : tracksErrorRawDetail ||
          "The track list couldn't be loaded. Please try again."
      : null;
  const resolutionDetail = episodeResolutionFailed
    ? "This episode couldn't be found."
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
  const showPlayer =
    streamInitialized && tracks && !fatalDetail && !missingTool;

  const code =
    episode && title?.kind === "tv" ? episodeCode(episode) : "";
  const episodeLabel = episode ? episodeDisplayName(episode) : "Now playing";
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
    const targetStart = prepareRequest
      ? prepareRequest.start
      : streamState.format === "hls"
        ? subtitleStartParam(hlsOffsetRef.current)
        : undefined;
    // Cancelling an already-mounted HLS stream (preparing overlay
    // still up) tears it down and leaves, like an initial cancel.
    const cancellingActiveHls =
      !prepareRequest && streamState.format === "hls";
    if (episodeIdValid && episodeId != null) {
      void api<PrepareStatusOut>(
        `/api/playback/${episodeId}/prepare${playbackQuery(targetAudio, targetFormat, targetStart)}`,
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

  // Transport state is element-relative; display/slider speak
  // absolute seconds while a seek bucket is active. The total is
  // the true runtime when known, so the slider does not grow
  // with the live edge while segmenting catches up.
  const hlsOffset = hlsOffsetRef.current;
  const subtitleBucket = subtitleStartParam(hlsOffset);
  const displayedCurrentTime = toAbsoluteTime(
    transport.currentTime,
    hlsOffset,
  );
  const displayedDuration = fullDurationSeconds(
    episode?.runtime_seconds,
    hlsOffset,
    transport.duration,
  );
  const bufferedPercent =
    displayedDuration > hlsOffset
      ? Math.min(
          100,
          (transport.bufferedEnd / (displayedDuration - hlsOffset)) * 100,
        )
      : 0;
  const transportMuted = transport.muted || transport.volume === 0;
  const currentRate = PLAYBACK_RATES.reduce(
    (best, rate) =>
      Math.abs(rate - transport.playbackRate) <
      Math.abs(best - transport.playbackRate)
        ? rate
        : best,
    PLAYBACK_RATES[0],
  );

  return (
    <section className="space-y-5">
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0 space-y-1">
          {title?.name ? (
            <p className="text-xs font-medium tracking-wide text-accent uppercase">
              {title.name}
            </p>
          ) : null}
          <h1 className="text-2xl font-semibold break-words text-text sm:text-3xl">
            {code ? <span className="text-muted">{code} · </span> : null}
            {episodeLabel}
          </h1>
          {episode?.filename ? (
            <p
              className="truncate text-xs text-muted"
              title={episode.filename}
            >
              {episode.filename}
            </p>
          ) : null}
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
        <div className="rounded-xl border border-border bg-surface">
          <ErrorState
            message="Browser player isn't available"
            detail={`This install is missing ${missingTool}, which the built-in browser player needs to play this file. External players work without it.`}
          />
          <div className="-mt-6 flex flex-col items-center gap-2 px-6 pb-8">
            <Button
              variant="primary"
              loading={playEpisode.isPending}
              onClick={handleExternalPlay}
              icon={
                <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
              }
              aria-label="Play in your player"
            >
              {playEpisode.isPending ? "Starting…" : "Play in your player"}
            </Button>
            {actionError ? (
              <p role="alert" className="max-w-md text-center text-xs text-danger">
                {actionError}
              </p>
            ) : null}
          </div>
        </div>
      ) : fatalDetail ? (
        <div className="rounded-xl border border-border bg-surface">
          <ErrorState
            message={
              resolutionDetail
                ? "Couldn't load this episode"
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
          />
          {resolutionDetail ? null : (
            <div className="-mt-6 flex flex-col items-center gap-2 px-6 pb-8">
              <Button
                variant="primary"
                loading={playEpisode.isPending}
                onClick={handleExternalPlay}
                icon={
                  <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
                }
                aria-label="Play in your player"
              >
                {playEpisode.isPending ? "Starting…" : "Play in your player"}
              </Button>
              {actionError ? (
                <p role="alert" className="max-w-md text-center text-xs text-danger">
                  {actionError}
                </p>
              ) : null}
            </div>
          )}
        </div>
      ) : showPlayer ? (
        <div
          className={`relative aspect-video w-full overflow-hidden rounded-xl border border-border bg-black lg:mx-auto lg:max-w-5xl${chromeHidden ? " cursor-none" : ""}`}
          style={
            { "--subtitle-size": subtitleSizeCue(subtitleSize) } as CSSProperties
          }
          onPointerDown={handleVideoPointerDown}
          onPointerUp={handleVideoPointerUp}
          onPointerMove={handleStagePointerMove}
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
            togglePlayback();
          }}
        >
          <video
            key={`${episodeId}:${streamState.key}`}
            ref={videoRef}
            aria-label={episodeLabel}
            className="h-full w-full bg-black"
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
                src={`/api/playback/${episodeId}/subtitles/${subtitle.index}.vtt${subtitleBucket > 0 ? `?start=${subtitleBucket}` : ""}`}
                srcLang={srclangFor(subtitle.language)}
                default={String(subtitle.index) === selectedSub}
              />
            ))}
          </video>
          {keyHint ? (
            <div
              aria-live="polite"
              className="pointer-events-none absolute top-3 left-1/2 z-10 -translate-x-1/2 rounded-full border border-border bg-surface px-3 py-1 text-sm text-text"
            >
              {keyHint}
            </div>
          ) : null}
          {isPreparing ? (
            <div
              role="status"
              aria-busy="true"
              className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center gap-3 bg-black/60 text-white"
            >
              <Loader2
                aria-hidden="true"
                className="size-8 animate-spin text-accent motion-reduce:animate-none"
              />
              <p className="text-sm font-medium">Preparing playback…</p>
              <p className="max-w-sm text-center text-xs text-white/80">
                First play prepares a browser-friendly copy of this file.
                Long episodes can take a moment.
              </p>
              <PrepareProgress percent={preparePercent} eta={prepareEta} />
              {prepareRequest || streamState.format === "hls" ? (
                <Button
                  variant="secondary"
                  size="sm"
                  className="pointer-events-auto"
                  onClick={handleCancelPrepare}
                >
                  Cancel
                </Button>
              ) : null}
            </div>
          ) : isPaused ? (
            <button
              type="button"
              tabIndex={-1}
              aria-hidden="true"
              onClick={togglePlayback}
              aria-label={isEnded ? "Replay" : "Play"}
              className="absolute top-1/2 left-1/2 flex size-16 min-h-16 min-w-16 -translate-x-1/2 -translate-y-1/2 items-center justify-center rounded-full bg-black/60 text-white transition hover:bg-black/75 focus-visible:outline-2 focus-visible:outline-accent"
            >
              {isEnded ? (
                <RotateCcw aria-hidden="true" className="size-8" />
              ) : (
                <Play aria-hidden="true" className="size-8 fill-current" />
              )}
            </button>
          ) : null}
          {resumeChoice ? (
            <div
              role="dialog"
              aria-label="Resume playback"
              className="absolute inset-0 z-20 flex items-center justify-center bg-black/60 px-4"
            >
              <div className="w-full max-w-sm space-y-3 rounded-xl border border-border bg-surface px-5 py-4 text-center">
                <p className="text-sm font-medium text-text">
                  Resume from {formatResumeAt(resumeChoice.target)}?
                </p>
                <div className="flex flex-wrap items-center justify-center gap-3">
                  <Button
                    variant="primary"
                    size="sm"
                    className="min-h-11"
                    onClick={handleResumeChoice}
                  >
                    Resume
                  </Button>
                  <Button
                    variant="secondary"
                    size="sm"
                    className="min-h-11"
                    onClick={handleStartOverChoice}
                  >
                    Start over
                  </Button>
                </div>
              </div>
            </div>
          ) : null}
          {tracks && streamInitialized && !fatalDetail ? (
            <>
              <div
                data-player-chrome=""
                className={`absolute inset-x-0 bottom-0 transition-opacity duration-200 motion-safe:motion-reduce-none ${chromeVisibleEffective ? "opacity-100" : "pointer-events-none translate-y-1 opacity-0"}`}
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
                <div className="relative space-y-2 px-3 pb-2 sm:px-4">
                  {upNext.remaining != null && nextEpisode ? (
                    <div className="flex flex-wrap items-center gap-3">
                      <p className="text-sm text-text">
                        {nextEpisodeLabel(nextEpisode)} · playing in{" "}
                        {upNext.remaining}s
                      </p>
                      <Button
                        variant="secondary"
                        size="sm"
                        className="min-h-11"
                        onClick={upNext.cancel}
                      >
                        Cancel
                      </Button>
                    </div>
                  ) : null}
                  {isEnded && nextEpisode && title ? (
                    <Button
                      size="sm"
                      onClick={() =>
                        navigate(playPath(nextEpisode, title))
                      }
                      className="w-full shrink-0 sm:w-auto"
                    >
                      {nextEpisodeLabel(nextEpisode)}
                    </Button>
                  ) : null}
                  <div className="flex items-center gap-3">
                    <div
                      className="relative flex h-11 flex-1 items-center"
                      onPointerMove={handleTimelinePointerMove}
                      onPointerLeave={handleTimelinePointerLeave}
                    >
                      <div className="absolute left-0 h-1.5 w-full overflow-hidden rounded-full bg-surface2">
                        <div
                          className="h-full bg-muted/40"
                          style={{ width: `${bufferedPercent}%` }}
                        />
                      </div>
                      {chapters.map((chapter) => {
                        const pct = chapterMarkerPercent(
                          chapter.start_seconds,
                          hlsOffset,
                          transport.duration,
                        );
                        return pct == null ? null : (
                          <div
                            key={chapter.index}
                            aria-hidden="true"
                            className="pointer-events-none absolute top-1/2 h-3 w-px -translate-y-1/2 bg-text/60"
                            style={{ left: `${pct}%` }}
                          />
                        );
                      })}
                      <input
                        type="range"
                        min={hlsOffset}
                        max={displayedDuration}
                        step={1}
                        value={
                          transport.duration > 0
                            ? Math.min(displayedCurrentTime, displayedDuration)
                            : 0
                        }
                        aria-label="Seek"
                        aria-valuetext={formatPlayerTime(displayedCurrentTime)}
                        onChange={handleSeekInput}
                        className="absolute inset-0 h-full w-full cursor-pointer accent-accent"
                      />
                      {storyboardPreview ? (
                        <div
                          aria-hidden="true"
                          className="pointer-events-none absolute -top-24 z-10 -translate-x-1/2"
                          style={{
                            left: `clamp(80px, ${storyboardPreview.pct}%, calc(100% - 80px))`,
                          }}
                        >
                          <div
                            className="overflow-hidden rounded-md border border-border bg-surface"
                            style={{
                              width: 160,
                              height: Math.round(
                                (160 / storyboardPreview.cue.w) *
                                  storyboardPreview.cue.h,
                              ),
                            }}
                          >
                            <div
                              className="h-full w-full"
                              style={previewStyle(storyboardPreview.cue)}
                            />
                          </div>
                          <p className="mt-1 text-center text-xs text-muted tabular-nums">
                            {formatPlayerTime(storyboardPreview.abs)}
                          </p>
                        </div>
                      ) : null}
                      {!storyboardCues && framePreview ? (
                        <div
                          aria-hidden="true"
                          className="pointer-events-none absolute -top-24 z-10 -translate-x-1/2"
                          style={{
                            left: `clamp(80px, ${framePreview.pct}%, calc(100% - 80px))`,
                          }}
                        >
                          <div
                            className="overflow-hidden rounded-md border border-border bg-surface"
                            style={{ width: 160, height: 90 }}
                          >
                            <img
                              src={framePreview.url}
                              alt=""
                              className="h-full w-full object-cover"
                            />
                          </div>
                          <p className="mt-1 text-center text-xs text-muted tabular-nums">
                            {formatPlayerTime(framePreview.abs)}
                          </p>
                        </div>
                      ) : null}
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    {prevEpisode && title ? (
                      <Button
                        variant="secondary"
                        size="sm"
                        className="min-h-11 min-w-11"
                        onClick={() =>
                          navigate(playPath(prevEpisode, title))
                        }
                        icon={
                          <SkipBack aria-hidden="true" className="size-4 shrink-0" />
                        }
                        aria-label="Previous episode (Shift+N)"
                        title="Previous episode (Shift+N)"
                      >
                        <span className="sr-only">Previous episode (Shift+N)</span>
                      </Button>
                    ) : null}
                    <Button
                      variant="secondary"
                      size="sm"
                      className="min-h-11 min-w-11"
                      onClick={togglePlayback}
                      icon={
                        isPaused ? (
                          <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
                        ) : (
                          <Pause aria-hidden="true" className="size-4 shrink-0" />
                        )
                      }
                      aria-label={isPaused ? "Play" : "Pause"}
                      title="Play/Pause (Space)"
                    >
                      <span className="sr-only">{isPaused ? "Play" : "Pause"}</span>
                    </Button>
                    <Button
                      variant="secondary"
                      size="sm"
                      className="min-h-11 min-w-11"
                      onClick={() => seekBySeconds(-10)}
                      icon={
                        <RotateCcw aria-hidden="true" className="size-4 shrink-0" />
                      }
                      aria-label="Back 10 seconds (Left/J)"
                      title="Back 10 seconds (Left/J)"
                    >
                      -10s
                    </Button>
                    <Button
                      variant="secondary"
                      size="sm"
                      className="min-h-11 min-w-11"
                      onClick={() => seekBySeconds(10)}
                      icon={
                        <RotateCw aria-hidden="true" className="size-4 shrink-0" />
                      }
                      aria-label="Forward 10 seconds (Right/L)"
                      title="Forward 10 seconds (Right/L)"
                    >
                      +10s
                    </Button>
                    {nextEpisode && !isEnded && title ? (
                      <Button
                        variant="secondary"
                        size="sm"
                        className="min-h-11 min-w-11"
                        onClick={() =>
                          navigate(playPath(nextEpisode, title))
                        }
                        icon={
                          <SkipForward aria-hidden="true" className="size-4 shrink-0" />
                        }
                        aria-label="Next episode (N)"
                        title="Next episode (N)"
                      >
                        <span className="sr-only">Next episode (N)</span>
                      </Button>
                    ) : null}
                    <Button
                      variant="secondary"
                      size="sm"
                      className="min-h-11 min-w-11"
                      onClick={handleToggleMute}
                      icon={
                        transportMuted ? (
                          <VolumeX aria-hidden="true" className="size-4 shrink-0" />
                        ) : (
                          <Volume2 aria-hidden="true" className="size-4 shrink-0" />
                        )
                      }
                      aria-label={transportMuted ? "Unmute (M)" : "Mute (M)"}
                      title={transportMuted ? "Unmute (M)" : "Mute (M)"}
                    >
                      <span className="sr-only">
                        {transportMuted ? "Unmute (M)" : "Mute (M)"}
                      </span>
                    </Button>
                    <input
                      type="range"
                      min={0}
                      max={1}
                      step={0.05}
                      value={transportMuted ? 0 : transport.volume}
                      onChange={handleVolumeInput}
                      aria-label="Volume"
                      className="hidden h-11 w-24 cursor-pointer accent-accent sm:block"
                    />
                    <span className="text-xs whitespace-nowrap text-muted tabular-nums">
                      {formatPlayerTime(displayedCurrentTime)} /{" "}
                      {formatPlayerTime(displayedDuration)}
                    </span>
                    <div className="ml-auto flex items-center gap-2">
                      <Button
                        variant="secondary"
                        size="sm"
                        className="min-h-11 min-w-11"
                        onClick={() => setShowChapters((v) => !v)}
                        icon={<List aria-hidden="true" className="size-4 shrink-0" />}
                        aria-label="Chapters"
                        title="Chapters"
                        aria-expanded={showChapters}
                        disabled={chapters.length === 0}
                      >
                        <span className="sr-only">Chapters</span>
                      </Button>
                      <span ref={settingsTriggerRef} className="flex">
                        <Button
                          variant="secondary"
                          size="sm"
                          className="min-h-11 min-w-11"
                          onClick={() => setShowSettings((v) => !v)}
                          icon={
                            <SlidersHorizontal
                              aria-hidden="true"
                              className="size-4 shrink-0"
                            />
                          }
                          aria-label="Player settings"
                          title="Player settings"
                          aria-expanded={showSettings}
                        >
                          <span className="sr-only">Player settings</span>
                        </Button>
                      </span>
                      {pipAvailable ? (
                        <Button
                          variant="secondary"
                          size="sm"
                          className="min-h-11 min-w-11"
                          onClick={handleTogglePip}
                          icon={
                            <PictureInPicture2
                              aria-hidden="true"
                              className="size-4 shrink-0"
                            />
                          }
                          aria-label="Picture in picture (I)"
                          title="Picture in picture (I)"
                        >
                          <span className="sr-only">Picture in picture (I)</span>
                        </Button>
                      ) : null}
                      <Button
                        variant="secondary"
                        size="sm"
                        className="min-h-11 min-w-11"
                        onClick={handleToggleFullscreen}
                        icon={
                          <Maximize aria-hidden="true" className="size-4 shrink-0" />
                        }
                        aria-label="Fullscreen (F)"
                        title="Fullscreen (F)"
                      >
                        <span className="sr-only">Fullscreen (F)</span>
                      </Button>
                    </div>
                  </div>
                </div>
              </div>
              {showSettings ? (
                <div
                  ref={settingsPopoverRef}
                  role="dialog"
                  aria-label="Player settings"
                  className="absolute inset-x-3 bottom-32 z-20 max-h-[calc(100%-9rem)] space-y-3 overflow-y-auto rounded-xl border border-border bg-surface p-4 shadow-xl sm:left-auto sm:right-3 sm:w-80"
                >
                  {tracks.audio.length > 1 ? (
                    <label className="block text-xs text-muted">
                      Audio
                      <select
                        value={
                          renditionAudio ??
                          streamState.audio ??
                          defaultAudioIndex ??
                          tracks.audio[0].index
                        }
                        onChange={handleAudioChange}
                        className={selectClassName}
                      >
                        {tracks.audio.map((track, audioIdx) => (
                          <option key={track.index} value={track.index}>
                            {trackLabel(track, "Audio", audioIdx + 1)}
                            {track.default ? " (default)" : ""}
                          </option>
                        ))}
                      </select>
                    </label>
                  ) : null}
                  {selectableSubtitles.length > 0 ? (
                    <label className="block text-xs text-muted">
                      Subtitles
                      <select
                        value={selectedSub}
                        onChange={handleSubtitleChange}
                        className={selectClassName}
                      >
                        <option value="off">Off</option>
                        {selectableSubtitles.map((track, subtitleIdx) => (
                          <option key={track.index} value={track.index}>
                            {trackLabel(track, "Subtitle", subtitleIdx + 1)}
                            {track.default ? " (default)" : ""}
                          </option>
                        ))}
                      </select>
                    </label>
                  ) : null}
                  {selectableSubtitles.length > 0 ? (
                    <label className="block text-xs text-muted">
                      Subtitle size
                      <select
                        value={subtitleSize}
                        onChange={handleSubtitleSizeChange}
                        className={selectClassName}
                      >
                        {SUBTITLE_SIZES.map((size) => (
                          <option key={size.value} value={size.value}>
                            {size.label}
                          </option>
                        ))}
                      </select>
                    </label>
                  ) : null}
                  <label className="block text-xs text-muted">
                    Playback speed
                    <select
                      value={currentRate}
                      onChange={handleSpeedChange}
                      aria-label="Playback speed"
                      className={selectClassName}
                    >
                      {PLAYBACK_RATES.map((rate) => (
                        <option key={rate} value={rate}>
                          {`${rate}x`}
                        </option>
                      ))}
                    </select>
                  </label>
                  <Button
                    variant="secondary"
                    size="sm"
                    loading={playEpisode.isPending}
                    onClick={handleExternalPlay}
                    icon={
                      <MonitorPlay aria-hidden="true" className="size-4 shrink-0" />
                    }
                    className="w-full"
                    aria-label="Play in your player (external player)"
                  >
                    {playEpisode.isPending ? "Starting…" : "External player"}
                  </Button>
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={() => {
                      setShowShortcuts((value) => !value);
                      setShowSettings(false);
                    }}
                    aria-expanded={showShortcuts}
                    className="w-full"
                  >
                    Shortcuts
                  </Button>
                </div>
              ) : null}
              {showChapters && chapters.length > 0 ? (
                <div
                  role="dialog"
                  aria-label="Chapters"
                  className="absolute inset-x-3 bottom-32 z-20 max-h-[calc(100%-9rem)] space-y-3 overflow-y-auto rounded-xl border border-border bg-surface p-4 shadow-xl sm:left-3 sm:right-auto sm:w-80"
                >
                  <ul className="space-y-2">
                    {chapters.map((chapter) => (
                      <li key={chapter.index}>
                        <Button
                          variant="secondary"
                          size="sm"
                          className="min-h-11 w-full justify-start"
                          onClick={() =>
                            seekToAbsolute(chapter.start_seconds)
                          }
                        >
                          <span className="tabular-nums">
                            {formatPlayerTime(chapter.start_seconds)}
                          </span>
                          <span>
                            {chapter.title ?? `Chapter ${chapter.index + 1}`}
                          </span>
                        </Button>
                      </li>
                    ))}
                  </ul>
                  <div className="flex justify-end">
                    <Button
                      variant="secondary"
                      size="sm"
                      className="min-h-11"
                      onClick={() => setShowChapters(false)}
                    >
                      Close
                    </Button>
                  </div>
                </div>
              ) : null}
            </>
          ) : null}
        </div>
      ) : prepareRequest ? (
        <div
          role="status"
          aria-busy="true"
          className="flex aspect-video w-full flex-col items-center justify-center gap-3 rounded-xl border border-border bg-surface px-6 text-sm text-muted"
        >
          <Loader2
            aria-hidden="true"
            className="size-8 animate-spin text-accent motion-reduce:animate-none"
          />
          <h2 className="text-sm font-medium text-text">Preparing playback…</h2>
          <p className="max-w-sm text-center text-xs">
            First play prepares a browser-friendly copy of this file. Long
            episodes can take a moment.
          </p>
          <PrepareProgress percent={preparePercent} eta={prepareEta} />
          <Button variant="secondary" size="sm" onClick={handleCancelPrepare}>
            Cancel
          </Button>
        </div>
      ) : (
        <div
          role="status"
          aria-busy="true"
          className="flex aspect-video w-full flex-col items-center justify-center gap-3 rounded-xl border border-border bg-surface text-sm text-muted"
        >
          <Loader2
            aria-hidden="true"
            className="size-8 animate-spin text-accent motion-reduce:animate-none"
          />
          Loading player…
        </div>
      )}

      {tracks && streamInitialized && !fatalDetail ? (
        <>
        {showShortcuts ? (
          <div
            role="dialog"
            aria-label="Keyboard shortcuts"
            className="space-y-3 rounded-xl border border-border bg-surface p-4"
          >
            <ul className="space-y-2">
              {SHORTCUT_HELP.map((row) => (
                <li
                  key={row.keys}
                  className="flex flex-wrap items-center gap-2 text-sm text-text"
                >
                  <kbd className="rounded border border-border bg-surface2 px-1.5 py-0.5 font-mono text-xs text-text">
                    {row.keys}
                  </kbd>
                  <span>{row.action}</span>
                </li>
              ))}
            </ul>
            <div className="flex justify-end">
              <Button
                variant="secondary"
                size="sm"
                className="min-h-11"
                onClick={() => setShowShortcuts(false)}
              >
                Close
              </Button>
            </div>
          </div>
        ) : null}
        </>
      ) : null}

      {actionError && !fatalDetail && !missingTool ? (
        <p role="alert" className="text-xs text-danger">
          {actionError}
        </p>
      ) : null}

    </section>
  );
}
