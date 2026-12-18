import { FolderSearch, Trash2, X } from "lucide-react";
import { useId, useLayoutEffect, useRef, useState } from "react";

import {
  AudioLanguagePanel,
  LibraryPanel,
  PlayerPanel,
  TmdbPanel,
  UpdatePanel,
} from "../components/SettingsPanels";
import { Button } from "../components/Button";
import { ErrorState } from "../components/ErrorState";
import { Skeleton } from "../components/Skeleton";
import { api, apiErrorDetail } from "../api/client";
import { useDownloadLimits, useSettings, useUpdateCheck } from "../api/hooks";
import { formatBytes } from "../lib/format";
import { useDialogHistoryGuard } from "../lib/useDialogHistoryGuard";

const REPO_URL = "https://github.com/zaheen4/circleflix";
const INSTALL_GUIDE_URL = `${REPO_URL}/blob/main/INSTALL.md`;
const SECURITY_ADVISORY_URL = `${REPO_URL}/security/advisories/new`;

/** Map the backend `sys.platform` string to a bug-report dropdown label. */
function platformOption(platform: string | undefined): string | null {
  if (!platform) return null;
  const normalized = platform.toLowerCase();
  if (normalized.includes("win")) return "Windows";
  if (normalized.includes("linux")) return "Linux";
  if (normalized.includes("darwin") || normalized.includes("mac")) {
    return "Other";
  }
  return null;
}

function AboutRow({
  label,
  value,
  mono = false,
  href,
}: {
  label: string;
  value: string;
  mono?: boolean;
  href?: string;
}) {
  return (
    <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
      <dt className="text-xs font-medium text-muted">{label}</dt>
      <dd
        className={`min-w-0 text-sm text-text ${
          mono ? "font-mono text-xs [overflow-wrap:anywhere]" : "truncate"
        }`}
      >
        {href ? (
          <a
            href={href}
            target="_blank"
            rel="noopener noreferrer"
            aria-label={`${label} — ${value}`}
            className="text-accent hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            {value}
          </a>
        ) : (
          value
        )}
      </dd>
    </div>
  );
}

interface OrphanFileOut {
  path: string;
  size_bytes: number;
  modified_at: string;
}

interface OrphansOut {
  root: string;
  total_bytes: number;
  files: OrphanFileOut[];
}

/**
 * Files on disk under the library root that no download job tracks
 * (for example, kept when a title was removed without deleting its
 * files). Scan/delete are explicit user actions; nothing runs in
 * the background.
 */
