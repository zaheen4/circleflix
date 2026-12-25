import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { TitleOut } from "../api/client";

const { mutate } = vi.hoisted(() => ({ mutate: vi.fn() }));

vi.mock("../api/hooks", () => ({
  usePosterFallback: () => ({ mutate }),
}));

import { PosterArtwork } from "./PosterCard";

function titleWithPoster(id: number): TitleOut {
  return {
    id,
    name: "Fixture Show",
    poster_relpath: `posters/tvmaze-${id}.jpg`,
  } as TitleOut;
}

describe("PosterArtwork missing-file heal", () => {
  it("triggers poster fallback once on image error, then shows placeholder", () => {
    mutate.mockClear();
    const title = titleWithPoster(424242);
    const { container, rerender } = render(<PosterArtwork title={title} />);
    const img = container.querySelector("img");
    expect(img).not.toBeNull();
    fireEvent.error(img as Element);
    expect(mutate).toHaveBeenCalledTimes(1);
    expect(mutate).toHaveBeenCalledWith(424242);
    // Placeholder replaces the broken image.
    expect(container.querySelector("img")).toBeNull();
    expect(screen.getByText("F")).toBeTruthy();

    // A remount with the same failing src does not re-trigger.
    rerender(<PosterArtwork title={title} />);
    const img2 = container.querySelector("img");
    if (img2) {
      fireEvent.error(img2);
    }
    expect(mutate).toHaveBeenCalledTimes(1);
  });

  it("does not trigger when the image loads", () => {
    mutate.mockClear();
    const title = titleWithPoster(424243);
    const { container } = render(<PosterArtwork title={title} />);
    expect(container.querySelector("img")).not.toBeNull();
    expect(mutate).not.toHaveBeenCalled();
  });
});
