import { render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type {
  EpisodeStatus,
  PlaybackTrackOut,
  PlaybackTracksOut,
} from "../api/client";
import {
  PrepareProgress,
  chapterMarkerPercent,
  findNextDownloadedEpisode,
  findPrevDownloadedEpisode,
  formatPlayerTime,
  formatPrepareEta,
  fullDurationSeconds,
  isBrowserNativeTracks,
  nextEpisodeLabel,
  shouldDeferPendingSeek,
  shouldOfferResume,
  storedPlaybackRate,
  storedVolume,
  storedAudioLangPrefs,
  persistAudioLangPrefs,
  formatEpisodeTrackSummary,
  languageName,
  preferredAudioIndex,
  preferredSubtitleFromLangPrefs,
  preferredSubtitleValue,
  trackDisplayLabel,
  persistSubtitleLangPrefs,
  storedSubtitleLangPrefs,
  frameSaveFilename,
  subtitleSizeCue,
  audioRenditionOrdinal,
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

describe("fullDurationSeconds", () => {
  it("prefers loaded element metadata over the probe runtime", () => {
    // P-B2 regression: probe runtime 3600 fabricated a 1:00:00
    // total over a 3249.9s element; metadata wins when known.
    expect(fullDurationSeconds(3600, 3249.9)).toBe(3249.9);
    expect(fullDurationSeconds(3240, 100)).toBe(100);
  });

  it("falls back to the probe runtime only for an infinite element duration", () => {
    expect(fullDurationSeconds(540, Infinity)).toBe(540);
    expect(fullDurationSeconds(null, Infinity)).toBe(0);
  });

  it("uses the element duration without a runtime", () => {
    expect(fullDurationSeconds(null, 540)).toBe(540);
    expect(fullDurationSeconds(undefined, 30)).toBe(30);
    expect(fullDurationSeconds(0, 540)).toBe(540);
    expect(fullDurationSeconds(Number.NaN, 50)).toBe(50);
  });

  it("treats unusable element durations as 0", () => {
    expect(fullDurationSeconds(null, 0)).toBe(0);
    expect(fullDurationSeconds(null, Number.NaN)).toBe(0);
  });
});

describe("preferredSubtitleValue", () => {
  const subs = [
    { index: 2, language: "eng", title: null, default: false },
    { index: 3, language: "eng", title: "SDH", default: false },
    { index: 4, language: "hin", title: null, default: true },
  ];

  it("returns null with no stored preference", () => {
    expect(preferredSubtitleValue(subs, null)).toBeNull();
  });

  it("honors an explicit off preference over the file default", () => {
    expect(preferredSubtitleValue(subs, "off")).toBe("off");
  });

  it("matches by exact language|title key before language", () => {
    expect(preferredSubtitleValue(subs, "english|sdh")).toBe("3");
    expect(preferredSubtitleValue(subs, "english|")).toBe("2");
  });

  it("falls back to language-only, then the file default", () => {
    expect(preferredSubtitleValue(subs, "english|cc")).toBe("2");
    expect(preferredSubtitleValue(subs, "french|")).toBe("4");
  });

  it("consults the language-preference list after a stored-pref miss", () => {
    expect(preferredSubtitleValue(subs, "french|", ["eng"])).toBe("2");
    expect(preferredSubtitleValue(subs, "french|", ["spa", "eng"])).toBe("2");
    // Non-empty list that matches nothing -> off, not the file default.
    expect(preferredSubtitleValue(subs, "french|", ["spa"])).toBe("off");
    // Explicit off still wins over the list.
    expect(preferredSubtitleValue(subs, "off", ["eng"])).toBe("off");
  });
});

describe("preferredSubtitleFromLangPrefs / storedSubtitleLangPrefs", () => {
  const subs = [
    { index: 2, language: "eng", title: null, default: false },
    { index: 3, language: "eng", title: "SDH", default: false },
    { index: 4, language: "hin", title: null, default: true },
  ];

  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    localStorage.clear();
  });

  it("tries entries in order; auto resolves to the file default", () => {
    expect(preferredSubtitleFromLangPrefs(subs, ["hin", "eng"])).toBe("4");
    expect(preferredSubtitleFromLangPrefs(subs, ["eng"])).toBe("2");
    expect(preferredSubtitleFromLangPrefs(subs, ["auto"])).toBe("4");
    expect(preferredSubtitleFromLangPrefs(subs, ["spa", "auto"])).toBe("4");
  });

  it("prefers regular tracks over SDH for the same language", () => {
    expect(preferredSubtitleFromLangPrefs(subs, ["eng"])).toBe("2");
    expect(
      preferredSubtitleFromLangPrefs(
        [{ index: 7, language: "eng", title: "SDH", default: false }],
        ["eng"],
      ),
    ).toBe("7");
  });

  it("returns off when a non-empty list matches nothing, null when empty", () => {
    expect(preferredSubtitleFromLangPrefs(subs, ["spa"])).toBe("off");
    expect(preferredSubtitleFromLangPrefs(subs, [])).toBeNull();
  });

  it("defaults to [auto] and round-trips persisted lists (empty allowed)", () => {
    expect(storedSubtitleLangPrefs()).toEqual(["auto"]);
    persistSubtitleLangPrefs(["hin", "auto"]);
    expect(storedSubtitleLangPrefs()).toEqual(["hin", "auto"]);
    persistSubtitleLangPrefs([]);
    expect(storedSubtitleLangPrefs()).toEqual([]);
  });
});

