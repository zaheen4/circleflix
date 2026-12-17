import { describe, expect, it } from "vitest";

import { doubleTapSeekDelta, tapRegion } from "./playerGestures";

describe("tapRegion", () => {
  // Rect from x=100 width=300: thirds at 200 (1/3) and 300 (2/3).
  it("classifies positions into thirds", () => {
    expect(tapRegion(100, 100, 300)).toBe("left");
    expect(tapRegion(199, 100, 300)).toBe("left");
    expect(tapRegion(200, 100, 300)).toBe("center");
    expect(tapRegion(250, 100, 300)).toBe("center");
    expect(tapRegion(299, 100, 300)).toBe("center");
    expect(tapRegion(300, 100, 300)).toBe("right");
    expect(tapRegion(399, 100, 300)).toBe("right");
  });

  it("returns center for non-positive or non-finite widths", () => {
    expect(tapRegion(150, 100, 0)).toBe("center");
    expect(tapRegion(150, 100, -10)).toBe("center");
    expect(tapRegion(150, 100, Number.NaN)).toBe("center");
  });
});

describe("doubleTapSeekDelta", () => {
  it("seeks -10s on a left double-tap within 350ms", () => {
    expect(
      doubleTapSeekDelta({ region: "left", timeMs: 1000 }, "left", 1300),
    ).toBe(-10);
  });

  it("seeks +10s on a right double-tap within 350ms", () => {
    expect(
      doubleTapSeekDelta({ region: "right", timeMs: 1000 }, "right", 1350),
    ).toBe(10);
  });

  it("returns 0 when the interval exceeds 350ms", () => {
    expect(
      doubleTapSeekDelta({ region: "left", timeMs: 1000 }, "left", 1351),
    ).toBe(0);
  });

  it("returns 0 on region mismatch", () => {
    expect(
      doubleTapSeekDelta({ region: "left", timeMs: 1000 }, "right", 1200),
    ).toBe(0);
  });

  it("returns 0 for center taps and null previous taps", () => {
    expect(
      doubleTapSeekDelta({ region: "center", timeMs: 1000 }, "center", 1100),
    ).toBe(0);
    expect(doubleTapSeekDelta(null, "left", 1100)).toBe(0);
    expect(doubleTapSeekDelta(null, "right", 1100)).toBe(0);
  });
});
