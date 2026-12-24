import { render } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";

import type {
  EpisodeSearchOut,
  PostSummaryOut,
  TitleOut,
} from "../api/client";
import {
  episodeCodeQuery,
  highlightMatch,
  moveActiveIndex,
  navTargetAt,
  readRecentTitleIds,
  recordRecentTitle,
} from "./GlobalSearch";

function title(id: number): TitleOut {
  return {
    id,
    name: `Title ${id}`,
    kind: "movie",
    year: 2020,
    backdrop_relpath: null,
    created_at: "2026-01-01T00:00:00Z",
    metadata_complete: true,
    poster_relpath: null,
    source_url: null,
    synopsis: null,
    tmdb_id: null,
    tvmaze_id: null,
  };
}

function post(postId: number): PostSummaryOut {
  return {
    post_id: postId,
    name: `Post ${postId}`,
    categories: [],
    tags: [],
    image_filename: null,
    image_url: null,
    quality: null,
    type: "movie",
    year: null,
  };
}

describe("moveActiveIndex", () => {
  it("moves from -1 down to the first result", () => {
    expect(moveActiveIndex(-1, 1, 3)).toBe(0);
  });

  it("moves from -1 up to the last result", () => {
    expect(moveActiveIndex(-1, -1, 3)).toBe(2);
  });

  it("wraps at both ends", () => {
    expect(moveActiveIndex(2, 1, 3)).toBe(0);
    expect(moveActiveIndex(0, -1, 3)).toBe(2);
  });

  it("steps normally within the list", () => {
    expect(moveActiveIndex(0, 1, 3)).toBe(1);
    expect(moveActiveIndex(1, -1, 3)).toBe(0);
  });

  it("returns -1 when there are no results", () => {
    expect(moveActiveIndex(-1, 1, 0)).toBe(-1);
    expect(moveActiveIndex(-1, -1, 0)).toBe(-1);
    expect(moveActiveIndex(0, 1, 0)).toBe(-1);
  });
});

function episode(id: number): EpisodeSearchOut {
  return {
    id,
    title_id: 42,
    title_name: "Example Series",
    title_kind: "tv",
    title_year: 2024,
    poster_relpath: null,
    season_number: 1,
    number: 2,
    name: "Second Episode",
    filename: "Example.Series.S01E02.1080p.WEB-DL.mp4",
  };
}

describe("navTargetAt", () => {
  const library = [title(10), title(20)];
  const episodes = [episode(7)];
  const remote = [post(99), post(100)];

  it("returns library results first by default", () => {
    expect(navTargetAt(0, library, episodes, remote)).toEqual({
      to: "/title/10-title-10-2020",
    });
    expect(navTargetAt(1, library, episodes, remote)).toEqual({
      to: "/title/20-title-20-2020",
    });
  });

  it("returns episode results after library by default", () => {
    expect(navTargetAt(2, library, episodes, remote)).toEqual({
      to: "/play/7-example-series-s01e02-second-episode",
    });
  });

  it("returns remote results last by default", () => {
    expect(navTargetAt(3, library, episodes, remote)).toEqual({
      to: "/add?post=99",
      state: { post: remote[0] },
    });
    expect(navTargetAt(4, library, episodes, remote)).toEqual({
      to: "/add?post=100",
      state: { post: remote[1] },
    });
  });

  it("leads with episodes for episode-code queries", () => {
    expect(navTargetAt(0, library, episodes, remote, true)).toEqual({
      to: "/play/7-example-series-s01e02-second-episode",
    });
    expect(navTargetAt(1, library, episodes, remote, true)).toEqual({
      to: "/title/10-title-10-2020",
    });
    expect(navTargetAt(3, library, episodes, remote, true)).toEqual({
      to: "/add?post=99",
      state: { post: remote[0] },
    });
  });

  it("includes the post in state for remote results", () => {
    const target = navTargetAt(3, library, episodes, remote);
    expect(target?.state?.post).toBe(remote[0]);
  });

  it("omits state for library and episode results", () => {
    expect(
      navTargetAt(0, library, episodes, remote)?.state,
    ).toBeUndefined();
    expect(
      navTargetAt(2, library, episodes, remote)?.state,
    ).toBeUndefined();
  });

  it("returns null for out-of-range and negative indexes", () => {
    expect(navTargetAt(-1, library, episodes, remote)).toBeNull();
    expect(navTargetAt(5, library, episodes, remote)).toBeNull();
    expect(navTargetAt(0, [], [], [])).toBeNull();
  });
});

describe("episodeCodeQuery", () => {
  it("recognises bare episode codes", () => {
    expect(episodeCodeQuery("S01E02")).toBe(true);
    expect(episodeCodeQuery("s1e2")).toBe(true);
    expect(episodeCodeQuery("1x02")).toBe(true);
    expect(episodeCodeQuery("  S12E105 ")).toBe(true);
  });

  it("rejects titles and suffixed queries", () => {
    expect(episodeCodeQuery("Example")).toBe(false);
    expect(episodeCodeQuery("S01E02 Pilot")).toBe(false);
    expect(episodeCodeQuery("")).toBe(false);
  });
});

describe("recent titles", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  it("records most-recent-first and dedupes", () => {
    recordRecentTitle(5);
    recordRecentTitle(3);
    recordRecentTitle(5);
    expect(readRecentTitleIds()).toEqual([5, 3]);
  });

  it("caps stored recents at three", () => {
    for (const id of [1, 2, 3, 4, 5, 6, 7, 8]) recordRecentTitle(id);
    expect(readRecentTitleIds()).toEqual([8, 7, 6]);
  });

  it("returns empty for missing or corrupt storage", () => {
    expect(readRecentTitleIds()).toEqual([]);
    window.localStorage.setItem("circleflix-palette-recents", "{nope");
    expect(readRecentTitleIds()).toEqual([]);
  });
});

describe("highlightMatch", () => {
  it("marks every case-insensitive occurrence preserving case", () => {
    const { container } = render(
      <div>{highlightMatch("Exam exam EXAM", "exam")}</div>,
    );
    const marks = [...container.querySelectorAll("mark")].map(
      (m) => m.textContent,
    );
    expect(marks).toEqual(["Exam", "exam", "EXAM"]);
    expect(container.textContent).toBe("Exam exam EXAM");
  });

  it("returns plain text without marks when there is no match", () => {
    const { container } = render(<div>{highlightMatch("Nothing", "zzz")}</div>);
    expect(container.querySelectorAll("mark").length).toBe(0);
    expect(container.textContent).toBe("Nothing");
  });
});
