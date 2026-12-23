import { Check, GripVertical, Minus, X } from "lucide-react";
import { Reorder, useDragControls } from "motion/react";
import { useEffect, useRef, useState } from "react";

import { useQueryClient } from "@tanstack/react-query";

import { api, ApiError, type PlayerTestOut } from "../api/client";
import { formatBytes } from "../lib/format";
import {
  settingsQueryKey,
  type PlayerCandidateOut,
  usePickLibraryFolder,
  usePlanLibraryMigration,
  usePlayerDetections,
  useSettings,
  useSetUpdateCheckEnabled,
  useTestPlayer,
  useTmdbKey,
  useUpdateCheck,
  useUpdateCheckNow,
  useUpdateLibrary,
  useUpdatePlayer,
} from "../api/hooks";
import {
  AUDIO_LANGUAGE_CHOICES,
  audioLangLabel,
  persistAudioLangPrefs,
  persistSubtitleLangPrefs,
  storedAudioLangPrefs,
  storedSubtitleLangPrefs,
} from "../pages/playerTimeline";
import { Button } from "./Button";
import { Checkbox } from "./Checkbox";
import { SegmentedControl } from "./SegmentedControl";
import { useThemeContext } from "../lib/useTheme";
import type { ThemePref } from "../lib/theme";
import { DialogShell } from "./dialog";
import { RadixSelect } from "./select";
import { useToast } from "./Toast";
import { useDialogHistoryGuard } from "../lib/useDialogHistoryGuard";

const inputClass =
  "mt-1 h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent-text disabled:opacity-65 ";
const selectClass =
  "h-11 w-full appearance-none rounded-md border border-border bg-surface2 py-2 pl-3 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent-text disabled:opacity-65 ";
const labelClass = "block text-meta font-medium text-muted";

function detailOf(error: Error, fallback: string): string {
  return error instanceof ApiError ? error.detail : error.message || fallback;
}

