import { useMutation, useQueryClient } from "@tanstack/react-query";
import { AlertCircle, Gauge, Pause, Play, RotateCcw, X } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import {
  ApiError,
  api,
  subscribeDownloads,
  type DownloadJobOut,
} from "../api/client";
import {
  titleQueryKey,
  useDownloadLimits,
  useDownloads,
  useLibraryStats,
  useTitles,
  useUpdateDownloadLimits,
} from "../api/hooks";
import { useToast } from "../components/Toast";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { ProgressBar } from "../components/ProgressBar";
import { Skeleton } from "../components/Skeleton";
import {
  episodeCode,
  formatBytes,
  formatDuration,
  formatSpeed,
} from "../lib/format";
import type { TitleDetailOut } from "../api/client";

const STATUS_RANK: Record<DownloadJobOut["status"], number> = {
  active: 0,
  queued: 0,
  paused: 0,
  complete: 1,
  error: 1,
};

const STATUS_PILL: Record<DownloadJobOut["status"], string> = {
  active: "border-accent text-accent",
  queued: "border-border text-muted",
  paused: "border-border text-muted",
  complete: "border-success text-success",
  error: "border-danger text-danger",
};

function basename(path: string): string {
  const parts = path.split(/[\\/]/).filter(Boolean);
  return parts[parts.length - 1] ?? path;
}

function jobPercent(job: DownloadJobOut): number | null {
  if (job.total_bytes == null || job.total_bytes <= 0) return null;
  return Math.min(100, (job.bytes_downloaded / job.total_bytes) * 100);
}

function jobEta(job: DownloadJobOut): string | null {
  if (job.download_speed_bps <= 0 || job.total_bytes == null) return null;
  const remaining = Math.max(0, job.total_bytes - job.bytes_downloaded);
  if (remaining === 0) return null;
  return `about ${formatDuration(remaining / job.download_speed_bps)} left`;
}

interface LimitsPanelProps {
  onError: (detail: string | null) => void;
}

function LimitsPanel({ onError }: LimitsPanelProps) {
  const limitsQuery = useDownloadLimits();
  const update = useUpdateDownloadLimits();
  const toast = useToast();
  const [kbps, setKbps] = useState("");
  const [concurrent, setConcurrent] = useState("");
  const [connections, setConnections] = useState("");
  const [validation, setValidation] = useState<string | null>(null);
  const [savedMessage, setSavedMessage] = useState<string | null>(null);

  useEffect(() => {
    if (limitsQuery.data) {
      setKbps(String(limitsQuery.data.max_overall_download_limit_kbps));
      setConcurrent(String(limitsQuery.data.max_concurrent_downloads));
      setConnections(String(limitsQuery.data.connections_per_file));
    }
  }, [limitsQuery.data]);

  const handleSave = (event: React.FormEvent) => {
    event.preventDefault();
    setValidation(null);
    setSavedMessage(null);
    onError(null);
    const kbpsValue = Number(kbps);
    const concurrentValue = Number(concurrent);
    const connectionsValue = Number(connections);
    if (kbps.trim() === "" || !Number.isInteger(kbpsValue) || kbpsValue < 0) {
      setValidation("Overall speed limit must be 0 or a positive number (KB/s).");
      return;
    }
    if (
      !Number.isInteger(concurrentValue) ||
      concurrentValue < 1 ||
      concurrentValue > 4
    ) {
      setValidation("Concurrent downloads must be between 1 and 4.");
      return;
    }
    if (
      !Number.isInteger(connectionsValue) ||
      connectionsValue < 1 ||
      connectionsValue > 16
    ) {
      setValidation("Connections per file must be between 1 and 16.");
      return;
    }
    update.mutate(
      {
        max_overall_download_limit_kbps: kbpsValue,
        max_concurrent_downloads: concurrentValue,
        connections_per_file: connectionsValue,
      },
      {
        onSuccess: () => {
          setSavedMessage("Download limits saved.");
          toast.success("Download limits saved");
        },
        onError: (error) =>
          onError(
            error instanceof ApiError
              ? error.detail
              : error.message || "Could not save download limits.",
          ),
      },
    );
  };

  const inputClass =
    "mt-1 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50";
  const labelClass = "block text-xs font-medium text-muted";

  return (
    <form
      onSubmit={handleSave}
      className="space-y-4 rounded-lg border border-border bg-surface p-4"
      aria-label="Download limits"
    >
      <div className="flex items-center gap-2">
        <Gauge aria-hidden="true" className="size-5 text-accent" />
        <h2 className="text-base font-semibold text-text">Download limits</h2>
      </div>

      {limitsQuery.isPending ? (
        <Skeleton className="h-16 w-full" />
      ) : limitsQuery.isError ? (
        <ErrorState
          message={limitsQuery.error.message || "Could not load download limits."}
          onRetry={() => void limitsQuery.refetch()}
        />
      ) : (
        <div className="grid gap-4 sm:grid-cols-3">
          <label className={labelClass}>
            Overall speed limit (KB/s)
            <input
              type="number"
              min={0}
              step={1}
              value={kbps}
              onChange={(event) => setKbps(event.target.value)}
              className={inputClass}
            />
            <span className="mt-1 block font-normal">
              0 means Unlimited.
            </span>
          </label>
          <label className={labelClass}>
            Concurrent downloads
            <select
              value={concurrent}
              onChange={(event) => setConcurrent(event.target.value)}
              className={inputClass}
            >
              {[1, 2, 3, 4].map((value) => (
                <option key={value} value={value}>
                  {value}
                </option>
              ))}
            </select>
          </label>
          <label className={labelClass}>
            Connections per file
            <select
              value={connections}
              onChange={(event) => setConnections(event.target.value)}
              className={inputClass}
            >
              {Array.from({ length: 16 }, (_, i) => i + 1).map((value) => (
                <option key={value} value={value}>
                  {value}
                </option>
              ))}
            </select>
            <span className="mt-1 block font-normal">Range 1–16.</span>
          </label>
        </div>
      )}

      {validation ? (
        <p role="alert" className="text-sm text-danger">
          {validation}
        </p>
      ) : null}
      {savedMessage ? (
        <p role="status" className="text-sm text-success">
          {savedMessage}
        </p>
      ) : null}

      <button
        type="submit"
        disabled={update.isPending || limitsQuery.isPending}
        className="rounded-md bg-accent px-4 py-2 text-sm font-medium text-bg transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50"
      >
        {update.isPending ? "Saving..." : "Save limits"}
      </button>
    </form>
  );
}

