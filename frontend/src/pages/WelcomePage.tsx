import { FolderSearch } from "lucide-react";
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

const STEPS = ["Welcome", "Library", "Tools", "Updates", "Done"] as const;

function detailOf(error: unknown, fallback: string): string {
  return apiErrorDetail(error) ?? fallback;
}

function ToolRow({ label, tool }: { label: string; tool: ToolStatusOut }) {
  return (
    <li className="flex items-start justify-between gap-3 border-b border-border py-3 last:border-b-0">
      <div className="min-w-0">
        <p className="text-sm font-medium text-text">{label}</p>
        {tool.path ? (
          <p className="mt-0.5 truncate font-mono text-xs text-muted" title={tool.path}>
            {tool.path}
          </p>
        ) : null}
        {!tool.found && tool.hint ? (
          <p className="mt-0.5 text-xs text-muted">{tool.hint}</p>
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
 * or was skipped. Steps are keyboard-first; every step can be
 * skipped, and Finish/Skip both persist `onboarded` so the root
 * guard stops redirecting here. Re-runnable from Settings →
 * Advanced ("Run setup again" clears the flag).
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

  const [step, setStep] = useState(0);
  const [libraryPath, setLibraryPath] = useState("");
  const [librarySynced, setLibrarySynced] = useState(false);
  const [libraryError, setLibraryError] = useState<string | null>(null);
  const [updatesEnabled, setUpdatesEnabled] = useState<boolean | null>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);

  useEffect(() => {
    if (settingsQuery.data && !librarySynced) {
      setLibraryPath(settingsQuery.data.library_path);
      setLibrarySynced(true);
    }
  }, [settingsQuery.data, librarySynced]);

  useEffect(() => {
    if (updatesEnabled === null && updateCheckQuery.data) {
      setUpdatesEnabled(updateCheckQuery.data.enabled);
    }
  }, [updateCheckQuery.data, updatesEnabled]);

  // Focus moves to the new step's heading on every step change.
  useEffect(() => {
    headingRef.current?.focus();
  }, [step]);

  const finish = () => {
    setOnboarded.mutate(true, {
      onSuccess: () => void navigate("/", { replace: true }),
    });
  };

  const skipToEnd = () => {
    finish();
  };

  const libraryInfo = settingsQuery.data?.library_info;
  const freeBytes = libraryInfo?.free_bytes ?? libraryInfo?.free_space_bytes ?? null;
  const writableValue = libraryInfo?.writable ?? libraryInfo?.is_writable;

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
    const path = libraryPath.trim();
    const current = settingsQuery.data?.library_path ?? "";
    if (!path || path === current) {
      setStep(2);
      return;
    }
    updateLibrary.mutate(
      { path },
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

  return (
    <section className="mx-auto max-w-2xl space-y-6">
      <ol className="flex flex-wrap gap-x-4 gap-y-1" aria-label="Setup progress">
        {STEPS.map((label, index) => (
          <li
            key={label}
            aria-current={index === step ? "step" : undefined}
            className={
              index === step
                ? "text-sm font-semibold text-text"
                : index < step
                  ? "text-sm text-muted"
                  : "text-sm text-muted/70"
            }
          >
            {index + 1}. {label}
          </li>
        ))}
      </ol>

      {step === 0 ? (
        <div className="space-y-4">
          <h1 ref={headingRef} tabIndex={-1} className="text-xl font-semibold text-text outline-none">
            Welcome to CircleFlix
          </h1>
          <p className="text-sm text-muted">
            CircleFlix organizes series and movies you download, with artwork, watched
            history, and playback in your own player or right in the browser. Setup takes a
            minute: choose where files live, check the tools, and decide on update checks.
          </p>
          <div className="flex flex-wrap gap-2">
            <Button variant="primary" onClick={() => setStep(1)}>
              Get started
            </Button>
            <Button variant="ghost" onClick={skipToEnd} loading={setOnboarded.isPending}>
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
            Downloads are saved under this folder, one subfolder per title. You can change it
            later in Settings → Library.
          </p>
          <div className="flex flex-col gap-2 sm:flex-row">
            <label className="sr-only" htmlFor="welcome-library-path">
              Library folder
            </label>
            <input
              id="welcome-library-path"
              type="text"
              value={libraryPath}
              onChange={(event) => setLibraryPath(event.target.value)}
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
          {libraryInfo ? (
            <p className="text-xs text-muted">
              {libraryInfo.exists
                ? libraryInfo.is_dir
                  ? writableValue
                    ? `Folder found${freeBytes != null ? ` · ${formatBytes(freeBytes)} free` : ""} · CircleFlix can save here.`
                    : "CircleFlix can't save here — choose another folder."
                  : "That path is a file, not a folder."
                : "This folder doesn't exist yet — CircleFlix will create it when you save."}
            </p>
          ) : null}
          {libraryError ? (
            <p role="alert" className="text-sm text-danger">
              {libraryError}
            </p>
          ) : null}
          <div className="flex flex-wrap gap-2">
            <Button variant="secondary" onClick={() => setStep(0)}>
              Back
            </Button>
            <Button
              variant="primary"
              onClick={handleLibraryNext}
              loading={updateLibrary.isPending}
            >
              Save and continue
            </Button>
            <Button variant="ghost" onClick={() => setStep(2)}>
              Skip this step
            </Button>
          </div>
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
            <p className="text-sm text-muted">Checking…</p>
          ) : toolsQuery.isError ? (
            <p role="alert" className="text-sm text-danger">
              {detailOf(toolsQuery.error, "Could not check tool status.")}
            </p>
          ) : tools ? (
            <ul>
              <ToolRow label="Download engine (aria2)" tool={tools.aria2} />
              <ToolRow label="FFmpeg (browser player)" tool={tools.ffmpeg} />
              <ToolRow label="FFprobe (browser player)" tool={tools.ffprobe} />
              <li className="flex items-start justify-between gap-3 border-b border-border py-3 last:border-b-0">
                <div className="min-w-0">
                  <p className="text-sm font-medium text-text">External player</p>
                  {tools.player.binary ? (
                    <p className="mt-0.5 truncate font-mono text-xs text-muted" title={tools.player.binary}>
                      {tools.player.binary}
                    </p>
                  ) : (
                    <p className="mt-0.5 text-xs text-muted">
                      No tracked player detected — playback opens your default app instead.
                    </p>
                  )}
                </div>
                <span className="shrink-0 text-sm text-text">
                  {tools.player.binary ? "Found" : "Default app"}
                </span>
              </li>
            </ul>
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
            the app. Nothing is downloaded or installed without your say-so, and you can turn
            this off any time in Settings → Updates.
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
            You&apos;re all set
          </h1>
          <p className="text-sm text-muted">
            Add a title from the Add page, or browse the archive to build your library. You
            can rerun this setup anytime from Settings → Advanced.
          </p>
          <div className="flex flex-wrap gap-2">
            <Button variant="secondary" onClick={() => setStep(3)}>
              Back
            </Button>
            <Button variant="primary" onClick={finish} loading={setOnboarded.isPending}>
              Finish
            </Button>
          </div>
        </div>
      ) : null}
    </section>
  );
}
