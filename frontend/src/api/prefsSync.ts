import { api } from "./client";
import {
  THEME_STORAGE_KEY,
  parseThemePref,
  type ThemePref,
} from "../lib/theme";

/**
 * Browser-independent user preferences: player/UI prefs used to
 * live only in localStorage (lost on browser change/site-data
 * clear). They now sync to the server store (/api/user-prefs);
 * localStorage remains the synchronous cache every existing
 * reader already uses. Hydration (App) migrates whichever side
 * has values; persist sites schedule a debounced upload.
 */
export interface UserPrefsBlob {
  volume?: number;
  speed?: number;
  subtitleSize?: string;
  audioLangPrefs?: string[];
  subtitleLangPrefs?: string[];
  subtitlePref?: string | null;
  sidebarCollapsed?: boolean;
  autoplayNext?: boolean;
  dismissedUpdate?: string;
  theme?: ThemePref;
}

const LS_KEYS = {
  volume: "circleflix-player-volume",
  speed: "circleflix-player-speed",
  subtitleSize: "circleflix-player-subtitle-size",
  audioLangPrefs: "circleflix-player-audio-lang-prefs",
  subtitleLangPrefs: "circleflix-player-subtitle-lang-prefs",
  subtitlePref: "circleflix-player-subtitle-pref",
  sidebarCollapsed: "circleflix-sidebar-collapsed",
  autoplayNext: "circleflix-player-autoplay-next",
  theme: THEME_STORAGE_KEY,
} as const;

const DISMISSED_UPDATE_PREFIX = "circleflix-dismissed-update=";

function parseNumber(raw: string | null): number | undefined {
  if (raw == null) return undefined;
  const value = Number(raw);
  return Number.isFinite(value) ? value : undefined;
}

function parseStringList(raw: string | null): string[] | undefined {
  if (raw == null) return undefined;
  try {
    const parsed: unknown = JSON.parse(raw);
    return Array.isArray(parsed)
      ? parsed.filter((v): v is string => typeof v === "string")
      : undefined;
  } catch {
    return undefined;
  }
}

/** Snapshot every known preference currently in localStorage. */
export function readLocalUserPrefs(): UserPrefsBlob {
  const blob: UserPrefsBlob = {};
  const volume = parseNumber(localStorage.getItem(LS_KEYS.volume));
  if (volume !== undefined) blob.volume = volume;
  const speed = parseNumber(localStorage.getItem(LS_KEYS.speed));
  if (speed !== undefined) blob.speed = speed;
  const subtitleSize = localStorage.getItem(LS_KEYS.subtitleSize);
  if (subtitleSize != null) blob.subtitleSize = subtitleSize;
  const audioLangPrefs = parseStringList(
    localStorage.getItem(LS_KEYS.audioLangPrefs),
  );
  if (audioLangPrefs !== undefined) blob.audioLangPrefs = audioLangPrefs;
  const subtitleLangPrefs = parseStringList(
    localStorage.getItem(LS_KEYS.subtitleLangPrefs),
  );
  if (subtitleLangPrefs !== undefined)
    blob.subtitleLangPrefs = subtitleLangPrefs;
  const subtitlePref = localStorage.getItem(LS_KEYS.subtitlePref);
  if (subtitlePref != null) blob.subtitlePref = subtitlePref;
  if (localStorage.getItem(LS_KEYS.sidebarCollapsed) != null) {
    blob.sidebarCollapsed =
      localStorage.getItem(LS_KEYS.sidebarCollapsed) === "1";
  }
  if (localStorage.getItem(LS_KEYS.autoplayNext) != null) {
    blob.autoplayNext = localStorage.getItem(LS_KEYS.autoplayNext) === "1";
  }
  const theme = localStorage.getItem(LS_KEYS.theme);
  if (theme != null) blob.theme = parseThemePref(theme);
  for (let i = 0; i < localStorage.length; i++) {
    const key = localStorage.key(i);
    if (
      key?.startsWith(DISMISSED_UPDATE_PREFIX) &&
      localStorage.getItem(key) === "1"
    ) {
      blob.dismissedUpdate = key.slice(DISMISSED_UPDATE_PREFIX.length);
      break;
    }
  }
  return blob;
}

