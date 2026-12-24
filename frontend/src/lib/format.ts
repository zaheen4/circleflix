import type { EpisodeOut, TitleOut } from "../api/client";

/** `/posters/<basename>` for a stored artwork relpath, or null. */
export function artworkUrl(relpath: string | null | undefined): string | null {
  if (!relpath) return null;
  const base = relpath.split(/[\\/]/).filter(Boolean).pop();
  if (!base) return null;
  return `/posters/${encodeURIComponent(base)}`;
}

export function safeHttpsUrl(value: string | null | undefined): string | null {
  if (!value) return null;
  try {
    return new URL(value).protocol === "https:" ? value : null;
  } catch {
    return null;
  }
}

export function posterUrl(title: Pick<TitleOut, "poster_relpath">): string | null {
  return artworkUrl(title.poster_relpath);
}

export function backdropUrl(
  title: Pick<TitleOut, "backdrop_relpath">,
): string | null {
  return artworkUrl(title.backdrop_relpath);
}

export function formatBytes(value: number | null | undefined): string {
  if (value == null) return "size unknown";
  if (value < 0) return "size unknown";
  if (value < 1024) return `${value} B`;
  const units = ["KiB", "MiB", "GiB", "TiB"];
  let size = value / 1024;
  let unit = units[0];
  for (let i = 1; i < units.length && size >= 1024; i += 1) {
    size /= 1024;
    unit = units[i];
  }
  const decimals = size >= 100 ? 0 : size >= 10 ? 1 : 2;
  return `${size.toFixed(decimals)} ${unit}`;
}

/**
 * Humanize raw byte counts in API detail text (e.g. the storage guardrail:
 * "needs 179100136244 bytes, free 87449948160 bytes" -> "needs 166.9 GiB,
 * free 81.4 GiB"). Backend detail strings are unchanged; display only.
 */
export function humanizeByteCounts(text: string): string {
  return text.replace(/(\d+) bytes/g, (_match, digits: string) =>
    formatBytes(Number(digits)),
  );
}

export function formatSpeed(bytesPerSecond: number): string {
  if (!bytesPerSecond || bytesPerSecond <= 0) return "0 B/s";
  return `${formatBytes(bytesPerSecond)}/s`;
}

export function formatDuration(totalSeconds: number): string {
  if (!Number.isFinite(totalSeconds) || totalSeconds <= 0) return "0s";
  const seconds = Math.round(totalSeconds);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  const remSeconds = seconds % 60;
  if (minutes < 60) {
    return remSeconds > 0 ? `${minutes}m ${remSeconds}s` : `${minutes}m`;
  }
  const hours = Math.floor(minutes / 60);
  const remMinutes = minutes % 60;
  return remMinutes > 0 ? `${hours}h ${remMinutes}m` : `${hours}h`;
}

/** Episode runtime label: `48m` under an hour, `1h 5m` above; null when unknown. */
export function formatRuntime(totalSeconds: number | null | undefined): string | null {
  if (totalSeconds == null || !Number.isFinite(totalSeconds) || totalSeconds <= 0) {
    return null;
  }
  const minutes = Math.round(totalSeconds / 60);
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  const remMinutes = minutes % 60;
  return remMinutes > 0 ? `${hours}h ${remMinutes}m` : `${hours}h`;
}

