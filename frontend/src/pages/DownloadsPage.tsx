import { useQueryClient } from "@tanstack/react-query";
import {
  AlertCircle,
  ArrowDown,
  ArrowUp,
  Check,
  ChevronDown,
  Copy,
  Film,
  Gauge,
  Pause,
  Play,
  RotateCcw,
  Settings as SettingsIcon,
  Trash2,
  X,
} from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import {
  ApiError,
  type DownloadJobOut,
  type JobPriorityDirection,
  type PlayerTestOut,
  type TitleDetailOut,
} from "../api/client";
import {
  resumeSuccessMessage,
  titleQueryKey,
  useCancelJob,
  useClearFinished,
  useDeleteWatchedFiles,
  useDownloadLimits,
  useLibraryStats,
  useOpenEpisodeJob,
  usePauseAll,
  usePauseJob,
  useResumeAll,
  useResumeJob,
  useRetryJob,
  useSetJobPriority,
  useSetUpdateCheckEnabled,
  useSettings,
  useTestPlayer,
  useTitles,
  useTmdbKey,
  useUpdateCheck,
  useUpdateCheckNow,
  useUpdateDownloadLimits,
  useUpdateLibrary,
  useUpdatePlayer,
} from "../api/hooks";
import { useLiveJobs } from "../api/liveJobs";
import { Button } from "../components/Button";
import { DeleteWatchedDialog } from "../components/DeleteWatchedDialog";
import { useToast } from "../components/Toast";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { SegmentedControl } from "../components/SegmentedControl";
import { Skeleton } from "../components/Skeleton";
import {
  artworkUrl,
  formatBytes,
  formatDuration,
  formatSpeed,
  posterUrl,
} from "../lib/format";

const STATUS_LABEL: Record<DownloadJobOut["status"], string> = {
  active: "Downloading",
  queued: "Queued",
  paused: "Paused",
  complete: "Complete",
  error: "Error",
};

const STATUS_PILL: Record<DownloadJobOut["status"], string> = {
  active: "border-accent text-accent",
  queued: "border-border text-muted",
  paused: "border-border text-muted",
  complete: "border-success text-success",
  error: "border-danger text-danger",
};

const STATUS_BAR: Record<DownloadJobOut["status"], string> = {
  active: "bg-accent",
  queued: "bg-muted",
  paused: "bg-muted",
  complete: "bg-success",
  error: "bg-danger/40",
};

/** Speed-limit presets (KB/s). Derived active state: a preset is active
 * only while the kbps field exactly equals its value, so manual edits
 * clear the highlight with no separate state. */
const SPEED_PRESETS = [
  { value: "0", label: "Unlimited" },
  { value: "2048", label: "2 MB/s" },
  { value: "5120", label: "5 MB/s" },
  { value: "10240", label: "10 MB/s" },
] as const;

function basename(path: string | null | undefined): string {
  if (!path) return "";
  const parts = path.split(/[\\/]/).filter(Boolean);
  return parts[parts.length - 1] ?? path;
}

