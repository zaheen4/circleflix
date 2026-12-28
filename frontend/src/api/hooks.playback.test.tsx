import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

import {
  playSuccessMessage,
  usePlayEpisode,
  usePlayPlaylist,
} from "./hooks";

interface DeferredResponse {
  url: string;
  resolve: (response: Response) => void;
}

function stubPendingFetch(): DeferredResponse[] {
  const requests: DeferredResponse[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((url: string) => {
      return new Promise<Response>((resolve) => {
        requests.push({ url: String(url), resolve });
      });
    }),
  );
  return requests;
}

function jsonResponse(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

function wrapperFor(client: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
  };
}

describe("external playback mutations", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("shares pending state across hooks and ignores concurrent launches", async () => {
    const requests = stubPendingFetch();
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const { result } = renderHook(
      () => ({ episode: usePlayEpisode(), playlist: usePlayPlaylist() }),
      { wrapper: wrapperFor(client) },
    );

    expect(result.current.episode.isPending).toBe(false);
    expect(result.current.playlist.isPending).toBe(false);

    act(() => {
      result.current.episode.mutate(1);
    });
    await waitFor(() => expect(requests.length).toBe(1));
    expect(result.current.episode.isPending).toBe(true);
    expect(result.current.playlist.isPending).toBe(true);

    act(() => {
      result.current.episode.mutate(2);
      result.current.playlist.mutate({ titleId: 9, fromEpisodeId: 1 });
    });
    expect(requests.length).toBe(1);

    act(() => {
      requests[0].resolve(
        jsonResponse({
          mode: "vlc",
          episode_id: 1,
          resumed_from: 30,
          already_playing: false,
        }),
      );
    });
    await waitFor(() => expect(result.current.episode.isPending).toBe(false));
    expect(result.current.playlist.isPending).toBe(false);

    act(() => {
      result.current.playlist.mutate({ titleId: 9, fromEpisodeId: 1 });
    });
    await waitFor(() => expect(requests.length).toBe(2));
    expect(requests[1].url).toBe("/api/playlists/play");

    act(() => {
      requests[1].resolve(
        jsonResponse({
          mode: "mpv",
          episode_ids: [1, 2],
          player_episodes_started: 2,
          episode_id: 1,
          resumed_from: 30,
        }),
      );
    });
    await waitFor(() => expect(result.current.playlist.isPending).toBe(false));
  });

  it("reports an already-playing launch distinctly", () => {
    expect(
      playSuccessMessage({
        mode: "vlc",
        episode_id: 1,
        resumed_from: 30,
        already_playing: true,
      }),
    ).toBe("Already playing in VLC");
    expect(
      playSuccessMessage({
        mode: "mpv",
        episode_id: 1,
        resumed_from: 30,
        already_playing: true,
      }),
    ).toBe("Already playing in mpv");
    expect(
      playSuccessMessage({
        mode: "vlc",
        episode_id: 1,
        resumed_from: 30,
        already_playing: false,
      }),
    ).toBe("Playing in VLC · progress tracked");
  });
});
