import { PLAYBACK_RATES } from "./playerKeyboard";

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

export function persistPlaybackRate(rate: number) {
  try {
    localStorage.setItem(SPEED_STORAGE_KEY, String(rate));
  } catch {
    // Storage unavailable: rate still applies for this session.
  }
}

/** Element (window-relative) time -> absolute source time. */
export function toAbsoluteTime(windowSeconds: number, offset: number): number {
  return Number.isFinite(windowSeconds) ? offset + windowSeconds : offset;
}

/** Absolute source time -> element (window-relative) time, clamped at 0. */
export function toWindowTime(absoluteSeconds: number, offset: number): number {
  return Math.max(0, absoluteSeconds - offset);
}

export interface PendingRestore {
  target: number;
  wasPlaying: boolean;
  // True only for the mount's initial resume restore (set by the
  // stream-init effect); audio-switch/retry restores never set it,
  // so they can never trigger the resume/start-over choice.
  initial?: boolean;
}

export interface PrepareRequest {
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

export interface HlsActivation {
  episodeId: number;
  audio: number | null;
  initial: boolean;
  start: number;
}

export interface PlayerStreamState {
  audio: number | null;
  key: number;
  format?: "hls";
}

export const MAX_PREPARE_POLLS = 1800;
export const PREPARE_TIMEOUT_ERROR =
  "Preparing this file is taking too long. Please try again.";
export const PREPARE_GENERIC_ERROR =
  "Could not prepare this file for browser playback.";

export function playbackQuery(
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

export function hlsPlaylistUrl(
  episodeId: number,
  audio: number | null,
  start?: number,
): string {
  return `/api/playback/${episodeId}/hls/index.m3u8${playbackQuery(audio, undefined, start)}`;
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

export function persistVolume(volume: number) {
  try {
    localStorage.setItem(VOLUME_STORAGE_KEY, String(volume));
  } catch {
    // Storage unavailable: volume still applies for this session.
  }
}
