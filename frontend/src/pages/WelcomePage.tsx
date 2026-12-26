import { Check, Copy, FolderSearch, RefreshCw } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

import { apiErrorDetail, type ToolStatusOut } from "../api/client";
import {
  usePickLibraryFolder,
  useSetOnboarded,
  useSetUpdateCheckEnabled,
  useSettings,
  useToolsStatus,
  useUpdateCheck,
  useUpdateLibrary,
} from "../api/hooks";
import { Button } from "../components/Button";
import { Checkbox } from "../components/Checkbox";
import { formatBytes } from "../lib/format";

const STEPS = ["Welcome", "Library", "Tools", "Updates", "Review"] as const;
const STEP_STORAGE_KEY = "circleflix-welcome-progress";

interface SavedProgress {
  step: number;
  libraryPath?: string;
}

function loadSavedProgress(): SavedProgress {
  try {
    const raw = window.localStorage.getItem(STEP_STORAGE_KEY);
    if (!raw) return { step: 0 };
    const parsed = JSON.parse(raw) as SavedProgress;
    const step =
      Number.isInteger(parsed.step) && parsed.step >= 0 && parsed.step < STEPS.length
        ? parsed.step
        : 0;
    return {
      step,
      libraryPath: typeof parsed.libraryPath === "string" ? parsed.libraryPath : undefined,
    };
  } catch {
    return { step: 0 };
  }
}

function detailOf(error: unknown, fallback: string): string {
  return apiErrorDetail(error) ?? fallback;
}

function ToolRow({
  label,
  tool,
  consequence,
}: {
  label: string;
  tool: ToolStatusOut;
  consequence: string;
}) {
  const [copied, setCopied] = useState(false);
  const copyCommand = () => {
    if (!tool.command) return;
    try {
      void navigator.clipboard?.writeText(tool.command).then(() => {
        setCopied(true);
        window.setTimeout(() => setCopied(false), 2000);
      });
    } catch {
      // Clipboard unavailable: the command stays visible to copy by hand.
    }
  };
  return (
    <li className="flex items-start justify-between gap-3 border-b border-border py-3 last:border-b-0">
      <div className="min-w-0">
        <p className="text-sm font-medium text-text">{label}</p>
        {tool.path ? (
          <p className="mt-0.5 truncate font-mono text-xs text-muted" title={tool.path}>
            {tool.path}
          </p>
        ) : (
          <p className="mt-0.5 text-xs text-muted">{consequence}</p>
        )}
        {!tool.found && tool.hint ? (
          <p className="mt-0.5 text-xs text-muted">{tool.hint}</p>
        ) : null}
        {!tool.found && tool.command ? (
          <div className="mt-2 flex items-center gap-2">
            <code className="min-w-0 truncate rounded-md bg-surface2 px-2.5 py-2 font-mono text-xs text-text">
              {tool.command}
            </code>
            <Button
              variant="ghost"
              size="sm"
              onClick={copyCommand}
              aria-label={copied ? `Copied install command for ${label}` : `Copy install command for ${label}`}
              icon={
                copied ? (
                  <Check aria-hidden="true" className="size-4 shrink-0 text-accent-text" />
                ) : (
                  <Copy aria-hidden="true" className="size-4 shrink-0" />
                )
              }
              className="shrink-0 px-2"
            >
              {copied ? "Copied" : "Copy"}
            </Button>
          </div>
        ) : null}
      </div>
      <span className={tool.found ? "shrink-0 text-sm text-text" : "shrink-0 text-sm text-danger"}>
        {tool.found ? "Found" : "Missing"}
      </span>
    </li>
  );
}

/**
 * First-run wizard (/welcome): shown only when setup never finished
 * or was skipped. Brief and skippable by design — one decision per
 * screen, sensible defaults prefilled, a truthful stepper whose
 * completed steps can be revisited, and progress saved locally so a
 * reload resumes where the user left off. Finish/Skip persist
 * `onboarded` so the root guard stops redirecting here; the final
 * step reviews the choices and routes to the first useful action.
 */
