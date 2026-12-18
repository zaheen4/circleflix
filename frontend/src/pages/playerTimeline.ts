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

export function languageName(language: string | null): string | null {
  if (!language) return null;
  const trimmed = language.trim();
  if (!trimmed) return null;
  return LANGUAGE_NAMES[trimmed.toLowerCase()] ?? trimmed;
}

/** Languages offered in the priority-list editor (ISO codes). */
export const AUDIO_LANGUAGE_CHOICES: { code: string; label: string }[] = [
  { code: "eng", label: "English" },
  { code: "hin", label: "Hindi" },
  { code: "spa", label: "Spanish" },
  { code: "fre", label: "French" },
  { code: "ger", label: "German" },
  { code: "ita", label: "Italian" },
  { code: "por", label: "Portuguese" },
  { code: "jpn", label: "Japanese" },
  { code: "kor", label: "Korean" },
  { code: "chi", label: "Chinese" },
  { code: "rus", label: "Russian" },
  { code: "ara", label: "Arabic" },
  { code: "dut", label: "Dutch" },
  { code: "swe", label: "Swedish" },
  { code: "nor", label: "Norwegian" },
  { code: "dan", label: "Danish" },
  { code: "fin", label: "Finnish" },
  { code: "pol", label: "Polish" },
  { code: "tur", label: "Turkish" },
  { code: "ukr", label: "Ukrainian" },
];

/** Display label for a preference entry ("auto" = the file's default). */
export function audioLangLabel(code: string): string {
  if (code === "auto") return "File default";
  return (
    AUDIO_LANGUAGE_CHOICES.find((c) => c.code === code)?.label ??
    languageName(code) ??
    code
  );
}

const AUDIO_LANG_PREFS_STORAGE_KEY = "circleflix-player-audio-lang-prefs";
const AUDIO_LANG_LEGACY_STORAGE_KEY = "circleflix-player-audio-lang";
const AUDIO_LANG_CODE_RE = /^[a-z]{2,3}(-[a-z0-9]+)*$/;

function normalizeAudioLangPrefs(values: unknown): string[] | null {
  if (!Array.isArray(values)) return null;
  const out: string[] = [];
  for (const raw of values) {
    if (typeof raw !== "string") continue;
    const value = raw.trim().toLowerCase();
    if (value !== "auto" && !AUDIO_LANG_CODE_RE.test(value)) continue;
    if (!out.includes(value)) out.push(value);
    if (out.length >= 8) break;
  }
  return out.length > 0 ? out : null;
}

/**
 * Ordered audio-language preference list (localStorage): ISO codes
 * and/or "auto" (honor each file's own default track at that
 * position in the list). Defaults to ["eng", "auto"]. Migrates the
 * legacy single-value key on first read.
 */
export function storedAudioLangPrefs(): string[] {
  try {
    const raw = localStorage.getItem(AUDIO_LANG_PREFS_STORAGE_KEY);
    if (raw != null) {
      const parsed = normalizeAudioLangPrefs(JSON.parse(raw));
      if (parsed) return parsed;
    }
    const legacy = localStorage.getItem(AUDIO_LANG_LEGACY_STORAGE_KEY);
    if (legacy != null) {
      const value = legacy.trim().toLowerCase();
      if (value === "auto") return ["auto"];
      if (AUDIO_LANG_CODE_RE.test(value)) return [value, "auto"];
    }
  } catch {
    // Storage unavailable: fall through to the default list.
  }
  return ["eng", "auto"];
}

export function persistAudioLangPrefs(prefs: string[]): void {
  const normalized = normalizeAudioLangPrefs(prefs) ?? ["eng", "auto"];
  try {
    localStorage.setItem(AUDIO_LANG_PREFS_STORAGE_KEY, JSON.stringify(normalized));
    // Keep the legacy scalar in sync (first choice) so older builds
    // reading it still respect the top preference.
    localStorage.setItem(AUDIO_LANG_LEGACY_STORAGE_KEY, normalized[0] ?? "auto");
  } catch {
    // Storage unavailable: the preference still applies for this session.
  }
}

export interface AudioTrackLike {
  index: number;
  language: string | null;
  title: string | null;
  default: boolean;
}

/**
 * Initial audio track for an ordered language preference list:
 * entries are tried in order — "auto" resolves to the file default
 * (marked default track, else first), a code matches by ISO code
 * first, then language-name/title. Falls back to the file default
 * when nothing matches. Null when the file has no audio tracks.
 */
export function preferredAudioIndex(
  tracks: AudioTrackLike[],
  prefs: string[],
): number | null {
  if (tracks.length === 0) return null;
  const fileDefault =
    tracks.find((track) => track.default)?.index ?? tracks[0].index;
  for (const raw of prefs) {
    const want = raw.trim().toLowerCase();
    if (!want || want === "auto") return fileDefault;
    const byCode = tracks.find(
      (track) => track.language?.trim().toLowerCase() === want,
    );
    if (byCode) return byCode.index;
    const byName = tracks.find(
      (track) =>
        languageName(track.language)?.toLowerCase() === want ||
        track.title?.trim().toLowerCase() === want,
    );
    if (byName) return byName.index;
  }
  return fileDefault;
}
