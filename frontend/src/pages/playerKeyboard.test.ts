import { describe, expect, it } from "vitest";

import {
  PLAYBACK_RATES,
  nextPlaybackRate,
  playerKeyAction,
  type PlayerKeyEventLike,
} from "./playerKeyboard";

function ev(partial: Partial<PlayerKeyEventLike> & { key: string }): PlayerKeyEventLike {
  return { targetKind: "other", ...partial };
}

describe("playerKeyAction play/pause guard", () => {
  it("maps Space and K to toggle-play for other targets", () => {
    expect(playerKeyAction(ev({ key: " " }))).toEqual({ type: "toggle-play" });
    expect(playerKeyAction(ev({ key: "k" }))).toEqual({ type: "toggle-play" });
    expect(playerKeyAction(ev({ key: "K" }))).toEqual({ type: "toggle-play" });
  });

  it("toggles play on Space/K on button/link/video targets too", () => {
    for (const targetKind of ["button", "link", "video"] as const) {
      // The shortcut handler preventDefaults keydown and suppresses
      // the keyup activation, so Space toggles play everywhere
      // non-editable instead of re-pressing the focused control.
      expect(playerKeyAction(ev({ key: " ", targetKind }))).toEqual({
        type: "toggle-play",
      });
      expect(playerKeyAction(ev({ key: "k", targetKind }))).toEqual({
        type: "toggle-play",
      });
      expect(playerKeyAction(ev({ key: "K", targetKind }))).toEqual({
        type: "toggle-play",
      });
    }
  });

  it("lets Space/K and letter keys work on the focused seek slider, arrows stay native", () => {
    expect(playerKeyAction(ev({ key: " ", targetKind: "range" }))).toEqual({
      type: "toggle-play",
    });
    expect(playerKeyAction(ev({ key: "k", targetKind: "range" }))).toEqual({
      type: "toggle-play",
    });
    expect(playerKeyAction(ev({ key: "m", targetKind: "range" }))).toEqual({
      type: "toggle-mute",
    });
    expect(playerKeyAction(ev({ key: "5", targetKind: "range" }))).toEqual({
      type: "seek-percent",
      percent: 50,
    });
    for (const key of ["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown"]) {
      expect(playerKeyAction(ev({ key, targetKind: "range" }))).toBeNull();
    }
  });
});

describe("playerKeyAction guards", () => {
  it("returns null for modified combos", () => {
    expect(playerKeyAction(ev({ key: " ", ctrlKey: true }))).toBeNull();
    expect(playerKeyAction(ev({ key: "m", metaKey: true }))).toBeNull();
    expect(playerKeyAction(ev({ key: "ArrowLeft", altKey: true }))).toBeNull();
    expect(playerKeyAction(ev({ key: "?", ctrlKey: true }))).toBeNull();
  });

  it("returns null for every key in editable and select targets", () => {
    const keys = [" ", "k", "ArrowLeft", "ArrowUp", "m", "5", "<", "n", "?"];
    for (const targetKind of ["editable", "select"] as const) {
      for (const key of keys) {
        expect(playerKeyAction(ev({ key, targetKind }))).toBeNull();
      }
    }
  });

  it("returns null for toggle-play on repeat but allows seek on repeat", () => {
    expect(playerKeyAction(ev({ key: " ", repeat: true }))).toBeNull();
    expect(playerKeyAction(ev({ key: "k", repeat: true }))).toBeNull();
    expect(playerKeyAction(ev({ key: "ArrowLeft", repeat: true }))).toEqual({
      type: "seek-by",
      seconds: -10,
    });
    expect(playerKeyAction(ev({ key: "ArrowUp", repeat: true }))).toEqual({
      type: "volume-step",
      delta: 0.1,
    });
    expect(playerKeyAction(ev({ key: ">", repeat: true }))).toEqual({
      type: "speed-step",
      direction: 1,
    });
    expect(playerKeyAction(ev({ key: "m", repeat: true }))).toBeNull();
  });

  it("returns null for unknown keys", () => {
    expect(playerKeyAction(ev({ key: "x" }))).toBeNull();
    expect(playerKeyAction(ev({ key: "Enter" }))).toBeNull();
    expect(playerKeyAction(ev({ key: "Escape" }))).toBeNull();
  });
});