function relativeCheckedText(iso: string | null | undefined): string {
  if (!iso) return "Never checked";
  const parsed = Date.parse(iso);
  if (Number.isNaN(parsed)) return "Never checked";
  const seconds = Math.max(0, Math.floor((Date.now() - parsed) / 1000));
  if (seconds < 60) return "just now";
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes} min ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours} h ${minutes % 60} min ago`;
  return `${Math.floor(hours / 24)} d ago`;
}

const DETECTED_PLAYER_LABEL: Record<string, string> = {
  vlc: "VLC",
  mpv: "mpv",
  mpc: "MPC",
  potplayer: "PotPlayer",
  smplayer: "SMPlayer",
  wmplayer: "Windows Media Player",
  other: "Other player",
};


export function AppearancePanel() {
  const { pref, setPref } = useThemeContext();
  return (
    <div className="space-y-2">
      <span className="block text-xs font-medium text-muted">Theme</span>
      <SegmentedControl<ThemePref>
        ariaLabel="Theme"
        value={pref}
        onChange={setPref}
        className="grid w-full max-w-72 grid-cols-3 gap-1"
        options={[
          { value: "light", label: "Light" },
          { value: "dark", label: "Dark" },
          { value: "system", label: "System" },
        ]}
      />
      <p className="text-sm text-muted">
        Applies immediately. System follows your computer&apos;s appearance
        setting.
      </p>
    </div>
  );
}

export function PlayerPanel() {
  const settingsQuery = useSettings();
  const detectionsQuery = usePlayerDetections();
  const updatePlayer = useUpdatePlayer();
  const testPlayer = useTestPlayer();
  const [synced, setSynced] = useState(false);
  const [mode, setMode] = useState("auto");
  const [playerPath, setPlayerPath] = useState("");
  const [playerMessage, setPlayerMessage] = useState<string | null>(null);
  const [playerError, setPlayerError] = useState<string | null>(null);
  const [testResult, setTestResult] = useState<PlayerTestOut | null>(null);
  const [showOptions, setShowOptions] = useState(false);

  // Seed the editable fields once from the loaded settings; afterwards the
  // cache merges PATCH responses, so later refetches must not snap the
  // user's in-progress edits back to the pre-restart singleton values.
  useEffect(() => {
    if (settingsQuery.data && !synced) {
      setMode(settingsQuery.data.player_mode);
      setPlayerPath(settingsQuery.data.player_path ?? "");
      setSynced(true);
    }
  }, [settingsQuery.data, synced]);

  const handleSavePlayer = (event: React.FormEvent) => {
    event.preventDefault();
    setPlayerMessage(null);
    setPlayerError(null);
    updatePlayer.mutate(
      { mode, player_path: playerPath.trim() || null },
      {
        onSuccess: () => {
          setPlayerMessage("Player settings saved — restart CircleFlix to apply.");
        },
        onError: (error) => setPlayerError(detailOf(error, "Could not save player settings.")),
      },
    );
  };

  const handleTestPlayer = () => {
    setTestResult(null);
    testPlayer.mutate(
      { mode, player_path: playerPath.trim() || null },
      {
        onSuccess: (result) => setTestResult(result),
        onError: (error) =>
          setTestResult({
            ok: false,
            binary: null,
            version_first_line: null,
            error: detailOf(error, "Could not test the player."),
          }),
      },
    );
  };

  const detected = settingsQuery.data?.detected;
  // Headline comes from the effective detection: a tracked binary names the
  // player actually used (named mode/PATH/probe hits have no default_player).
  // The OS-association default is shown only as a system-default attribution.
  const labelForPlayer = (player: string) =>
    DETECTED_PLAYER_LABEL[player] ?? player;
  const nameFromBinary = (binary: string): string => {
    const base = (binary.split(/[\/]/).filter(Boolean).pop() ?? binary)
      .replace(/\.[a-z0-9]+$/i, "")
      .toLowerCase();
    if (base.includes("vlc")) return labelForPlayer("vlc");
    if (base.includes("mpv")) return labelForPlayer("mpv");
    if (base.includes("potplayer")) return labelForPlayer("potplayer");
    return base;
  };
  let detectedLabel: string;
  if (detected?.tracked && detected.binary) {
    detectedLabel = nameFromBinary(detected.binary);
  } else if (detected?.default_player) {
    detectedLabel = labelForPlayer(detected.default_player);
  } else {
    detectedLabel = "No player detected";
  }
  const playerPathPlaceholder = detected?.binary ?? "Path to player executable";
  // Dirty-only amber (critic S-B1): a clean panel's Save stays a
  // quiet secondary; only unsaved edits earn the accent fill.
  // Tracked modes are only selectable when the live probe found the
  // player (or a custom path is entered, which detection honours
  // first). While detections are loading/errored, nothing is blocked:
  // an unknown probe must not lock the menu. Auto stays untouched, so
  // non-listed players (OS default, custom path) keep working.
  const trackedEnabled = (mode: string): boolean => {
    if (playerPath.trim() !== "") return true;
    const candidate = detectionsQuery.data?.find((c) => c.mode === mode);
    return candidate ? candidate.found : true;
  };
  const playerDirty =
    synced &&
    settingsQuery.data != null &&
    (mode !== settingsQuery.data.player_mode ||
      playerPath.trim() !== (settingsQuery.data.player_path ?? ""));

  const candidateFor = (m: string) =>
    detectionsQuery.data?.find((c) => c.mode === m);
  const playerOptionDesc = (m: string): string => {
    if (detectionsQuery.isLoading) return "Checking…";
    const c = candidateFor(m);
    if (!c?.found) {
      return m === "mpv"
        ? "Not found — usually bundled with the CircleFlix installer."
        : "Not found on this computer.";
    }
    if (m === "mpv" && c.source === "bundled") {
      return "Bundled with CircleFlix. Remembers where you stopped.";
    }
    return "Found. Remembers where you stopped.";
  };
  const autoOptionDesc = detected?.tracked
    ? `Use ${detectedLabel} automatically. CircleFlix remembers where you stopped.`
    : detected?.default_player
      ? `Use your default app (${detectedLabel}).`
      : "Use your default app if one is set.";
  // Hero card: the effective player (what Auto resolves to right
  // now), its consequence, and where it came from. The option list
  // behind Change is the exception path, not the default view.
  const heroName =
    detectedLabel === "No player detected" ? "No player found yet" : detectedLabel;
  const heroConsequence = detected?.tracked
    ? "CircleFlix remembers where you stopped."
    : detected?.default_player
      ? "Plays your videos, but CircleFlix can't remember your place there."
      : "Videos will open in your default app if one is set.";
  const heroChip =
    !detected?.binary && !detected?.default_player
      ? "Not found yet"
      : detected?.source === "bundled"
        ? "Bundled with CircleFlix"
        : detected?.source === "association"
          ? "Your default app"
          : detected?.source === "player_path"
            ? "Custom path"
            : "Found on this computer";

  const playerOptions: {
    value: string;
    label: string;
    desc: string;
    disabled: boolean;
  }[] = [
    { value: "auto", label: "Automatic (recommended)", desc: autoOptionDesc, disabled: false },
    { value: "vlc", label: "VLC", desc: playerOptionDesc("vlc"), disabled: !trackedEnabled("vlc") },
    { value: "mpv", label: "mpv", desc: playerOptionDesc("mpv"), disabled: !trackedEnabled("mpv") },
    { value: "none", label: "None", desc: "Don't open an external player.", disabled: false },
  ];

  return (
          <form onSubmit={handleSavePlayer} className="space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border bg-surface px-4 py-3">
              <div className="min-w-0 space-y-1">
                <p className="text-base font-semibold text-text">{heroName}</p>
                <p className="text-sm text-muted">{heroConsequence}</p>
                <span
                  className={`inline-flex rounded-full border px-2 py-0.5 text-[11px] font-medium ${
                    detected?.tracked
                      ? "border-success text-success"
                      : "border-border text-muted"
                  }`}
                >
                  {heroChip}
                </span>
              </div>
              <Button
                type="button"
                variant="secondary"
                size="sm"
                aria-expanded={showOptions}
                onClick={() => setShowOptions((v) => !v)}
              >
                {showOptions ? "Hide options" : "Change"}
              </Button>
            </div>
            {showOptions ? (
            <fieldset>
              <legend className="sr-only">Player</legend>
              <div
                className="overflow-hidden rounded-lg border border-border"
                role="radiogroup"
                aria-label="Player"
              >
                {playerOptions.map((option, i) => {
                  const selected = mode === option.value;
                  return (
                    <label
                      key={option.value}
                      className={`flex min-h-11 cursor-pointer items-center gap-3 px-3 py-2 transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] ${
                        i > 0 ? "border-t border-border" : ""
                      } ${
                        selected
                          ? "bg-surface2"
                          : "hover:bg-surface2"
                      } ${option.disabled ? "cursor-not-allowed opacity-50" : ""}`}
                    >
                      <input
                        type="radio"
                        name="player-mode"
                        value={option.value}
                        checked={selected}
                        disabled={option.disabled}
                        onChange={() => setMode(option.value)}
                        style={{ accentColor: "var(--color-accent)" }}
                        className="size-4 shrink-0"
                      />
                      <span className="min-w-0 flex-1 text-sm font-medium text-text">
                        {option.label}
                      </span>
                      <span className="max-w-[58%] text-right text-xs leading-snug text-muted">
                        {option.desc}
                      </span>
                    </label>
                  );
                })}
              </div>
            </fieldset>
            ) : null}
            <details>
              <summary className="inline-flex min-h-11 cursor-pointer items-center text-sm font-medium text-accent-text hover:underline focus-visible:outline-2 focus-visible:outline-accent-text">
                Player details
              </summary>
              <div className="mt-3 space-y-4">
                <PlayerDetectionsList inUseBinary={detected?.binary} />
                <div>
                  <label className={labelClass}>
                    Custom player path (advanced)
                    <input
                      type="text"
                      value={playerPath}
                      onChange={(event) => setPlayerPath(event.target.value)}
                      placeholder={playerPathPlaceholder}
                      className={`${inputClass} font-mono`}
                    />
                  </label>
                  {playerPath.trim() !== "" ? (
                    <Button
                      type="button"
                      variant="ghost"
                      size="sm"
                      className="mt-2"
                      onClick={() => setPlayerPath("")}
                    >
                      Clear custom path
                    </Button>
                  ) : null}
                </div>
              </div>
            </details>
            {playerError ? (
              <p role="alert" className="text-sm text-danger">
                {playerError}
              </p>
            ) : null}
            {playerMessage ? <SavedNote message={playerMessage} /> : null}
            {testResult ? (
              testResult.ok ? (
                <p
                  role="status"
                  className="text-sm break-words text-success"
                  title={testResult.version_first_line ?? undefined}
                >
                  {testResult.version_first_line}
                </p>
              ) : (
                <p role="alert" className="text-sm text-danger">
                  {testResult.error}
                </p>
              )
            ) : null}
            <div className="flex flex-wrap gap-3">
              <Button
                type="submit"
                variant={playerDirty || updatePlayer.isPending ? "primary" : "secondary"}
                loading={updatePlayer.isPending}
                disabled={updatePlayer.isPending || !playerDirty}
              >
                {updatePlayer.isPending ? "Saving..." : "Save player"}
              </Button>
              <Button
                type="button"
                variant="secondary"
                loading={testPlayer.isPending}
                disabled={testPlayer.isPending}
                onClick={handleTestPlayer}
              >
                {testPlayer.isPending ? "Checking..." : "Check player"}
              </Button>
            </div>
          </form>
  );
}

/** One shared boxed saved-note for every settings panel whose
 * change only applies after restart (S6): same look, same wording. */
export function SavedNote({ message }: { message: string }) {
  return (
    <p
      role="status"
      className="rounded-md border border-success/60 bg-surface2 px-3 py-2 text-sm text-success"
    >
      {message}
    </p>
  );
}

const DETECTION_SOURCE_LABEL: Record<string, string> = {
  player_path: "custom path",
  path: "in PATH",
  probe: "standard install location",
  bundled: "bundled",
};

/** Live per-mode player probe rows (S5): one row per tracked mode,
 * found/not-found with binary path and how it was found. */
function PlayerDetectionsList({
  inUseBinary,
}: {
  inUseBinary: string | null | undefined;
}) {
  const detections = usePlayerDetections();
  const queryClient = useQueryClient();
  const [redetecting, setRedetecting] = useState(false);
  const [redetectFailed, setRedetectFailed] = useState(false);
  // Re-detect bypasses the server's 60s probe cache (?fresh=1 also
  // refreshes the effective-detection cache there); plain refetches
  // serve the cached probe, which is fine for passive mounts.
  const handleRedetect = async () => {
    setRedetecting(true);
    setRedetectFailed(false);
    try {
      const data = await api<{ candidates: PlayerCandidateOut[] }>(
        "/api/settings/player/detections?fresh=1",
      );
      queryClient.setQueryData<PlayerCandidateOut[]>(
        ["player-detections"],
        data.candidates ?? [],
      );
      void queryClient.invalidateQueries({ queryKey: settingsQueryKey });
    } catch {
      setRedetectFailed(true);
    } finally {
      setRedetecting(false);
    }
  };
  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-3">
        <p className="text-meta font-medium text-muted">Detected players</p>
        <Button
          type="button"
          variant="ghost"
          size="sm"
          loading={detections.isFetching || redetecting}
          disabled={detections.isFetching || redetecting}
          onClick={() => void handleRedetect()}
        >
          Re-detect
        </Button>
      </div>
      {detections.isLoading ? (
        <p className="text-sm text-muted">Checking for players…</p>
      ) : detections.isError || redetectFailed ? (
        <p role="alert" className="text-sm text-danger">
          Couldn’t check for players — press Re-detect to try again.
        </p>
      ) : (
        <ul className="space-y-1.5">
          {(detections.data ?? []).map((candidate) => (
            <li
              key={candidate.mode}
              className="flex min-w-0 items-center gap-2 text-sm"
            >
              {candidate.found ? (
                <Check
                  aria-hidden="true"
                  className="size-4 shrink-0 text-success"
                />
              ) : (
                <Minus
                  aria-hidden="true"
                  className="size-4 shrink-0 text-muted"
                />
              )}
              <span className="shrink-0 font-medium text-text">
                {DETECTED_PLAYER_LABEL[candidate.mode] ?? candidate.mode}
              </span>
              {candidate.found ? (
                <span
                  className="min-w-0 truncate font-mono text-xs text-muted"
                  title={candidate.binary ?? undefined}
                >
                  {candidate.binary}
                  {candidate.source
                    ? ` · ${DETECTION_SOURCE_LABEL[candidate.source] ?? candidate.source}`
                    : ""}
                  {inUseBinary && candidate.binary === inUseBinary
                    ? " · in use"
                    : ""}
                </span>
              ) : (
                <span className="text-meta text-muted">Not found</span>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export function LibraryPanel() {
  const settingsQuery = useSettings();
  const updateLibrary = useUpdateLibrary();
  const pickFolder = usePickLibraryFolder();
  const [synced, setSynced] = useState(false);
  const [libraryPath, setLibraryPath] = useState("");
  const [moveChoice, setMoveChoice] = useState<"keep" | "move">("keep");
  const planMigration = usePlanLibraryMigration();
  const [libraryMessage, setLibraryMessage] = useState<string | null>(null);
  const [libraryError, setLibraryError] = useState<string | null>(null);

  useEffect(() => {
    if (settingsQuery.data && !synced) {
      setLibraryPath(settingsQuery.data.library_path);
      setSynced(true);
    }
  }, [settingsQuery.data, synced]);

  const handlePickFolder = () => {
    setLibraryMessage(null);
    setLibraryError(null);
    pickFolder.mutate({ start: libraryPath.trim() || undefined }, {
      onSuccess: (result) => {
        if (result.cancelled || !result.path) return;
        setLibraryPath(result.path);
      },
      onError: (error) =>
        setLibraryError(detailOf(error, "Could not open the folder picker — enter the path manually.")),
    });
  };

  const handleSaveLibrary = (event: React.FormEvent) => {
    event.preventDefault();
    setLibraryMessage(null);
    setLibraryError(null);
    const oldPath = settingsQuery.data?.library_path ?? "";
    const newPath = libraryPath.trim();
    const scheduleMove = moveChoice === "move" && newPath !== "" && newPath !== oldPath;
    updateLibrary.mutate(
      { path: newPath },
      {
        onSuccess: () => {
          if (!scheduleMove) {
            setLibraryMessage(
              "Library path saved — restart CircleFlix to apply the new location.",
            );
            return;
          }
          planMigration.mutate(
            { fromPath: oldPath, toPath: newPath },
            {
              onSuccess: () => {
                setLibraryMessage(
                  "Library path saved — restart CircleFlix to apply the new location. Existing files will move after the restart; progress appears on the Downloads page.",
                );
                setMoveChoice("keep");
              },
              onError: (error) =>
                setLibraryError(
                  detailOf(error, "Could not schedule the file move."),
                ),
            },
          );
        },
        onError: (error) => setLibraryError(detailOf(error, "Could not save the library path.")),
      },
    );
  };

  const libraryDirty =
    synced &&
    settingsQuery.data != null &&
    libraryPath.trim() !== settingsQuery.data.library_path;
  const libraryInfo = settingsQuery.data?.library_info;
  const freeBytes = libraryInfo?.free_bytes ?? libraryInfo?.free_space_bytes ?? null;
  const writableValue = libraryInfo?.writable ?? libraryInfo?.is_writable;
  const libraryStatusText = libraryInfo
    ? [
        libraryInfo.exists === undefined
          ? "—"
          : libraryInfo.exists
            ? "Exists"
            : "Not created",
        freeBytes != null ? `${formatBytes(freeBytes)} free` : "—",
        writableValue === undefined
          ? "—"
          : writableValue
            ? "Writable"
            : "Not writable",
      ].join(" · ")
    : "—";

  const currentPath = settingsQuery.data?.library_path ?? "";
  const currentFolderName =
    currentPath.split(/[\\/]/).filter(Boolean).pop() ?? currentPath;
  const pendingFolderName =
    libraryPath.trim().split(/[\\/]/).filter(Boolean).pop() ?? libraryPath.trim();
  const statusSentence = !libraryInfo
    ? "—"
    : libraryInfo.exists
      ? libraryInfo.is_dir
        ? writableValue
          ? `Folder found${freeBytes != null ? ` · ${formatBytes(freeBytes)} free` : ""} · CircleFlix can save here.`
          : "CircleFlix can't save here — choose another folder."
        : "That path is a file, not a folder."
      : "This folder doesn't exist yet — CircleFlix will create it when you save.";

  return (
          <form
            onSubmit={handleSaveLibrary}
            className="space-y-4"
          >
            <div className="space-y-1.5 rounded-md border border-border bg-surface2 px-3 py-2.5">
              <p className="text-sm font-medium break-all text-text">
                {currentFolderName}
              </p>
              <p className="font-mono text-xs break-all text-muted">
                {currentPath || "—"}
              </p>
              <p className="text-xs text-muted">{statusSentence}</p>
            </div>
            {libraryError ? (
              <p role="alert" className="text-sm text-danger">
                {libraryError}
              </p>
            ) : null}
            {libraryMessage ? <SavedNote message={libraryMessage} /> : null}
            <div className="flex flex-wrap gap-3">
              <Button
                type="button"
                variant="secondary"
                loading={pickFolder.isPending}
                disabled={pickFolder.isPending || updateLibrary.isPending}
                onClick={handlePickFolder}
              >
                {pickFolder.isPending ? "Choosing..." : "Choose folder…"}
              </Button>
            </div>
            {libraryDirty ? (
              <div className="space-y-3 rounded-md border border-accent-text px-3 py-3">
                <p className="text-sm text-text">
                  Save downloads to{" "}
                  <span className="font-medium">{pendingFolderName}</span>?
                </p>
                <p className="font-mono text-xs break-all text-muted">
                  {libraryPath.trim()}
                </p>
                <fieldset>
                  <legend className="sr-only">Existing downloaded files</legend>
                  <div className="space-y-2" role="radiogroup" aria-label="Existing downloaded files">
                    {(
                      [
                        {
                          value: "keep",
                          label: "Keep existing files where they are",
                          desc: "New downloads go to the new folder. Existing files stay put.",
                        },
                        {
                          value: "move",
                          label: "Move existing downloads too",
                          desc: "Files move in the background after restart. Progress appears on the Downloads page.",
                        },
                      ] as const
                    ).map((option) => (
                      <label
                        key={option.value}
                        className={`flex min-h-11 cursor-pointer items-start gap-3 rounded-md border px-3 py-2.5 transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] ${
                          moveChoice === option.value
                            ? "border-accent-text bg-surface2"
                            : "border-border hover:bg-surface2"
                        }`}
                      >
                        <input
                          type="radio"
                          name="move-existing-files"
                          value={option.value}
                          checked={moveChoice === option.value}
                          onChange={() => setMoveChoice(option.value)}
                          style={{ accentColor: "var(--color-accent)" }}
                          className="mt-0.5 size-4 shrink-0"
                        />
                        <span className="min-w-0">
                          <span className="block text-sm font-medium text-text">
                            {option.label}
                          </span>
                          <span className="block text-xs text-muted">
                            {option.desc}
                          </span>
                        </span>
                      </label>
                    ))}
                  </div>
                </fieldset>
                <div className="flex flex-wrap gap-3">
                  <Button
                    type="submit"
                    variant="primary"
                    loading={updateLibrary.isPending || planMigration.isPending}
                    disabled={updateLibrary.isPending || planMigration.isPending}
                  >
                    {updateLibrary.isPending || planMigration.isPending
                      ? "Saving..."
                      : "Save folder"}
                  </Button>
                  <Button
                    type="button"
                    variant="secondary"
                    disabled={updateLibrary.isPending || planMigration.isPending}
                    onClick={() => {
                      setLibraryPath(currentPath);
                      setMoveChoice("keep");
                    }}
                  >
                    Cancel
                  </Button>
                </div>
              </div>
            ) : null}
            <details>
              <summary className="inline-flex min-h-11 cursor-pointer items-center text-sm font-medium text-accent-text hover:underline focus-visible:outline-2 focus-visible:outline-accent-text">
                Advanced: type path manually
              </summary>
              <label className={`${labelClass} mt-2`}>
                Library path
                <input
                  type="text"
                  value={libraryPath}
                  onChange={(event) => setLibraryPath(event.target.value)}
                  className={`${inputClass} font-mono`}
                />
              </label>
            </details>
          </form>
  );
}

export function TmdbPanel() {
  const settingsQuery = useSettings();
  const updateTmdb = useTmdbKey();
  const [confirmClear, setConfirmClear] = useState(false);
  useDialogHistoryGuard(confirmClear, () => setConfirmClear(false), {
    disabled: updateTmdb.isPending,
  });
  const [tmdbKey, setTmdbKey] = useState("");
  const [tmdbMessage, setTmdbMessage] = useState<string | null>(null);
  const [tmdbError, setTmdbError] = useState<string | null>(null);

  const handleSaveTmdb = (clear: boolean) => {
    setTmdbMessage(null);
    setTmdbError(null);
    updateTmdb.mutate(
      { api_key: clear ? "" : tmdbKey.trim() },
      {
        onSuccess: (result) => {
          setConfirmClear(false);
          setTmdbKey("");
          setTmdbMessage(
            result.configured
              ? "TMDB key saved — restart CircleFlix to apply."
              : "TMDB key cleared.",
          );
        },
        onError: (error) => {
          setConfirmClear(false);
          setTmdbError(detailOf(error, "Could not save the TMDB key."));
        },
      },
    );
  };

  return (
          <form
            onSubmit={(event) => {
              event.preventDefault();
              handleSaveTmdb(false);
            }}
            className="space-y-4"
          >
            <div className="flex flex-wrap items-center gap-2">
              <p className="text-sm text-text">TMDB</p>
              <span
                className={`rounded-full border px-2.5 py-1 text-xs font-medium ${
                  settingsQuery.data?.tmdb_configured
                    ? "border-success text-success"
                    : "border-border text-muted"
                }`}
              >
                {settingsQuery.data?.tmdb_configured ? "Key saved" : "No key saved"}
              </span>
            </div>
            <label className={labelClass}>
              TMDB API key (leave blank to keep the saved key)
              <input
                type="password"
                value={tmdbKey}
                onChange={(event) => setTmdbKey(event.target.value)}
                autoComplete="new-password"
                className={inputClass}
              />
            </label>
            {tmdbError ? (
              <p role="alert" className="text-sm text-danger">
                {tmdbError}
              </p>
            ) : null}
            {tmdbMessage ? <SavedNote message={tmdbMessage} /> : null}
            <div className="flex flex-wrap gap-3">
              <Button
                type="submit"
                variant={tmdbKey.trim() !== "" || updateTmdb.isPending ? "primary" : "secondary"}
                loading={updateTmdb.isPending}
                disabled={updateTmdb.isPending || tmdbKey.trim() === ""}
              >
                {updateTmdb.isPending ? "Saving..." : "Save TMDB key"}
              </Button>
              <Button
                type="button"
                variant="ghost"
                loading={updateTmdb.isPending}
                disabled={updateTmdb.isPending || !settingsQuery.data?.tmdb_configured}
                onClick={() => setConfirmClear(true)}
              >
                Clear
              </Button>
            </div>
            <DialogShell
              open={confirmClear}
              onClose={() => setConfirmClear(false)}
              pending={updateTmdb.isPending}
              title="Remove saved TMDB key?"
              description="Metadata fetching and matching will stop until a new key is saved."
            >
              <div className="flex flex-wrap justify-end gap-2">
                <Button
                  variant="secondary"
                  disabled={updateTmdb.isPending}
                  onClick={() => setConfirmClear(false)}
                >
                  Keep key
                </Button>
                <Button
                  variant="danger"
                  loading={updateTmdb.isPending}
                  onClick={() => handleSaveTmdb(true)}
                >
                  {updateTmdb.isPending ? "Removing..." : "Remove key"}
                </Button>
              </div>
            </DialogShell>
          </form>
  );
}

export function UpdatePanel() {
  const updateQuery = useUpdateCheck();
  const checkNow = useUpdateCheckNow();
  const setUpdateEnabled = useSetUpdateCheckEnabled();
  const toast = useToast();
  const [checkError, setCheckError] = useState<string | null>(null);

  const handleToggleUpdateCheck = () => {
    const next = !(updateQuery.data?.enabled ?? false);
    setCheckError(null);
    setUpdateEnabled.mutate(
      { enabled: next },
      {
        onError: (error) => setCheckError(detailOf(error, "Could not update the update-check setting.")),
      },
    );
  };

  const handleCheckNow = () => {
    setCheckError(null);
    checkNow.mutate(undefined, {
      onSuccess: (result) => {
        if (result.error) {
          setCheckError(result.error);
        } else if (result.update_available) {
          toast.success(`Update available: ${result.latest_version}`);
        } else {
          toast.success(`You're up to date (${result.current_version})`);
        }
      },
      onError: (error) => setCheckError(detailOf(error, "Could not check for updates.")),
    });
  };

  const updateEnabled = updateQuery.data?.enabled ?? false;

  return (
          <div className="space-y-4">
            <div className="flex items-center gap-3">
              <Button
                variant="ghost"
                size="sm"
                role="switch"
                aria-checked={updateEnabled}
                aria-label="Weekly update check"
                disabled={
                  updateQuery.isPending || updateQuery.isError || setUpdateEnabled.isPending
                }
                onClick={handleToggleUpdateCheck}
                className="min-h-11 min-w-11 shrink-0 px-2"
              >
                <span
                  aria-hidden="true"
                  className={`inline-flex h-6 w-11 items-center rounded-full border px-0.5 transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] motion-reduce:transition-none ${
                    updateEnabled ? "border-accent-text bg-accent" : "border-text/40 bg-surface2"
                  }`}
                >
                  <span
                    className={`size-5 rounded-full transition-transform duration-[var(--dur-enter)] ease-[var(--ease-expo-out)] motion-reduce:transition-none ${
                      updateEnabled ? "translate-x-5 bg-on-accent" : "translate-x-0 bg-text/60"
                    }`}
                  />
                </span>
              </Button>
              <div className="min-w-0">
                <p className="text-sm text-text">Weekly update check</p>
                <p className="text-meta text-muted">
                  Checks for a new release at startup, at most once a week.
                </p>
              </div>
            </div>
            {updateQuery.isError ? (
              <p className="text-sm text-danger">
                {detailOf(updateQuery.error, "Could not load update-check status.")}
              </p>
            ) : null}
            {checkError ? (
              <p role="alert" className="text-sm text-danger">
                {checkError}
              </p>
            ) : null}
            {updateQuery.data?.update_available && updateQuery.data.latest_version ? (
              <p className="text-sm text-accent-text">
                Version {updateQuery.data.latest_version} is available.
              </p>
            ) : null}
            <div className="flex flex-wrap items-center gap-3">
              <Button
                type="button"
                variant="secondary"
                loading={checkNow.isPending}
                disabled={checkNow.isPending}
                onClick={handleCheckNow}
              >
                {checkNow.isPending ? "Checking..." : "Check now"}
              </Button>
              <div className="min-w-0 text-meta text-muted">
                <p>
                  {updateQuery.isPending
                    ? "Loading update status..."
                    : `Last checked: ${relativeCheckedText(updateQuery.data?.checked_at)}`}
                </p>
                {updateQuery.data?.latest_version ? (
                  <p>
                    Latest {updateQuery.data.latest_version} (current{" "}
                    {updateQuery.data.current_version})
                  </p>
                ) : null}
              </div>
            </div>
          </div>
  );
}