function OrphanFilesPanel() {
  const [scan, setScan] = useState<OrphansOut | null>(null);
  const [busy, setBusy] = useState<"scan" | "delete" | null>(null);
  const [error, setError] = useState<string | null>(null);
  // Destructive deletes always confirm first (count + bytes named),
  // matching every other destructive flow in the app.
  const [pendingDelete, setPendingDelete] = useState<{
    paths: string[];
    bytes: number;
  } | null>(null);
  const deleteDialogRef = useRef<HTMLDialogElement>(null);
  const deleteUid = useId().replace(/[^a-zA-Z0-9_-]/g, "");
  const deleteHeadingId = `orphan-delete-heading-${deleteUid}`;
  const deleteDescId = `orphan-delete-desc-${deleteUid}`;
  const deleteBusy = busy === "delete";
  useDialogHistoryGuard(pendingDelete != null, () => setPendingDelete(null), {
    disabled: deleteBusy,
  });
  useLayoutEffect(() => {
    const dialog = deleteDialogRef.current;
    if (!dialog) return;
    if (pendingDelete != null && !dialog.open) dialog.showModal();
    else if (pendingDelete == null && dialog.open) dialog.close();
  }, [pendingDelete]);

  const runScan = async () => {
    setBusy("scan");
    setError(null);
    try {
      const data = await api<OrphansOut>("/api/library/orphans");
      setScan(data);
    } catch (err) {
      setError(apiErrorDetail(err) || "Could not scan the library folder.");
    } finally {
      setBusy(null);
    }
  };

  const removeFiles = async (paths: string[]) => {
    setBusy("delete");
    setError(null);
    try {
      await api<{ deleted_files: number; deleted_bytes: number }>(
        "/api/library/orphans/delete",
        { method: "POST", body: JSON.stringify({ paths }) },
      );
      const removed = new Set(paths);
      setScan((prev) => {
        if (!prev) return prev;
        const files = prev.files.filter((f) => !removed.has(f.path));
        return {
          ...prev,
          files,
          total_bytes: files.reduce((sum, f) => sum + f.size_bytes, 0),
        };
      });
    } catch (err) {
      setError(apiErrorDetail(err) || "Could not delete the selected files.");
    } finally {
      setBusy(null);
    }
  };

  return (
    <div className="space-y-4 rounded-lg border border-border bg-surface p-4">
      <p className="text-sm text-muted">
        Files in your library folder that CircleFlix isn&apos;t tracking —
        for example, files kept when a title was removed without deleting
        them. Scanning only reads; deleting is permanent.
      </p>
      <div className="flex flex-wrap items-center gap-2">
        <Button
          variant="secondary"
          loading={busy === "scan"}
          onClick={() => void runScan()}
          icon={<FolderSearch aria-hidden="true" className="size-4 shrink-0" />}
        >
          Scan for untracked files
        </Button>
        {scan && scan.files.length > 0 ? (
          <Button
            variant="danger"
            loading={busy === "delete"}
            onClick={() =>
              setPendingDelete({
                paths: scan.files.map((f) => f.path),
                bytes: scan.total_bytes,
              })
            }
            icon={<Trash2 aria-hidden="true" className="size-4 shrink-0" />}
          >
            Delete all ({formatBytes(scan.total_bytes)})
          </Button>
        ) : null}
      </div>
      {error ? (
        <p role="alert" className="text-sm text-danger">
          {error}
        </p>
      ) : null}
      {scan && scan.files.length === 0 ? (
        <p role="status" className="text-sm text-muted">
          No untracked files found in {scan.root}.
        </p>
      ) : null}
      {scan && scan.files.length > 0 ? (
        <>
          <p role="status" className="text-sm text-text">
            {scan.files.length}{" "}
            {scan.files.length === 1 ? "file" : "files"} ·{" "}
            {formatBytes(scan.total_bytes)} not tracked by CircleFlix
          </p>
          <ul className="space-y-2">
            {scan.files.map((file) => (
              <li
                key={file.path}
                className="flex items-center gap-2 rounded-md border border-border bg-surface2 px-3 py-2"
              >
                <span
                  className="min-w-0 flex-1 truncate font-mono text-xs text-text"
                  title={file.path}
                >
                  {file.path}
                </span>
                <span className="shrink-0 text-xs text-muted tabular-nums">
                  {formatBytes(file.size_bytes)}
                </span>
                <Button
                  variant="ghost"
                  size="sm"
                  icon={<Trash2 aria-hidden="true" className="size-4 shrink-0" />}
                  aria-label={`Delete untracked file ${file.path}`}
                  disabled={busy === "delete"}
                  onClick={() =>
                    setPendingDelete({ paths: [file.path], bytes: file.size_bytes })
                  }
                  className="shrink-0"
                >
                  <span className="sr-only">Delete {file.path}</span>
                </Button>
              </li>
            ))}
          </ul>
        </>
      ) : null}
      <dialog
        ref={deleteDialogRef}
        aria-labelledby={deleteHeadingId}
        aria-describedby={deleteDescId}
        onClose={() => setPendingDelete(null)}
        onCancel={(event) => {
          if (deleteBusy) event.preventDefault();
        }}
        onClick={(event) => {
          if (event.target === event.currentTarget && !deleteBusy) {
            setPendingDelete(null);
          }
        }}
        className="m-auto w-[calc(100vw-2rem)] max-w-md rounded-lg border border-border bg-surface p-0 text-text shadow-2xl backdrop:bg-bg/80"
      >
        <div className="space-y-4 p-5">
          <div className="flex items-start justify-between gap-3">
            <h3 id={deleteHeadingId} className="text-base font-semibold text-text">
              Delete untracked files?
            </h3>
            <Button
              variant="ghost"
              size="sm"
              disabled={deleteBusy}
              onClick={() => setPendingDelete(null)}
              aria-label="Close"
              className="min-w-11 px-2"
            >
              <X aria-hidden="true" className="size-4" />
            </Button>
          </div>
          <p id={deleteDescId} className="text-sm text-muted">
            {pendingDelete
              ? `${pendingDelete.paths.length} untracked file${pendingDelete.paths.length === 1 ? "" : "s"} · ${formatBytes(pendingDelete.bytes)} will be permanently deleted from your library. This cannot be undone.`
              : ""}
          </p>
          <div className="flex flex-wrap justify-end gap-2">
            <Button
              variant="secondary"
              disabled={deleteBusy}
              onClick={() => setPendingDelete(null)}
            >
              Cancel
            </Button>
            <Button
              variant="danger"
              loading={deleteBusy}
              disabled={pendingDelete == null}
              onClick={() => {
                const paths = pendingDelete?.paths ?? [];
                setPendingDelete(null);
                void removeFiles(paths);
              }}
              icon={<Trash2 aria-hidden="true" className="size-4 shrink-0" />}
            >
              Delete
            </Button>
          </div>
        </div>
      </dialog>
    </div>
  );
}

