import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import type { PlaybackTrackOut, PlaybackTracksOut } from "../api/client";
import {
  PrepareProgress,
  formatPrepareEta,
  isBrowserNativeTracks,
} from "./PlayerPage";

function track(partial: Partial<PlaybackTrackOut>): PlaybackTrackOut {
  return {
    index: 1,
    codec: "aac",
    language: null,
    title: null,
    default: false,
    ...partial,
  };
}

function tracks(partial: Partial<PlaybackTracksOut>): PlaybackTracksOut {
  return {
    audio: [track({})],
    subtitles: [],
    video_codec: "h264",
    container: "mp4",
    ...partial,
  };
}

describe("isBrowserNativeTracks", () => {
  it("accepts mp4/h264/aac", () => {
    expect(isBrowserNativeTracks(tracks({}))).toBe(true);
  });

  it("rejects non-mp4 containers", () => {
    expect(isBrowserNativeTracks(tracks({ container: "mkv" }))).toBe(false);
  });

  it("rejects non-h264 video", () => {
    expect(isBrowserNativeTracks(tracks({ video_codec: "hevc" }))).toBe(false);
  });

  it("rejects non-aac audio", () => {
    expect(
      isBrowserNativeTracks(
        tracks({ audio: [track({ codec: "dts", index: 1 })] }),
      ),
    ).toBe(false);
  });

  it("accepts silent mp4 (no audio tracks)", () => {
    expect(isBrowserNativeTracks(tracks({ audio: [] }))).toBe(true);
  });
});

describe("formatPrepareEta", () => {
  it("formats seconds and minutes", () => {
    expect(formatPrepareEta(null)).toBeNull();
    expect(formatPrepareEta(45)).toBe("about 45s left");
    expect(formatPrepareEta(125)).toBe("about 2m left");
    expect(formatPrepareEta(0)).toBe("about 0s left");
  });
});

describe("PrepareProgress", () => {
  it("renders determinate progress with ETA", () => {
    render(<PrepareProgress percent={73} eta="about 1s left" />);
    const bar = screen.getByRole("progressbar");
    expect(bar.getAttribute("aria-valuenow")).toBe("73");
    expect(screen.getByText(/73% · about 1s left/)).not.toBeNull();
  });

  it("renders nothing when percent is unknown", () => {
    const { container } = render(<PrepareProgress percent={null} eta={null} />);
    expect(container.firstChild).toBeNull();
  });
});
