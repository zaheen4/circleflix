export type PlayerKeyAction =
  | { type: "save-frame" }
  | { type: "toggle-play" }
  | { type: "seek-by"; seconds: number }
  | { type: "seek-percent"; percent: number }
  | { type: "volume-step"; delta: number }
  | { type: "toggle-mute" }
  | { type: "toggle-fullscreen" }
  | { type: "toggle-captions" }
  | { type: "toggle-pip" }
  | { type: "speed-step"; direction: 1 | -1 }
  | { type: "next-episode" }
  | { type: "prev-episode" }
  | { type: "toggle-help" }
  | { type: "toggle-loop" };

export interface PlayerKeyEventLike {
  key: string;
  repeat?: boolean;
  ctrlKey?: boolean;
  metaKey?: boolean;
  altKey?: boolean;
  targetKind:
    | "editable"
    | "select"
    | "button"
    | "radio"
    | "link"
    | "video"
    | "range"
    | "other";
}

const REPEATABLE_ACTIONS = new Set<PlayerKeyAction["type"]>([
  "seek-by",
  "seek-percent",
  "volume-step",
  "speed-step",
]);

export function playerKeyAction(
  e: PlayerKeyEventLike,
): PlayerKeyAction | null {
  if (e.ctrlKey || e.metaKey || e.altKey) return null;
  if (e.targetKind === "editable" || e.targetKind === "select") return null;

  let action: PlayerKeyAction | null = null;
  const { key } = e;

  if (e.targetKind === "radio" && key.startsWith("Arrow")) {
    // Radio-pattern controls own the arrow keys (selection
    // movement); volume/seek must not hijack them.
    return null;
  }
  if (e.targetKind === "range" && key.startsWith("Arrow")) {
    // The focused slider owns the arrow keys natively (its change
    // events drive the same seek path); acting here too would
    // double-seek.
    return null;
  }

  if (key === " " || key === "k" || key === "K") {
    // Space always toggles play on non-editable targets: the handler
    // preventDefaults keydown and suppresses the keyup activation a
    // focused button/link/video would otherwise fire, so there is no
    // double-toggle. (K never had native activation anywhere.)
    action = { type: "toggle-play" };
  } else if (key === "ArrowLeft" || key === "j" || key === "J") {
    action = { type: "seek-by", seconds: -10 };
  } else if (key === "L") {
    // Shift+L: plain l is seek-forward (YouTube convention), so
    // loop rides the shifted chord (same pattern as Shift+N prev).
    action = { type: "toggle-loop" };
  } else if (key === "ArrowRight" || key === "l") {
    action = { type: "seek-by", seconds: 10 };
  } else if (key === "ArrowUp") {
    action = { type: "volume-step", delta: 0.1 };
  } else if (key === "ArrowDown") {
    action = { type: "volume-step", delta: -0.1 };
  } else if (key === "m" || key === "M") {
    action = { type: "toggle-mute" };
  } else if (key === "f" || key === "F") {
    action = { type: "toggle-fullscreen" };
  } else if (key === "c" || key === "C") {
    action = { type: "toggle-captions" };
  } else if (key === "i" || key === "I") {
    action = { type: "toggle-pip" };
  } else if (/^[0-9]$/.test(key)) {
    action = { type: "seek-percent", percent: Number(key) * 10 };
  } else if (key === "<") {
    action = { type: "speed-step", direction: -1 };
  } else if (key === ">") {
    action = { type: "speed-step", direction: 1 };
  } else if (key === "n") {
    action = { type: "next-episode" };
  } else if (key === "N") {
    action = { type: "prev-episode" };
  } else if (key === "?") {
    action = { type: "toggle-help" };
  } else if (key === "s" || key === "S") {
    action = { type: "save-frame" };
  }

  if (!action) return null;
  if (e.repeat && !REPEATABLE_ACTIONS.has(action.type)) return null;
  return action;
}

export const PLAYBACK_RATES = [0.25, 0.5, 0.75, 1, 1.25, 1.5, 1.75, 2];

export function nextPlaybackRate(current: number, direction: 1 | -1): number {
  const index = PLAYBACK_RATES.indexOf(current);
  if (index >= 0) {
    const nextIndex =
      direction === 1
        ? Math.min(index + 1, PLAYBACK_RATES.length - 1)
        : Math.max(index - 1, 0);
    return PLAYBACK_RATES[nextIndex];
  }
  if (direction === 1) {
    return PLAYBACK_RATES.find((rate) => rate > current) ?? PLAYBACK_RATES[PLAYBACK_RATES.length - 1];
  }
  const below = [...PLAYBACK_RATES].reverse().find((rate) => rate < current);
  return below ?? PLAYBACK_RATES[0];
}

export const SHORTCUT_HELP: { keys: string; action: string }[] = [
  { keys: "Space / K", action: "Play / pause" },
  { keys: "ArrowLeft / J", action: "Seek back 10 seconds" },
  { keys: "ArrowRight / L", action: "Seek forward 10 seconds" },
  { keys: "Shift + L", action: "Loop on / off" },
  { keys: "ArrowUp", action: "Volume up" },
  { keys: "ArrowDown", action: "Volume down" },
  { keys: "0–9", action: "Seek to 0%–90% of the video" },
  { keys: "M", action: "Mute / unmute" },
  { keys: "F", action: "Fullscreen on / off" },
  { keys: "C", action: "Subtitles on / off" },
  { keys: "I", action: "Picture in picture on / off" },
  { keys: "<", action: "Decrease playback speed" },
  { keys: ">", action: "Increase playback speed" },
  { keys: "n", action: "Next episode" },
  { keys: "Shift + N", action: "Previous episode" },
  { keys: "?", action: "Show / hide keyboard shortcuts" },
  { keys: "S", action: "Save frame as image" },
];