export function DownloadsPage() {
  const queryClient = useQueryClient();
  const downloadsQuery = useDownloads();
  const statsQuery = useLibraryStats();
  const titlesQuery = useTitles();
  const [liveJobs, setLiveJobs] = useState<DownloadJobOut[] | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [busyJobId, setBusyJobId] = useState<number | null>(null);

  useEffect(() => {
    const unsubscribe = subscribeDownloads((jobs) => {
      setLiveJobs(jobs);
    });
    return unsubscribe;
  }, []);

  const controlMutation = useMutation({
    mutationFn: ({ jobId, action }: { jobId: number; action: string }) =>
      api<DownloadJobOut>(`/api/downloads/${jobId}/${action}`, {
        method: "POST",
      }),
    onMutate: ({ jobId }) => setBusyJobId(jobId),
    onSuccess: () => {
      setLiveJobs(null);
      void queryClient.invalidateQueries({ queryKey: ["downloads"] });
      void queryClient.invalidateQueries({ queryKey: ["title"] });
      void queryClient.invalidateQueries({ queryKey: ["home"] });
    },
    onError: (error) =>
      setActionError(
        error instanceof ApiError
          ? error.detail
          : error instanceof Error
            ? error.message
            : "Download action failed.",
      ),
    onSettled: () => setBusyJobId(null),
  });

  const jobs = useMemo(() => {
    const source = liveJobs ?? downloadsQuery.data ?? [];
    return [...source].sort((a, b) => {
      const rank = STATUS_RANK[a.status] - STATUS_RANK[b.status];
      if (rank !== 0) return rank;
      if (STATUS_RANK[a.status] === 0) return a.id - b.id;
      return b.id - a.id;
    });
  }, [liveJobs, downloadsQuery.data]);

  const titleNames = useMemo(() => {
    const map = new Map<number, string>();
    for (const title of titlesQuery.data ?? []) map.set(title.id, title.name);
    return map;
  }, [titlesQuery.data]);

  const cachedEpisodeFor = (job: DownloadJobOut) => {
    if (job.episode_id == null) return null;
    const cached = queryClient.getQueryData<TitleDetailOut>(
      titleQueryKey(job.title_id),
    );
    return cached?.episodes.find((e) => e.id === job.episode_id) ?? null;
  };

  const episodeLabelFor = (job: DownloadJobOut): string => {
    const episode = cachedEpisodeFor(job);
    if (episode) {
      const code = episodeCode(episode);
      const name = episode.name || episode.filename || "";
      return [code, name].filter(Boolean).join(" · ");
    }
    return basename(job.dest_path);
  };

  const friendlyLabelFor = (job: DownloadJobOut, titleName: string): string => {
    const episode = cachedEpisodeFor(job);
    if (episode) {
      const code = episodeCode(episode);
      const name = episode.name || "";
      const suffix = [code, name].filter(Boolean).join(" ");
      return suffix ? `${titleName} — ${suffix}` : titleName;
    }
    return titleName;
  };

  const showDestFor = (job: DownloadJobOut, friendlyLabel: string): boolean => {
    const dest = basename(job.dest_path);
    if (!dest) return false;
    const episode = cachedEpisodeFor(job);
    if (episode?.filename && dest === episode.filename) return false;
    if (friendlyLabel.includes(dest)) return false;
    return true;
  };

  if (downloadsQuery.isPending && liveJobs == null) {
    return (
      <section aria-busy="true" aria-label="Loading downloads" className="space-y-4">
        <Skeleton className="h-7 w-40" />
        <Skeleton className="h-28 w-full" />
        <Skeleton className="h-16" />
        <Skeleton className="h-16" />
        <Skeleton className="h-16" />
      </section>
    );
  }

  if (downloadsQuery.isError && liveJobs == null) {
    return (
      <div className="space-y-6">
        <ErrorState
          message={downloadsQuery.error.message || "Could not load downloads."}
          onRetry={() => void downloadsQuery.refetch()}
        />
        <LimitsPanel onError={setActionError} />
      </div>
    );
  }

  return (
    <section className="space-y-6">
      <h1 className="text-xl font-semibold text-text">Downloads</h1>

      <LimitsPanel onError={setActionError} />

      {statsQuery.data ? (
        <p className="text-xs text-muted">
          Free space: {formatBytes(statsQuery.data.free_bytes)}
        </p>
      ) : null}

      {actionError ? (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-md border border-danger bg-surface px-3 py-2 text-sm text-danger"
        >
          <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <span>{actionError}</span>
        </div>
      ) : null}

      {jobs.length === 0 ? (
        <EmptyState
          title="No downloads yet"
          message="Downloads you start will appear here."
        />
      ) : (
        <ul className="space-y-3">
          {jobs.map((job) => {
            const percent = jobPercent(job);
            const eta = jobEta(job);
            const titleName = titleNames.get(job.title_id) ?? `Title #${job.title_id}`;
            const friendlyLabel = friendlyLabelFor(job, titleName);
            const destBase = basename(job.dest_path);
            const showDest = showDestFor(job, friendlyLabel);
            const metaLine = [
              `${formatBytes(job.bytes_downloaded)} downloaded${
                job.total_bytes != null
                  ? ` of ${formatBytes(job.total_bytes)}`
                  : " · total size unknown"
              }`,
              percent != null && job.status !== "complete"
                ? `${Math.round(percent)}%`
                : null,
              job.download_speed_bps > 0
                ? formatSpeed(job.download_speed_bps)
                : null,
              eta,
            ]
              .filter(Boolean)
              .join(" · ");
            const busy = busyJobId === job.id;
            const buttonClass =
              "inline-flex items-center gap-1.5 rounded-md border border-border bg-surface2 px-2.5 py-1.5 text-xs font-medium text-text transition-colors hover:bg-surface focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:cursor-not-allowed disabled:opacity-50";
            return (
              <li
                key={job.id}
                className="space-y-3 rounded-lg border border-border bg-surface p-4"
              >
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0">
                    <Link
                      to={`/title/${job.title_id}`}
                      className="block truncate text-sm font-medium text-text hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                      title={friendlyLabel}
                    >
                      {friendlyLabel}
                    </Link>
                    {showDest ? (
                      <p className="truncate text-xs text-muted" title={job.dest_path}>
                        {destBase}
                      </p>
                    ) : null}
                  </div>
                  <span
                    className={`rounded-full border bg-surface2 px-2.5 py-1 text-xs font-medium capitalize ${STATUS_PILL[job.status]}`}
                  >
                    {job.status}
                  </span>
                </div>

                <ProgressBar
                  percent={job.status === "complete" ? 100 : percent}
                  label={`Download progress for ${episodeLabelFor(job)}`}
                />

                <p className="truncate text-xs text-muted" title={metaLine}>
                  {metaLine}
                </p>

                {job.error ? (
                  <p className="text-sm text-danger">{job.error}</p>
                ) : null}

                <div className="flex flex-wrap gap-2">
                  {(job.status === "active" || job.status === "queued") && (
                    <button
                      type="button"
                      disabled={busy}
                      onClick={() =>
                        controlMutation.mutate({ jobId: job.id, action: "pause" })
                      }
                      className={buttonClass}
                    >
                      <Pause aria-hidden="true" className="size-3.5" />
                      Pause
                    </button>
                  )}
                  {job.status === "paused" && (
                    <button
                      type="button"
                      disabled={busy}
                      onClick={() =>
                        controlMutation.mutate({ jobId: job.id, action: "resume" })
                      }
                      className={buttonClass}
                    >
                      <Play aria-hidden="true" className="size-3.5" />
                      Resume
                    </button>
                  )}
                  {(job.status === "queued" ||
                    job.status === "active" ||
                    job.status === "paused") && (
                    <button
                      type="button"
                      disabled={busy}
                      onClick={() =>
                        controlMutation.mutate({ jobId: job.id, action: "cancel" })
                      }
                      className={buttonClass}
                    >
                      <X aria-hidden="true" className="size-3.5" />
                      Cancel
                    </button>
                  )}
                  {job.status === "error" && (
                    <button
                      type="button"
                      disabled={busy}
                      onClick={() =>
                        controlMutation.mutate({ jobId: job.id, action: "retry" })
                      }
                      className={buttonClass}
                    >
                      <RotateCcw aria-hidden="true" className="size-3.5" />
                      Retry
                    </button>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