describe("playerKeyAction seek and volume", () => {
  it("maps arrows and J/L to 10s seeks", () => {
    expect(playerKeyAction(ev({ key: "ArrowLeft" }))).toEqual({
      type: "seek-by",
      seconds: -10,
    });
    expect(playerKeyAction(ev({ key: "j" }))).toEqual({
      type: "seek-by",
      seconds: -10,
    });
    expect(playerKeyAction(ev({ key: "J" }))).toEqual({
      type: "seek-by",
      seconds: -10,
    });
    expect(playerKeyAction(ev({ key: "ArrowRight" }))).toEqual({
      type: "seek-by",
      seconds: 10,
    });
    expect(playerKeyAction(ev({ key: "l" }))).toEqual({
      type: "seek-by",
      seconds: 10,
    });
    // Shift+L is loop (plain l above stays seek-forward).
    expect(playerKeyAction(ev({ key: "L" }))).toEqual({
      type: "toggle-loop",
    });
  });

  it("maps ArrowUp/ArrowDown to volume steps", () => {
    expect(playerKeyAction(ev({ key: "ArrowUp" }))).toEqual({
      type: "volume-step",
      delta: 0.1,
    });
    expect(playerKeyAction(ev({ key: "ArrowDown" }))).toEqual({
      type: "volume-step",
      delta: -0.1,
    });
  });

  it("maps digits 0-9 to seek-percent values", () => {
    expect(playerKeyAction(ev({ key: "0" }))).toEqual({
      type: "seek-percent",
      percent: 0,
    });
    expect(playerKeyAction(ev({ key: "5" }))).toEqual({
      type: "seek-percent",
      percent: 50,
    });
    expect(playerKeyAction(ev({ key: "9" }))).toEqual({
      type: "seek-percent",
      percent: 90,
    });
  });
});

describe("playerKeyAction toggles, speed, episodes, help", () => {
  it("maps M/F/C/I (both cases) to toggles", () => {
    expect(playerKeyAction(ev({ key: "m" }))).toEqual({ type: "toggle-mute" });
    expect(playerKeyAction(ev({ key: "M" }))).toEqual({ type: "toggle-mute" });
    expect(playerKeyAction(ev({ key: "f" }))).toEqual({
      type: "toggle-fullscreen",
    });
    expect(playerKeyAction(ev({ key: "F" }))).toEqual({
      type: "toggle-fullscreen",
    });
    expect(playerKeyAction(ev({ key: "c" }))).toEqual({
      type: "toggle-captions",
    });
    expect(playerKeyAction(ev({ key: "C" }))).toEqual({
      type: "toggle-captions",
    });
    expect(playerKeyAction(ev({ key: "i" }))).toEqual({ type: "toggle-pip" });
    expect(playerKeyAction(ev({ key: "I" }))).toEqual({ type: "toggle-pip" });
  });

  it("maps s/S to save-frame, once (held key does not repeat)", () => {
    expect(playerKeyAction(ev({ key: "s" }))).toEqual({ type: "save-frame" });
    expect(playerKeyAction(ev({ key: "S" }))).toEqual({ type: "save-frame" });
    expect(playerKeyAction(ev({ key: "s", repeat: true }))).toBeNull();
  });

  it("maps < and > to speed steps in the right direction", () => {
    expect(playerKeyAction(ev({ key: "<" }))).toEqual({
      type: "speed-step",
      direction: -1,
    });
    expect(playerKeyAction(ev({ key: ">" }))).toEqual({
      type: "speed-step",
      direction: 1,
    });
  });

  it("maps n to next episode and capital N to previous episode", () => {
    expect(playerKeyAction(ev({ key: "n" }))).toEqual({ type: "next-episode" });
    expect(playerKeyAction(ev({ key: "N" }))).toEqual({
      type: "prev-episode",
    });
  });

  it("maps ? to toggle-help", () => {
    expect(playerKeyAction(ev({ key: "?" }))).toEqual({ type: "toggle-help" });
  });
});

describe("nextPlaybackRate", () => {
  it("steps within the rate list", () => {
    expect(PLAYBACK_RATES).toEqual([0.25, 0.5, 0.75, 1, 1.25, 1.5, 1.75, 2]);
    expect(nextPlaybackRate(1, 1)).toBe(1.25);
    expect(nextPlaybackRate(1, -1)).toBe(0.75);
    expect(nextPlaybackRate(1.5, 1)).toBe(1.75);
    expect(nextPlaybackRate(1.5, -1)).toBe(1.25);
  });

  it("clamps at 0.25 and 2", () => {
    expect(nextPlaybackRate(0.25, -1)).toBe(0.25);
    expect(nextPlaybackRate(2, 1)).toBe(2);
  });

  it("snaps from off-list rates", () => {
    expect(nextPlaybackRate(1.1, 1)).toBe(1.25);
    expect(nextPlaybackRate(1.1, -1)).toBe(1);
    expect(nextPlaybackRate(0.25, 1)).toBe(0.5);
    expect(nextPlaybackRate(0.3, -1)).toBe(0.25);
    expect(nextPlaybackRate(2.5, 1)).toBe(2);
    expect(nextPlaybackRate(2.5, -1)).toBe(2);
  });
});

describe("radio targets", () => {
  it("leaves arrow keys native on radio-pattern controls", () => {
    for (const key of ["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"]) {
      expect(playerKeyAction(ev({ key, targetKind: "radio" }))).toBeNull();
    }
  });

  it("still toggles loop on Shift+L only", () => {
    expect(playerKeyAction(ev({ key: "L" }))).toEqual({ type: "toggle-loop" });
    expect(playerKeyAction(ev({ key: "l" }))).toEqual({
      type: "seek-by",
      seconds: 10,
    });
  });
});