/** Clock-style resume position: `m:ss` under an hour, `h:mm:ss` above. */
export function formatResumeAt(totalSeconds: number): string {
  if (!Number.isFinite(totalSeconds) || totalSeconds <= 0) return "0:00";
  const seconds = Math.floor(totalSeconds);
  const pad = (n: number) => String(n).padStart(2, "0");
  const secs = seconds % 60;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}:${pad(secs)}`;
  const hours = Math.floor(minutes / 60);
  return `${hours}:${pad(minutes % 60)}:${pad(secs)}`;
}

/** Human size summary: known total plus an honest unknown-size note. */
export function summarizeSizes(
  sizes: Array<number | null>,
): { knownBytes: number; knownCount: number; unknownCount: number; label: string } {
  let knownBytes = 0;
  let knownCount = 0;
  let unknownCount = 0;
  for (const size of sizes) {
    if (size == null) unknownCount += 1;
    else {
      knownBytes += size;
      knownCount += 1;
    }
  }
  let label: string;
  if (unknownCount === 0) {
    label = formatBytes(knownBytes);
  } else if (knownCount === 0) {
    label = `size unknown for ${unknownCount} ${unknownCount === 1 ? "episode" : "episodes"}`;
  } else {
    label = `${formatBytes(knownBytes)} known · size unknown for ${unknownCount} ${
      unknownCount === 1 ? "episode" : "episodes"
    }`;
  }
  return { knownBytes, knownCount, unknownCount, label };
}

export function episodeCode(episode: Pick<EpisodeOut, "season_number" | "number">): string {
  if (episode.season_number != null && episode.number != null) {
    return `S${String(episode.season_number).padStart(2, "0")}E${String(
      episode.number,
    ).padStart(2, "0")}`;
  }
  if (episode.number != null) return `E${String(episode.number).padStart(2, "0")}`;
  if (episode.season_number != null) return `Season ${episode.season_number}`;
  return "";
}

/**
 * URL slug: NFKD-normalized (diacritics stripped), lowercased, runs
 * of non-[a-z0-9] collapsed to single "-", capped at 48 chars.
 */
export function slugify(text: string): string {
  const slug = text
    .normalize("NFKD")
    .replace(/[\u0300-\u036f]/g, "")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "");
  return slug.length > 48 ? slug.slice(0, 48).replace(/-+$/, "") : slug;
}

/**
 * Title URL segment: the numeric id stays authoritative (prefix),
 * with a readable slug suffix when the name/year produce one, so
 * old numeric bookmarks keep working and renames never break links.
 */
export function titleSegment(
  title: Pick<TitleOut, "id" | "name" | "year">,
): string {
  const slug = slugify(title.name + (title.year != null ? ` ${title.year}` : ""));
  return slug ? `${title.id}-${slug}` : `${title.id}`;
}

export function titlePath(
  title: Pick<TitleOut, "id" | "name" | "year">,
): string {
  return `/title/${titleSegment(title)}`;
}

/**
 * Player URL with a descriptive slug mirroring titlePath:
 * /play/{episodeId}-{title-slug}-{code-or-clean-name}. The numeric
 * prefix is authoritative (PlayerPage prefix-parses it), bare
 * numeric and legacy ?title= forms still resolve. The ?title=
 * query is no longer generated: direct loads resolve the title
 * through the episode's own title_id.
 */
export function playPath(
  episode: Pick<EpisodeOut, "id" | "season_number" | "number" | "name">,
  title: Pick<TitleOut, "id" | "name" | "year">,
): string {
  const code = episodeCode(episode);
  const clean = episodeCleanName(episode);
  const slug = slugify([title.name, code, clean ?? ""].filter(Boolean).join(" "));
  return slug ? `/play/${episode.id}-${slug}` : `/play/${episode.id}`;
}

/**
 * Release-junk markers in a stored episode name: an episode code,
 * quality/source/codec tokens, or bracketed release groups. A name
 * carrying any of these is a release filename, not a title, and must
 * not be promoted to headline copy (critic H-M1/T-M3) — callers fall
 * back to the episode code and demote the filename to meta.
 */
const RELEASE_JUNK_RE =
  /\bs\d{1,2}[\s._-]*e\d{1,3}\b|\b(?:480p|720p|1080p|1440p|2160p|4k|8k)\b|blu-?ray|web-?dl|webrip|hdrip|bdrip|dvdrip|\bh\.?26[45]\b|\bx26[45]\b|\bhevc\b|\bamzn\b|\[/i;

/**
 * The episode's own (metadata) name when it reads as a title rather
 * than a release filename. Dots, underscores and a trailing extension
 * alone do not disqualify: Mr. Robot's real episode titles are
 * stylized filenames ("eps1.0_hellofriend.mov",
 * "eps2.1_k3rnel-pan1c.ksd") and must still headline. A name that is
 * exactly the episode's filename (or its stem) is the raw-file-string
 * fallback for untitled episodes and is rejected as junk too.
 */
export function episodeCleanName(episode: {
  name?: string | null;
  filename?: string | null;
}): string | null {
  const name = episode.name?.trim();
  if (!name) return null;
  if (RELEASE_JUNK_RE.test(name)) return null;
  const filename = episode.filename?.trim();
  if (filename) {
    const stem = filename.replace(/\.[a-z0-9]{2,4}$/i, "");
    if (name === filename || name === stem) return null;
  }
  return name;
}

export function episodeDisplayName(
  episode: Pick<EpisodeOut, "name" | "filename">,
): string {
  if (episode.name) return episode.name;
  const filename = episode.filename;
  if (!filename) return "Untitled episode";
  // Filename fallback only (no metadata name): strip extension, bracketed
  // release groups and separators so it reads as a title, not a path.
  const cleaned = filename
    .replace(/\.[a-z0-9]{2,4}$/i, "")
    .replace(/\[[^\]]*\]/g, " ")
    .replace(/[._]+/g, " ")
    .replace(/\s+/g, " ")
    .trim();
  return cleaned || filename;
}

export function errorDetail(error: unknown, fallback: string): string {
  if (error instanceof Error && error.message) return error.message;
  return fallback;
}

/**
 * Platform label for the Cmd/Ctrl+K palette shortcut: macOS shows the
 * command glyph, everywhere else the Ctrl key its users actually press.
 * (Windows symbol-font fallback renders ⌘ oversized, and the key does
 * not exist there at all.)
 */
export function commandKLabel(
  userAgent: string = navigator.userAgent,
): string {
  return /Macintosh|Mac OS X/.test(userAgent) ? "⌘K" : "Ctrl K";
}

/** True when the browser runs on Windows (path-display flavour). */
export function isWindowsPlatform(
  userAgent: string = navigator.userAgent,
): boolean {
  return /Win/.test(userAgent);
}

/** Default scan folder label, OS-flavoured (~ is expanded by the server). */
export function homeVideosPathLabel(
  userAgent: string = navigator.userAgent,
): string {
  return isWindowsPlatform(userAgent) ? "~\\Downloads\\Videos" : "~/Downloads/Videos";
}

/** Final component of a filesystem path in either separator style. */
export function basenameOfPath(path: string): string {
  const parts = path.split(/[\\/]/).filter(Boolean);
  return parts[parts.length - 1] ?? path;
}

/** Parent of a filesystem path, joined with the path's own separator
 * and a trailing separator ("" when there is no parent to show). */
export function dirnameDisplay(path: string): string {
  const sep = path.includes("\\") ? "\\" : "/";
  const parts = path.split(/[\\/]/).filter(Boolean);
  if (parts.length < 2) return "";
  const isDrive = /^[A-Za-z]:/.test(path);
  const isUnc = path.startsWith("\\\\");
  const root = isDrive
    ? parts[0] + sep
    : path.startsWith("/")
      ? "/"
      : isUnc
        ? "\\\\"
        : "";
  const body = (isDrive ? parts.slice(1, -1) : parts.slice(0, -1)).join(sep);
  return root + body + (body ? sep : "");
}

/** Collapse the user's home prefix to ~ in either OS style. */
export function tildeHomePath(path: string): string {
  return path
    .replace(/^\/(?:home|Users)\/[^/]+(?=\/|$)/, "~")
    .replace(/^[A-Za-z]:\\Users\\[^\\]+(?=\\|$)/, "~");
}