export function SettingsPage() {
  const settingsQuery = useSettings();
  const limitsQuery = useDownloadLimits();
  const updateQuery = useUpdateCheck();
  const settings = settingsQuery.data;

  const version =
    settings?.app_version ?? updateQuery.data?.current_version ?? "—";
  const logFolder = settings?.log_file
    ? settings.log_file.slice(
        0,
        Math.max(
          settings.log_file.lastIndexOf("/"),
          settings.log_file.lastIndexOf("\\"),
        ),
      ) || "—"
    : "—";
  const releasesUrl = updateQuery.data?.release_url
    ? updateQuery.data.release_url.replace(/\/releases\/tag\/.*$/, "/releases")
    : null;
  const platform = platformOption(settings?.platform);
  const reportParams = [
    ...(version && version !== "—"
      ? [`version=${encodeURIComponent(version)}`]
      : []),
    ...(platform ? [`platform=${encodeURIComponent(platform)}`] : []),
  ];
  const reportIssueUrl = `${REPO_URL}/issues/new?template=bug_report.yml${
    reportParams.length ? `&${reportParams.join("&")}` : ""
  }`;
  const limits = limitsQuery.data;

  return (
    <div className="max-w-2xl space-y-6">
      <h1 className="text-lg font-semibold text-text">Settings</h1>

      {settingsQuery.isPending ? (
        <Skeleton className="h-64 w-full" />
      ) : settingsQuery.isError ? (
        <ErrorState
          message={settingsQuery.error.message || "Could not load settings."}
          detail={apiErrorDetail(settingsQuery.error)}
          onRetry={() => void settingsQuery.refetch()}
        />
      ) : (
        <>
          <section id="playback" aria-label="Playback settings" className="scroll-mt-6 space-y-3">
            <h2 className="text-base font-semibold text-text">Playback</h2>
            <PlayerPanel />
          </section>

          <section id="audio-language" aria-label="Audio language preferences" className="scroll-mt-6 space-y-3">
            <h2 className="text-base font-semibold text-text">Audio language</h2>
            <AudioLanguagePanel />
          </section>

          <section id="library" aria-label="Library settings" className="scroll-mt-6 space-y-3">
            <h2 className="text-base font-semibold text-text">Library</h2>
            <LibraryPanel />
          </section>

          <section id="library-files" aria-label="Library files" className="scroll-mt-6 space-y-3">
            <h2 className="text-base font-semibold text-text">Library files</h2>
            <OrphanFilesPanel />
          </section>

          <section id="metadata" aria-label="Metadata settings" className="scroll-mt-6 space-y-3">
            <h2 className="text-base font-semibold text-text">Metadata</h2>
            <TmdbPanel />
          </section>

          <section id="updates" aria-label="Update settings" className="scroll-mt-6 space-y-3">
            <h2 className="text-base font-semibold text-text">Updates</h2>
            <UpdatePanel />
          </section>

          <section id="downloads" aria-label="Download settings summary" className="scroll-mt-6 space-y-3">
            <h2 className="text-base font-semibold text-text">Downloads</h2>
            <div className="space-y-4 rounded-lg border border-border bg-surface p-4">
              {limitsQuery.isPending ? (
                <Skeleton className="h-16 w-full" />
              ) : limitsQuery.isError ? (
                <ErrorState
                  message={limitsQuery.error.message || "Could not load download limits."}
                  detail={apiErrorDetail(limitsQuery.error)}
                  onRetry={() => void limitsQuery.refetch()}
                />
              ) : limits ? (
                <dl className="space-y-2">
                  <AboutRow
                    label="Overall speed limit"
                    value={
                      limits.max_overall_download_limit_kbps === 0
                        ? "Unlimited"
                        : `${limits.max_overall_download_limit_kbps} KB/s`
                    }
                  />
                  <AboutRow
                    label="Concurrent downloads"
                    value={String(limits.max_concurrent_downloads)}
                  />
                  <AboutRow
                    label="Connections per file"
                    value={String(limits.connections_per_file)}
                  />
                  <AboutRow
                    label="Queue"
                    value={
                      limits.queue_paused === undefined
                        ? "—"
                        : limits.queue_paused
                          ? "Paused"
                          : "Running"
                    }
                  />
                </dl>
              ) : null}
              <Button variant="secondary" to="/downloads">
                Open download settings
              </Button>
            </div>
          </section>

          <section id="about" aria-label="About CircleFlix" className="scroll-mt-6 space-y-3">
            <h2 className="text-base font-semibold text-text">About</h2>
            <div className="space-y-4 rounded-lg border border-border bg-surface p-4">
              <dl className="space-y-2">
                <AboutRow label="Version" value={version} />
                <AboutRow label="Platform" value={settings?.platform ?? "—"} />
                <AboutRow label="Config directory" value={settings?.config_dir ?? "—"} mono />
                <AboutRow label="State directory" value={settings?.state_dir ?? "—"} mono />
                <AboutRow label="Log file" value={settings?.log_file ?? "—"} mono />
                <AboutRow label="Log folder" value={logFolder} mono />
                <AboutRow
                  label="Install guide"
                  value="INSTALL.md (repository root)"
                  href={INSTALL_GUIDE_URL}
                />
              </dl>
              <div className="flex flex-wrap items-center gap-2">
                {releasesUrl ? (
                  <Button
                    variant="ghost"
                    size="sm"
                    href={releasesUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="text-accent hover:text-accent"
                  >
                    View releases
                  </Button>
                ) : null}
                <Button
                  variant="ghost"
                  size="sm"
                  href={reportIssueUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="text-accent hover:text-accent"
                >
                  Report an issue
                </Button>
              </div>
              <p className="text-xs text-muted">
                Opens GitHub in your browser. Nothing is sent
                automatically, and no paths or settings are attached.
              </p>
              <a
                href={SECURITY_ADVISORY_URL}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex min-h-11 items-center text-xs font-medium text-muted hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent sm:min-h-9"
              >
                Report a vulnerability privately
              </a>
            </div>
          </section>
        </>
      )}
    </div>
  );
}
