import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it } from "vitest";

import { THEME_STORAGE_KEY } from "../lib/theme";
import { ThemeProvider } from "../lib/useTheme";
import { ThemeToggle } from "./ThemeToggle";

describe("ThemeToggle", () => {
  beforeEach(() => {
    window.localStorage.clear();
    delete document.documentElement.dataset.theme;
  });

  it("offers light from the dark default and pins the choice on click", () => {
    render(
      <ThemeProvider>
        <ThemeToggle variant="wide" />
      </ThemeProvider>,
    );
    const button = screen.getByRole("button", {
      name: "Switch to light theme",
    });
    expect(document.documentElement.dataset.theme).toBe("dark");

    fireEvent.click(button);

    expect(window.localStorage.getItem(THEME_STORAGE_KEY)).toBe("light");
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(
      screen.getByRole("button", { name: "Switch to dark theme" }),
    ).toBeTruthy();
  });
});
