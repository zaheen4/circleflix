/**
 * Storyboard (trickplay) parsing for seek previews. The captions
 * file (`GET /api/playback/{id}/storyboard.vtt`) carries cues whose
 * payloads are sprite-sheet tiles: `sprite-NNN.jpg#xywh=x,y,w,h`
 * on a 10x10 grid. Cue times are absolute source seconds.
 *
 * `parseStoryboard` stores the payload image filename as-is; the
 * caller rewrites it to an absolute URL (e.g.
 * `/api/playback/${episodeId}/trickplay/${name}`) before handing
 * cues to `previewStyle`.
 */
export interface StoryboardCue {
  start: number;
  end: number;
  image: string;
  x: number;
  y: number;
  w: number;
  h: number;
}

function parseTimestamp(ts: string): number | null {
  const match = ts
    .trim()
    .match(/^(?:(\d+):)?(\d{1,2}):(\d{2})\.(\d{1,3})$/);
  if (!match) return null;
  const hours = match[1] ? Number(match[1]) : 0;
  const minutes = Number(match[2]);
  const seconds = Number(match[3]);
  if (minutes >= 60 || seconds >= 60) return null;
  const millis = Number(match[4].padEnd(3, "0"));
  return hours * 3600 + minutes * 60 + seconds + millis / 1000;
}

const XYWH_PATTERN = /^(.+?)#xywh=(\d+),(\d+),(\d+),(\d+)\s*$/;

export function parseStoryboard(text: string): StoryboardCue[] {
  const cues: StoryboardCue[] = [];
  const blocks = text.replace(/\r\n/g, "\n").split(/\n{2,}/);
  for (const block of blocks) {
    const lines = block
      .split("\n")
      .map((line) => line.trim())
      .filter((line) => line !== "");
    const timingIndex = lines.findIndex((line) => line.includes("-->"));
    if (timingIndex < 0) continue;
    const [startToken, endToken] = lines[timingIndex]
      .split(/\s+-->\s+/)
      .map((part) => part.trim().split(/\s+/)[0]);
    const start = parseTimestamp(startToken ?? "");
    const end = parseTimestamp(endToken ?? "");
    if (start == null || end == null || end <= start) continue;
    const payload = lines[timingIndex + 1];
    if (!payload) continue;
    const match = payload.match(XYWH_PATTERN);
    if (!match) continue;
    const x = Number(match[2]);
    const y = Number(match[3]);
    const w = Number(match[4]);
    const h = Number(match[5]);
    if (w <= 0 || h <= 0) continue;
    cues.push({ start, end, image: match[1].trim(), x, y, w, h });
  }
  return cues;
}

/**
 * Cue covering absolute time `t` (start <= t < end), or null when
 * `t` is before the first cue, in a gap, or at/after the last end.
 */
export function cueAtTime(
  cues: StoryboardCue[],
  t: number,
): StoryboardCue | null {
  if (cues.length === 0 || t < cues[0].start) return null;
  for (const cue of cues) {
    if (t >= cue.start && t < cue.end) return cue;
  }
  return null;
}

/**
 * CSS background for showing one tile scaled to `displayWidth`.
 * The sprite grid is 10x10 tiles of `cue.w`x`cue.h` each.
 */
export function previewStyle(
  cue: StoryboardCue,
  displayWidth = 160,
): { backgroundImage: string; backgroundSize: string; backgroundPosition: string } {
  const spriteW = cue.w * 10;
  const spriteH = cue.h * 10;
  const scale = cue.w > 0 ? displayWidth / cue.w : 0;
  return {
    backgroundImage: `url("${cue.image}")`,
    backgroundSize: `${spriteW * scale}px ${spriteH * scale}px`,
    backgroundPosition: `-${cue.x * scale}px -${cue.y * scale}px`,
  };
}

/** 10s slot a frame request quantises to (invalid/negative -> 0). */
export function frameSlot(seconds: number): number {
  return Number.isFinite(seconds) && seconds > 0
    ? Math.floor(seconds / 10) * 10
    : 0;
}

/** On-demand single-frame URL for the slot containing `seconds`. */
export function frameUrl(episodeId: number, seconds: number): string {
  return `/api/playback/${episodeId}/frame?at=${frameSlot(seconds)}`;
}
