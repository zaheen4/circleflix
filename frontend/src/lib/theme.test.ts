import { describe, expect, it } from "vitest";

import {
  DEFAULT_THEME_PREF,
  parseThemePref,
  resolveTheme,
} from "./theme";

describe("parseThemePref", () => {
  it("accepts the three stored values", () => {
    expect(parseThemePref("dark")).toBe("dark");
    expect(parseThemePref("light")).toBe("light");
    expect(parseThemePref("system")).toBe("system");
  });

  it("falls back to dark for unset or invalid values", () => {
    expect(parseThemePref(null)).toBe(DEFAULT_THEME_PREF);
    expect(parseThemePref(undefined)).toBe(DEFAULT_THEME_PREF);
    expect(parseThemePref("")).toBe(DEFAULT_THEME_PREF);
    expect(parseThemePref("sepia")).toBe(DEFAULT_THEME_PREF);
    expect(parseThemePref("DARK")).toBe(DEFAULT_THEME_PREF);
  });

  it("defaults to dark so upgrades never flip an existing user", () => {
    expect(DEFAULT_THEME_PREF).toBe("dark");
  });
});

describe("resolveTheme", () => {
  it("passes explicit prefs through", () => {
    expect(resolveTheme("dark", true)).toBe("dark");
    expect(resolveTheme("dark", false)).toBe("dark");
    expect(resolveTheme("light", true)).toBe("light");
    expect(resolveTheme("light", false)).toBe("light");
  });

  it("resolves system from the OS preference", () => {
    expect(resolveTheme("system", true)).toBe("dark");
    expect(resolveTheme("system", false)).toBe("light");
  });
});
