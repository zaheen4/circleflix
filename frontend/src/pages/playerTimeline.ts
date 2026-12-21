import { scheduleUserPrefsSync } from "../api/prefsSync";
import { PLAYBACK_RATES } from "./playerKeyboard";

/**
 * True total duration for display/seek math: the element's loaded
 * metadata once known. Probe runtimes proved unreliable as totals
 * (rounded container values fabricated a 1:00:00 label over a
 * 54:09 file — critic P-B2), so they are used only when the
 * element reports Infinity (live-edge HLS, no finite total).
 * Before metadata loads this returns 0 and callers render no
 * total rather than an invented one. The HLS timeline is
 * absolute (full-length VOD playlist), so element time IS
 * source time everywhere and no offset mapping exists.
 */
export function fullDurationSeconds(
  runtimeSeconds: number | null | undefined,
  elementDuration: number,
): number {
  if (Number.isFinite(elementDuration) && elementDuration > 0) {
    return elementDuration;
  }
  if (
    elementDuration === Infinity &&
    runtimeSeconds != null &&
    Number.isFinite(runtimeSeconds) &&
    runtimeSeconds > 0
  ) {
    return runtimeSeconds;
  }
  return 0;
}

const SPEED_STORAGE_KEY = "circleflix-player-speed";
const VOLUME_STORAGE_KEY = "circleflix-player-volume";
const AUTOPLAY_NEXT_STORAGE_KEY = "circleflix-player-autoplay-next";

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

export function storedAutoplayNext(): boolean {
  try {
    return localStorage.getItem(AUTOPLAY_NEXT_STORAGE_KEY) === "1";
  } catch {
    return false;
  }
}

export function persistAutoplayNext(enabled: boolean) {
  try {
    localStorage.setItem(AUTOPLAY_NEXT_STORAGE_KEY, enabled ? "1" : "0");
    scheduleUserPrefsSync();
  } catch {
    // Storage unavailable: setting still applies for this session.
  }
}

export function persistPlaybackRate(rate: number) {
  try {
    localStorage.setItem(SPEED_STORAGE_KEY, String(rate));
    scheduleUserPrefsSync();
  } catch {
    // Storage unavailable: rate still applies for this session.
  }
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
  // "hls" requests on-demand VOD segmenting for this activation
  // (instant start); absent means the existing remux-then-play flow.
  // The VOD timeline is absolute: no start offset is ever sent.
  format?: "hls";
}

export interface HlsActivation {
  episodeId: number;
  audio: number | null;
  initial: boolean;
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
): string {
  const params = new URLSearchParams();
  if (audio != null) params.set("audio", String(audio));
  if (format) params.set("format", format);
  const query = params.toString();
  return query ? `?${query}` : "";
}

export function hlsPlaylistUrl(
  episodeId: number,
  audio: number | null,
): string {
  return `/api/playback/${episodeId}/hls/index.m3u8${playbackQuery(audio, undefined)}`;
}

