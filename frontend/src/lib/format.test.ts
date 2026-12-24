import { describe, expect, it } from "vitest";

import {
  basenameOfPath,
  commandKLabel,
  dirnameDisplay,
  episodeCleanName,
  homeVideosPathLabel,
  playPath,
  slugify,
  tildeHomePath,
  titlePath,
  titleSegment,
} from "./format";

describe("slugify", () => {
  it("strips diacritics", () => {
    expect(slugify("Amélie")).toBe("amelie");
    expect(slugify("Café del Mar!")).toBe("cafe-del-mar");
  });

  it("collapses runs of punctuation and whitespace to single hyphens", () => {
    expect(slugify("Mr.  Robot: 2015!!")).toBe("mr-robot-2015");
    expect(slugify(" --Alien-- ")).toBe("alien");
  });

  it("returns empty for empty or punctuation-only input", () => {
    expect(slugify("")).toBe("");
    expect(slugify("!!! ---")).toBe("");
  });

  it("caps at 48 characters and trims a trailing hyphen after the cap", () => {
    const capped = slugify("word ".repeat(20));
    expect(capped.length).toBeLessThanOrEqual(48);
    expect(capped.endsWith("-")).toBe(false);
    expect(capped.startsWith("word-word")).toBe(true);

    // The 48-char cut lands exactly on the separator hyphen.
    expect(slugify(`${"a".repeat(47)} b c`)).toBe("a".repeat(47));
  });
});

describe("titleSegment", () => {
  it("prefixes the id and appends the name/year slug", () => {
    expect(titleSegment({ id: 1, name: "Mr. Robot", year: 2015 })).toBe(
      "1-mr-robot-2015",
    );
  });

  it("omits the year when null", () => {
    expect(titleSegment({ id: 2, name: "Amélie", year: null })).toBe(
      "2-amelie",
    );
  });

  it("falls back to the bare id when the slug is empty", () => {
    expect(titleSegment({ id: 3, name: "!!!", year: null })).toBe("3");
  });

  it("keeps a year-only slug when the name is empty", () => {
    expect(titleSegment({ id: 4, name: "", year: 2020 })).toBe("4-2020");
  });
});

describe("titlePath", () => {
  it("builds the slugged title path", () => {
    expect(titlePath({ id: 1, name: "Mr. Robot", year: 2015 })).toBe(
      "/title/1-mr-robot-2015",
    );
  });

  it("falls back to the bare numeric path when there is no slug", () => {
    expect(titlePath({ id: 3, name: "!!!", year: null })).toBe("/title/3");
  });
});

describe("episodeCleanName", () => {
  it("keeps plain metadata names", () => {
    expect(episodeCleanName({ name: "Good News About Hell" })).toBe(
      "Good News About Hell",
    );
    expect(episodeCleanName({ name: "Geheimnisse" })).toBe("Geheimnisse");
  });

  it("keeps Mr. Robot's filename-stylized titles", () => {
    expect(episodeCleanName({ name: "eps1.0_hellofriend.mov" })).toBe(
      "eps1.0_hellofriend.mov",
    );
    expect(episodeCleanName({ name: "eps2.0_unm4sk-pt1.tc" })).toBe(
      "eps2.0_unm4sk-pt1.tc",
    );
    expect(episodeCleanName({ name: "eps2.1_k3rnel-pan1c.ksd" })).toBe(
      "eps2.1_k3rnel-pan1c.ksd",
    );
  });

  it("rejects release filenames carrying junk tokens", () => {
    expect(
      episodeCleanName({
        name: "Mr.Robot.S01E01.eps1.0_hellofriend.mov.1080p.AMZN.WEB-DL.DD+5.1.H.264-Telly.mkv",
      }),
    ).toBeNull();
    expect(
      episodeCleanName({
        name: "Dune Part Two (2024) 1080p BluRay [Dual Audio] [Hindi+English] x264",
      }),
    ).toBeNull();
    expect(episodeCleanName({ name: "Some Show S02E03 720p" })).toBeNull();
  });

  it("rejects a name that is exactly the episode filename or its stem", () => {
    expect(
      episodeCleanName({
        name: "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv",
        filename: "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv",
      }),
    ).toBeNull();
    expect(
      episodeCleanName({
        name: "some.raw.filename",
        filename: "some.raw.filename.mkv",
      }),
    ).toBeNull();
    // Same name against a *different* release file is a real title.
    expect(
      episodeCleanName({
        name: "eps1.0_hellofriend.mov",
        filename: "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv",
      }),
    ).toBe("eps1.0_hellofriend.mov");
  });

  it("returns null for missing or blank names", () => {
    expect(episodeCleanName({ name: null })).toBeNull();
    expect(episodeCleanName({ name: "  " })).toBeNull();
    expect(episodeCleanName({})).toBeNull();
  });
});

