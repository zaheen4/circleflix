import { describe, expect, it } from "vitest";

import { playPath, slugify, titlePath, titleSegment } from "./format";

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

describe("playPath", () => {
  const title = { id: 1, name: "Mr. Robot", year: 2015 };

  it("suffixes the lowercase episode code and slugged title segment", () => {
    expect(
      playPath({ id: 10, season_number: 1, number: 10 }, title),
    ).toBe("/play/10-s01e10?title=1-mr-robot-2015");
  });

  it("suffixes season-only and number-only codes", () => {
    expect(
      playPath({ id: 11, season_number: 2, number: null }, title),
    ).toBe("/play/11-season-2?title=1-mr-robot-2015");
    expect(
      playPath({ id: 12, season_number: null, number: 3 }, title),
    ).toBe("/play/12-e03?title=1-mr-robot-2015");
  });

  it("adds no suffix when the episode has no code", () => {
    expect(
      playPath(
        { id: 13, season_number: null, number: null },
        { id: 2, name: "Amélie", year: null },
      ),
    ).toBe("/play/13?title=2-amelie");
  });
});