function folderBasename(path: string | null | undefined): string {
  if (!path) return "";
  const parts = path.split(/[\\/]/).filter(Boolean);
  return parts.length > 1 ? parts[parts.length - 2] : "";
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

/** Static auto-retry label from payload (`Retry 2/3 · next try 14:05`);
 * absolute HH:MM from retry_at — no ticking countdown timers. Gated to
 * error jobs, or queued jobs waiting for a scheduled retry — a stray
 * attempts count on a running/complete card must not show the label. */
function retryLabel(job: DownloadJobOut): string | null {
  const attempts = job.attempts ?? 0;
  if (attempts <= 0) return null;
  if (
    job.status !== "error" &&
    !(job.status === "queued" && job.retry_at != null)
  )
    return null;
  if (!job.retry_at) return `Retry ${attempts}/3`;
  const when = new Date(job.retry_at);
  if (Number.isNaN(when.getTime())) return `Retry ${attempts}/3`;
  const hh = String(when.getHours()).padStart(2, "0");
  const mm = String(when.getMinutes()).padStart(2, "0");
  return `Retry ${attempts}/3 · next try ${hh}:${mm}`;
}

/** Server-resolved heading `{title_name} — {episode_code} {episode_name}`,
 * trimmed sensibly; falls back to the filename basename when the payload
 * carries no labels (pre-integration server / orphan jobs). */
function serverHeading(job: DownloadJobOut): { heading: string; hasLabels: boolean } {
  const titleName = job.title_name?.trim() ?? "";
  const episodePart = [job.episode_code, job.episode_name]
    .map((part) => part?.trim() ?? "")
    .filter(Boolean)
    .join(" ");
  const heading = [titleName, episodePart].filter(Boolean).join(" — ");
  if (heading) return { heading, hasLabels: true };
  return { heading: basename(job.dest_path), hasLabels: false };
}

function finishedTime(job: DownloadJobOut): number {
  const raw = job.updated_at || job.created_at;
  const time = raw ? Date.parse(raw) : NaN;
  return Number.isFinite(time) ? time : 0;
}

/** Filename stem (basename minus extension), trimmed + lowercased for
 * redundancy compares. */
function normalizedStem(name: string | null | undefined): string {
  const base = basename(name ?? "");
  const dot = base.lastIndexOf(".");
  const stem = dot > 0 ? base.slice(0, dot) : base;
  return stem.trim().toLowerCase();
}

/**
 * Display-only Finished collapse (rows are untouched; Clear finished
 * still deletes every finished row). Input must be sorted newest-first
 * (finishedTime desc, then id desc): per episode only the latest
 * complete job shows (duplicate completes from e.g. import + download
 * collapse to one card), and its error jobs are hidden; for an episode
 * with no complete job, only the latest error job shows. Jobs with no
 * episode show all (no collapse key to trust — dest_path/id grouping
 * would invent identity the payload doesn't carry).
 */
function dedupeFinishedJobs(jobs: DownloadJobOut[]): DownloadJobOut[] {
  const completeEpisodeIds = new Set<number>();
  for (const job of jobs) {
    if (job.status === "complete" && job.episode_id != null) {
      completeEpisodeIds.add(job.episode_id);
    }
  }
  const seenCompleteEpisodes = new Set<number>();
  const seenErrorEpisodes = new Set<number>();
  return jobs.filter((job) => {
    if (job.episode_id == null) return true;
    if (job.status === "complete") {
      if (seenCompleteEpisodes.has(job.episode_id)) return false;
      seenCompleteEpisodes.add(job.episode_id);
      return true;
    }
    // error job for a known episode
    if (completeEpisodeIds.has(job.episode_id)) return false;
    if (seenErrorEpisodes.has(job.episode_id)) return false;
    seenErrorEpisodes.add(job.episode_id);
    return true;
  });
}

type PendingAction = "pause" | "resume" | "cancel" | "retry" | "play" | null;

interface JobCardProps {
  job: DownloadJobOut;
  thumbSrc: string | null;
  heading: string;
  hasLabels: boolean;
  busy: boolean;
  pendingAction: PendingAction;
  /** Total reorderable (queued+paused) jobs, for queue-end disables. */
  queueTotal?: number;
  /** Direction being moved for this job while its mutation is pending. */
  priorityDirection?: JobPriorityDirection | null;
  onPause: (job: DownloadJobOut) => void;
  onResume: (job: DownloadJobOut) => void;
  onCancel: (job: DownloadJobOut) => void;
  onRetry: (job: DownloadJobOut) => void;
  onPlay: (job: DownloadJobOut) => void;
  onPriority: (job: DownloadJobOut, direction: JobPriorityDirection) => void;
}

function JobCard({
  job,
  thumbSrc,
  heading,
  hasLabels,
  busy,
  pendingAction,
  queueTotal,
  priorityDirection = null,
  onPause,
  onResume,
  onCancel,
  onRetry,
  onPlay,
  onPriority,
}: JobCardProps) {
  const toast = useToast();
  const [thumbError, setThumbError] = useState(false);
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    setThumbError(false);
  }, [thumbSrc]);

  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(false), 2000);
    return () => clearTimeout(timer);
  }, [copied]);

  const handleCopyPath = async () => {
    if (!job.dest_path) return;
    try {
      await navigator.clipboard.writeText(job.dest_path);
      setCopied(true);
    } catch {
      toast.error("Could not copy the file path.");
    }
  };

  const percent = job.status === "complete" ? 100 : jobPercent(job);
  const eta = job.status === "active" ? jobEta(job) : null;
  const destBase = basename(job.dest_path);
  const destFolder = folderBasename(job.dest_path);
  // Suppress the muted filename line when it only repeats the heading:
  // dest stem matches the episode name (lowercased, extension stripped),
  // or the heading already ends with the dest stem.
  const destStem = normalizedStem(destBase);
  const episodeNameNorm = (job.episode_name ?? "").trim().toLowerCase();
  const filenameRedundant =
    destStem !== "" &&
    (destStem === episodeNameNorm ||
      destStem === normalizedStem(job.episode_name) ||
      heading.trim().toLowerCase().endsWith(destStem));
  const showFilename =
    hasLabels && destBase !== "" && destBase !== heading && !filenameRedundant;
  // "Season 01" folder meta is redundant with the S01.. episode code.
  const showDestFolder =
    destFolder !== "" && !/^Season \d+$/i.test(destFolder.trim());

  const queuePosition = job.queue_position ?? null;
  const isReorderable = job.status === "queued" || job.status === "paused";
  const showQueueControls =
    isReorderable && queuePosition != null && queuePosition > 0;
  const queueText =
    isReorderable && queuePosition != null && queuePosition > 0
      ? `#${queuePosition} in queue`
      : null;
  const moveCode = job.episode_code?.trim() || heading;
  const retryText = retryLabel(job);

  const metaParts = [
    job.status === "active" && job.download_speed_bps > 0
      ? formatSpeed(job.download_speed_bps)
      : null,
    eta,
    queueText,
    `${formatBytes(job.bytes_downloaded)}${
      job.total_bytes != null ? ` of ${formatBytes(job.total_bytes)}` : ""
    }`,
    showDestFolder ? destFolder : null,
  ].filter(Boolean);

  return (
    <li className="flex gap-3 rounded-lg border border-border bg-surface p-3 sm:gap-4 sm:p-4">
      <div
        aria-hidden="true"
        className="aspect-video w-24 shrink-0 self-start overflow-hidden rounded-md bg-surface2 sm:w-28"
      >
        {thumbSrc && !thumbError ? (
          <img
            src={thumbSrc}
            alt=""
            loading="lazy"
            onError={() => setThumbError(true)}
            className="h-full w-full object-cover"
          />
        ) : (
          <div className="flex h-full w-full items-center justify-center">
            <Film aria-hidden="true" className="size-6 text-muted" />
          </div>
        )}
      </div>

      <div className="min-w-0 flex-1 space-y-2">
        <div className="flex items-start justify-between gap-3">
          <div className="min-w-0">
            <Link
              to={`/title/${job.title_id}`}
              className="block truncate text-sm font-medium text-text hover:text-accent focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
              title={heading}
            >
              {heading}
            </Link>
            {showFilename ? (
              <p className="truncate text-xs text-muted" title={job.dest_path}>
                {destBase}
              </p>
            ) : null}
          </div>
          <span
            className={`shrink-0 rounded-full border bg-surface2 px-2.5 py-1 text-xs font-medium ${STATUS_PILL[job.status]}`}
          >
            {STATUS_LABEL[job.status]}
          </span>
        </div>

        <div className="flex items-center gap-2">
          <div
            role="progressbar"
            aria-label={`Download progress for ${heading}`}
            aria-valuemin={0}
            aria-valuemax={100}
            aria-valuenow={percent == null ? undefined : Math.round(percent)}
            aria-valuetext={
              percent == null ? "Unknown progress" : `${Math.round(percent)}%`
            }
            className="h-2 flex-1 overflow-hidden rounded-full bg-surface2"
          >
            <div
              className={`h-full rounded-full ${STATUS_BAR[job.status]} ${
                percent == null
                  ? "w-full animate-pulse opacity-60 motion-reduce:animate-none"
                  : "transition-[width]"
              }`}
              style={percent == null ? undefined : { width: `${percent}%` }}
            />
          </div>
          {percent != null ? (
            <span className="w-10 shrink-0 text-right text-xs text-muted tabular-nums">
              {Math.round(percent)}%
            </span>
          ) : null}
        </div>

        <p className="truncate text-xs text-muted" title={metaParts.join(" · ")}>
          {metaParts.join(" · ")}
        </p>

        {job.error ? (
          <p className="text-sm text-danger">{job.error}</p>
        ) : null}

        {retryText ? (
          <p className="text-xs text-muted">{retryText}</p>
        ) : null}

        <div className="flex flex-wrap justify-end gap-2">
          {showQueueControls ? (
            <>
              <Button
                variant="ghost"
                size="sm"
                loading={priorityDirection === "up"}
                disabled={
                  busy ||
                  priorityDirection != null ||
                  queuePosition === 1 ||
                  queueTotal == null
                }
                onClick={() => onPriority(job, "up")}
                aria-label={`Move ${moveCode} up in queue`}
                title="Move up in queue"
                icon={<ArrowUp aria-hidden="true" className="size-3.5" />}
                className="min-w-11 px-2"
              />
              <Button
                variant="ghost"
                size="sm"
                loading={priorityDirection === "down"}
                disabled={
                  busy ||
                  priorityDirection != null ||
                  queueTotal == null ||
                  queuePosition >= queueTotal
                }
                onClick={() => onPriority(job, "down")}
                aria-label={`Move ${moveCode} down in queue`}
                title="Move down in queue"
                icon={<ArrowDown aria-hidden="true" className="size-3.5" />}
                className="min-w-11 px-2"
              />
            </>
          ) : null}
          {job.status === "active" && (
            <Button
              variant="secondary"
              size="sm"
              loading={pendingAction === "pause"}
              disabled={busy}
              onClick={() => onPause(job)}
              icon={<Pause aria-hidden="true" className="size-3.5" />}
            >
              Pause
            </Button>
          )}
          {job.status === "paused" && (
            <Button
              variant="secondary"
              size="sm"
              loading={pendingAction === "resume"}
              disabled={busy}
              onClick={() => onResume(job)}
              icon={<Play aria-hidden="true" className="size-3.5" />}
            >
              Resume
            </Button>
          )}
          {(job.status === "queued" ||
            job.status === "active" ||
            job.status === "paused") && (
            <Button
              variant="ghost"
              size="sm"
              loading={pendingAction === "cancel"}
              disabled={busy}
              onClick={() => onCancel(job)}
              icon={<X aria-hidden="true" className="size-3.5" />}
            >
              Cancel
            </Button>
          )}
          {job.status === "error" && (
            <Button
              variant="danger"
              size="sm"
              loading={pendingAction === "retry"}
              disabled={busy}
              onClick={() => onRetry(job)}
              icon={<RotateCcw aria-hidden="true" className="size-3.5" />}
            >
              Retry
            </Button>
          )}
          {job.status === "complete" && job.episode_id != null && (
            <Button
              variant="primary"
              size="sm"
              loading={pendingAction === "play"}
              disabled={busy}
              onClick={() => onPlay(job)}
              aria-label={`Play ${heading} in your player`}
              icon={
                <Play
                  aria-hidden="true"
                  className="size-4 shrink-0 fill-current"
                />
              }
            >
              {pendingAction === "play" ? "Starting…" : "Play"}
            </Button>
          )}
          {(job.status === "complete" || job.status === "error") &&
            job.dest_path && (
              <Button
                variant="ghost"
                size="sm"
                disabled={busy}
                onClick={() => void handleCopyPath()}
                aria-label={`Copy file path for ${heading}`}
                title="Copy file path"
                icon={
                  copied ? (
                    <Check aria-hidden="true" className="size-3.5 text-success" />
                  ) : (
                    <Copy aria-hidden="true" className="size-3.5" />
                  )
                }
              />
            )}
        </div>
      </div>
    </li>
  );
}

