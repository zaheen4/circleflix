import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { Tooltip as TooltipPrimitive } from "radix-ui";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { THEME_STORAGE_KEY } from "../lib/theme";
import { ThemeProvider } from "../lib/useTheme";
import { ThemeToggle } from "./ThemeToggle";

afterEach(() => {
  cleanup();
});

describe("ThemeToggle wide", () => {
  beforeEach(() => {
    window.localStorage.clear();
    delete document.documentElement.dataset.theme;
  });

  it("shows all three prefs pressed by stored value and pins on click", () => {
    render(
      <TooltipPrimitive.Provider delayDuration={150}>
        <ThemeProvider>
          <ThemeToggle variant="wide" />
        </ThemeProvider>
      </TooltipPrimitive.Provider>,
    );
    const dark = screen.getByRole("button", { name: "Dark theme" });
    const light = screen.getByRole("button", { name: "Light theme" });
    const system = screen.getByRole("button", { name: "System theme" });
    // Default pref is dark.
    expect(dark.getAttribute("aria-pressed")).toBe("true");
    expect(light.getAttribute("aria-pressed")).toBe("false");
    expect(system.getAttribute("aria-pressed")).toBe("false");

    fireEvent.click(light);

    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(light.getAttribute("aria-pressed")).toBe("true");
    expect(dark.getAttribute("aria-pressed")).toBe("false");
  });
});

describe("ThemeToggle rail", () => {
  beforeEach(() => {
    window.localStorage.clear();
    delete document.documentElement.dataset.theme;
  });

  it("flips to the explicit opposite of the effective theme", () => {
    render(
      <TooltipPrimitive.Provider delayDuration={150}>
        <ThemeProvider>
          <ThemeToggle variant="rail" />
        </ThemeProvider>
      </TooltipPrimitive.Provider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Switch to light theme" }),
    );
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
    expect(
      screen.getByRole("button", { name: "Switch to dark theme" }),
    ).toBeTruthy();
  });
});

describe("ThemeToggle mobile", () => {
  beforeEach(() => {
    window.localStorage.clear();
    delete document.documentElement.dataset.theme;
  });

  it("flips like rail but without a tooltip", () => {
    render(
      <ThemeProvider>
        <ThemeToggle variant="mobile" />
      </ThemeProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Switch to light theme" }),
    );
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
    expect(document.documentElement.dataset.theme).toBe("light");
  });
});

describe("ThemeToggle view transition", () => {
  const originalMatchMedia = window.matchMedia;

  const stubMatchMedia = (reducedMotion: boolean) => {
    window.matchMedia = vi.fn((query: string) => ({
      matches: reducedMotion && query.includes("prefers-reduced-motion"),
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      addListener: vi.fn(),
      removeListener: vi.fn(),
      dispatchEvent: vi.fn(),
    })) as unknown as typeof window.matchMedia;
  };

  beforeEach(() => {
    window.localStorage.clear();
    delete document.documentElement.dataset.theme;
    stubMatchMedia(false);
  });

  afterEach(() => {
    window.matchMedia = originalMatchMedia;
    Reflect.deleteProperty(document, "startViewTransition");
  });

  it("applies the new theme before the update callback returns", () => {
    let themeInCallback: string | undefined;
    const startViewTransition = vi.fn((update: () => void) => {
      update();
      themeInCallback = document.documentElement.dataset.theme;
      return { ready: Promise.resolve(), finished: Promise.resolve() };
    });
    Object.defineProperty(document, "startViewTransition", {
      configurable: true,
      writable: true,
      value: startViewTransition,
    });
    render(
      <TooltipPrimitive.Provider>
        <ThemeProvider>
          <ThemeToggle variant="wide" />
        </ThemeProvider>
      </TooltipPrimitive.Provider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Light theme" }));
    expect(startViewTransition).toHaveBeenCalledTimes(1);
    expect(themeInCallback).toBe("light");
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
  });

  it("skips the transition for the already active option", () => {
    const startViewTransition = vi.fn(() => ({
      ready: Promise.resolve(),
      finished: Promise.resolve(),
    }));
    Object.defineProperty(document, "startViewTransition", {
      configurable: true,
      writable: true,
      value: startViewTransition,
    });
    render(
      <TooltipPrimitive.Provider>
        <ThemeProvider>
          <ThemeToggle variant="wide" />
        </ThemeProvider>
      </TooltipPrimitive.Provider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Dark theme" }));
    expect(startViewTransition).not.toHaveBeenCalled();
  });

  it("skips the transition under reduced motion", () => {
    stubMatchMedia(true);
    const startViewTransition = vi.fn();
    Object.defineProperty(document, "startViewTransition", {
      configurable: true,
      writable: true,
      value: startViewTransition,
    });
    render(
      <ThemeProvider>
        <ThemeToggle variant="mobile" />
      </ThemeProvider>,
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Switch to light theme" }),
    );
    expect(startViewTransition).not.toHaveBeenCalled();
    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
  });
});
