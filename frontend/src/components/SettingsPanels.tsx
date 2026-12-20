import { GripVertical, X } from "lucide-react";
import { Reorder, useDragControls } from "motion/react";
import { useEffect, useRef, useState } from "react";

import { ApiError, type PlayerTestOut } from "../api/client";
import { formatBytes } from "../lib/format";
import {
  usePickLibraryFolder,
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
import { RadixSelect } from "./select";
import { useToast } from "./Toast";

const inputClass =
  "mt-1 h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50 sm:h-10";
const selectClass =
  "h-11 w-full appearance-none rounded-md border border-border bg-surface2 py-2 pl-3 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50 sm:h-10";
const labelClass = "block text-xs font-medium text-muted";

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


export function PlayerPanel() {
  const settingsQuery = useSettings();
  const updatePlayer = useUpdatePlayer();
  const testPlayer = useTestPlayer();
  const [synced, setSynced] = useState(false);
  const [mode, setMode] = useState("auto");
  const [playerPath, setPlayerPath] = useState("");
  const [playerMessage, setPlayerMessage] = useState<string | null>(null);
  const [playerError, setPlayerError] = useState<string | null>(null);
  const [testResult, setTestResult] = useState<PlayerTestOut | null>(null);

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
    if (base.includes("mpc")) return labelForPlayer("mpc");
    if (base.includes("mpv")) return labelForPlayer("mpv");
    if (base.includes("potplayer")) return labelForPlayer("potplayer");
    return base;
  };
  let detectedLabel: string;
  let headlineFromDefault = false;
  if (detected?.tracked && detected.binary) {
    detectedLabel = nameFromBinary(detected.binary);
  } else if (detected?.default_player) {
    detectedLabel = labelForPlayer(detected.default_player);
    headlineFromDefault = true;
  } else {
    detectedLabel = "No player detected";
  }
  const systemDefaultLabel =
    detected?.default_player && !headlineFromDefault
      ? labelForPlayer(detected.default_player)
      : null;
  const shownSystemDefault =
    systemDefaultLabel && systemDefaultLabel !== detectedLabel
      ? systemDefaultLabel
      : null;
  const playerPathPlaceholder = detected?.binary ?? "Path to player executable";
  // Dirty-only amber (critic S-B1): a clean panel's Save stays a
  // quiet secondary; only unsaved edits earn the accent fill.
  const playerDirty =
    synced &&
    settingsQuery.data != null &&
    (mode !== settingsQuery.data.player_mode ||
      playerPath.trim() !== (settingsQuery.data.player_path ?? ""));

  return (
          <form onSubmit={handleSavePlayer} className="space-y-4">
            <div className="flex flex-wrap items-center gap-2">
              <p className="text-sm text-text">{detectedLabel}</p>
              <span
                className={`rounded-full border px-2.5 py-1 text-xs font-medium ${
                  detected?.tracked
                    ? "border-success text-success"
                    : "border-border text-muted"
                }`}
              >
                {detected?.tracked ? "Tracked" : "Untracked"}
              </span>
            </div>
            {detected?.binary ? (
              <p className="truncate font-mono text-xs text-muted" title={detected.binary}>
                {detected.binary}
              </p>
            ) : (
              <p className="text-xs text-muted">No player binary found</p>
            )}
            {detected?.source ? (
              <p className="text-xs text-muted">Source: {detected.source}</p>
            ) : null}
            {shownSystemDefault ? (
              <p className="text-xs text-muted">
                System default: {shownSystemDefault}
              </p>
            ) : null}
            {detected && !detected.tracked && detected.default_player ? (
              <p className="text-xs text-muted">
                Playback starts in your default player without progress tracking.
                Choose VLC, mpv, or MPC for tracked resume.
              </p>
            ) : null}
            <div className="grid gap-4 sm:grid-cols-2">
              <label className={labelClass}>
                Player mode
                <RadixSelect
                  value={mode}
                  onValueChange={setMode}
                  ariaLabel="Player mode"
                  className={selectClass}
                  options={[
                    { value: "auto", label: "Auto" },
                    { value: "vlc", label: "VLC" },
                    { value: "mpv", label: "mpv" },
                    { value: "mpc", label: "MPC" },
                    { value: "none", label: "None" },
                  ]}
                />
              </label>
              <label className={labelClass}>
                Player path (optional)
                <input
                  type="text"
                  value={playerPath}
                  onChange={(event) => setPlayerPath(event.target.value)}
                  placeholder={playerPathPlaceholder}
                  className={`${inputClass} font-mono`}
                />
              </label>
            </div>
            {playerError ? (
              <p role="alert" className="text-sm text-danger">
                {playerError}
              </p>
            ) : null}
            {playerMessage ? (
              <p role="status" className="text-sm text-success">
                {playerMessage}
              </p>
            ) : null}
            {testResult ? (
              testResult.ok ? (
                <p
                  role="status"
                  className="truncate text-sm text-success"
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
                {testPlayer.isPending ? "Testing..." : "Test"}
              </Button>
            </div>
          </form>
  );
}

export function LibraryPanel() {
  const settingsQuery = useSettings();
  const updateLibrary = useUpdateLibrary();
  const pickFolder = usePickLibraryFolder();
  const [synced, setSynced] = useState(false);
  const [libraryPath, setLibraryPath] = useState("");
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
    pickFolder.mutate(undefined, {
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
    updateLibrary.mutate(
      { path: libraryPath.trim() },
      {
        onSuccess: () => {
          setLibraryMessage(
            "Library path saved — restart CircleFlix to apply the new location.",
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

  return (
          <form
            onSubmit={handleSaveLibrary}
            className="space-y-4"
          >
            <div>
              <p className="text-xs text-muted">Library folder</p>
              <p
                className="mt-1 truncate font-mono text-xs text-muted"
                title={settingsQuery.data?.library_path}
              >
                {settingsQuery.data?.library_path}
              </p>
              <p className="mt-1 text-xs text-muted">{libraryStatusText}</p>
            </div>
            <label className={labelClass}>
              New library path
              <input
                type="text"
                value={libraryPath}
                onChange={(event) => setLibraryPath(event.target.value)}
                className={`${inputClass} font-mono`}
              />
              <span className="mt-1 block font-normal">
                Applies to new downloads. Existing files stay where they are.
                Restart required.
              </span>
            </label>
            {libraryError ? (
              <p role="alert" className="text-sm text-danger">
                {libraryError}
              </p>
            ) : null}
            {libraryMessage ? (
              <p
                role="status"
                className="rounded-md border border-success/60 bg-surface2 px-3 py-2 text-sm text-success"
              >
                {libraryMessage}
              </p>
            ) : null}
            <div className="flex flex-wrap gap-3">
              <Button
                type="submit"
                variant={libraryDirty || updateLibrary.isPending ? "primary" : "secondary"}
                loading={updateLibrary.isPending}
                disabled={updateLibrary.isPending || !libraryDirty}
              >
                {updateLibrary.isPending ? "Saving..." : "Save library path"}
              </Button>
              <Button
                type="button"
                variant="secondary"
                loading={pickFolder.isPending}
                disabled={pickFolder.isPending}
                onClick={handlePickFolder}
              >
                {pickFolder.isPending ? "Choosing..." : "Choose…"}
              </Button>
            </div>
          </form>
  );
}

export function TmdbPanel() {
  const settingsQuery = useSettings();
  const updateTmdb = useTmdbKey();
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
          setTmdbKey("");
          setTmdbMessage(
            result.configured
              ? "TMDB key saved — restart CircleFlix to apply."
              : "TMDB key cleared.",
          );
        },
        onError: (error) => setTmdbError(detailOf(error, "Could not save the TMDB key.")),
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
              <p className="text-sm text-text">TMDB key</p>
              <span
                className={`rounded-full border px-2.5 py-1 text-xs font-medium ${
                  settingsQuery.data?.tmdb_configured
                    ? "border-success text-success"
                    : "border-border text-muted"
                }`}
              >
                {settingsQuery.data?.tmdb_configured ? "Configured" : "Not configured"}
              </span>
            </div>
            <label className={labelClass}>
              API key (leave blank to keep the saved key)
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
            {tmdbMessage ? (
              <p role="status" className="text-sm text-success">
                {tmdbMessage}
              </p>
            ) : null}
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
                onClick={() => handleSaveTmdb(true)}
              >
                Clear
              </Button>
            </div>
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
                    updateEnabled ? "border-accent bg-accent" : "border-border bg-surface2"
                  }`}
                >
                  <span
                    className={`size-5 rounded-full transition-transform duration-[var(--dur-enter)] ease-[var(--ease-expo-out)] motion-reduce:transition-none ${
                      updateEnabled ? "translate-x-5 bg-bg" : "translate-x-0 bg-muted"
                    }`}
                  />
                </span>
              </Button>
              <div className="min-w-0">
                <p className="text-sm text-text">Weekly update check</p>
                <p className="text-xs text-muted">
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
              <p className="text-sm text-accent">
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
              <p className="text-xs text-muted">
                {updateQuery.isPending
                  ? "Loading update status..."
                  : `Last checked: ${relativeCheckedText(updateQuery.data?.checked_at)}`}
                {updateQuery.data?.latest_version
                  ? ` · Latest ${updateQuery.data.latest_version} (current ${updateQuery.data.current_version})`
                  : ""}
              </p>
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
            onMoveByKey(code, -1);
          } else if (event.key === "ArrowDown") {
            event.preventDefault();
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
            const next = prefsRef.current.filter((c) => c !== code);
            prefsRef.current = next;
            onChange(next);
          }}
          onMoveByKey={moveByKey}
        />
      ))}
    </Reorder.Group>
  );
}

/**
 * Ordered audio-language preference list (browser-local, like the
 * other player prefs): playback tries entries in order, where
 * "auto" resolves to each file's own default track at that
 * position. Takes effect from the next playback start.
 */
export function AudioLanguagePanel() {
  const [prefs, setPrefs] = useState<string[]>(() => storedAudioLangPrefs());
  const [adding, setAdding] = useState("eng");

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
  const effectiveAdding = addOptions.some((o) => o.code === adding)
    ? adding
    : (addOptions[0]?.code ?? "");

  // Add the language the dropdown actually shows (effectiveAdding):
  // the raw `adding` state goes stale once its value is already in
  // the list, which silently ate Add clicks until re-selection.
  const add = () => {
    if (!effectiveAdding || prefs.includes(effectiveAdding)) return;
    update([...prefs, effectiveAdding]);
  };

  return (
    <div className="space-y-4">
      <p className="text-meta text-text/80">
        Languages are tried in this order when playback starts. “File
        default” means the track the file itself marks default, at
        that position in the list. Applies to new playback. Drag the
        handle, or focus it and use the arrow keys.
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
  const [adding, setAdding] = useState("eng");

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
  const effectiveAdding = addOptions.some((o) => o.code === adding)
    ? adding
    : (addOptions[0]?.code ?? "");

  // Add the language the dropdown actually shows (effectiveAdding):
  // the raw `adding` state goes stale once its value is already in
  // the list, which silently ate Add clicks until re-selection.
  const add = () => {
    if (!effectiveAdding || prefs.includes(effectiveAdding)) return;
    update([...prefs, effectiveAdding]);
  };

  return (
    <div className="space-y-4">
      <p className="text-meta text-text/80">
        Languages are tried in this order when playback starts, after
        any subtitle you picked in the player itself. “File default”
        means the track the file itself marks default, at that
        position in the list; if nothing matches, subtitles stay
        off. Drag the handle, or focus it and use the arrow keys.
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
        </div>
      ) : null}
    </div>
  );
}
