import { fireEvent, render, screen } from "@testing-library/react";
import { Tooltip as TooltipPrimitive } from "radix-ui";
import { beforeEach, describe, expect, it } from "vitest";

import { THEME_STORAGE_KEY } from "../lib/theme";
import { ThemeProvider } from "../lib/useTheme";
import { ThemeToggle } from "./ThemeToggle";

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
