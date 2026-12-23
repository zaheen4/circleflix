import { describe, expect, it } from "vitest";

import {
  bestDidYouMeanForQuery,
  damerauLevenshtein,
  normalizeSearchText,
  rankNamesForQuery,
} from "./searchMatch";

const TITLES = [
  { name: "Example Manor", year: 2024 },
  { name: "Example Series", year: 2025 },
  { name: "Sample Voyage", year: 2019 },
  { name: "Amélie", year: 2001 },
];

describe("normalizeSearchText", () => {
  it("strips diacritics, punctuation, and extra whitespace", () => {
    expect(normalizeSearchText("Amélie")).toBe("amelie");
    expect(normalizeSearchText("  The   Dark--Knight ")).toBe("the dark knight");
  });
});

describe("damerauLevenshtein", () => {
  it("counts a transposition as one edit", () => {
    expect(damerauLevenshtein("ab", "ba")).toBe(1);
    expect(damerauLevenshtein("kitten", "sitting")).toBe(3);
  });
});

describe("rankNamesForQuery", () => {
  it("finds titles despite typos", () => {
    expect(rankNamesForQuery("exampel manro", TITLES).map((t) => t.name)).toContain(
      "Example Manor",
    );
  });

  it("matches regardless of word order and accents", () => {
    expect(rankNamesForQuery("manor example", TITLES)[0]?.name).toBe(
      "Example Manor",
    );
    expect(rankNamesForQuery("amelie", TITLES)[0]?.name).toBe("Amélie");
  });

  it("ranks exact/prefix hits above fuzzy ones", () => {
    const ranked = rankNamesForQuery("example", TITLES).map((t) => t.name);
    expect(ranked[0]).toBe("Example Manor");
    // "Sample Voyage" is a tier-4 fuzzy hit (example~sample, 2 edits):
    // present, but ranked below every prefix match.
    expect(ranked[ranked.length - 1]).toBe("Sample Voyage");
  });

  it("demotes a wrong year below the right one at the same tier", () => {
    const ranked = rankNamesForQuery("example manor 2025", [
      { name: "Example Manor", year: 2025 },
      { name: "Example Manor", year: 2024 },
    ]).map((t) => t.year);
    expect(ranked).toEqual([2025, 2024]);
  });

  it("ignores article stopwords in the query", () => {
    expect(rankNamesForQuery("the example manor", TITLES)[0]?.name).toBe(
      "Example Manor",
    );
  });

  it("returns nothing for unrelated queries", () => {
    expect(rankNamesForQuery("zzzzz", TITLES)).toEqual([]);
  });
});

describe("bestDidYouMeanForQuery", () => {
  it("suggests the closest title for a garbled query", () => {
    const got = bestDidYouMeanForQuery("exampel zzz", [
      "Example Manor",
      "Sample Voyage",
    ]);
    expect(got).toBe("Example Manor");
  });

  it("returns null when nothing is close", () => {
    expect(bestDidYouMeanForQuery("qqqqqq", ["Example Manor"])).toBeNull();
  });
});