/** Write a server blob into localStorage (only fields present). */
export function applyUserPrefs(blob: UserPrefsBlob): void {
  if (blob.volume !== undefined)
    localStorage.setItem(LS_KEYS.volume, String(blob.volume));
  if (blob.speed !== undefined)
    localStorage.setItem(LS_KEYS.speed, String(blob.speed));
  if (blob.subtitleSize !== undefined)
    localStorage.setItem(LS_KEYS.subtitleSize, blob.subtitleSize);
  if (blob.audioLangPrefs !== undefined)
    localStorage.setItem(
      LS_KEYS.audioLangPrefs,
      JSON.stringify(blob.audioLangPrefs),
    );
  if (blob.subtitleLangPrefs !== undefined)
    localStorage.setItem(
      LS_KEYS.subtitleLangPrefs,
      JSON.stringify(blob.subtitleLangPrefs),
    );
  if (blob.subtitlePref !== undefined) {
    if (blob.subtitlePref === null) {
      localStorage.removeItem(LS_KEYS.subtitlePref);
    } else {
      localStorage.setItem(LS_KEYS.subtitlePref, blob.subtitlePref);
    }
  }
  // Only adopt the synced collapse pref once this device has toggled
  // it itself: first run elsewhere always opens the wide sidebar.
  if (
    blob.sidebarCollapsed !== undefined &&
    localStorage.getItem(LS_KEYS.sidebarCollapsed) != null
  )
    localStorage.setItem(
      LS_KEYS.sidebarCollapsed,
      blob.sidebarCollapsed ? "1" : "0",
    );
  // Same first-run rule as the sidebar: never enable another
  // device's autoplay choice here until this device toggles it.
  if (
    blob.autoplayNext !== undefined &&
    localStorage.getItem(LS_KEYS.autoplayNext) != null
  )
    localStorage.setItem(
      LS_KEYS.autoplayNext,
      blob.autoplayNext ? "1" : "0",
    );
  if (blob.theme !== undefined) {
    localStorage.setItem(LS_KEYS.theme, parseThemePref(blob.theme));
  }
  if (blob.dismissedUpdate !== undefined) {
    for (let i = localStorage.length - 1; i >= 0; i--) {
      const key = localStorage.key(i);
      if (key?.startsWith(DISMISSED_UPDATE_PREFIX)) localStorage.removeItem(key);
    }
    localStorage.setItem(
      `${DISMISSED_UPDATE_PREFIX}${blob.dismissedUpdate}`,
      "1",
    );
  }
}

export async function fetchUserPrefs(): Promise<UserPrefsBlob> {
  const data = await api<{ prefs: UserPrefsBlob }>("/api/user-prefs");
  return data.prefs ?? {};
}

export async function putUserPrefs(blob: UserPrefsBlob): Promise<void> {
  await api<{ prefs: UserPrefsBlob }>("/api/user-prefs", {
    method: "PUT",
    body: JSON.stringify({ prefs: blob }),
  });
}

/**
 * One-time startup hydration (called from main.tsx before first
 * render): server values win per field; local-only fields are
 * uploaded so a pre-existing localStorage setup migrates. Never
 * throws — on any failure the local cache / defaults apply.
 */
export async function hydrateUserPrefs(): Promise<void> {
  if (typeof fetch === "undefined") return;
  try {
    const server = await Promise.race([
      fetchUserPrefs(),
      new Promise<never>((_, reject) =>
        setTimeout(() => reject(new Error("user-prefs timeout")), 3000),
      ),
    ]);
    const local = readLocalUserPrefs();
    const merged: UserPrefsBlob = { ...local, ...server };
    applyUserPrefs(merged);
    const serverKeys = Object.keys(server).length;
    const mergedKeys = Object.keys(merged).length;
    if (mergedKeys > serverKeys) {
      await putUserPrefs(merged);
    }
  } catch {
    // Server unreachable/slow: keep local cache as-is this session.
  }
}

let syncTimer: ReturnType<typeof setTimeout> | null = null;

/** Debounced upload of the current localStorage prefs snapshot. */
let pagehideRegistered = false;

function flushUserPrefsSync(): void {
  if (syncTimer == null) return;
  clearTimeout(syncTimer);
  syncTimer = null;
  void putUserPrefs(readLocalUserPrefs()).catch(() => {
    // Server unreachable: local cache still applies this session.
  });
}

export function scheduleUserPrefsSync(): void {
  if (typeof fetch === "undefined") return;
  if (!pagehideRegistered) {
    pagehideRegistered = true;
    // A toggle followed quickly by tab close must still reach the
    // server: flush the pending debounced write on pagehide.
    window.addEventListener("pagehide", flushUserPrefsSync);
  }
  if (syncTimer != null) clearTimeout(syncTimer);
  syncTimer = setTimeout(flushUserPrefsSync, 400);
}
