/**
 * Theme preference plumbing: the stored pref ("dark" | "light" |
 * "system") resolves to an effective theme applied as
 * `data-theme` on <html> (light token overrides key off it) plus
 * the matching `color-scheme` for UA widgets. The localStorage key
 * doubles as the prefsSync cache key, so the choice roams via
 * /api/user-prefs like the other UI prefs. Default is dark:
 * upgrades never flip an existing user's appearance, and "system"
 * is an explicit opt-in. Dark is also what renders until the
 * light token set lands — the attribute is already correct.
 */
export type ThemePref = "dark" | "light" | "system";
export type EffectiveTheme = "dark" | "light";

export const THEME_STORAGE_KEY = "circleflix-theme";
export const DEFAULT_THEME_PREF: ThemePref = "dark";

export function parseThemePref(
  raw: string | null | undefined,
): ThemePref {
  return raw === "light" || raw === "system" || raw === "dark"
    ? raw
    : DEFAULT_THEME_PREF;
}

export function resolveTheme(
  pref: ThemePref,
  systemPrefersDark: boolean,
): EffectiveTheme {
  if (pref === "system") return systemPrefersDark ? "dark" : "light";
  return pref;
}

export function systemPrefersDark(): boolean {
  try {
    return !window.matchMedia("(prefers-color-scheme: light)").matches;
  } catch {
    return true;
  }
}

export function readThemePref(): ThemePref {
  try {
    return parseThemePref(window.localStorage.getItem(THEME_STORAGE_KEY));
  } catch {
    return DEFAULT_THEME_PREF;
  }
}

export function persistThemePref(pref: ThemePref): void {
  try {
    window.localStorage.setItem(THEME_STORAGE_KEY, pref);
  } catch {
    // Storage unavailable (privacy mode): the choice lasts this session.
  }
}

const THEME_COLORS: Record<EffectiveTheme, string> = {
  dark: "#0b0b0e",
  light: "#f3f3f5",
};

/** Apply the effective theme for a pref; returns what was applied. */
export function applyTheme(pref: ThemePref): EffectiveTheme {
  const effective = resolveTheme(pref, systemPrefersDark());
  document.documentElement.dataset.theme = effective;
  document.documentElement.style.colorScheme = effective;
  // Browser chrome (mobile URL bar etc.) follows the effective
  // theme, not just the OS one the meta media queries describe.
  document
    .querySelectorAll('meta[name="theme-color"]')
    .forEach((meta) => meta.setAttribute("content", THEME_COLORS[effective]));
  return effective;
}