/**
 * One preference row: grip-button drag (Motion Reorder, pointer
 * captured on the grip only so page scroll is never hijacked),
 * arrow-key reorder on the focused grip, and remove. Shared by
 * the audio and subtitle language preference lists.
 */
function PreferenceRow({
  code,
  label,
  index,
  onRemove,
  onMoveByKey,
}: {
  code: string;
  label: string;
  index: number;
  onRemove: () => void;
  onMoveByKey: (code: string, direction: -1 | 1) => void;
}) {
  const controls = useDragControls();
  const [dragging, setDragging] = useState(false);
  return (
    <Reorder.Item
      value={code}
      dragListener={false}
      dragControls={controls}
      onDragStart={() => setDragging(true)}
      onDragEnd={() => setDragging(false)}
      whileDrag={{ scale: 1.01 }}
      className={`flex items-center gap-1 rounded-md border border-border bg-surface2 py-1 pr-3 pl-1 ${
        dragging ? "relative z-10 shadow-lg ring-2 ring-accent" : ""
      }`}
    >
      <button
        type="button"
        aria-label={`Reorder ${label}: drag, or use arrow keys`}
        title="Drag or use arrow keys to reorder"
        onPointerDown={(event) => {
          event.preventDefault();
          void controls.start(event);
        }}
        onKeyDown={(event) => {
          if (event.key === "ArrowUp") {
            event.preventDefault();
            event.stopPropagation();
            onMoveByKey(code, -1);
          } else if (event.key === "ArrowDown") {
            event.preventDefault();
            event.stopPropagation();
            onMoveByKey(code, 1);
          }
        }}
        className="-ml-1 flex min-h-11 min-w-11 shrink-0 cursor-grab touch-none items-center justify-center rounded-md text-muted transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text active:cursor-grabbing"
      >
        <GripVertical aria-hidden="true" className="size-5 shrink-0" />
      </button>
      <span
        aria-hidden="true"
        className="w-6 shrink-0 text-center text-xs font-semibold text-muted tabular-nums"
      >
        {index + 1}
      </span>
      <span className="min-w-0 flex-1 truncate text-sm text-text">
        {label}
      </span>
      <Button
        variant="ghost"
        size="sm"
        className="min-h-11 min-w-11 shrink-0 px-2"
        icon={<X aria-hidden="true" className="size-4 shrink-0" />}
        aria-label={`Remove ${label} from preferences`}
        onClick={onRemove}
      >
        <span className="sr-only">Remove</span>
      </Button>
    </Reorder.Item>
  );
}

