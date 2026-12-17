import { describe, expect, it } from "vitest";

import type { PostSummaryOut, TitleOut } from "../api/client";
import { moveActiveIndex, navTargetAt } from "./GlobalSearch";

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

describe("navTargetAt", () => {
  const library = [title(10), title(20)];
  const remote = [post(99), post(100)];

  it("returns library results first in render order", () => {
    expect(navTargetAt(0, library, remote)).toEqual({
      to: "/title/10-title-10-2020",
    });
    expect(navTargetAt(1, library, remote)).toEqual({
      to: "/title/20-title-20-2020",
    });
  });

  it("returns remote results after the library results", () => {
    expect(navTargetAt(2, library, remote)).toEqual({
      to: "/add?post=99",
      state: { post: remote[0] },
    });
    expect(navTargetAt(3, library, remote)).toEqual({
      to: "/add?post=100",
      state: { post: remote[1] },
    });
  });

  it("includes the post in state for remote results", () => {
    const target = navTargetAt(2, library, remote);
    expect(target?.state?.post).toBe(remote[0]);
  });

  it("omits state for library results", () => {
    expect(navTargetAt(0, library, remote)?.state).toBeUndefined();
  });

  it("returns null for out-of-range and negative indexes", () => {
    expect(navTargetAt(-1, library, remote)).toBeNull();
    expect(navTargetAt(4, library, remote)).toBeNull();
    expect(navTargetAt(0, [], [])).toBeNull();
  });
});
