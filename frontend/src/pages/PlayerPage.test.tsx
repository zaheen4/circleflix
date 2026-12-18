import { render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type {
  EpisodeStatus,
  PlaybackTrackOut,
  PlaybackTracksOut,
} from "../api/client";
import {
  PrepareProgress,
  activationOffset,
  bucketForResume,
  chapterMarkerPercent,
  findNextDownloadedEpisode,
  findPrevDownloadedEpisode,
  formatPlayerTime,
  formatPrepareEta,
  fullDurationSeconds,
  isBrowserNativeTracks,
  nextEpisodeLabel,
  seekNeedsRestart,
  shouldDeferPendingSeek,
  shouldOfferResume,
  startOverNeedsBucketRestart,
  storedPlaybackRate,
  storedVolume,
  storedAudioLangPref,
  preferredAudioIndex,
  audioLangOptions,
  frameSaveFilename,
  subtitleSizeCue,
  subtitleStartParam,
  audioRenditionOrdinal,
  toAbsoluteTime,
  toWindowTime,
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
    chapters: [],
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

describe("findPrevDownloadedEpisode", () => {
  const ep = (id: number, season: number | null, number: number | null, status: EpisodeStatus) => ({
    id,
    season_number: season,
    number,
    status,
  });

  it("returns the previous downloaded episode in season order", () => {
    const eps = [ep(3, 1, 3, "downloaded"), ep(2, 1, 2, "downloaded"), ep(1, 1, 1, "watched")];
    expect(findPrevDownloadedEpisode(eps, 3)?.id).toBe(2);
  });

  it("skips episodes that are not downloaded backwards", () => {
    const eps = [ep(1, 1, 1, "downloaded"), ep(2, 1, 2, "available"), ep(3, 1, 3, "watched")];
    expect(findPrevDownloadedEpisode(eps, 3)?.id).toBe(1);
  });

  it("crosses back into the previous season", () => {
    const eps = [ep(1, 1, 1, "downloaded"), ep(4, 2, 1, "watched"), ep(2, 1, 10, "downloaded")];
    expect(findPrevDownloadedEpisode(eps, 4)?.id).toBe(2);
  });

  it("returns null at the start and for unknown current", () => {
    const eps = [ep(1, 1, 1, "downloaded"), ep(2, 1, 2, "watched")];
    expect(findPrevDownloadedEpisode(eps, 1)).toBeNull();
    expect(findPrevDownloadedEpisode(eps, 999)).toBeNull();
    expect(findPrevDownloadedEpisode(eps, null)).toBeNull();
  });
});

describe("nextEpisodeLabel", () => {
  const episode = (partial: {
    season_number?: number | null;
    number?: number | null;
    name?: string | null;
    filename?: string | null;
  }) => ({
    season_number: null,
    number: null,
    name: null,
    filename: null,
    ...partial,
  });

  it("includes the code and the name", () => {
    expect(
      nextEpisodeLabel(episode({ season_number: 1, number: 2, name: "Pilot" })),
    ).toBe("Play next: S01E02 Pilot");
  });

  it("includes the code when there is no name", () => {
    expect(nextEpisodeLabel(episode({ season_number: 1, number: 2 }))).toBe(
      "Play next: S01E02",
    );
  });

  it("includes the name when there is no code", () => {
    expect(nextEpisodeLabel(episode({ name: "Pilot" }))).toBe("Play next: Pilot");
  });

  it("falls back to the generic label when there is nothing to add", () => {
    expect(nextEpisodeLabel(episode({}))).toBe("Play next episode");
  });

  it("uses the cleaned filename when the name is missing", () => {
    expect(nextEpisodeLabel(episode({ filename: "My.Show.Pilot.mkv" }))).toBe(
      "Play next: My Show Pilot",
    );
  });
});

describe("shouldOfferResume", () => {
  it("offers resume at 10 seconds and above", () => {
    expect(shouldOfferResume(10)).toBe(true);
    expect(shouldOfferResume(600)).toBe(true);
  });

  it("does not offer resume below 10 seconds", () => {
    expect(shouldOfferResume(0)).toBe(false);
    expect(shouldOfferResume(9.9)).toBe(false);
  });

  it("does not offer resume for NaN or negative positions", () => {
    expect(shouldOfferResume(Number.NaN)).toBe(false);
    expect(shouldOfferResume(-5)).toBe(false);
  });
});

describe("formatPlayerTime", () => {
  it("formats sub-hour positions as m:ss", () => {
    expect(formatPlayerTime(0)).toBe("0:00");
    expect(formatPlayerTime(9)).toBe("0:09");
    expect(formatPlayerTime(65)).toBe("1:05");
    expect(formatPlayerTime(600)).toBe("10:00");
    expect(formatPlayerTime(3599)).toBe("59:59");
  });

  it("formats hour-plus positions as h:mm:ss", () => {
    expect(formatPlayerTime(3600)).toBe("1:00:00");
    expect(formatPlayerTime(3661)).toBe("1:01:01");
  });

  it("formats NaN and negative positions as 0:00", () => {
    expect(formatPlayerTime(Number.NaN)).toBe("0:00");
    expect(formatPlayerTime(-5)).toBe("0:00");
  });
});

describe("bucketForResume", () => {
  it("uses bucket 0 below 300 seconds", () => {
    expect(bucketForResume(0)).toBe(0);
    expect(bucketForResume(299)).toBe(0);
  });

  it("floors resumes at or above 300 seconds to 300s buckets", () => {
    expect(bucketForResume(300)).toBe(300);
    expect(bucketForResume(1581)).toBe(1500);
  });

  it("returns 0 for NaN and negative positions", () => {
    expect(bucketForResume(Number.NaN)).toBe(0);
    expect(bucketForResume(-5)).toBe(0);
  });
});

describe("activationOffset", () => {
  it("uses the reported start_pts when present (including 0)", () => {
    expect(activationOffset({ start_pts: 2702.4 }, 2700)).toBe(2702.4);
    expect(activationOffset({ start_pts: 0 }, 2700)).toBe(0);
  });

  it("falls back to the requested bucket when start_pts is null or absent", () => {
    expect(activationOffset({ start_pts: null }, 2700)).toBe(2700);
    expect(activationOffset({}, 2700)).toBe(2700);
  });

  it("falls back to the requested bucket for negative or NaN start_pts", () => {
    expect(activationOffset({ start_pts: -1 }, 2700)).toBe(2700);
    expect(activationOffset({ start_pts: Number.NaN }, 2700)).toBe(2700);
  });
});

describe("audioRenditionOrdinal", () => {
  it("maps stream indexes to probe-order ordinals (any audio count)", () => {
    expect(audioRenditionOrdinal(1, [1, 2])).toBe(0);
    expect(audioRenditionOrdinal(2, [1, 2])).toBe(1);
    expect(audioRenditionOrdinal(4, [1, 2, 4])).toBe(2);
    expect(audioRenditionOrdinal(3, [1, 2, 4])).toBe(-1);
    expect(audioRenditionOrdinal(1, [])).toBe(-1);
    expect(audioRenditionOrdinal(1, [1])).toBe(0);
  });
});

describe("subtitleStartParam", () => {
  it("quantises actual PTS offsets back to their bucket", () => {
    expect(subtitleStartParam(1794.626)).toBe(1800);
    expect(subtitleStartParam(298.173)).toBe(300);
    expect(subtitleStartParam(2915.5)).toBe(3000);
    expect(subtitleStartParam(300)).toBe(300);
  });

  it("rounds near-boundary offsets to the nearest bucket", () => {
    expect(subtitleStartParam(299.9)).toBe(300);
    expect(subtitleStartParam(0.083)).toBe(0);
    expect(subtitleStartParam(0)).toBe(0);
  });

  it("returns 0 for negative and non-finite offsets", () => {
    expect(subtitleStartParam(-5)).toBe(0);
    expect(subtitleStartParam(Number.NaN)).toBe(0);
    expect(subtitleStartParam(Number.POSITIVE_INFINITY)).toBe(0);
  });
});

describe("fullDurationSeconds", () => {
  it("prefers the known runtime over offset + element duration", () => {
    expect(fullDurationSeconds(3240, 2700, 100)).toBe(3240);
    expect(fullDurationSeconds(3240, 0, 100)).toBe(3240);
  });

  it("falls back to offset + element duration without a runtime", () => {
    expect(fullDurationSeconds(null, 2700, 540)).toBe(3240);
    expect(fullDurationSeconds(undefined, 0, 30)).toBe(30);
    expect(fullDurationSeconds(0, 2700, 540)).toBe(3240);
    expect(fullDurationSeconds(Number.NaN, 100, 50)).toBe(150);
  });

  it("treats unusable element durations as 0 beyond the offset", () => {
    expect(fullDurationSeconds(null, 2700, 0)).toBe(2700);
    expect(fullDurationSeconds(null, 2700, Number.NaN)).toBe(2700);
  });
});

describe("startOverNeedsBucketRestart", () => {
  it("is false when no bucket offset is active", () => {
    expect(startOverNeedsBucketRestart(0)).toBe(false);
  });

  it("is true when a seek bucket offset is active", () => {
    expect(startOverNeedsBucketRestart(1500)).toBe(true);
  });

  it("is false for negative offsets", () => {
    expect(startOverNeedsBucketRestart(-300)).toBe(false);
  });
});

describe("toAbsoluteTime / toWindowTime", () => {
  it("maps window time to absolute with the bucket offset", () => {
    expect(toAbsoluteTime(81, 1500)).toBe(1581);
    expect(toAbsoluteTime(0, 1500)).toBe(1500);
    expect(toAbsoluteTime(81, 0)).toBe(81);
  });

  it("maps absolute time to window time, clamped at 0", () => {
    expect(toWindowTime(1581, 1500)).toBe(81);
    expect(toWindowTime(1500, 1500)).toBe(0);
    expect(toWindowTime(1000, 1500)).toBe(0);
    expect(toWindowTime(81, 0)).toBe(81);
  });

  it("returns the offset for non-finite window times", () => {
    expect(toAbsoluteTime(Number.NaN, 1500)).toBe(1500);
    expect(toAbsoluteTime(Number.POSITIVE_INFINITY, 1500)).toBe(1500);
  });
});

describe("shouldDeferPendingSeek", () => {
  it("defers when the target is beyond the known duration", () => {
    expect(shouldDeferPendingSeek(215, 80)).toBe(true);
  });

  it("does not defer at or below the duration", () => {
    expect(shouldDeferPendingSeek(80, 215)).toBe(false);
    expect(shouldDeferPendingSeek(215, 215)).toBe(false);
  });

  it("does not defer for NaN duration or NaN target", () => {
    expect(shouldDeferPendingSeek(215, Number.NaN)).toBe(false);
    expect(shouldDeferPendingSeek(Number.NaN, 215)).toBe(false);
  });
});

describe("seekNeedsRestart", () => {
  it("is false inside the served window", () => {
    expect(seekNeedsRestart(1800, 1500, 600, 600)).toBe(false);
  });

  it("is true before the window", () => {
    expect(seekNeedsRestart(1000, 1500, 600, 600)).toBe(true);
  });

  it("is true beyond buffered edge + 60, false exactly at it", () => {
    // offset 1500 + bufferedEnd 300 + 60 = 1860 threshold.
    expect(seekNeedsRestart(1861, 1500, 300, 600)).toBe(true);
    expect(seekNeedsRestart(1860, 1500, 300, 600)).toBe(false);
  });

  it("falls back to windowDuration when bufferedEnd is 0", () => {
    // offset 1500 + duration 600 + 60 = 2160 threshold.
    expect(seekNeedsRestart(2000, 1500, 0, 600)).toBe(false);
    expect(seekNeedsRestart(2200, 1500, 0, 600)).toBe(true);
  });

  it("is false for non-finite inputs", () => {
    expect(seekNeedsRestart(Number.NaN, 1500, 300, 600)).toBe(false);
    expect(seekNeedsRestart(1800, Number.NaN, 300, 600)).toBe(false);
    expect(seekNeedsRestart(1800, 1500, 0, Number.NaN)).toBe(false);
  });
});

describe("chapterMarkerPercent", () => {
  it("returns null before the window and beyond its end", () => {
    expect(chapterMarkerPercent(1000, 1500, 600)).toBeNull();
    expect(chapterMarkerPercent(2200, 1500, 600)).toBeNull();
  });

  it("maps window start, middle, and end to 0, 50, and 100", () => {
    expect(chapterMarkerPercent(1500, 1500, 600)).toBe(0);
    expect(chapterMarkerPercent(1800, 1500, 600)).toBe(50);
    expect(chapterMarkerPercent(2100, 1500, 600)).toBe(100);
  });

  it("returns null for zero or non-finite durations/inputs", () => {
    expect(chapterMarkerPercent(1800, 1500, 0)).toBeNull();
    expect(chapterMarkerPercent(1800, 1500, Number.NaN)).toBeNull();
    expect(chapterMarkerPercent(Number.NaN, 1500, 600)).toBeNull();
  });
});

describe("frameSaveFilename", () => {
  const day = new Date(2026, 11, 18, 10, 30, 0);
  it("slugifies title/code and formats the position with capture datetime", () => {
    expect(frameSaveFilename("Dune: Part Two", "", 5025, day)).toBe(
      "2026-12-18T10-30-00_dune-part-two_1-23-45.jpg",
    );
    expect(frameSaveFilename("Mr. Robot", "S01E10", 754, day)).toBe(
      "2026-12-18T10-30-00_mr-robot_s01e10_12-34.jpg",
    );
    expect(frameSaveFilename("  ", "", 0, day)).toBe("2026-12-18T10-30-00_0-00.jpg");
    expect(frameSaveFilename("Amélie!!", "", 61, day)).toBe(
      "2026-12-18T10-30-00_am-lie_1-01.jpg",
    );
  });
});

describe("preferredAudioIndex / audioLangOptions / storedAudioLangPref", () => {
  const dune = [
    { index: 1, language: "hin", title: "mkvCinemas", default: true },
    { index: 2, language: "eng", title: "mkvCinemas", default: false },
  ];

  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    localStorage.clear();
  });

  it("prefers English over the file default by default", () => {
    expect(preferredAudioIndex(dune, "eng")).toBe(2);
    expect(preferredAudioIndex(dune, "ENG")).toBe(2);
  });

  it("honors the file default for auto, and falls back when absent", () => {
    expect(preferredAudioIndex(dune, "auto")).toBe(1);
    expect(preferredAudioIndex(dune, "spa")).toBe(1);
    expect(preferredAudioIndex(dune, "")).toBe(1);
  });

  it("matches by language name/title and handles edge cases", () => {
    expect(preferredAudioIndex(dune, "hindi")).toBe(1);
    expect(preferredAudioIndex([], "eng")).toBeNull();
    const noDefault = [
      { index: 5, language: "fra", title: null, default: false },
      { index: 7, language: "eng", title: null, default: false },
    ];
    expect(preferredAudioIndex(noDefault, "auto")).toBe(5);
    expect(preferredAudioIndex(noDefault, "eng")).toBe(7);
  });

  it("stored pref defaults to eng and validates values", () => {
    expect(storedAudioLangPref()).toBe("eng");
    localStorage.setItem("circleflix-player-audio-lang", "hin");
    expect(storedAudioLangPref()).toBe("hin");
    localStorage.setItem("circleflix-player-audio-lang", "auto");
    expect(storedAudioLangPref()).toBe("auto");
    localStorage.setItem("circleflix-player-audio-lang", "not a lang!");
    expect(storedAudioLangPref()).toBe("eng");
  });

  it("options are English, File default, then other file languages", () => {
    expect(audioLangOptions(dune)).toEqual([
      { value: "eng", label: "English" },
      { value: "auto", label: "File default" },
      { value: "hin", label: "Hindi" },
    ]);
    // Duplicate eng tracks and language-less tracks add nothing.
    expect(
      audioLangOptions([
        ...dune,
        { index: 9, language: "eng", title: null, default: false },
        { index: 10, language: null, title: "Commentary", default: false },
      ]),
    ).toHaveLength(3);
  });
});

