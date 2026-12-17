import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import type {
  EpisodeStatus,
  PlaybackTrackOut,
  PlaybackTracksOut,
} from "../api/client";
import {
  PrepareProgress,
  findNextDownloadedEpisode,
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

describe("findNextDownloadedEpisode", () => {
  const ep = (id: number, season: number | null, number: number | null, status: EpisodeStatus) => ({
    id,
    season_number: season,
    number,
    status,
  });

  it("returns the next downloaded episode in season order", () => {
    const eps = [ep(3, 1, 3, "downloaded"), ep(2, 1, 2, "downloaded"), ep(1, 1, 1, "watched")];
    expect(findNextDownloadedEpisode(eps, 1)?.id).toBe(2);
  });

  it("skips episodes that are not downloaded", () => {
    const eps = [ep(1, 1, 1, "watched"), ep(2, 1, 2, "available"), ep(3, 1, 3, "downloaded")];
    expect(findNextDownloadedEpisode(eps, 1)?.id).toBe(3);
  });

  it("crosses into the next season", () => {
    const eps = [ep(1, 1, 10, "watched"), ep(4, 2, 1, "downloaded"), ep(2, 1, 9, "downloaded")];
    expect(findNextDownloadedEpisode(eps, 1)?.id).toBe(4);
  });

  it("returns null at the end and for unknown current", () => {
    const eps = [ep(1, 1, 1, "watched"), ep(2, 1, 2, "downloaded")];
    expect(findNextDownloadedEpisode(eps, 2)).toBeNull();
    expect(findNextDownloadedEpisode(eps, 999)).toBeNull();
    expect(findNextDownloadedEpisode(eps, null)).toBeNull();
  });

  it("returns null for a movie (single episode)", () => {
    const eps = [ep(7, 1, 1, "downloaded")];
    expect(findNextDownloadedEpisode(eps, 7)).toBeNull();
  });

  it("returns null when later episodes exist but none are downloaded", () => {
    const eps = [
      ep(1, 1, 1, "downloaded"),
      ep(2, 1, 2, "available"),
      ep(3, 2, 1, "queued"),
    ];
    expect(findNextDownloadedEpisode(eps, 1)).toBeNull();
  });

  it("treats a missing season as season 1", () => {
    const eps = [ep(1, null, 1, "watched"), ep(2, 1, 2, "downloaded"), ep(3, 2, 1, "downloaded")];
    expect(findNextDownloadedEpisode(eps, 1)?.id).toBe(2);
  });
});