interface LimitsPanelProps {
  onError: (detail: string | null) => void;
}

function LimitsPanel({ onError }: LimitsPanelProps) {
  const limitsQuery = useDownloadLimits();
  const statsQuery = useLibraryStats();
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

  // Derived active preset: highlights only while the field exactly matches.
  const activePreset = SPEED_PRESETS.some((preset) => preset.value === kbps)
    ? kbps
    : "";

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
    "mt-1 h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50 sm:h-10";
  const selectClass =
    "h-11 w-full appearance-none rounded-md border border-border bg-surface2 py-2 pr-10 pl-3 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50 sm:h-10";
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
        <>
          <div className="space-y-2">
            <span className="block text-xs font-medium text-muted">
              Speed preset
            </span>
            <SegmentedControl
              options={[...SPEED_PRESETS]}
              value={activePreset}
              onChange={(value) => setKbps(value)}
              ariaLabel="Speed limit presets"
              className="flex flex-wrap"
            />
          </div>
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
              <span className="relative mt-1 block">
                <select
                  value={concurrent}
                  onChange={(event) => setConcurrent(event.target.value)}
                  className={selectClass}
                >
                  {[1, 2, 3, 4].map((value) => (
                    <option key={value} value={value}>
                      {value}
                    </option>
                  ))}
                </select>
                <ChevronDown
                  aria-hidden="true"
                  className="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-muted"
                />
              </span>
            </label>
            <label className={labelClass}>
              Connections per file
              <span className="relative mt-1 block">
                <select
                  value={connections}
                  onChange={(event) => setConnections(event.target.value)}
                  className={selectClass}
                >
                  {Array.from({ length: 16 }, (_, i) => i + 1).map((value) => (
                    <option key={value} value={value}>
                      {value}
                    </option>
                  ))}
                </select>
                <ChevronDown
                  aria-hidden="true"
                  className="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-muted"
                />
              </span>
              <span className="mt-1 block font-normal">Range 1–16.</span>
            </label>
          </div>
        </>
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

      <div className="flex flex-wrap items-center gap-3">
        <Button
          type="submit"
          variant="primary"
          loading={update.isPending}
          disabled={update.isPending || limitsQuery.isPending}
        >
          {update.isPending ? "Saving..." : "Save limits"}
        </Button>
        {statsQuery.data ? (
          <p className="text-xs text-muted">
            Free space: {formatBytes(statsQuery.data.free_bytes)}
          </p>
        ) : null}
      </div>
    </form>
  );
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

