/**
 * Touch double-tap seek gestures (Video.js pattern): two taps in
 * the same edge third of the video within 350ms seek ∓10s; center
 * taps and single taps do nothing.
 */
export type TapRegion = "left" | "center" | "right";

export function tapRegion(
  clientX: number,
  rectLeft: number,
  rectWidth: number,
): TapRegion {
  if (
    !Number.isFinite(clientX) ||
    !Number.isFinite(rectLeft) ||
    !Number.isFinite(rectWidth) ||
    rectWidth <= 0
  ) {
    return "center";
  }
  const fraction = (clientX - rectLeft) / rectWidth;
  if (fraction < 1 / 3) return "left";
  if (fraction < 2 / 3) return "center";
  return "right";
}

export function doubleTapSeekDelta(
  prev: { region: TapRegion; timeMs: number } | null,
  curRegion: TapRegion,
  nowMs: number,
): number {
  if (!prev || curRegion === "center" || prev.region !== curRegion) return 0;
  const elapsed = nowMs - prev.timeMs;
  if (elapsed < 0 || elapsed > 350) return 0;
  return curRegion === "left" ? -10 : 10;
}
