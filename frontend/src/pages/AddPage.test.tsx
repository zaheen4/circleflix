import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";

import type { PostSummaryOut, TitleOut } from "../api/client";
import { titlesQueryKey } from "../api/hooks";
import { ToastProvider } from "../components/Toast";
import { AddPage, dedupePosts } from "./AddPage";

function post(postId: number, name: string, year: string | null): PostSummaryOut {
  return {
    post_id: postId,
    name,
    year,
    quality: null,
    type: "movie",
    image_url: null,
    image_filename: null,
    categories: [],
    tags: [],
  };
}

function title(id: number, name: string): TitleOut {
  return {
    id,
    name,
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

describe("dedupePosts", () => {
  it("keeps distinct non-Latin titles with the same year separate", () => {
    const a = post(1, "夜の街", "2021");
    const b = post(2, "海の街", "2021");
    expect(dedupePosts([a, b])).toEqual([
      { post: a, count: 1 },
      { post: b, count: 1 },
    ]);
  });

  it("collapses folded/punctuation variants of the same title+year", () => {
    const a = post(1, "Amélie — 2001", "2001");
    const b = post(2, "amelie 2001", "2001");
    expect(dedupePosts([a, b])).toEqual([{ post: a, count: 2 }]);
  });

  it("never groups unnamed posts together", () => {
    const a = post(10, "!!!", "2020");
    const b = post(11, "---", "2020");
    expect(dedupePosts([a, b])).toEqual([
      { post: a, count: 1 },
      { post: b, count: 1 },
    ]);
  });
});

describe("AddPage suggestion dropdown focus", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("keeps the dropdown open when focus moves into a suggestion", () => {
    vi.useFakeTimers();
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response("{}", { status: 200 })),
    );
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(titlesQueryKey(), [title(1, "Amelie")]);

    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter>
          <ToastProvider>
            <AddPage />
          </ToastProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    );

    const input = screen.getByRole("searchbox", { name: "Search CircleFTP" });
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: "ame" } });
    const suggestion = screen.getByRole("button", { name: /Amelie/ });
    fireEvent.blur(input, { relatedTarget: suggestion });
    fireEvent.focus(suggestion);
    vi.advanceTimersByTime(300);
    expect(screen.getByRole("button", { name: /Amelie/ })).toBeTruthy();
  });
});
