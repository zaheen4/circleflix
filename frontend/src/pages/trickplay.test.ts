import { describe, expect, it } from "vitest";

import {
  cueAtTime,
  frameSlot,
  frameUrl,
  parseStoryboard,
  previewStyle,
  type StoryboardCue,
} from "./trickplay";

const cue = (partial: Partial<StoryboardCue>): StoryboardCue => ({
  start: 0,
  end: 10,
  image: "sprite-000.jpg",
  x: 0,
  y: 0,
  w: 160,
  h: 90,
  ...partial,
});

describe("parseStoryboard", () => {
  it("parses cues with identifiers and fractional seconds", () => {
    const text = [
      "WEBVTT",
      "",
      "1",
      "00:00:00.000 --> 00:00:10.000",
      "sprite-000.jpg#xywh=0,0,160,90",
      "",
      "2",
      "00:00:10.000 --> 00:00:20.500",
      "sprite-000.jpg#xywh=160,0,160,90",
      "",
    ].join("\n");

    expect(parseStoryboard(text)).toEqual([
      { start: 0, end: 10, image: "sprite-000.jpg", x: 0, y: 0, w: 160, h: 90 },
      {
        start: 10,
        end: 20.5,
        image: "sprite-000.jpg",
        x: 160,
        y: 0,
        w: 160,
        h: 90,
      },
    ]);
  });

  it("handles CRLF line endings and hour timestamps", () => {
    const text =
      "WEBVTT\r\n\r\n00:01:00.250 --> 00:01:05.750\r\nsprite-001.jpg#xywh=320,180,160,90\r\n";

    expect(parseStoryboard(text)).toEqual([
      { start: 60.25, end: 65.75, image: "sprite-001.jpg", x: 320, y: 180, w: 160, h: 90 },
    ]);
  });

  it("skips malformed blocks (bad timing, missing or invalid xywh)", () => {
    const text = [
      "WEBVTT",
      "",
      "bad-timing",
      "00:00:XX.000 --> 00:00:10.000",
      "sprite-000.jpg#xywh=0,0,160,90",
      "",
      "no-xywh",
      "00:00:10.000 --> 00:00:20.000",
      "sprite-000.jpg",
      "",
      "zero-width",
      "00:00:20.000 --> 00:00:30.000",
      "sprite-000.jpg#xywh=0,0,0,90",
      "",
      "good",
      "00:00:30.000 --> 00:00:40.000",
      "sprite-002.jpg#xywh=480,90,160,90",
      "",
    ].join("\n");

    expect(parseStoryboard(text)).toEqual([
      { start: 30, end: 40, image: "sprite-002.jpg", x: 480, y: 90, w: 160, h: 90 },
    ]);
  });

  it("returns an empty array for empty or header-only input", () => {
    expect(parseStoryboard("")).toEqual([]);
    expect(parseStoryboard("WEBVTT\n")).toEqual([]);
  });
});

describe("cueAtTime", () => {
  const cues = [
    cue({ start: 10, end: 20, image: "sprite-000.jpg" }),
    cue({ start: 20, end: 30, image: "sprite-000.jpg", x: 160 }),
    cue({ start: 30, end: 45, image: "sprite-001.jpg" }),
  ];

  it("returns null before the first cue", () => {
    expect(cueAtTime(cues, 0)).toBeNull();
    expect(cueAtTime(cues, 9.99)).toBeNull();
  });

  it("returns the containing cue, with exact boundaries belonging to the next cue", () => {
    expect(cueAtTime(cues, 10)).toBe(cues[0]);
    expect(cueAtTime(cues, 19.99)).toBe(cues[0]);
    expect(cueAtTime(cues, 20)).toBe(cues[1]);
    expect(cueAtTime(cues, 30)).toBe(cues[2]);
    expect(cueAtTime(cues, 44.99)).toBe(cues[2]);
  });

  it("returns null at and beyond the last cue end", () => {
    expect(cueAtTime(cues, 45)).toBeNull();
    expect(cueAtTime(cues, 600)).toBeNull();
  });

  it("returns null for an empty cue list", () => {
    expect(cueAtTime([], 10)).toBeNull();
  });
});

describe("frameSlot", () => {
  it("floors to 10s slots", () => {
    expect(frameSlot(0)).toBe(0);
    expect(frameSlot(9.9)).toBe(0);
    expect(frameSlot(10)).toBe(10);
    expect(frameSlot(2915.5)).toBe(2910);
  });

  it("returns 0 for negative and non-finite inputs", () => {
    expect(frameSlot(-5)).toBe(0);
    expect(frameSlot(Number.NaN)).toBe(0);
    expect(frameSlot(Number.POSITIVE_INFINITY)).toBe(0);
  });
});

describe("frameUrl", () => {
  it("builds the frame URL at the floored slot", () => {
    expect(frameUrl(10, 2915.5)).toBe("/api/playback/10/frame?at=2910");
    expect(frameUrl(990, 0)).toBe("/api/playback/990/frame?at=0");
    expect(frameUrl(990, 9.9)).toBe("/api/playback/990/frame?at=0");
  });
});

describe("previewStyle", () => {
  const tile = cue({ image: "sprite-000.jpg", x: 160, y: 90, w: 160, h: 90 });

  it("sizes the 10x10 sheet and offsets at display width 160", () => {
    expect(previewStyle(tile)).toEqual({
      backgroundImage: 'url("sprite-000.jpg")',
      backgroundSize: "1600px 900px",
      backgroundPosition: "-160px -90px",
    });
  });

  it("scales size and position at display width 80", () => {
    expect(previewStyle(tile, 80)).toEqual({
      backgroundImage: 'url("sprite-000.jpg")',
      backgroundSize: "800px 450px",
      backgroundPosition: "-80px -45px",
    });
  });
});
