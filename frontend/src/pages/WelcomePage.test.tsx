import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";

import { WelcomePage } from "./WelcomePage";

function jsonResponse(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

describe("WelcomePage wizard", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("walks steps with skips and persists onboarded on Finish", async () => {
    const calls: Array<{ url: string; method: string; body?: string }> = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        const method = init?.method ?? "GET";
        calls.push({ url, method, body: typeof init?.body === "string" ? init.body : undefined });
        if (url.startsWith("/api/settings/tools")) {
          return jsonResponse({
            aria2: { found: true, path: "/usr/bin/aria2c", source: "path" },
            ffmpeg: { found: false, path: null, source: "missing", hint: "Install ffmpeg." },
            ffprobe: { found: false, path: null, source: "missing", hint: "Install ffmpeg." },
            player: { default_player: null, tracked: false, binary: null, source: null },
          });
        }
        if (url.startsWith("/api/settings/update-check")) {
          return jsonResponse({
            enabled: true,
            current_version: "dev",
            latest_version: null,
            update_available: false,
            checked_at: null,
            release_url: null,
          });
        }
        if (url.startsWith("/api/settings/onboarding")) {
          return jsonResponse({ ok: true, onboarded: true });
        }
        if (url.startsWith("/api/settings")) {
          return jsonResponse({
            player_mode: "auto",
            player_path: null,
            detected: { default_player: null, tracked: false, binary: null, source: null },
            library_path: "/home/user/Videos/CircleLibrary",
            library_info: { exists: false, is_dir: false, free_bytes: 10_000_000_000, writable: true },
            tmdb_configured: false,
            onboarded: false,
            queue_paused: false,
            app_version: "dev",
            platform: "linux",
            arch: "64-bit",
            config_dir: "/home/user/.config/circleflix",
            state_dir: "/home/user/.local/state/circleflix",
            db_path: "/home/user/.local/state/circleflix/circleflix.db",
            log_file: "/home/user/.local/state/circleflix/logs/circleflix.log",
          });
        }
        return jsonResponse({});
      }),
    );
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <MemoryRouter initialEntries={["/welcome"]}>
          <WelcomePage />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    expect(await screen.findByText("Welcome to CircleFlix")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Get started" }));
    expect(await screen.findByText("Where should your library live?")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Skip this step" }));
    expect(await screen.findByText("Tools on this computer")).toBeTruthy();
    expect(await screen.findByText("/usr/bin/aria2c")).toBeTruthy();
    expect(screen.getAllByText("Missing").length).toBeGreaterThan(0);

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Update checks")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("You're all set")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Finish" }));
    await waitFor(() => {
      expect(
        calls.some(
          (c) => c.url.startsWith("/api/settings/onboarding") && c.body?.includes('"onboarded":true'),
        ),
      ).toBe(true);
    });
  });
});