describe("storedPlaybackRate / storedVolume", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    localStorage.clear();
  });

  it("defaults to 1 when nothing is stored", () => {
    expect(storedPlaybackRate()).toBe(1);
    expect(storedVolume()).toBe(1);
  });

  it("returns valid stored values", () => {
    localStorage.setItem("circleflix-player-speed", "1.5");
    localStorage.setItem("circleflix-player-volume", "0.4");
    expect(storedPlaybackRate()).toBe(1.5);
    expect(storedVolume()).toBe(0.4);
  });

  it("rejects out-of-range stored values", () => {
    localStorage.setItem("circleflix-player-speed", "3");
    localStorage.setItem("circleflix-player-volume", "1.5");
    expect(storedPlaybackRate()).toBe(1);
    expect(storedVolume()).toBe(1);

    localStorage.setItem("circleflix-player-speed", "0.3");
    localStorage.setItem("circleflix-player-volume", "-0.2");
    expect(storedPlaybackRate()).toBe(1);
    expect(storedVolume()).toBe(1);
  });

  it("rejects garbage stored values", () => {
    localStorage.setItem("circleflix-player-speed", "fast");
    localStorage.setItem("circleflix-player-volume", "loud");
    expect(storedPlaybackRate()).toBe(1);
    expect(storedVolume()).toBe(1);
  });

  it("accepts boundary values 2x speed and volume 0", () => {
    localStorage.setItem("circleflix-player-speed", "2");
    localStorage.setItem("circleflix-player-volume", "0");
    expect(storedPlaybackRate()).toBe(2);
    expect(storedVolume()).toBe(0);
  });
});

describe("subtitleSizeCue", () => {
  it("returns the cue for each known size", () => {
    expect(subtitleSizeCue("small")).toBe("0.85em");
    expect(subtitleSizeCue("default")).toBe("1em");
    expect(subtitleSizeCue("large")).toBe("1.3em");
  });

  it("falls back to the default cue for unknown or null values", () => {
    expect(subtitleSizeCue("huge")).toBe("1em");
    expect(subtitleSizeCue(null)).toBe("1em");
  });
});