function SettingsPanel() {
  const settingsQuery = useSettings();
  const updateQuery = useUpdateCheck();
  const updatePlayer = useUpdatePlayer();
  const testPlayer = useTestPlayer();
  const updateLibrary = useUpdateLibrary();
  const updateTmdb = useTmdbKey();
  const checkNow = useUpdateCheckNow();
  const setUpdateEnabled = useSetUpdateCheckEnabled();
  const toast = useToast();
  const [synced, setSynced] = useState(false);
  const [mode, setMode] = useState("auto");
  const [playerPath, setPlayerPath] = useState("");
  const [libraryPath, setLibraryPath] = useState("");
  const [tmdbKey, setTmdbKey] = useState("");
  const [playerMessage, setPlayerMessage] = useState<string | null>(null);
  const [playerError, setPlayerError] = useState<string | null>(null);
  const [testResult, setTestResult] = useState<PlayerTestOut | null>(null);
  const [libraryMessage, setLibraryMessage] = useState<string | null>(null);
  const [libraryError, setLibraryError] = useState<string | null>(null);
  const [tmdbMessage, setTmdbMessage] = useState<string | null>(null);
  const [tmdbError, setTmdbError] = useState<string | null>(null);
  const [checkError, setCheckError] = useState<string | null>(null);

  // Seed the editable fields once from the loaded settings; afterwards the
  // cache merges PATCH responses, so later refetches must not snap the
  // user's in-progress edits back to the pre-restart singleton values.
  useEffect(() => {
    if (settingsQuery.data && !synced) {
      setMode(settingsQuery.data.player_mode);
      setPlayerPath(settingsQuery.data.player_path ?? "");
      setLibraryPath(settingsQuery.data.library_path);
      setSynced(true);
    }
  }, [settingsQuery.data, synced]);

  const detailOf = (error: Error, fallback: string) =>
    error instanceof ApiError ? error.detail : error.message || fallback;

  const handleSavePlayer = (event: React.FormEvent) => {
    event.preventDefault();
    setPlayerMessage(null);
    setPlayerError(null);
    updatePlayer.mutate(
      { mode, player_path: playerPath.trim() || null },
      {
        onSuccess: () => {
          setPlayerMessage("Player settings saved — restart CircleFlix to apply.");
          toast.success("Player settings saved");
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
          toast.success("Library path saved");
        },
        onError: (error) => setLibraryError(detailOf(error, "Could not save the library path.")),
      },
    );
  };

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
          toast.success(result.configured ? "TMDB key saved" : "TMDB key cleared");
        },
        onError: (error) => setTmdbError(detailOf(error, "Could not save the TMDB key.")),
      },
    );
  };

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

  const inputClass =
    "mt-1 h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50 sm:h-10";
  const selectClass =
    "h-11 w-full appearance-none rounded-md border border-border bg-surface2 py-2 pr-10 pl-3 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50 sm:h-10";
  const labelClass = "block text-xs font-medium text-muted";
  const groupTitleClass = "text-sm font-semibold text-text";

  const detected = settingsQuery.data?.detected;
  // Headline comes from the effective detection: a tracked binary names the
  // player actually used (named mode/PATH/probe hits have no default_player).
  // The OS-association default is shown only as a system-default attribution.
  const labelForPlayer = (player: string) =>
    DETECTED_PLAYER_LABEL[player] ?? player;
  const nameFromBinary = (binary: string): string => {
    const base = (binary.split(/[\\/]/).filter(Boolean).pop() ?? binary)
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
  const playerPathPlaceholder = detected?.binary ?? "Path to player executable";
  const updateEnabled = updateQuery.data?.enabled ?? false;

  return (
    <section
      aria-label="Player and library settings"
      className="space-y-6 rounded-lg border border-border bg-surface p-4"
    >
      <div className="flex items-center gap-2">
        <SettingsIcon aria-hidden="true" className="size-5 text-accent" />
        <h2 className="text-base font-semibold text-text">Player &amp; library</h2>
      </div>

      {settingsQuery.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : settingsQuery.isError ? (
        <ErrorState
          message={settingsQuery.error.message || "Could not load settings."}
          onRetry={() => void settingsQuery.refetch()}
        />
      ) : (
        <>
          <form onSubmit={handleSavePlayer} className="space-y-4">
            <h3 className={groupTitleClass}>Player</h3>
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
            {systemDefaultLabel ? (
              <p className="text-xs text-muted">
                System default: {systemDefaultLabel}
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
                <span className="relative mt-1 block">
                  <select
                    value={mode}
                    onChange={(event) => setMode(event.target.value)}
                    className={selectClass}
                  >
                    <option value="auto">Auto</option>
                    <option value="vlc">VLC</option>
                    <option value="mpv">mpv</option>
                    <option value="mpc">MPC</option>
                    <option value="none">None</option>
                  </select>
                  <ChevronDown
                    aria-hidden="true"
                    className="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-muted"
                  />
                </span>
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
                variant="primary"
                loading={updatePlayer.isPending}
                disabled={updatePlayer.isPending}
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

          <form
            onSubmit={handleSaveLibrary}
            className="space-y-4 border-t border-border pt-4"
          >
            <h3 className={groupTitleClass}>Library</h3>
            <div>
              <p className="text-xs text-muted">Current library path</p>
              <p
                className="mt-1 truncate font-mono text-sm text-text"
                title={settingsQuery.data?.library_path}
              >
                {settingsQuery.data?.library_path}
              </p>
            </div>
            <label className={labelClass}>
              New library path
              <input
                type="text"
                value={libraryPath}
                onChange={(event) => setLibraryPath(event.target.value)}
                className={`${inputClass} font-mono`}
              />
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
            <Button
              type="submit"
              variant="primary"
              loading={updateLibrary.isPending}
              disabled={updateLibrary.isPending}
            >
              {updateLibrary.isPending ? "Saving..." : "Save library path"}
            </Button>
          </form>

          <form
            onSubmit={(event) => {
              event.preventDefault();
              handleSaveTmdb(false);
            }}
            className="space-y-4 border-t border-border pt-4"
          >
            <h3 className={groupTitleClass}>TMDB API key</h3>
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
                variant="primary"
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

          <div className="space-y-4 border-t border-border pt-4">
            <h3 className={groupTitleClass}>Updates</h3>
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
                  className={`inline-flex h-6 w-11 items-center rounded-full border px-0.5 transition duration-200 ease-out motion-reduce:transition-none ${
                    updateEnabled ? "border-accent bg-accent" : "border-border bg-surface2"
                  }`}
                >
                  <span
                    className={`size-5 rounded-full transition-transform duration-200 ease-out motion-reduce:transition-none ${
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
        </>
      )}
    </section>
  );
}

function SectionHeading({ title, count }: { title: string; count: number }) {
  return (
    <h2 className="text-lg font-semibold text-text">
      {title} <span className="font-normal text-muted">· {count}</span>
    </h2>
  );
}

export function DownloadsPage() {
  const queryClient = useQueryClient();
  const toast = useToast();
  const { jobs: liveJobs, isPending, loadError } = useLiveJobs();
  const statsQuery = useLibraryStats();
  const titlesQuery = useTitles();
  const [actionError, setActionError] = useState<string | null>(null);
  const pauseJob = usePauseJob();
  const resumeJob = useResumeJob();
  const cancelJob = useCancelJob();
  const retryJob = useRetryJob();
  const openEpisode = useOpenEpisodeJob();
  const clearFinished = useClearFinished();
  const deleteWatched = useDeleteWatchedFiles();
  const [deleteWatchedOpen, setDeleteWatchedOpen] = useState(false);
  const pauseAll = usePauseAll();
  const resumeAll = useResumeAll();
  const setPriority = useSetJobPriority();
  const limitsQuery = useDownloadLimits();
  const queuePaused = limitsQuery.data?.queue_paused ?? false;

  const handleControlError = (error: Error) =>
    setActionError(
      error instanceof ApiError
        ? error.detail
        : error.message || "Download action failed.",
    );

  const pendingActionFor = (job: DownloadJobOut): PendingAction => {
    if (pauseJob.isPending && pauseJob.variables === job.id) return "pause";
    if (resumeJob.isPending && resumeJob.variables === job.id) return "resume";
    if (cancelJob.isPending && cancelJob.variables === job.id) return "cancel";
    if (retryJob.isPending && retryJob.variables === job.id) return "retry";
    if (
      openEpisode.isPending &&
      job.episode_id != null &&
      openEpisode.variables === job.episode_id
    ) {
      return "play";
    }
    return null;
  };

  const downloadingJobs = useMemo(
    () =>
      liveJobs
        .filter((job) => job.status === "active" || job.status === "paused")
        .sort((a, b) => a.id - b.id),
    [liveJobs],
  );
  const queuedJobs = useMemo(
    () =>
      liveJobs
        .filter((job) => job.status === "queued")
        .sort((a, b) => {
          const pa = a.queue_position ?? Number.MAX_SAFE_INTEGER;
          const pb = b.queue_position ?? Number.MAX_SAFE_INTEGER;
          return pa !== pb ? pa - pb : a.id - b.id;
        }),
    [liveJobs],
  );
  const queueTotal = useMemo(
    () =>
      liveJobs.filter(
        (job) => job.status === "queued" || job.status === "paused",
      ).length,
    [liveJobs],
  );
  const aggregateSpeedBps = useMemo(
    () =>
      liveJobs
        .filter((job) => job.status === "active")
        .reduce((sum, job) => sum + (job.download_speed_bps || 0), 0),
    [liveJobs],
  );
  const finishedJobs = useMemo(
    () =>
      liveJobs
        .filter(
          (job) => job.status === "complete" || job.status === "error",
        )
        .sort((a, b) => {
          const diff = finishedTime(b) - finishedTime(a);
          return diff !== 0 ? diff : b.id - a.id;
        }),
    [liveJobs],
  );
  // Display collapse only — raw finishedJobs still drives Clear finished.
  const displayedFinishedJobs = useMemo(
    () => dedupeFinishedJobs(finishedJobs),
    [finishedJobs],
  );

  const titlePosterById = useMemo(() => {
    const map = new Map<number, string | null>();
    for (const title of titlesQuery.data ?? []) {
      map.set(title.id, posterUrl(title));
    }
    return map;
  }, [titlesQuery.data]);

  const thumbSrcFor = (job: DownloadJobOut): string | null => {
    // Server-resolved thumb (episode thumb ?? title poster ?? null) wins
    // whenever the field is present — including explicit null. The cache
    // lookup below is only a transition fallback for payloads that
    // predate the field (absent/undefined).
    if (job.thumb_relpath !== undefined) {
      return artworkUrl(job.thumb_relpath);
    }
    if (job.episode_id != null) {
      const cached = queryClient.getQueryData<TitleDetailOut>(
        titleQueryKey(job.title_id),
      );
      const episode = cached?.episodes.find((e) => e.id === job.episode_id);
      const thumb = artworkUrl(episode?.thumb_relpath);
      if (thumb) return thumb;
    }
    return titlePosterById.get(job.title_id) ?? null;
  };

  const handlePlay = (job: DownloadJobOut) => {
    if (job.episode_id == null) return;
    openEpisode.mutate(job.episode_id, {
      onError: (error) =>
        toast.error(
          error instanceof ApiError
            ? error.detail
            : error.message || "Could not play this episode.",
        ),
    });
  };

  const handleClearFinished = () => {
    setActionError(null);
    clearFinished.mutate(undefined, {
      onSuccess: (result) => {
        const deleted = result.deleted ?? 0;
        toast.success(
          `Cleared ${deleted} finished job${deleted === 1 ? "" : "s"}`,
        );
      },
      onError: handleControlError,
    });
  };

  const handleConfirmDeleteWatched = () => {
    deleteWatched.mutate(
      {},
      {
        onSuccess: (result) => {
          setDeleteWatchedOpen(false);
          toast.success(
            `Deleted ${result.deleted_files} watched file${
              result.deleted_files === 1 ? "" : "s"
            } · freed ${formatBytes(result.freed_bytes)}`,
          );
        },
        onError: (error) =>
          toast.error(
            error instanceof ApiError
              ? error.detail
              : error.message || "Could not delete watched files.",
          ),
      },
    );
  };

  const handlePauseAll = () => {
    setActionError(null);
    pauseAll.mutate(undefined, {
      onSuccess: () => toast.success("Queue paused"),
      onError: handleControlError,
    });
  };

  const handleResumeAll = () => {
    setActionError(null);
    resumeAll.mutate(undefined, {
      onSuccess: (result) => {
        const resumed = result.resumed ?? 0;
        toast.success(
          resumed > 0
            ? `Queue resumed · ${resumed} resumed`
            : "Queue resumed",
        );
      },
      onError: handleControlError,
    });
  };

  const handlePriority = (
    job: DownloadJobOut,
    direction: JobPriorityDirection,
  ) => {
    setPriority.mutate(
      { jobId: job.id, direction },
      {
        onError: (error) =>
          toast.error(
            error instanceof ApiError
              ? error.detail
              : error.message || "Could not move this job in the queue.",
          ),
      },
    );
  };

  const priorityDirectionFor = (
    job: DownloadJobOut,
  ): JobPriorityDirection | null => {
    if (
      setPriority.isPending &&
      setPriority.variables?.jobId === job.id
    ) {
      return setPriority.variables.direction;
    }
    return null;
  };

  const renderJob = (job: DownloadJobOut) => {
    const { heading, hasLabels } = serverHeading(job);
    const pendingAction = pendingActionFor(job);
    const priorityDirection = priorityDirectionFor(job);
    return (
      <JobCard
        key={job.id}
        job={job}
        thumbSrc={thumbSrcFor(job)}
        heading={heading}
        hasLabels={hasLabels}
        busy={pendingAction !== null || priorityDirection !== null}
        pendingAction={pendingAction}
        queueTotal={queueTotal}
        priorityDirection={priorityDirection}
        onPause={(j) => pauseJob.mutate(j.id, { onError: handleControlError })}
        onResume={(j) =>
          resumeJob.mutate(j.id, {
            onSuccess: (result) =>
              toast.success(
                resumeSuccessMessage(result, serverHeading(result).heading),
              ),
            onError: handleControlError,
          })
        }
        onCancel={(j) =>
          cancelJob.mutate(j.id, { onError: handleControlError })
        }
        onRetry={(j) => retryJob.mutate(j.id, { onError: handleControlError })}
        onPlay={handlePlay}
        onPriority={handlePriority}
      />
    );
  };

  if (isPending) {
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

  if (loadError) {
    return (
      <div className="space-y-6">
        <ErrorState
          message={loadError.message || "Could not load downloads."}
          onRetry={() =>
            void queryClient.invalidateQueries({ queryKey: ["downloads"] })
          }
        />
        <LimitsPanel onError={setActionError} />
          <SettingsPanel />
      </div>
    );
  }

  const stats = statsQuery.data;
  // Tolerate the pre-integration server (fields absent -> hidden).
  const watchedDownloadedCount = stats?.watched_downloaded_count ?? 0;
  const watchedDownloadedBytes = stats?.watched_downloaded_bytes ?? 0;
  const deleteWatchedError = deleteWatched.error
    ? deleteWatched.error instanceof ApiError
      ? deleteWatched.error.detail
      : deleteWatched.error.message
    : null;
  const usagePercent = stats
    ? (() => {
        const denom =
          stats.total_bytes - stats.free_bytes + stats.library_bytes;
        return denom > 0
          ? Math.min(100, (stats.library_bytes / denom) * 100)
          : 0;
      })()
    : 0;
  const isEmpty =
    downloadingJobs.length === 0 &&
    queuedJobs.length === 0 &&
    finishedJobs.length === 0;
  const hasPausable = downloadingJobs.length + queuedJobs.length > 0;
  const hasResumable =
    queuePaused ||
    downloadingJobs.some((job) => job.status === "paused");

  return (
    <section className="space-y-6">
      <div className="space-y-1.5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <h1 className="text-lg font-semibold text-text">Downloads</h1>
          <div className="flex flex-wrap items-center gap-2">
            {aggregateSpeedBps > 0 ? (
              <span className="text-xs text-muted tabular-nums">
                {formatSpeed(aggregateSpeedBps)}
              </span>
            ) : null}
            {queuePaused ? (
              <Button
                variant="primary"
                size="sm"
                loading={resumeAll.isPending}
                disabled={resumeAll.isPending || !hasResumable}
                onClick={handleResumeAll}
                icon={
                  <Play
                    aria-hidden="true"
                    className="size-3.5 shrink-0 fill-current"
                  />
                }
              >
                Resume all
              </Button>
            ) : (
              <Button
                variant="secondary"
                size="sm"
                loading={pauseAll.isPending}
                disabled={pauseAll.isPending || !hasPausable}
                onClick={handlePauseAll}
                icon={<Pause aria-hidden="true" className="size-3.5" />}
              >
                Pause all
              </Button>
            )}
            {finishedJobs.length > 0 ? (
              <Button
                variant="ghost"
                size="sm"
                loading={clearFinished.isPending}
                disabled={clearFinished.isPending}
                onClick={handleClearFinished}
              >
                Clear finished
              </Button>
            ) : null}
          </div>
        </div>
        {queuePaused ? (
          <p
            role="status"
            className="rounded-md border border-accent/40 bg-surface px-3 py-2 text-sm text-accent"
          >
            Queue paused — downloads resume when you press Resume all
          </p>
        ) : null}
        {stats ? (
          <>
            <p className="text-xs text-muted">
              {formatBytes(stats.library_bytes)} in library ·{" "}
              {formatBytes(stats.free_bytes)} free
            </p>
            <div
              aria-hidden="true"
              className="h-1.5 w-full max-w-xs overflow-hidden rounded-full bg-surface2"
            >
              <div
                className="h-full rounded-full bg-accent"
                style={{ width: `${usagePercent}%` }}
              />
            </div>
            {watchedDownloadedCount > 0 ? (
              <div className="flex flex-wrap items-center gap-2">
                <p className="text-xs text-muted">
                  Watched files take {formatBytes(watchedDownloadedBytes)}
                </p>
                <Button
                  id="delete-watched-files-trigger"
                  variant="ghost"
                  size="sm"
                  icon={<Trash2 aria-hidden="true" className="size-3.5" />}
                  onClick={() => {
                    deleteWatched.reset();
                    setDeleteWatchedOpen(true);
                  }}
                >
                  Delete watched files
                </Button>
              </div>
            ) : null}
          </>
        ) : null}
      </div>

      {actionError ? (
        <div
          role="alert"
          className="flex items-start gap-2 rounded-md border border-danger bg-surface px-3 py-2 text-sm text-danger"
        >
          <AlertCircle aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <span>{actionError}</span>
        </div>
      ) : null}

      {isEmpty ? (
        <>
          <EmptyState
            title="No downloads yet"
            message="Downloads you start will appear here."
          />
          <LimitsPanel onError={setActionError} />
          <SettingsPanel />
        </>
      ) : (
        <>
          {downloadingJobs.length > 0 ? (
            <section aria-label="Downloading" className="space-y-3">
              <SectionHeading
                title="Downloading"
                count={downloadingJobs.length}
              />
              <ul className="space-y-3">{downloadingJobs.map(renderJob)}</ul>
            </section>
          ) : null}

          {queuedJobs.length > 0 ? (
            <section aria-label="Queued" className="space-y-3">
              <SectionHeading title="Queued" count={queuedJobs.length} />
              <ul className="space-y-3">{queuedJobs.map(renderJob)}</ul>
            </section>
          ) : null}

          {displayedFinishedJobs.length > 0 ? (
            <section aria-label="Finished" className="space-y-3">
              <SectionHeading
                title="Finished"
                count={displayedFinishedJobs.length}
              />
              <ul className="space-y-3">
                {displayedFinishedJobs.map(renderJob)}
              </ul>
            </section>
          ) : null}

          <LimitsPanel onError={setActionError} />
          <SettingsPanel />
        </>
      )}

      <DeleteWatchedDialog
        open={deleteWatchedOpen}
        onClose={() => setDeleteWatchedOpen(false)}
        count={watchedDownloadedCount}
        bytes={watchedDownloadedBytes}
        triggerId="delete-watched-files-trigger"
        pending={deleteWatched.isPending}
        error={deleteWatchedError}
        onConfirm={handleConfirmDeleteWatched}
      />
    </section>
  );
}