/**
 * Ordered preference list with grip drag-to-reorder (Motion
 * Reorder) plus arrow-key moves on the grip. Controlled: every
 * reorder/remove calls onChange with the next code list.
 */
function LanguagePreferenceList({
  prefs,
  labelFor,
  onChange,
}: {
  prefs: string[];
  labelFor: (code: string) => string;
  onChange: (next: string[]) => void;
}) {
  // Latest-value ref: batched same-tick removals/moves must compute
  // from the newest list, not the render-scoped snapshot.
  const prefsRef = useRef(prefs);
  prefsRef.current = prefs;
  const toast = useToast();
  const moveByKey = (code: string, direction: -1 | 1) => {
    const current = prefsRef.current;
    const index = current.indexOf(code);
    const target = index + direction;
    if (index < 0 || target < 0 || target >= current.length) return;
    const next = [...current];
    [next[index], next[target]] = [next[target], next[index]];
    prefsRef.current = next;
    onChange(next);
  };
  return (
    <Reorder.Group
      axis="y"
      values={prefs}
      onReorder={onChange}
      className="space-y-2"
    >
      {prefs.map((code, i) => (
        <PreferenceRow
          key={code}
          code={code}
          label={labelFor(code)}
          index={i}
          onRemove={() => {
            const removedIndex = prefsRef.current.indexOf(code);
            const next = prefsRef.current.filter((c) => c !== code);
            prefsRef.current = next;
            onChange(next);
            toast.info(`${labelFor(code)} removed`, {
              label: "Undo",
              onClick: () => {
                const current = [...prefsRef.current];
                if (current.includes(code)) return;
                const at = Math.min(
                  removedIndex < 0 ? current.length : removedIndex,
                  current.length,
                );
                current.splice(at, 0, code);
                prefsRef.current = current;
                onChange(current);
              },
            });
          }}
          onMoveByKey={moveByKey}
        />
      ))}
    </Reorder.Group>
  );
}

