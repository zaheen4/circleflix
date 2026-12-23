import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useState,
  type ReactNode,
} from "react";

import { scheduleUserPrefsSync } from "../api/prefsSync";
import {
  applyTheme,
  persistThemePref,
  readThemePref,
  resolveTheme,
  systemPrefersDark,
  type EffectiveTheme,
  type ThemePref,
} from "./theme";

export interface ThemeState {
  pref: ThemePref;
  resolved: EffectiveTheme;
  setPref: (pref: ThemePref) => void;
}

/**
 * Theme pref state: reads the localStorage cache synchronously (the
 * pre-paint script in index.html already applied it), reapplies on
 * change, and follows OS dark/light switches live while the pref is
 * "system". Server-synced values hydrate into localStorage via
 * prefsSync and take effect on next load, like the sidebar pref.
 * One provider instance (App) backs every consumer — sidebar
 * toggle and Settings Appearance — so surfaces cannot disagree.
 */
function useThemeState(): ThemeState {
  const [pref, setPrefState] = useState<ThemePref>(() => readThemePref());
  const [resolved, setResolved] = useState<EffectiveTheme>(() =>
    resolveTheme(readThemePref(), systemPrefersDark()),
  );

  useEffect(() => {
    setResolved(applyTheme(pref));
  }, [pref]);

  useEffect(() => {
    if (pref !== "system") return;
    const query = window.matchMedia("(prefers-color-scheme: light)");
    const onChange = () => setResolved(applyTheme("system"));
    query.addEventListener("change", onChange);
    return () => query.removeEventListener("change", onChange);
  }, [pref]);

  const setPref = useCallback((next: ThemePref) => {
    persistThemePref(next);
    scheduleUserPrefsSync();
    setPrefState(next);
  }, []);

  return { pref, resolved, setPref };
}

const ThemeContext = createContext<ThemeState | null>(null);

export function ThemeProvider({ children }: { children: ReactNode }) {
  const state = useThemeState();
  return (
    <ThemeContext.Provider value={state}>{children}</ThemeContext.Provider>
  );
}

export function useThemeContext(): ThemeState {
  const state = useContext(ThemeContext);
  if (!state) {
    throw new Error("useThemeContext requires ThemeProvider");
  }
  return state;
}
