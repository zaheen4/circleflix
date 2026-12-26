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

interface FetchCall {
  url: string;
  method: string;
  body?: string;
}

function stubWizardFetch(): FetchCall[] {
  const calls: FetchCall[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      calls.push({ url, method, body: typeof init?.body === "string" ? init.body : undefined });
      if (url.startsWith("/api/settings/tools")) {
        return jsonResponse({
          aria2: { found: true, path: "/usr/bin/aria2c", source: "path" },
          ffmpeg: { found: false, path: null, source: "missing", hint: "Install it with your distribution's package manager:", command: "sudo apt install ffmpeg" },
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
  return calls;
}

function renderWizard() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/welcome"]}>
        <WelcomePage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("WelcomePage wizard", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    window.localStorage.clear();
  });

  it("walks steps with skips, clickable completed steps, review, and persists onboarded on Finish", async () => {
    const calls = stubWizardFetch();
    renderWizard();

    expect(await screen.findByText("Welcome to CircleFlix")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Get started" }));
    expect(await screen.findByText("Where should your library live?")).toBeTruthy();
    expect(screen.getAllByText(/recommended default/).length).toBeGreaterThan(0);

    fireEvent.click(screen.getByRole("button", { name: "Skip this step" }));
    expect(await screen.findByText("Tools on this computer")).toBeTruthy();
    expect(await screen.findByText("/usr/bin/aria2c")).toBeTruthy();
    expect(screen.getAllByText("Missing").length).toBeGreaterThan(0);
    // Distro-exact install command with a copy affordance.
    expect(screen.getByText("sudo apt install ffmpeg")).toBeTruthy();
    expect(
      screen.getByRole("button", { name: /Copy install command for FFmpeg/ }),
    ).toBeTruthy();

    // Completed steps in the stepper navigate back.
    fireEvent.click(screen.getByRole("button", { name: "Go back to Library" }));
    expect(await screen.findByText("Where should your library live?")).toBeTruthy();
    // Unchanged default path: the primary button reads Continue.
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));

    expect(await screen.findByText("Tools on this computer")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Update checks")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Review your setup")).toBeTruthy();
    expect(screen.getByText(/1 of 4/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Finish and add a title" }));
    await waitFor(() => {
      expect(
        calls.some(
          (c) => c.url.startsWith("/api/settings/onboarding") && c.body?.includes('"onboarded":true'),
        ),
      ).toBe(true);
    });
    await waitFor(() => {
      expect(window.localStorage.getItem("circleflix-welcome-progress")).toBeNull();
    });
  });

  it("resumes saved progress instead of restarting at the first step", async () => {
    window.localStorage.setItem(
      "circleflix-welcome-progress",
      JSON.stringify({ step: 2, libraryPath: "/home/user/Videos/CircleLibrary" }),
    );
    stubWizardFetch();
    renderWizard();
    expect(await screen.findByText("Tools on this computer")).toBeTruthy();
  });
});