export function WelcomePage() {
  const navigate = useNavigate();
  const settingsQuery = useSettings();
  const toolsQuery = useToolsStatus();
  const updateCheckQuery = useUpdateCheck();
  const pickFolder = usePickLibraryFolder();
  const updateLibrary = useUpdateLibrary();
  const setUpdateCheckEnabled = useSetUpdateCheckEnabled();
  const setOnboarded = useSetOnboarded();

  const [step, setStep] = useState(() => loadSavedProgress().step);
  const [libraryPath, setLibraryPath] = useState(
    () => loadSavedProgress().libraryPath ?? "",
  );
  const [librarySynced, setLibrarySynced] = useState(false);
  const [libraryError, setLibraryError] = useState<string | null>(null);
  const [updatesEnabled, setUpdatesEnabled] = useState<boolean | null>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);

  useEffect(() => {
    if (settingsQuery.data && !librarySynced) {
      setLibraryPath((current) => current || settingsQuery.data.library_path);
      setLibrarySynced(true);
    }
  }, [settingsQuery.data, librarySynced]);

  useEffect(() => {
    if (updatesEnabled === null && updateCheckQuery.data) {
      setUpdatesEnabled(updateCheckQuery.data.enabled);
    }
  }, [updateCheckQuery.data, updatesEnabled]);

  // Remember progress (step + library draft) so a reload resumes
  // instead of restarting. Cleared when setup finishes or is skipped.
  useEffect(() => {
    try {
      window.localStorage.setItem(
        STEP_STORAGE_KEY,
        JSON.stringify({ step, libraryPath: libraryPath.trim() || undefined }),
      );
    } catch {
      // Storage unavailable: progress simply is not saved.
    }
  }, [step, libraryPath]);

  // Focus moves to the new step's heading on every step change.
  useEffect(() => {
    headingRef.current?.focus();
  }, [step]);

  const finish = (destination: string) => {
    setOnboarded.mutate(true, {
      onSuccess: () => {
        try {
          window.localStorage.removeItem(STEP_STORAGE_KEY);
        } catch {
          // Ignore: stale progress is harmless once onboarded.
        }
        void navigate(destination, { replace: true });
      },
    });
  };

  const libraryInfo = settingsQuery.data?.library_info;
  const freeBytes = libraryInfo?.free_bytes ?? libraryInfo?.free_space_bytes ?? null;
  const writableValue = libraryInfo?.writable ?? libraryInfo?.is_writable;
  const libraryChanged =
    librarySynced &&
    settingsQuery.data != null &&
    libraryPath.trim() !== "" &&
    libraryPath.trim() !== settingsQuery.data.library_path;
  const effectiveLibraryPath =
    settingsQuery.data?.library_path ?? libraryPath.trim();
  const trimmedLibraryPath = libraryPath.trim();
  const libraryPreviewBase =
    trimmedLibraryPath.split(/[\\/]/).filter(Boolean).pop() ?? trimmedLibraryPath;

  const handlePickFolder = () => {
    setLibraryError(null);
    pickFolder.mutate(
      { start: libraryPath.trim() || undefined },
      {
        onSuccess: (result) => {
          if (result.cancelled || !result.path) return;
          setLibraryPath(result.path);
        },
        onError: (error) =>
          setLibraryError(detailOf(error, "Could not open the folder picker — enter the path manually.")),
      },
    );
  };

  const handleLibraryNext = () => {
    setLibraryError(null);
    if (!trimmedLibraryPath || !libraryChanged) {
      setStep(2);
      return;
    }
    updateLibrary.mutate(
      { path: trimmedLibraryPath },
      {
        onSuccess: () => setStep(2),
        onError: (error) => setLibraryError(detailOf(error, "Could not save the library path.")),
      },
    );
  };

  const handleUpdatesNext = () => {
    if (updatesEnabled === null || updatesEnabled === updateCheckQuery.data?.enabled) {
      setStep(4);
      return;
    }
    setUpdateCheckEnabled.mutate(
      { enabled: updatesEnabled },
      { onSuccess: () => setStep(4), onError: () => setStep(4) },
    );
  };

  const tools = toolsQuery.data;
  const toolRows = tools
    ? [
        { label: "Download engine (aria2)", tool: tools.aria2, consequence: "Downloads stay unavailable until aria2c is installed." },
        { label: "FFmpeg (browser player)", tool: tools.ffmpeg, consequence: "Only the built-in browser player needs this; external players still work." },
        { label: "FFprobe (browser player)", tool: tools.ffprobe, consequence: "Only the built-in browser player needs this; external players still work." },
      ]
    : [];
  const foundCount = tools
    ? toolRows.filter((r) => r.tool.found).length +
      (tools.player.binary ? 1 : 0)
    : 0;
  const missingNames = tools
    ? [
        ...toolRows.filter((r) => !r.tool.found).map((r) => r.label),
        ...(tools.player.binary ? [] : ["External player (your default app will be used)"]),
      ]
    : [];

  return (
    <section className="mx-auto max-w-2xl space-y-6">
      <nav aria-label="Setup progress">
        <ol className="flex flex-wrap items-center gap-x-1 gap-y-1">
          {STEPS.map((label, index) => {
            const state =
              index < step ? "complete" : index === step ? "current" : "upcoming";
            return (
              <li key={label} className="flex items-center">
                {state === "complete" ? (
                  <button
                    type="button"
                    onClick={() => setStep(index)}
                    aria-label={`Go back to ${label}`}
                    className="inline-flex min-h-11 items-center gap-1.5 rounded-md px-2 text-sm text-muted outline-none hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
                  >
                    <Check aria-hidden="true" className="size-4 shrink-0 text-accent-text" />
                    {label}
                  </button>
                ) : (
                  <span
                    aria-current={state === "current" ? "step" : undefined}
                    className={
                      state === "current"
                        ? "inline-flex min-h-11 items-center px-2 text-sm font-semibold text-text"
                        : "inline-flex min-h-11 items-center px-2 text-sm text-muted/70"
                    }
                  >
                    {index + 1}. {label}
                  </span>
                )}
              </li>
            );
          })}
        </ol>
        <p className="px-2 text-xs text-muted" aria-live="polite">
          Step {step + 1} of {STEPS.length}
        </p>
      </nav>

      {step === 0 ? (
        <div className="space-y-4">
          <h1 ref={headingRef} tabIndex={-1} className="text-xl font-semibold text-text outline-none">
            Welcome to CircleFlix
          </h1>
          <p className="text-sm text-muted">
            CircleFlix keeps the series and movies you download organized, with artwork,
            watched history, and playback. Setup chooses where your files live and checks
            the tools this computer needs — nothing gets installed for you.
          </p>
          <p className="text-xs text-muted">
            About a minute · Skip any step · Change anything later in Settings
          </p>
          <div className="flex flex-wrap gap-2">
            <Button variant="primary" onClick={() => setStep(1)}>
              Get started
            </Button>
            <Button variant="ghost" onClick={() => finish("/")} loading={setOnboarded.isPending}>
              Skip setup
            </Button>
          </div>
        </div>
      ) : null}

      {step === 1 ? (
        <div className="space-y-4">
          <h1 ref={headingRef} tabIndex={-1} className="text-xl font-semibold text-text outline-none">
            Where should your library live?
          </h1>
          <p className="text-sm text-muted">
            Downloads are saved under this folder — one subfolder per series or movie, in a
            layout other media servers can read as-is. The folder shown is the recommended
            default; change it only if you keep media somewhere else.
          </p>
          <form
            className="space-y-3"
            onSubmit={(event) => {
              event.preventDefault();
              handleLibraryNext();
            }}
          >
            <div className="flex flex-col gap-2 sm:flex-row">
              <label className="sr-only" htmlFor="welcome-library-path">
                Library folder
              </label>
              <input
                id="welcome-library-path"
                type="text"
                value={libraryPath}
                onChange={(event) => setLibraryPath(event.target.value)}
                aria-invalid={libraryError ? true : undefined}
                aria-describedby={
                  libraryError ? "welcome-library-error welcome-library-status" : "welcome-library-status"
                }
                className="min-h-11 flex-1 rounded-md border border-border bg-surface px-3 text-sm text-text outline-none focus-visible:outline-2 focus-visible:outline-accent-text"
              />
              <Button
                variant="secondary"
                onClick={handlePickFolder}
                loading={pickFolder.isPending}
                icon={<FolderSearch aria-hidden="true" className="size-4 shrink-0" />}
              >
                Browse
              </Button>
            </div>
            <p id="welcome-library-status" className="text-xs text-muted">
              {libraryInfo && trimmedLibraryPath ? (
                <>
                  {libraryInfo.exists
                    ? libraryInfo.is_dir
                      ? writableValue
                        ? `Folder found${freeBytes != null ? ` · ${formatBytes(freeBytes)} free` : ""} · CircleFlix can save here as “${libraryPreviewBase}”.`
                        : "CircleFlix can't save here — choose another folder."
                      : "That path is a file, not a folder."
                    : "This folder doesn't exist yet — CircleFlix will create it when you save."}
                  {!libraryChanged ? " This is the recommended default." : ""}
                  {libraryChanged ? " Saving a new folder takes effect after a restart, which the app will offer." : ""}
                </>
              ) : (
                "Loading folder status…"
              )}
            </p>
            {libraryError ? (
              <p
                key={libraryError}
                id="welcome-library-error"
                role="alert"
                className="cf-shake text-sm text-danger"
              >
                {libraryError}
              </p>
            ) : null}
            <div className="flex flex-wrap gap-2">
              <Button variant="secondary" onClick={() => setStep(0)}>
                Back
              </Button>
              <Button variant="primary" type="submit" loading={updateLibrary.isPending}>
                {libraryChanged ? "Save and continue" : "Continue"}
              </Button>
              <Button variant="ghost" onClick={() => setStep(2)}>
                Skip this step
              </Button>
            </div>
          </form>
        </div>
      ) : null}

      {step === 2 ? (
        <div className="space-y-4">
          <h1 ref={headingRef} tabIndex={-1} className="text-xl font-semibold text-text outline-none">
            Tools on this computer
          </h1>
          <p className="text-sm text-muted">
            CircleFlix reports what it found; nothing is installed during setup. Missing
            tools are explained, and external players work without the browser-player tools.
          </p>
          {toolsQuery.isPending ? (
            <p className="text-sm text-muted" aria-busy="true">
              Checking…
            </p>
          ) : toolsQuery.isError ? (
            <p role="alert" className="text-sm text-danger">
              {detailOf(toolsQuery.error, "Could not check tool status.")}
            </p>
          ) : tools ? (
            <>
              <p className="text-sm text-muted">
                {foundCount} of 4 found
                {missingNames.length > 0
                  ? ` — missing: ${missingNames.join(", ")}. You can fix these later; setup continues either way.`
                  : " — everything CircleFlix can use is here."}
              </p>
              <ul>
                {toolRows.map((row) => (
                  <ToolRow key={row.label} label={row.label} tool={row.tool} consequence={row.consequence} />
                ))}
                <li className="flex items-start justify-between gap-3 border-b border-border py-3 last:border-b-0">
                  <div className="min-w-0">
                    <p className="text-sm font-medium text-text">External player</p>
                    {tools.player.binary ? (
                      <p className="mt-0.5 truncate font-mono text-xs text-muted" title={tools.player.binary}>
                        {tools.player.binary}
                      </p>
                    ) : (
                      <p className="mt-0.5 text-xs text-muted">
                        No tracked player detected — playback opens your default app instead, without resume tracking.
                      </p>
                    )}
                  </div>
                  <span className="shrink-0 text-sm text-text">
                    {tools.player.binary ? "Found" : "Default app"}
                  </span>
                </li>
              </ul>
            </>
          ) : null}
          <div className="flex flex-wrap gap-2">
            <Button variant="secondary" onClick={() => setStep(1)}>
              Back
            </Button>
            <Button variant="primary" onClick={() => setStep(3)}>
              Continue
            </Button>
            <Button variant="ghost" onClick={() => setStep(3)}>
              Skip this step
            </Button>
            <Button
              variant="ghost"
              onClick={() => void toolsQuery.refetch()}
              loading={toolsQuery.isFetching}
              icon={<RefreshCw aria-hidden="true" className="size-4 shrink-0" />}
            >
              Re-check tools
            </Button>
          </div>
        </div>
      ) : null}

      {step === 3 ? (
        <div className="space-y-4">
          <h1 ref={headingRef} tabIndex={-1} className="text-xl font-semibold text-text outline-none">
            Update checks
          </h1>
          <p className="text-sm text-muted">
            Once a week, CircleFlix checks GitHub for a newer release and shows a notice in
            the app. Nothing is downloaded or installed without your say-so, no library data
            is ever sent, and you can turn this off any time in Settings → Updates.
          </p>
          <div className="flex items-center gap-3">
            <Checkbox
              id="welcome-updates"
              checked={updatesEnabled ?? true}
              onCheckedChange={(checked) => setUpdatesEnabled(checked)}
              ariaLabel="Check weekly for updates"
            />
            <label htmlFor="welcome-updates" className="text-sm text-text">
              Check weekly for updates
            </label>
          </div>
          <div className="flex flex-wrap gap-2">
            <Button variant="secondary" onClick={() => setStep(2)}>
              Back
            </Button>
            <Button
              variant="primary"
              onClick={handleUpdatesNext}
              loading={setUpdateCheckEnabled.isPending}
            >
              Continue
            </Button>
            <Button variant="ghost" onClick={() => setStep(4)}>
              Skip this step
            </Button>
          </div>
        </div>
      ) : null}

      {step === 4 ? (
        <div className="space-y-4">
          <h1 ref={headingRef} tabIndex={-1} className="text-xl font-semibold text-text outline-none">
            Review your setup
          </h1>
          <dl className="space-y-3">
            <div className="flex items-start justify-between gap-3 border-b border-border py-2">
              <dt className="text-sm font-medium text-text">Library folder</dt>
              <dd className="min-w-0 text-right font-mono text-xs break-all text-muted">
                {effectiveLibraryPath || "—"}
                {libraryChanged ? " (applies after restart)" : ""}
              </dd>
            </div>
            <div className="flex items-start justify-between gap-3 border-b border-border py-2">
              <dt className="text-sm font-medium text-text">Tools found</dt>
              <dd className="text-right text-xs text-muted">
                {tools ? `${foundCount} of 4` : "—"}
                {missingNames.length > 0 ? ` · missing: ${missingNames.join(", ")}` : ""}
              </dd>
            </div>
            <div className="flex items-start justify-between gap-3 border-b border-border py-2">
              <dt className="text-sm font-medium text-text">Weekly update checks</dt>
              <dd className="text-sm text-muted">
                {updatesEnabled === null ? "—" : updatesEnabled ? "On" : "Off"}
              </dd>
            </div>
          </dl>
          <p className="text-sm text-muted">
            Everything here can be changed later in Settings. Add a title to get started —
            search the archive or paste a folder link, and CircleFlix takes it from there.
          </p>
          <div className="flex flex-wrap gap-2">
            <Button variant="secondary" onClick={() => setStep(3)}>
              Back
            </Button>
            <Button variant="primary" onClick={() => finish("/add")} loading={setOnboarded.isPending}>
              Finish and add a title
            </Button>
            <Button variant="ghost" onClick={() => finish("/")} loading={setOnboarded.isPending}>
              Finish
            </Button>
          </div>
        </div>
      ) : null}
    </section>
  );
}
