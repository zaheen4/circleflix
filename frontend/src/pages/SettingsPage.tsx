import {
  LibraryPanel,
  PlayerPanel,
  TmdbPanel,
  UpdatePanel,
} from "../components/SettingsPanels";
import { Button } from "../components/Button";
import { ErrorState } from "../components/ErrorState";
import { Skeleton } from "../components/Skeleton";
import { apiErrorDetail } from "../api/client";
import { useDownloadLimits, useSettings, useUpdateCheck } from "../api/hooks";

function AboutRow({
  label,
  value,
  mono = false,
}: {
  label: string;
  value: string;
  mono?: boolean;
}) {
  return (
    <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
      <dt className="text-xs font-medium text-muted">{label}</dt>
      <dd
        className={`min-w-0 text-sm text-text ${
          mono ? "font-mono text-xs [overflow-wrap:anywhere]" : "truncate"
        }`}
      >
        {value}
      </dd>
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

          <section id="library" aria-label="Library settings" className="scroll-mt-6 space-y-3">
            <h2 className="text-base font-semibold text-text">Library</h2>
            <LibraryPanel />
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
                <AboutRow label="Install guide" value="INSTALL.md (repository root)" />
              </dl>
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
            </div>
          </section>
        </>
      )}
    </div>
  );
}