/**
 * Ordered audio-language preference list (localStorage-cached,
 * synced to the server user-prefs store): playback tries entries in order, where
 * "auto" resolves to each file's own default track at that
 * position. Takes effect from the next playback start.
 */
export function AudioLanguagePanel() {
  const [prefs, setPrefs] = useState<string[]>(() => storedAudioLangPrefs());
  const [adding, setAdding] = useState("");
  const [addToTop, setAddToTop] = useState(false);

  const update = (next: string[]) => {
    setPrefs(next);
    persistAudioLangPrefs(next);
  };
  const addOptions = [
    ...(prefs.includes("auto")
      ? []
      : [{ code: "auto", label: "File default" }]),
    ...AUDIO_LANGUAGE_CHOICES.filter((c) => !prefs.includes(c.code)),
  ];
  // No silent preselection (L4): Add stays disabled until an
  // explicit pick; a stale pick (already in the list) clears.
  const effectiveAdding = addOptions.some((o) => o.code === adding)
    ? adding
    : "";

  // Add the language the dropdown actually shows (effectiveAdding):
  // the raw `adding` state goes stale once its value is already in
  // the list, which silently ate Add clicks until re-selection.
  const add = () => {
    if (!effectiveAdding || prefs.includes(effectiveAdding)) return;
    update(addToTop ? [effectiveAdding, ...prefs] : [...prefs, effectiveAdding]);
    setAdding("");
  };

  return (
    <div className="space-y-4">
      <p className="text-meta text-text/80">
        Languages are tried in this order when playback starts.
      </p>
      {prefs.length === 0 ? (
        <p className="text-sm text-muted">
          No preferences — each file&apos;s own default track is used.
        </p>
      ) : (
        <LanguagePreferenceList
          prefs={prefs}
          labelFor={audioLangLabel}
          onChange={update}
        />
      )}
      {addOptions.length > 0 ? (
        <div className="flex flex-wrap items-end gap-2">
          <label className={`${labelClass} min-w-44 flex-1 sm:max-w-xs`}>
            Add language
            <RadixSelect
              className={selectClass}
              value={effectiveAdding}
              onValueChange={setAdding}
              ariaLabel="Language to add"
              placeholder="Choose language…"
              options={addOptions.map((option) => ({
                value: option.code,
                label: option.label,
              }))}
            />
          </label>
          <Button
            variant="secondary"
            onClick={add}
            disabled={!effectiveAdding}
          >
            Add
          </Button>
          <label className="flex min-h-11 items-center gap-2 text-sm text-text">
            <Checkbox
              checked={addToTop}
              onCheckedChange={setAddToTop}
              ariaLabel="Add new language to the top"
            />
            Add to top
          </label>
        </div>
      ) : null}
    </div>
  );
}