export function persistVolume(volume: number) {
  try {
    localStorage.setItem(VOLUME_STORAGE_KEY, String(volume));
    scheduleUserPrefsSync();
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
  tam: "Tamil",
  tel: "Telugu",
  mal: "Malayalam",
  kan: "Kannada",
  ben: "Bengali",
  mar: "Marathi",
  pan: "Punjabi",
  urd: "Urdu",
  guj: "Gujarati",
  nep: "Nepali",
  sin: "Sinhala",
  tha: "Thai",
  vie: "Vietnamese",
  ind: "Indonesian",
  msa: "Malay",
  fil: "Filipino",
  tgl: "Tagalog",
  heb: "Hebrew",
  fas: "Persian",
  per: "Persian",
  ell: "Greek",
  ces: "Czech",
  hun: "Hungarian",
  ron: "Romanian",
  bul: "Bulgarian",
  hrv: "Croatian",
  srp: "Serbian",
  slk: "Slovak",
  slv: "Slovenian",
  lav: "Latvian",
  lit: "Lithuanian",
  est: "Estonian",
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

/** Structural subset of a probed track needed for display labels. */
export interface TrackLabelLike {
  language: string | null;
  title: string | null;
  codec?: string;
  convertible?: boolean;
  original?: boolean;
  forced?: boolean;
  hearing_impaired?: boolean;
}

/**
 * Recognized track qualifier from disposition flags / title tags
 * (industry labeling: original marked, dubs named, SDH/commentary
 * distinguished). Unrecognized title junk (release-group tags)
 * yields no qualifier rather than cluttering the label.
 */
export function trackQualifier(track: TrackLabelLike): string | null {
  const title = (track.title ?? "").toLowerCase();
  if (track.original) return "Original";
  if (/\b(dub|dubbed|dubbing)\b/.test(title)) return "Dub";
  if (/\bcommentary\b/.test(title)) return "Commentary";
  if (
    track.hearing_impaired ||
    /\b(sdh|cc|hearing[ -]?impaired|captions?)\b/.test(title)
  ) {
    return "SDH";
  }
  if (track.forced || /\bforced\b/.test(title)) return "Forced";
  return null;
}

/**
 * Player-visible track label: full language name plus qualifier
 * ("English (Original)", "Hindi Dub", "English SDH"). Without a
 * language tag the track title itself is the identity.
 */
export interface TrackDisplayParts {
  primary: string;
  /** Qualifier shown as muted secondary text (SDH/Dub/Forced/…). */
  secondary: string | null;
}

export function trackDisplayParts(
  track: TrackLabelLike,
  kind: "Audio" | "Subtitle",
  ordinal: number,
): TrackDisplayParts {
  const language = languageName(track.language);
  if (!language) {
    const title = track.title?.trim();
    return {
      primary: title ? title.slice(0, 32) : `${kind} ${ordinal}`,
      secondary: null,
    };
  }
  return { primary: language, secondary: trackQualifier(track) };
}

export function trackDisplayLabel(
  track: TrackLabelLike,
  kind: "Audio" | "Subtitle",
  ordinal: number,
): string {
  const { primary, secondary } = trackDisplayParts(track, kind, ordinal);
  if (secondary === "Original") return `${primary} (Original)`;
  return secondary ? `${primary} ${secondary}` : primary;
}

function cappedTrackLabels(labels: string[], max = 3): string {
  const seen = [...new Set(labels)];
  const head = seen.slice(0, max).join(", ");
  return seen.length > max ? `${head} +${seen.length - max} more` : head;
}

/**
 * Pre-playback summary for episode rows, e.g.
 * "Audio: Hindi, English · Subs: English SDH, Hindi, Tamil +1 more".
 * Graphical subtitles carry their codec tag. Null when the file
 * reports no audio/subtitle tracks.
 */
export function formatEpisodeTrackSummary(
  audio: TrackLabelLike[],
  subtitles: TrackLabelLike[],
): string | null {
  const parts: string[] = [];
  if (audio.length > 0) {
    parts.push(
      `Audio: ${cappedTrackLabels(
        audio.map((track, i) => trackDisplayLabel(track, "Audio", i + 1)),
      )}`,
    );
  }
  if (subtitles.length > 0) {
    parts.push(
      `Subs: ${cappedTrackLabels(
        subtitles.map((track, i) => {
          const label = trackDisplayLabel(track, "Subtitle", i + 1);
          if (track.convertible === false) {
            const tag =
              track.codec === "hdmv_pgs_subtitle"
                ? "PGS"
                : track.codec === "dvd_subtitle"
                  ? "VobSub"
                  : (track.codec ?? "image").toUpperCase();
            return `${label} (${tag})`;
          }
          return label;
        }),
      )}`,
    );
  }
  return parts.length > 0 ? parts.join(" · ") : null;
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
  // Empty is valid (means: just the file default, like subtitle prefs);
  // only non-array input is invalid.
  return out;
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
    scheduleUserPrefsSync();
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
export interface SubtitleTrackLike {
  index: number;
  language: string | null;
  title: string | null;
  default?: boolean;
  convertible?: boolean;
}

/**
 * Stable identity for a subtitle track across episodes: normalized
 * "language|title" (language via its display name when known).
 * Track indexes are per-file and meaningless across episodes, so
 * the persisted preference stores this key, never an index.
 */
export function subtitlePrefKey(track: SubtitleTrackLike): string {
  const lang = (
    languageName(track.language) ??
    track.language ??
    ""
  )
    .trim()
    .toLowerCase();
  const title = (track.title ?? "").trim().toLowerCase();
  return lang || title ? `${lang}|${title}` : "";
}

const SUBTITLE_PREF_STORAGE_KEY = "circleflix-player-subtitle-pref";

/** Stored subtitle preference key, "off", or null when never set. */
export function storedSubtitlePref(): string | null {
  try {
    return localStorage.getItem(SUBTITLE_PREF_STORAGE_KEY);
  } catch {
    return null;
  }
}

export function persistSubtitlePref(value: string | null): void {
  try {
    if (value) {
      localStorage.setItem(SUBTITLE_PREF_STORAGE_KEY, value);
    } else {
      localStorage.removeItem(SUBTITLE_PREF_STORAGE_KEY);
    }
    scheduleUserPrefsSync();
  } catch {
    // Storage unavailable: the selection still applies this session.
  }
}

const SUBTITLE_LANG_PREFS_STORAGE_KEY = "circleflix-player-subtitle-lang-prefs";

/**
 * Ordered subtitle-language preference list (localStorage), edited
 * in Settings like the audio list: ISO codes and/or "auto" (the
 * file's own default subtitle at that position). Unlike audio, an
 * empty list is valid and means "no language preference" (legacy
 * file-default behavior). Default when never set: ["auto"], which
 * exactly preserves the pre-existing file-default behavior.
 */
export function storedSubtitleLangPrefs(): string[] {
  try {
    const raw = localStorage.getItem(SUBTITLE_LANG_PREFS_STORAGE_KEY);
    if (raw != null) {
      const parsed = JSON.parse(raw);
      if (Array.isArray(parsed)) {
        const out: string[] = [];
        for (const value of parsed) {
          if (typeof value !== "string") continue;
          const code = value.trim().toLowerCase();
          if (code !== "auto" && !AUDIO_LANG_CODE_RE.test(code)) continue;
          if (!out.includes(code)) out.push(code);
          if (out.length >= 8) break;
        }
        return out;
      }
    }
  } catch {
    // Storage unavailable: fall through to the default list.
  }
  return ["auto"];
}

export function persistSubtitleLangPrefs(prefs: string[]): void {
  try {
    localStorage.setItem(
      SUBTITLE_LANG_PREFS_STORAGE_KEY,
      JSON.stringify(prefs),
    );
    scheduleUserPrefsSync();
  } catch {
    // Storage unavailable: the preference still applies this session.
  }
}

/**
 * Initial subtitle from the ordered language-preference list:
 * entries are tried in order — "auto" resolves to the file default
 * subtitle at that position, a code matches by language (regular
 * tracks before SDH for the same language). Returns "off" when a
 * non-empty list matches nothing, and null for an empty list
 * (caller keeps the legacy file-default fallback).
 */
export function preferredSubtitleFromLangPrefs(
  tracks: SubtitleTrackLike[],
  prefs: string[],
): string | null {
  if (prefs.length === 0) return null;
  const usable = tracks.filter((track) => track.convertible !== false);
  const fileDefault = usable.find((track) => track.default);
  for (const raw of prefs) {
    const want = raw.trim().toLowerCase();
    if (!want) continue;
    if (want === "auto") {
      if (fileDefault) return String(fileDefault.index);
      continue;
    }
    const wantName = (languageName(want) ?? want).toLowerCase();
    const matches = usable.filter((track) => {
      const lang = (
        languageName(track.language) ??
        track.language ??
        ""
      )
        .trim()
        .toLowerCase();
      return lang === wantName || track.language?.trim().toLowerCase() === want;
    });
    if (matches.length > 0) {
      const regular = matches.find(
        (track) => !/sdh/i.test(track.title ?? ""),
      );
      return String((regular ?? matches[0]).index);
    }
  }
  return "off";
}

/**
 * Initial subtitle selection (as a track-index string, or "off")
 * from a stored preference: exact key match first, then a
 * language-only match, then the ordered subtitle-language
 * preference list, else the file default. Returns null when
 * no preference is stored (caller falls back to session/default).
 */
export function preferredSubtitleValue(
  tracks: SubtitleTrackLike[],
  pref: string | null,
  langPrefs: string[] = [],
): string | null {
  if (pref == null) return null;
  if (pref === "off") return "off";
  const exact = tracks.find((track) => subtitlePrefKey(track) === pref);
  if (exact) return String(exact.index);
  const lang = pref.split("|")[0];
  const byLang = tracks.find(
    (track) =>
      subtitlePrefKey(track) !== "" &&
      subtitlePrefKey(track).split("|")[0] === lang,
  );
  if (byLang) return String(byLang.index);
  const fromLangPrefs = preferredSubtitleFromLangPrefs(tracks, langPrefs);
  if (fromLangPrefs != null) return fromLangPrefs;
  const fileDefault = tracks.find((track) => track.default);
  return fileDefault ? String(fileDefault.index) : "off";
}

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