describe("playPath", () => {
  const title = { id: 1, name: "Mr. Robot", year: 2015 };

  it("slugs title + episode code into the path", () => {
    expect(
      playPath({ id: 10, season_number: 1, number: 10, name: null }, title),
    ).toBe("/play/10-mr-robot-s01e10");
  });

  it("suffixes season-only and number-only codes", () => {
    expect(
      playPath({ id: 11, season_number: 2, number: null, name: null }, title),
    ).toBe("/play/11-mr-robot-season-2");
    expect(
      playPath({ id: 12, season_number: null, number: 3, name: null }, title),
    ).toBe("/play/12-mr-robot-e03");
  });

  it("includes a clean episode name when one exists", () => {
    expect(
      playPath(
        { id: 14, season_number: 1, number: 2, name: "The Second Episode" },
        title,
      ),
    ).toBe("/play/14-mr-robot-s01e02-the-second-episode");
  });

  it("falls back to the title slug alone for movies", () => {
    expect(
      playPath(
        { id: 13, season_number: null, number: null, name: null },
        { id: 2, name: "Amélie", year: null },
      ),
    ).toBe("/play/13-amelie");
  });
});

describe("commandKLabel", () => {
  it("shows the command glyph on macOS", () => {
    expect(
      commandKLabel(
        "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15",
      ),
    ).toBe("⌘K");
  });

  it("shows Ctrl K on Windows and Linux", () => {
    expect(
      commandKLabel("Mozilla/5.0 (Windows NT 10.0; Win64; x64)"),
    ).toBe("Ctrl K");
    expect(commandKLabel("Mozilla/5.0 (X11; Linux x86_64)")).toBe("Ctrl K");
  });
});

describe("OS path display helpers", () => {
  it("labels the default scan folder per platform", () => {
    expect(homeVideosPathLabel("Mozilla/5.0 (Windows NT 10.0; Win64; x64)")).toBe(
      "~\\Downloads\\Videos",
    );
    expect(homeVideosPathLabel("Mozilla/5.0 (X11; Linux x86_64)")).toBe(
      "~/Downloads/Videos",
    );
  });

  it("basename works in both separator styles", () => {
    expect(basenameOfPath("C:\\Users\\docker\\Videos\\Show - E01.mkv")).toBe(
      "Show - E01.mkv",
    );
    expect(basenameOfPath("/home/docker/Videos/Show - E01.mkv")).toBe(
      "Show - E01.mkv",
    );
  });

  it("dirname display preserves the path separator style", () => {
    expect(dirnameDisplay("C:\\Users\\docker\\Videos\\file.mkv")).toBe(
      "C:\\Users\\docker\\Videos\\",
    );
    expect(dirnameDisplay("/home/docker/Videos/file.mkv")).toBe(
      "/home/docker/Videos/",
    );
    expect(dirnameDisplay("C:\\file.mkv")).toBe("C:\\");
    expect(dirnameDisplay("\\\\nas\\media\\Videos\\file.mkv")).toBe(
      "\\\\nas\\media\\Videos\\",
    );
    expect(dirnameDisplay("\\\\nas\\file.mkv")).toBe("\\\\nas\\");
    expect(dirnameDisplay("file.mkv")).toBe("");
  });

  it("tilde-collapses the home prefix in both styles", () => {
    expect(tildeHomePath("/home/docker/Downloads/Videos")).toBe(
      "~/Downloads/Videos",
    );
    expect(tildeHomePath("/Users/alex/Downloads/Videos")).toBe(
      "~/Downloads/Videos",
    );
    expect(tildeHomePath("/Users/alex")).toBe("~");
    expect(tildeHomePath("C:\\Users\\docker\\Downloads\\Videos")).toBe(
      "~\\Downloads\\Videos",
    );
    expect(tildeHomePath("/media/nas/Videos")).toBe("/media/nas/Videos");
  });
});