describe("trackDisplayLabel / formatEpisodeTrackSummary", () => {
  const t = (
    partial: Partial<Parameters<typeof trackDisplayLabel>[0]> &
      Partial<{ index: number }>,
  ) => ({ language: null, title: null, ...partial });

  it("names languages beyond the original 24 (tam/tel from real files)", () => {
    expect(languageName("tam")).toBe("Tamil");
    expect(languageName("tel")).toBe("Telugu");
    expect(languageName("mal")).toBe("Malayalam");
    expect(languageName("urd")).toBe("Urdu");
    // Unknown codes pass through trimmed, never invented.
    expect(languageName("xyz")).toBe("xyz");
    expect(languageName(null)).toBeNull();
  });

  it("labels dub/original/SDH/commentary/forced qualifiers", () => {
    expect(
      trackDisplayLabel(t({ language: "hin", title: "Hindi Dub" }), "Audio", 1),
    ).toBe("Hindi Dub");
    expect(
      trackDisplayLabel(
        t({ language: "hin", title: "Hindi Dubbed" }),
        "Audio",
        1,
      ),
    ).toBe("Hindi Dub");
    expect(
      trackDisplayLabel(
        t({ language: "jpn", title: null, original: true }),
        "Audio",
        1,
      ),
    ).toBe("Japanese (Original)");
    expect(
      trackDisplayLabel(
        t({ language: "eng", title: "English (SDH)" }),
        "Subtitle",
        1,
      ),
    ).toBe("English SDH");
    expect(
      trackDisplayLabel(
        t({ language: "eng", title: null, hearing_impaired: true }),
        "Subtitle",
        1,
      ),
    ).toBe("English SDH");
    expect(
      trackDisplayLabel(
        t({ language: "eng", title: "Director Commentary" }),
        "Audio",
        2,
      ),
    ).toBe("English Commentary");
    expect(
      trackDisplayLabel(
        t({ language: "spa", title: null, forced: true }),
        "Subtitle",
        1,
      ),
    ).toBe("Spanish Forced");
  });

  it("drops release-group title junk; title is identity without language", () => {
    expect(
      trackDisplayLabel(
        t({ language: "hin", title: "mkvCinemas" }),
        "Audio",
        1,
      ),
    ).toBe("Hindi");
    expect(
      trackDisplayLabel(t({ language: null, title: "Commentary" }), "Audio", 2),
    ).toBe("Commentary");
    expect(trackDisplayLabel(t({}), "Subtitle", 3)).toBe("Subtitle 3");
  });

  it("summarizes tracks for episode rows (cap + graphical tag)", () => {
    expect(
      formatEpisodeTrackSummary(
        [
          t({ language: "hin", title: "Hindi" }),
          t({ language: "eng", title: "English" }),
        ],
        [
          t({ language: "eng", title: "English (SDH)" }),
          t({ language: "hin", title: "Hindi" }),
          t({ language: "tam", title: "Tamil" }),
          t({ language: "tel", title: "Telugu" }),
        ],
      ),
    ).toBe("Audio: Hindi, English · Subs: English SDH, Hindi, Tamil +1 more");
    expect(
      formatEpisodeTrackSummary(
        [],
        [
          t({
            language: "eng",
            title: "SDH / PGS",
            codec: "hdmv_pgs_subtitle",
            convertible: false,
          }),
        ],
      ),
    ).toBe("Subs: English SDH (PGS)");
    expect(formatEpisodeTrackSummary([], [])).toBeNull();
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

describe("chapterMarkerPercent", () => {
  it("returns null before the start and beyond the end", () => {
    expect(chapterMarkerPercent(-10, 600)).toBeNull();
    expect(chapterMarkerPercent(2200, 600)).toBeNull();
  });

  it("maps start, middle, and end to 0, 50, and 100", () => {
    expect(chapterMarkerPercent(0, 600)).toBe(0);
    expect(chapterMarkerPercent(300, 600)).toBe(50);
    expect(chapterMarkerPercent(600, 600)).toBe(100);
  });

  it("returns null for zero or non-finite durations/inputs", () => {
    expect(chapterMarkerPercent(300, 0)).toBeNull();
    expect(chapterMarkerPercent(300, Number.NaN)).toBeNull();
    expect(chapterMarkerPercent(Number.NaN, 600)).toBeNull();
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

describe("preferredAudioIndex / storedAudioLangPrefs", () => {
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

  it("tries preferences in order, auto resolves to the file default", () => {
    expect(preferredAudioIndex(dune, ["eng", "auto"])).toBe(2);
    expect(preferredAudioIndex(dune, ["hin", "eng"])).toBe(1);
    expect(preferredAudioIndex(dune, ["auto"])).toBe(1);
    expect(preferredAudioIndex(dune, ["spa", "auto"])).toBe(1);
    expect(preferredAudioIndex(dune, ["spa"])).toBe(1);
    expect(preferredAudioIndex(dune, [])).toBe(1);
  });

  it("matches by language name/title and handles edge cases", () => {
    expect(preferredAudioIndex(dune, ["hindi"])).toBe(1);
    expect(preferredAudioIndex([], ["eng"])).toBeNull();
    const noDefault = [
      { index: 5, language: "fra", title: null, default: false },
      { index: 7, language: "eng", title: null, default: false },
    ];
    expect(preferredAudioIndex(noDefault, ["auto"])).toBe(5);
    expect(preferredAudioIndex(noDefault, ["eng"])).toBe(7);
  });

  it("stored prefs default to [eng, auto] and roundtrip through persist", () => {
    expect(storedAudioLangPrefs()).toEqual(["eng", "auto"]);
    persistAudioLangPrefs(["hin", "eng"]);
    expect(storedAudioLangPrefs()).toEqual(["hin", "eng"]);
    // Legacy scalar key stays in sync with the first preference.
    expect(localStorage.getItem("circleflix-player-audio-lang")).toBe("hin");
  });

  it("empty list persists (file-default semantics, no resurrection)", () => {
    persistAudioLangPrefs([]);
    expect(storedAudioLangPrefs()).toEqual([]);
    expect(preferredAudioIndex(dune, [])).toBe(1);
  });

  it("migrates the legacy scalar pref and validates entries", () => {
    localStorage.setItem("circleflix-player-audio-lang", "spa");
    expect(storedAudioLangPrefs()).toEqual(["spa", "auto"]);
    localStorage.clear();
    localStorage.setItem("circleflix-player-audio-lang", "auto");
    expect(storedAudioLangPrefs()).toEqual(["auto"]);
    localStorage.setItem(
      "circleflix-player-audio-lang-prefs",
      JSON.stringify(["ENG", "eng", "not a lang!", "hin", 42, "auto"]),
    );
    expect(storedAudioLangPrefs()).toEqual(["eng", "hin", "auto"]);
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
  it("returns the cue multiplier for each known size", () => {
    expect(subtitleSizeCue("small")).toBe("0.85");
    expect(subtitleSizeCue("default")).toBe("1");
    expect(subtitleSizeCue("large")).toBe("1.3");
  });

  it("falls back to the default cue for unknown or null values", () => {
    expect(subtitleSizeCue("huge")).toBe("1");
    expect(subtitleSizeCue(null)).toBe("1");
  });
});