/**
 * Ordered subtitle-language preference list (browser-local):
 * playback tries entries in order after any subtitle picked in
 * the player itself, where "auto" resolves to each file's own
 * default subtitle at that position. If nothing matches,
 * subtitles stay off for that playback. Empty list = file
 * default behavior. Takes effect from the next playback start.
 */
export function SubtitleLanguagePanel() {
  const [prefs, setPrefs] = useState<string[]>(() =>
    storedSubtitleLangPrefs(),
  );
  const [adding, setAdding] = useState("");
  const [addToTop, setAddToTop] = useState(false);

  const update = (next: string[]) => {
    setPrefs(next);
    persistSubtitleLangPrefs(next);
  };
  const addOptions = [
    ...(prefs.includes("auto")
      ? []
      : [{ code: "auto", label: "File default" }]),
    ...AUDIO_LANGUAGE_CHOICES.filter((c) => !prefs.includes(c.code)),
  ];
  // No silent preselection (L4): Add stays disabled until an
  // explicit pick; a stale pick (already in the list) clears.
  const effectiveAdding = addOptions.some((o) => o.code === adding)
    ? adding
    : "";

  // Add the language the dropdown actually shows (effectiveAdding):
  // the raw `adding` state goes stale once its value is already in
  // the list, which silently ate Add clicks until re-selection.
  const add = () => {
    if (!effectiveAdding || prefs.includes(effectiveAdding)) return;
    update(addToTop ? [effectiveAdding, ...prefs] : [...prefs, effectiveAdding]);
    setAdding("");
  };

  return (
    <div className="space-y-4">
      <p className="text-meta text-text/80">
        Languages are tried in this order when playback starts — the
        first match is used, and if none match, subtitles stay off.
      </p>
      {prefs.length === 0 ? (
        <p className="text-sm text-muted">
          No preferences — each file&apos;s own default subtitle is
          used.
        </p>
      ) : (
        <LanguagePreferenceList
          prefs={prefs}
          labelFor={audioLangLabel}
          onChange={update}
        />
      )}
      {addOptions.length > 0 ? (
        <div className="flex flex-wrap items-end gap-2">
          <label className={`${labelClass} min-w-44 flex-1 sm:max-w-xs`}>
            Add language
            <RadixSelect
              className={selectClass}
              value={effectiveAdding}
              onValueChange={setAdding}
              ariaLabel="Subtitle language to add"
              placeholder="Choose language…"
              options={addOptions.map((option) => ({
                value: option.code,
                label: option.label,
              }))}
            />
          </label>
          <Button
            variant="secondary"
            onClick={add}
            disabled={!effectiveAdding}
          >
            Add
          </Button>
          <label className="flex min-h-11 items-center gap-2 text-sm text-text">
            <Checkbox
              checked={addToTop}
              onCheckedChange={setAddToTop}
              ariaLabel="Add new language to the top"
            />
            Add to top
          </label>
        </div>
      ) : null}
    </div>
  );
}
