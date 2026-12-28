import { useMutation, useQueryClient } from "@tanstack/react-query";
import {
  AlertCircle,
  Check,
  ChevronDown,
  Copy,
  Film,
  Gauge,
  GripVertical,
  HardDrive,
  Pause,
  Play,
  RotateCcw,
  FileX,
  X,
} from "lucide-react";
import {
  AnimatePresence,
  Reorder,
  motion,
  useDragControls,
} from "motion/react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";

import { DUR, EASE, SPRING } from "../lib/motion";
import { SavedNote } from "../components/SettingsPanels";
import { Link } from "react-router-dom";

import {
  ApiError,
  api,
  apiErrorDetail,
  type DeleteFilesScope,
  type DownloadJobOut,
  type JobPriorityDirection,
  type LibraryStatsOut,
  type TitleDetailOut,
  type TitleOut,
} from "../api/client";
import {
  titleQueryKey,
  useCancelJob,
  useClearFinished,
  useDeleteFiles,
  useDownloadLimits,
  useLibraryMigration,
  useMoveJournals,
  useUndoMoveJournal,
  useLibraryStats,
  useOpenEpisodeJob,
  usePauseAll,
  usePauseJob,
  useResumeAll,
  useResumeJob,
  useRetryJob,
  useMoveJobToPosition,
  useSetJobPriority,
  useTitles,
  useUpdateDownloadLimits,
} from "../api/hooks";
import { useLiveJobs } from "../api/liveJobs";
import { Button } from "../components/Button";
import { ProgressBar } from "../components/ProgressBar";
import { RadixSelect } from "../components/select";
import { DeleteFilesDialog } from "../components/DeleteFilesDialog";
import { DialogShell } from "../components/dialog";
import { useDialogHistoryGuard } from "../lib/useDialogHistoryGuard";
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
  titlePath,
} from "../lib/format";
import { useSpatialGrid } from "../lib/useSpatialGrid";

const STATUS_LABEL: Record<DownloadJobOut["status"], string> = {
  active: "Downloading",
  queued: "Queued",
  paused: "Paused",
  complete: "Complete",
  error: "Error",
};

// Soft-fill status chips (maintainer-approved 2026-12-19, superseding
// the outline-pill scheme): paused/error get token soft fills with
// same-hue 600 labels; queued stays neutral. Active/complete render
// no pill — live speed/bar and the check disc carry those states,
// with an sr-only status retained for assistive tech.
const STATUS_PILL: Record<DownloadJobOut["status"], string> = {
  active: "",
  queued: "border-border bg-surface2 font-medium text-muted",
  paused: "border-transparent bg-accent-soft font-semibold text-accent-text",
  complete: "",
  error: "border-transparent bg-danger-soft font-semibold text-danger",
};

const STATUS_BAR: Record<DownloadJobOut["status"], string> = {
  active: "bg-success",
  queued: "bg-muted",
  paused: "bg-muted",
  complete: "bg-success",
  error: "bg-danger/40",
};

/** Speed-limit presets (KB/s). Derived active state: a preset is active
 * only while the kbps field exactly equals its value, so manual edits
 * clear the highlight with no separate state. */
const SPEED_PRESETS = [
  { value: "0", label: "No limit" },
  { value: "2", label: "2 MB/s" },
  { value: "5", label: "5 MB/s" },
  { value: "10", label: "10 MB/s" },
] as const;

/** Server KB/s -> MB/s display string (0 = unlimited). */
function kbpsToMbps(kbps: number): string {
  if (kbps <= 0) return "0";
  return (kbps / 1024).toFixed(3).replace(/\.?0+$/, "");
}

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

/** Scheduler order: unified queue position, then creation id. */
function byQueuePosition(a: DownloadJobOut, b: DownloadJobOut): number {
  const pa = a.queue_position ?? Number.MAX_SAFE_INTEGER;
  const pb = b.queue_position ?? Number.MAX_SAFE_INTEGER;
  return pa !== pb ? pa - pb : a.id - b.id;
}

interface JobCardProps {
  job: DownloadJobOut;
  title: TitleOut | null;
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
  /** Rendered inside a Reorder.Group: root becomes Reorder.Item. */
  inReorderGroup?: boolean;
  onDragStart?: () => void;
  onDragEnd?: () => void;
}

function JobCard({
  job,
  title,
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
  inReorderGroup = false,
  onDragStart,
  onDragEnd,
}: JobCardProps) {
  const toast = useToast();
  const dragControls = useDragControls();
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
  const destFolder = folderBasename(job.dest_path);
  // "Season 01" folder meta is redundant with the S01.. episode code.
  const showDestFolder =
    destFolder !== "" && !/^Season \d+$/i.test(destFolder.trim());

  const queuePosition = job.queue_position ?? null;
  const isReorderable = job.status === "queued" || job.status === "paused";
  const queueText =
    isReorderable && queuePosition != null && queuePosition > 0
      ? `#${queuePosition} in queue`
      : null;
  const moveCode = job.episode_code?.trim() || heading;
  const retryText = retryLabel(job);

  const activeLeadParts =
    job.status === "active"
      ? [
          "Downloading",
          job.download_speed_bps > 0
            ? formatSpeed(job.download_speed_bps)
            : null,
          eta,
        ].filter((part): part is string => Boolean(part))
      : [];
  const metaParts = [
    job.status === "complete" ? "Complete" : null,
    queueText,
    `${formatBytes(job.bytes_downloaded)}${
      job.total_bytes != null ? ` of ${formatBytes(job.total_bytes)}` : ""
    }`,
    showDestFolder ? destFolder : null,
  ].filter(Boolean);

  const showGrip =
    isReorderable && queueTotal != null && queueTotal > 1 && inReorderGroup;
  // Queue cards (active or waiting) always reserve the grip column so
  // a job starting/finishing never shifts the card content sideways;
  // finished/error cards live in a separate list and keep no slot.
  const showGhostGrip =
    !showGrip && job.status !== "complete" && job.status !== "error";
  const body = (
    <>
      <div className="flex gap-3 sm:gap-4">
      {showGrip ? (
        <button
          type="button"
          aria-label={`Drag to reorder ${moveCode}${queuePosition != null ? ` (position ${queuePosition})` : ""}, or use arrow keys`}
          data-grip-job={job.id}
          title="Drag or use arrow keys to reorder"
          disabled={busy || priorityDirection != null}
          onKeyDown={(event) => {
            if (busy || priorityDirection != null) return;
            const afterMove = () => {
              // Keep keyboard focus on THIS job's grip after the list
              // reorders (mirrors the Settings language lists).
              requestAnimationFrame(() => {
                document
                  .querySelector<HTMLElement>(`[data-grip-job="${job.id}"]`)
                  ?.focus({ preventScroll: true });
              });
            };
            if (event.key === "ArrowUp" && queuePosition != null && queuePosition > 1) {
              event.preventDefault();
              event.stopPropagation();
              onPriority(job, "up");
              afterMove();
            } else if (
              event.key === "ArrowDown" &&
              queuePosition != null &&
              queueTotal != null &&
              queuePosition < queueTotal
            ) {
              event.preventDefault();
              event.stopPropagation();
              onPriority(job, "down");
              afterMove();
            }
          }}
          onPointerDown={(event) => {
            event.preventDefault();
            onDragStart?.();
            void dragControls.start(event);
          }}
          className="-ml-2 flex min-h-11 min-w-11 shrink-0 touch-none cursor-grab sm:-ml-1 sm:min-w-12 items-center justify-center self-stretch rounded-md text-muted transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text active:cursor-grabbing"
        >
          <GripVertical aria-hidden="true" className="size-6 shrink-0" />
        </button>
      ) : showGhostGrip ? (
        <span
          aria-hidden="true"
          className="-ml-2 flex min-w-11 shrink-0 items-center justify-center self-stretch text-muted opacity-40 sm:-ml-1 sm:min-w-12"
        >
          <GripVertical className="size-6 shrink-0" />
        </span>
      ) : null}
      <div
        aria-hidden="true"
        className="aspect-video w-[clamp(3.5rem,8vw,6rem)] shrink-0 self-start overflow-hidden rounded-md bg-surface2"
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
              data-rove=""
              to={title ? titlePath(title) : `/title/${job.title_id}`}
              className="block text-sm font-medium break-words text-text hover:text-accent-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text line-clamp-2 sm:truncate"
              title={heading}
            >
              {heading}
            </Link>
          </div>
          {job.status === "complete" ? (
            <span
              aria-hidden="true"
              className="flex size-6 shrink-0 items-center justify-center rounded-full bg-success text-bg shadow-sm ring-1 ring-black/30"
            >
              <Check aria-hidden="true" className="size-3.5" strokeWidth={3} />
            </span>
          ) : null}
          {STATUS_PILL[job.status] ? (
            <span
              className={`shrink-0 rounded-full border px-2.5 py-1 text-xs ${STATUS_PILL[job.status]}`}
            >
              {STATUS_LABEL[job.status]}
            </span>
          ) : (
            <span className="sr-only">
              Status: {STATUS_LABEL[job.status]}
            </span>
          )}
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
              className={`h-full w-full origin-left rounded-full ${STATUS_BAR[job.status]} ${
                percent == null
                  ? "cf-skeleton opacity-60 motion-reduce:animate-none"
                  : "transition-transform duration-200 ease-linear motion-reduce:transition-none"
              }`}
              style={
                percent == null
                  ? undefined
                  : { transform: `scaleX(${Math.max(0, Math.min(1, percent / 100))})` }
              }
            />
          </div>
          {percent != null ? (
            <span className="w-10 shrink-0 text-right text-xs text-muted tabular-nums">
              {Math.round(percent)}%
            </span>
          ) : null}
        </div>

        <p
          className="text-meta break-words text-muted line-clamp-2 sm:truncate"
          title={[...activeLeadParts, ...metaParts].join(" · ")}
        >
          {activeLeadParts.length > 0 ? (
            <>
              <span className="cf-numeric font-medium text-text">
                {activeLeadParts.join(" · ")}
              </span>
              {metaParts.length > 0 ? " · " : ""}
            </>
          ) : null}
          {metaParts.join(" · ")}
        </p>

        {job.error ? (
          <p className="text-sm text-danger">{job.error}</p>
        ) : null}

        {retryText ? (
          <p className="text-meta text-muted">{retryText}</p>
        ) : null}

      </div>
      </div>
      <div className="mt-2 flex flex-wrap items-center justify-end gap-2">
        <div className="flex items-center gap-2">
          {job.status === "active" && (
            <Button
              variant="secondary"
              size="sm"
              loading={pendingAction === "pause"}
              disabled={busy}
              onClick={() => onPause(job)}
              icon={<Pause aria-hidden="true" className="size-4" />}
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
              icon={<Play aria-hidden="true" className="size-4" />}
            >
              Resume
            </Button>
          )}
          {job.status === "active" || job.status === "paused" ? (
            <span
              aria-hidden="true"
              className="mx-1 h-6 w-px shrink-0 bg-border"
            />
          ) : null}
          {(job.status === "queued" ||
            job.status === "active" ||
            job.status === "paused") && (
            <Button
              variant="ghost"
              size="sm"
              loading={pendingAction === "cancel"}
              disabled={busy}
              className="hover:bg-danger/10 hover:text-danger"
              onClick={() => onCancel(job)}
              icon={<X aria-hidden="true" className="size-4" />}
              aria-label={`Cancel download of ${heading}`}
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
              icon={<RotateCcw aria-hidden="true" className="size-4" />}
            >
              Retry
            </Button>
          )}
          {job.status === "complete" && job.episode_id != null && (
            <Button
              variant="secondary"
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
                className="min-h-11 min-w-11 px-2"
                disabled={busy}
                onClick={() => void handleCopyPath()}
                aria-label={`Copy file path for ${heading}`}
                title="Copy file path"
                icon={
                  copied ? (
                    <Check aria-hidden="true" className="size-4 text-success" />
                  ) : (
                    <Copy aria-hidden="true" className="size-4" />
                  )
                }
              >
                <span className="hidden sm:inline">Copy</span>
              </Button>
            )}
        </div>
      </div>
    </>
  );

  const itemProps = {
    layout: true,
    initial: { opacity: 0, y: 8 },
    animate: { opacity: 1, y: 0 },
    exit: {
      opacity: 0,
      scale: 0.98,
      height: 0,
      paddingTop: 0,
      paddingBottom: 0,
      marginTop: 0,
      marginBottom: 0,
      transition: { duration: DUR.exit, ease: EASE.exit },
    },
    transition: {
      layout: SPRING.layout,
      duration: DUR.enter,
      ease: EASE.expoOut,
    },
    className: "rounded-lg border border-border bg-surface p-3 sm:p-4",
    style: { overflow: "hidden" },
  } as const;
  if (inReorderGroup) {
    return (
      <Reorder.Item
        {...itemProps}
        value={job}
        dragListener={false}
        dragControls={dragControls}
        whileDrag={{
          scale: 1.02,
          boxShadow: "var(--shadow-menu)",
          zIndex: 10,
        }}
        onDragStart={() => onDragStart?.()}
        onDragEnd={() => onDragEnd?.()}
      >
        {body}
      </Reorder.Item>
    );
  }
  return (
    <motion.li {...itemProps}>
      {body}
    </motion.li>
  );
}

/**
 * Drag-reorderable job list (queued/paused groups). Order is frozen
 * to the local copy while a drag is in flight so 1s SSE snapshots
 * cannot yank the card mid-gesture; the commit fires once on
 * release with the group's final order. Non-draggable rows (active
 * jobs in the in-progress group) ride along as fixed slots.
 */
function QueueReorderList({
  jobs,
  grid,
  onCommitOrder,
  renderJob,
}: {
  jobs: DownloadJobOut[];
  grid: ReturnType<typeof useSpatialGrid<HTMLUListElement>>;
  onCommitOrder: (after: DownloadJobOut[], dragged: DownloadJobOut) => void;
  renderJob: (
    job: DownloadJobOut,
    drag: { onDragStart: () => void; onDragEnd: () => void },
  ) => ReactNode;
}) {
  const [order, setOrder] = useState(jobs);
  const orderRef = useRef(jobs);
  const draggingRef = useRef(false);
  const draggedRef = useRef<DownloadJobOut | null>(null);

  useEffect(() => {
    if (!draggingRef.current) {
      orderRef.current = jobs;
      setOrder(jobs);
    }
  }, [jobs]);

  return (
    <Reorder.Group
      axis="y"
      values={order}
      onReorder={(next) => {
        orderRef.current = next;
        setOrder(next);
      }}
      ref={grid.ref}
      onKeyDown={grid.onKeyDown}
      onFocus={grid.onFocus}
      className="space-y-3"
    >
      <AnimatePresence initial={false}>
        {order.map((job) =>
          renderJob(job, {
            onDragStart: () => {
              draggingRef.current = true;
              draggedRef.current = job;
            },
            onDragEnd: () => {
              draggingRef.current = false;
              if (draggedRef.current) {
                onCommitOrder(orderRef.current, draggedRef.current);
              }
              draggedRef.current = null;
            },
          }),
        )}
      </AnimatePresence>
    </Reorder.Group>
  );
}

interface LimitsPanelProps {
  onError: (detail: string | null) => void;
  /** Compact (Settings page): presets lead, numeric fields collapse
   * under Advanced, and the panel's own heading is omitted (the
   * section supplies it). */
  compact?: boolean;
}

export function LimitsPanel({ onError, compact = false }: LimitsPanelProps) {
  const limitsQuery = useDownloadLimits();
  const update = useUpdateDownloadLimits();
  const [mbps, setMbps] = useState("");
  const [concurrent, setConcurrent] = useState("");
  const [connections, setConnections] = useState("");
  const [validation, setValidation] = useState<string | null>(null);
  const [savedMessage, setSavedMessage] = useState<string | null>(null);
  // Once the user edits a field, background refetches (window focus)
  // must not clobber the in-progress values.
  const editedRef = useRef(false);

  useEffect(() => {
    if (limitsQuery.data && !editedRef.current) {
      setMbps(kbpsToMbps(limitsQuery.data.max_overall_download_limit_kbps));
      setConcurrent(String(limitsQuery.data.max_concurrent_downloads));
      setConnections(String(limitsQuery.data.connections_per_file));
    }
  }, [limitsQuery.data]);

  // Derived active preset: highlights only while the field exactly matches.
  const activePreset = SPEED_PRESETS.some((preset) => preset.value === mbps)
    ? mbps
    : "";

  // Dirty-only amber (critic S-B1/D-M4): clean limits keep Save a
  // quiet secondary; feedback is the inline message, never a toast.
  const limitsDirty =
    limitsQuery.data != null &&
    (mbps !== kbpsToMbps(limitsQuery.data.max_overall_download_limit_kbps) ||
      concurrent !== String(limitsQuery.data.max_concurrent_downloads) ||
      connections !== String(limitsQuery.data.connections_per_file));

  const handleSave = (event: React.FormEvent) => {
    event.preventDefault();
    setValidation(null);
    setSavedMessage(null);
    onError(null);
    const mbpsValue = Number(mbps);
    const kbpsValue = Math.round(mbpsValue * 1024);
    const concurrentValue = Number(concurrent);
    const connectionsValue = Number(connections);
    if (mbps.trim() === "" || !Number.isFinite(mbpsValue) || mbpsValue < 0) {
      setValidation("Overall speed limit must be 0 or a positive number (MB/s).");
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
          editedRef.current = false;
          setSavedMessage("Download limits saved.");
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
    "h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text [appearance:textfield] focus-visible:outline-2 focus-visible:outline-accent-text disabled:opacity-65 [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none ";
  const selectClass =
    "h-11 w-full appearance-none rounded-md border border-border bg-surface2 py-2 pl-3 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent-text disabled:opacity-65 ";
  const labelClass = "block text-meta font-medium text-muted";

  const advancedFields = (
<div className="grid grid-cols-2 gap-4 @md:grid-cols-3 lg:grid-cols-3">
            <label className={`${labelClass} col-span-2 @md:col-span-1 lg:col-span-1`}>
              <span className="hidden @md:inline">Overall speed limit</span>
              <span className="@md:hidden">Speed limit</span>
              <span className="relative mt-1 block">
                <input
                  type="number"
                  min={0}
                  step="any"
                  inputMode="decimal"
                  value={mbps}
                  onChange={(event) => {
                    editedRef.current = true;
                    setMbps(event.target.value);
                  }}
                  className={`${inputClass} pr-12`}
                />
                <span
                  aria-hidden="true"
                  className="pointer-events-none absolute top-1/2 right-3 -translate-y-1/2 text-xs text-muted"
                >
                  MB/s
                </span>
              </span>
            </label>
            <label className={labelClass}>
              <span className="hidden @md:inline">Concurrent downloads</span>
              <span className="@md:hidden">Concurrent</span>
              <span className="relative mt-1 block">
                <RadixSelect
                  value={concurrent}
                  onValueChange={(v) => {
                    editedRef.current = true;
                    setConcurrent(v);
                  }}
                  ariaLabel="Concurrent downloads"
                  className={selectClass}
                  options={[1, 2, 3, 4].map((value) => ({
                    value: String(value),
                    label: String(value),
                  }))}
                />
              </span>
            </label>
            <label className={labelClass}>
              <span className="hidden @md:inline">Connections per file</span>
              <span className="@md:hidden">Connections</span>
              <span className="relative mt-1 block">
                <RadixSelect
                  value={connections}
                  onValueChange={(v) => {
                    editedRef.current = true;
                    setConnections(v);
                  }}
                  ariaLabel="Connections per file"
                  className={selectClass}
                  options={Array.from({ length: 16 }, (_, i) => i + 1).map(
                    (value) => ({ value: String(value), label: String(value) }),
                  )}
                />
              </span>
            </label>
          </div>
  );

  return (
    <form onSubmit={handleSave} className="space-y-4 @container" aria-label="Download limits">
      {!compact ? (
        <div className="flex items-center gap-2">
          <Gauge aria-hidden="true" className="size-5 text-accent-text" />
          <h2 className="text-base font-semibold text-text">Download limits</h2>
        </div>
      ) : null}

      {limitsQuery.isPending ? (
        <Skeleton className="h-16 w-full" />
      ) : limitsQuery.isError ? (
        <ErrorState
          message={limitsQuery.error.message || "Could not load download limits."}
          detail={apiErrorDetail(limitsQuery.error)}
          onRetry={() => void limitsQuery.refetch()}
        />
      ) : (
        <>
          <div className="space-y-2">
            <span className="block text-xs font-medium text-muted">
              Speed preset
            </span>
            <SegmentedControl
              padded
              options={[...SPEED_PRESETS]}
              value={activePreset}
              onChange={(value) => {
                editedRef.current = true;
                setMbps(value);
              }}
              ariaLabel="Speed limit presets"
              className="grid w-full grid-cols-4 gap-1"
            />
          </div>
          {compact ? (
            <details>
              <summary className="inline-flex min-h-11 cursor-pointer items-center text-sm font-medium text-accent-text hover:underline focus-visible:outline-2 focus-visible:outline-accent-text">
                Advanced
              </summary>
              <div className="mt-3">{advancedFields}</div>
            </details>
          ) : (
            advancedFields
          )}
        </>
      )}

      {validation ? (
        <p role="alert" className="text-sm text-danger">
          {validation}
        </p>
      ) : null}
      {savedMessage ? <SavedNote message={savedMessage} /> : null}

      <div className="flex flex-wrap items-center gap-3">
        <Button
          type="submit"
          variant={limitsDirty || update.isPending ? "primary" : "secondary"}
          loading={update.isPending}
          disabled={update.isPending || limitsQuery.isPending || !limitsDirty}
        >
          {update.isPending ? "Saving..." : "Save limits"}
        </Button>
      </div>
    </form>
  );
}

function LibraryStorageCard({
  stats,
  onDeleteWatched,
  onDeleteUnwatched,
}: {
  stats: LibraryStatsOut | undefined;
  onDeleteWatched: () => void;
  onDeleteUnwatched: () => void;
}) {
  const libraryBytes = stats?.library_bytes ?? 0;
  // Bar is rebased to the whole disk (audit D9): library-relative
  // percentages read as "disk 47% full" when the library is ~6% of it.
  const totalBytes = stats?.total_bytes ?? 0;
  const watchedBytes = stats?.watched_downloaded_bytes ?? 0;
  const unwatchedBytes = stats?.unwatched_downloaded_bytes ?? 0;
  const otherBytes = Math.max(
    0,
    libraryBytes - watchedBytes - unwatchedBytes,
  );
  const pctOfDisk = (bytes: number) =>
    totalBytes > 0 ? Math.min(100, (bytes / totalBytes) * 100) : 0;
  const watchedPct = pctOfDisk(watchedBytes);
  const unwatchedPct = pctOfDisk(unwatchedBytes);
  const otherPct = pctOfDisk(otherBytes);
  const watchedCount = stats?.watched_downloaded_count ?? 0;
  const unwatchedCount = stats?.unwatched_downloaded_count ?? 0;
  const cacheBytes = stats?.stream_cache_bytes ?? 0;

  // Hovering (or focusing) a category row spotlights its bar segment.
  const [hotSegment, setHotSegment] = useState<string | null>(null);
  const segmentClass = (key: string) =>
    `h-full transition-opacity duration-[var(--dur-hover)] ease-[var(--ease-standard)] ${
      hotSegment && hotSegment !== key ? "opacity-35" : ""
    }`;
  const hotProps = (key: string) => ({
    onMouseEnter: () => setHotSegment(key),
    onMouseLeave: () => setHotSegment((cur) => (cur === key ? null : cur)),
    onFocus: () => setHotSegment(key),
    onBlur: () => setHotSegment((cur) => (cur === key ? null : cur)),
  });

  const deleteButton = (triggerId: string, onDelete: () => void) => (
    <Button
      id={triggerId}
      variant="ghost"
      size="sm"
      icon={<FileX aria-hidden="true" className="size-4" />}
      onClick={onDelete}
      className="shrink-0 text-danger hover:bg-danger/10 hover:text-danger"
    >
      Delete
    </Button>
  );

  const categoryRow = (
    key: string,
    dotClass: string,
    label: string,
    detail: string,
    action?: ReactNode,
    muted = false,
  ) => (
    <li
      {...hotProps(key)}
      className="flex items-center gap-2.5 py-1.5"
    >
      <span
        aria-hidden="true"
        className={`size-2.5 shrink-0 rounded-sm ${dotClass}`}
      />
      <span className="min-w-0 flex-1">
        <span
          className={`block truncate text-sm ${
            muted ? "text-muted" : "text-text"
          }`}
          title={label}
        >
          {label}
        </span>
        <span className="block text-meta text-muted tabular-nums">
          {detail}
        </span>
      </span>
      {action}
    </li>
  );

  return (
    <section aria-label="Library storage" className="space-y-3">
      <div className="flex items-center gap-2">
        <HardDrive aria-hidden="true" className="size-5 text-accent-text" />
        <h2 className="text-base font-semibold text-text">Library storage</h2>
      </div>
      {stats ? (
        <>
          <div
            aria-hidden="true"
            className="flex h-2 w-full overflow-hidden rounded-full bg-surface2"
          >
            <div
              className={`${segmentClass("watched")} bg-accent`}
              style={{ width: `${watchedPct}%` }}
            />
            <div
              className={`${segmentClass("unwatched")} bg-success`}
              style={{ width: `${unwatchedPct}%` }}
            />
            <div
              className={`${segmentClass("other")} bg-text/50`}
              style={{ width: `${otherPct}%` }}
            />
          </div>
          <ul className="divide-y divide-border">
            {watchedCount > 0 || watchedBytes > 0
              ? categoryRow(
                  "watched",
                  "bg-accent",
                  "Watched",
                  `${watchedCount} ${watchedCount === 1 ? "file" : "files"} · ${formatBytes(watchedBytes)}`,
                  watchedCount > 0
                    ? deleteButton(
                        "delete-watched-files-trigger",
                        onDeleteWatched,
                      )
                    : undefined,
                )
              : null}
            {unwatchedCount > 0 || unwatchedBytes > 0
              ? categoryRow(
                  "unwatched",
                  "bg-success",
                  "Unwatched",
                  `${unwatchedCount} ${unwatchedCount === 1 ? "file" : "files"} · ${formatBytes(unwatchedBytes)}`,
                  unwatchedCount > 0
                    ? deleteButton(
                        "delete-unwatched-files-trigger",
                        onDeleteUnwatched,
                      )
                    : undefined,
                )
              : null}
            {otherBytes > 0
              ? categoryRow(
                  "other",
                  "bg-text/50",
                  "Other files",
                  formatBytes(otherBytes),
                )
              : null}
            {totalBytes > 0
              ? categoryRow(
                  "free",
                  "bg-transparent ring-1 ring-muted/60",
                  "Free space",
                  `${formatBytes(stats.free_bytes)}`,
                )
              : null}
            {cacheBytes > 0
              ? categoryRow(
                  "cache",
                  "bg-muted/25",
                  "Player cache",
                  `${formatBytes(cacheBytes)} · auto-cleaned`,
                  undefined,
                  true,
                )
              : null}
          </ul>
        </>
      ) : (
        <Skeleton className="h-16 w-full" />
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

function JobCardSkeleton() {
  return (
    <div
      aria-hidden="true"
      className="rounded-lg border border-border bg-surface p-3 sm:p-4"
    >
      <div className="flex gap-3 sm:gap-4">
        <Skeleton className="aspect-video w-[clamp(3.5rem,8vw,6rem)] shrink-0" />
        <div className="min-w-0 flex-1 space-y-2">
          <div className="flex items-start justify-between gap-3">
            <Skeleton className="h-5 w-1/2" />
            <Skeleton className="h-5 w-16 shrink-0 rounded-full" />
          </div>
          <Skeleton className="h-3 w-1/3" />
          <Skeleton className="h-2 w-full" />
          <Skeleton className="h-3 w-2/3" />
        </div>
      </div>
      <div className="mt-2 flex items-center justify-between gap-2">
        <div className="flex gap-2">
          <Skeleton className="h-9 w-11" />
          <Skeleton className="h-9 w-11" />
        </div>
        <div className="flex gap-2">
          <Skeleton className="h-9 w-24" />
          <Skeleton className="h-9 w-20" />
        </div>
      </div>
    </div>
  );
}

type DownloadsTab = "all" | "in-progress" | "paused" | "finished";


/** Library-move progress (Settings → Library path, "move files"):
 * pending until the restart that applies the new path, then a
 * background job the worker pauses the queue for. */
function LibraryMigrationCard() {
  const queryClient = useQueryClient();
  const migration = useLibraryMigration();
  const journals = useMoveJournals();
  const undoMove = useUndoMoveJournal();
  const toast = useToast();
  const [confirmUndo, setConfirmUndo] = useState(false);
  const undoEntry = (journals.data ?? []).find(
    (j) => j.kind === "migration" && !j.undone_at,
  );
  const [dismissed, setDismissed] = useState(false);
  const cancel = useMutation({
    mutationFn: () =>
      api("/api/library/migration/cancel", { method: "POST", body: "{}" }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["library-migration"] });
    },
  });
  const status = migration.data;
  if (!status || status.state === "idle") return null;
  if ((status.state === "done" || status.state === "canceled") && dismissed) return null;
  const pct = status.total > 0 ? Math.round((status.done / status.total) * 100) : 0;
  return (
    <section
      aria-label="Library move"
      className="space-y-2 rounded-lg border border-border bg-surface p-4"
    >
      <div className="flex items-center justify-between gap-3">
        <h2 className="text-sm font-semibold text-text">
          {status.state === "pending" && "Library move scheduled"}
          {status.state === "running" && "Moving your library…"}
          {status.state === "done" && "Library moved"}
          {status.state === "canceled" && "Library move canceled"}
          {status.state === "error" && "Library move failed"}
        </h2>
        {status.state === "done" || status.state === "canceled" ? (
          <Button
            variant="ghost"
            size="sm"
            onClick={() => setDismissed(true)}
            aria-label="Dismiss library move notice"
            className="min-h-11 min-w-11 shrink-0 px-2"
            icon={<X aria-hidden="true" className="size-4" />}
          />
        ) : (
          <Button
            variant="ghost"
            size="sm"
            loading={cancel.isPending}
            disabled={cancel.isPending}
            onClick={() => cancel.mutate()}
          >
            Cancel move
          </Button>
        )}
      </div>
      {status.state === "pending" ? (
        <p className="text-sm text-muted">
          Downloaded files will move from{" "}
          <span className="font-mono text-xs">{status.from_path}</span> to{" "}
          <span className="font-mono text-xs">{status.to_path}</span> after
          CircleFlix restarts.
        </p>
      ) : null}
      {status.state === "running" ? (
        <>
          <ProgressBar
            percent={pct}
            tone="accent"
            label="Library move progress"
          />
          <p className="cf-numeric truncate font-mono text-xs text-muted" title={status.current}>
            {status.done}/{status.total} files · {status.current}
          </p>
        </>
      ) : null}
      {status.state === "done" ? (
        <p className="text-sm text-muted">
          {status.done} of {status.total} files moved to{" "}
          <span className="font-mono text-xs">{status.to_path}</span>.
        </p>
      ) : null}
      {status.state === "done" && undoEntry ? (
        confirmUndo ? (
          <div className="flex flex-wrap items-center gap-2">
            <p className="text-sm text-text">
              Move {undoEntry.move_count} files back to{" "}
              <span className="font-mono text-xs">{status.from_path}</span>?
            </p>
            <Button
              variant="primary"
              size="sm"
              loading={undoMove.isPending}
              disabled={undoMove.isPending}
              onClick={() =>
                undoMove.mutate(
                  { id: undoEntry.id },
                  {
                    onSuccess: (data) => {
                      if (data.errors.length > 0) {
                        toast.error(data.errors[0]);
                      } else {
                        toast.success(
                          `Undone — ${data.moved_back} ${data.moved_back === 1 ? "file" : "files"} moved back. Restart CircleFlix to apply the restored library path.`,
                        );
                        setDismissed(true);
                      }
                    },
                    onError: (error) =>
                      toast.error(apiErrorDetail(error) ?? "Could not undo the library move."),
                  },
                )
              }
            >
              Move files back
            </Button>
            <Button
              variant="ghost"
              size="sm"
              disabled={undoMove.isPending}
              onClick={() => setConfirmUndo(false)}
            >
              Keep new location
            </Button>
          </div>
        ) : (
          <div>
            <Button
              variant="secondary"
              size="sm"
              onClick={() => setConfirmUndo(true)}
            >
              Undo library move
            </Button>
          </div>
        )
      ) : null}
      {status.state === "canceled" ? (
        <p className="text-sm text-muted">
          Files already moved stay in the new location. Restart CircleFlix
          to resume moving the rest.
        </p>
      ) : null}
      {status.failures.length > 0 ? (
        <ul className="space-y-1">
          {status.failures.map((failure) => (
            <li
              key={failure.filename}
              className="flex items-start gap-1.5 text-xs text-danger"
            >
              <AlertCircle aria-hidden="true" className="mt-0.5 size-3.5 shrink-0" />
              <span className="min-w-0">
                <span className="font-mono">{failure.filename}</span> —{" "}
                {failure.error}
              </span>
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  );
}

export function DownloadsPage() {
  const queryClient = useQueryClient();
  const toast = useToast();
  const { jobs: liveJobs, isPending, loadError } = useLiveJobs();
  const statsQuery = useLibraryStats();
  const titlesQuery = useTitles();
  const inProgressGrid = useSpatialGrid<HTMLUListElement>();
  const pausedGrid = useSpatialGrid<HTMLUListElement>();
  const finishedGrid = useSpatialGrid<HTMLUListElement>();
  const tabGrid = useSpatialGrid<HTMLUListElement>();
  const [tab, setTab] = useState<DownloadsTab>("all");
  const [railOpen, setRailOpen] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);
  const pauseJob = usePauseJob();
  const resumeJob = useResumeJob();
  const cancelJob = useCancelJob();
  const retryJob = useRetryJob();
  const openEpisode = useOpenEpisodeJob();
  const clearFinished = useClearFinished();
  const deleteFiles = useDeleteFiles();
  const [deleteScope, setDeleteScope] = useState<DeleteFilesScope | null>(null);
  const [pendingCancelJob, setPendingCancelJob] =
    useState<DownloadJobOut | null>(null);
  useDialogHistoryGuard(
    pendingCancelJob != null,
    () => setPendingCancelJob(null),
    { disabled: cancelJob.isPending },
  );
  const pauseAll = usePauseAll();
  const resumeAll = useResumeAll();
  const setPriority = useSetJobPriority();
  const moveToPosition = useMoveJobToPosition();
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

  // Truthful state buckets (D1): paused jobs never file under
  // "Downloading" — they get their own bucket/tab.
  const inProgressJobs = useMemo(() => {
    const active = liveJobs
      .filter((job) => job.status === "active")
      .sort((a, b) => a.id - b.id);
    const queued = liveJobs
      .filter((job) => job.status === "queued")
      .sort(byQueuePosition);
    return [...active, ...queued];
  }, [liveJobs]);
  // Paused follows queue position too (unified queued+paused order);
  // sorting by id left rows stationary while # labels renumbered.
  const pausedJobs = useMemo(
    () =>
      liveJobs
        .filter((job) => job.status === "paused")
        .sort(byQueuePosition),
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
  const remainingBytes = useMemo(
    () =>
      liveJobs
        .filter(
          (job) =>
            (job.status === "active" || job.status === "queued") &&
            job.total_bytes != null,
        )
        .reduce(
          (sum, job) =>
            sum + Math.max(0, (job.total_bytes ?? 0) - job.bytes_downloaded),
          0,
        ),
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

  const titleById = useMemo(() => {
    const map = new Map<number, TitleOut>();
    for (const title of titlesQuery.data ?? []) {
      map.set(title.id, title);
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
            : error.message || "Could not play this file.",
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

  const handleConfirmDeleteFiles = () => {
    if (!deleteScope) return;
    const scope = deleteScope;
    deleteFiles.mutate(
      { scope },
      {
        onSuccess: (result) => {
          setDeleteScope(null);
          toast.success(
            `Deleted ${result.deleted_files} ${scope} file${
              result.deleted_files === 1 ? "" : "s"
            } · freed ${formatBytes(result.freed_bytes)}`,
          );
        },
        onError: (error) =>
          toast.error(
            error instanceof ApiError
              ? error.detail
              : error.message || "Could not delete files.",
          ),
      },
    );
  };

  const handlePauseAll = () => {
    setActionError(null);
    // No success toast: the Queue paused banner is the feedback
    // (same as Resume all below).
    pauseAll.mutate(undefined, { onError: handleControlError });
  };

  const handleResumeAll = () => {
    setActionError(null);
    // No success toast: the cards changing state is the feedback.
    resumeAll.mutate(undefined, { onError: handleControlError });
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

  // Commit a group drag as one position-based move: the dragged
  // job's target is anchored on its new neighbors within the group,
  // then mapped into the unified queued+paused queue order.
  const handleGroupReorder = (
    after: DownloadJobOut[],
    dragged: DownloadJobOut,
  ) => {
    const members = after.filter(
      (job) => job.status === "queued" || job.status === "paused",
    );
    const idx = members.findIndex((job) => job.id === dragged.id);
    if (idx < 0 || members.length < 2) return;
    const global = liveJobs
      .filter((job) => job.status === "queued" || job.status === "paused")
      .sort(byQueuePosition)
      .filter((job) => job.id !== dragged.id);
    let insertAt: number;
    if (idx > 0) {
      insertAt = global.findIndex((job) => job.id === members[idx - 1].id) + 1;
    } else {
      insertAt = global.findIndex((job) => job.id === members[idx + 1].id);
    }
    if (insertAt < 0) insertAt = global.length;
    const targetPosition = insertAt + 1;
    if (dragged.queue_position === targetPosition) return;
    moveToPosition.mutate(
      { jobId: dragged.id, position: targetPosition },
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

  const renderJob = (
    job: DownloadJobOut,
    drag?: { onDragStart: () => void; onDragEnd: () => void },
  ) => {
    const { heading, hasLabels } = serverHeading(job);
    const pendingAction = pendingActionFor(job);
    const priorityDirection = priorityDirectionFor(job);
    return (
      <JobCard
        key={job.id}
        job={job}
        title={titleById.get(job.title_id) ?? null}
        thumbSrc={thumbSrcFor(job)}
        heading={heading}
        hasLabels={hasLabels}
        busy={
          pendingAction !== null ||
          openEpisode.isPending ||
          priorityDirection !== null ||
          (moveToPosition.isPending &&
            moveToPosition.variables?.jobId === job.id)
        }
        pendingAction={pendingAction}
        queueTotal={queueTotal}
        priorityDirection={priorityDirection}
        onPause={(j) => pauseJob.mutate(j.id, { onError: handleControlError })}
        onResume={(j) =>
          resumeJob.mutate(j.id, { onError: handleControlError })
        }
        onCancel={(j) => setPendingCancelJob(j)}
        onRetry={(j) => retryJob.mutate(j.id, { onError: handleControlError })}
        onPlay={handlePlay}
        onPriority={handlePriority}
        inReorderGroup={drag != null}
        onDragStart={drag?.onDragStart}
        onDragEnd={drag?.onDragEnd}
      />
    );
  };

  if (isPending) {
    return (
      <section aria-busy="true" aria-label="Loading downloads" className="space-y-4">
        <div className="flex items-center justify-between gap-3">
          <Skeleton className="h-7 w-40" />
          <div className="flex gap-2">
            <Skeleton className="h-9 w-28" />
            <Skeleton className="h-9 w-24" />
          </div>
        </div>
        <Skeleton className="h-6 w-40" />
        <JobCardSkeleton />
        <JobCardSkeleton />
        <JobCardSkeleton />
      </section>
    );
  }

  const stats = statsQuery.data;
  // Tolerate the pre-integration server (fields absent -> 0/hidden).
  const watchedDownloadedCount = stats?.watched_downloaded_count ?? 0;
  const watchedDownloadedBytes = stats?.watched_downloaded_bytes ?? 0;
  const unwatchedDownloadedCount = stats?.unwatched_downloaded_count ?? 0;
  const unwatchedDownloadedBytes = stats?.unwatched_downloaded_bytes ?? 0;
  const deleteFilesError = deleteFiles.error
    ? deleteFiles.error instanceof ApiError
      ? deleteFiles.error.detail
      : deleteFiles.error.message
    : null;
  const isEmpty =
    inProgressJobs.length === 0 &&
    pausedJobs.length === 0 &&
    finishedJobs.length === 0;
  const hasPausable = inProgressJobs.length > 0;
  const hasResumable = pausedJobs.length > 0;
  const tabJobs =
    tab === "in-progress"
      ? inProgressJobs
      : tab === "paused"
        ? pausedJobs
        : tab === "finished"
          ? displayedFinishedJobs
          : [];
  const tabHeading =
    tab === "in-progress" ? "In progress" : tab === "paused" ? "Paused" : "Finished";
  const tabEmptyText =
    tab === "in-progress"
      ? "Nothing downloading right now."
      : tab === "paused"
        ? "No paused downloads."
        : "No finished downloads yet.";
  const totalJobCount =
    inProgressJobs.length + pausedJobs.length + displayedFinishedJobs.length;

  return (
    <section className="@container space-y-6">
      <div className="space-y-1.5">
        <h1 className="text-lg font-semibold text-text">Downloads</h1>
        {stats ? (
          <button
            type="button"
            aria-expanded={railOpen}
            aria-controls="downloads-rail"
            onClick={() => setRailOpen((v) => !v)}
            className="flex min-h-11 w-full items-center gap-2 rounded-md border border-border bg-surface px-3 text-sm text-text outline-none transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:bg-surface2 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text @min-[60rem]:hidden"
          >
            <HardDrive aria-hidden="true" className="size-4 shrink-0 text-muted" />
            <span>Storage &amp; limits</span>
            <span className="ml-auto text-meta text-muted tabular-nums">
              {formatBytes(stats.free_bytes)} free
            </span>
            <ChevronDown
              aria-hidden="true"
              className={`size-4 shrink-0 transition-transform duration-[var(--dur-hover)] motion-reduce:transition-none ${railOpen ? "rotate-180" : ""}`}
            />
          </button>
        ) : null}
        {queuePaused ? (
          <p
            role="status"
            className="rounded-md border border-accent-text/40 bg-surface px-3 py-2 text-sm text-accent-text"
          >
            Queue paused — downloads resume when you press Resume all
          </p>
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

      <div className="grid gap-6 @min-[60rem]:grid-cols-[minmax(0,1fr)_20rem] @min-[60rem]:[grid-template-areas:'main_rail'_'main_rail'_'main_rail'] @min-[75rem]:grid-cols-[minmax(0,1fr)_22.5rem]">
        <div
          id="downloads-rail"
          className={`min-w-0 scroll-mt-6 @min-[60rem]:[grid-area:rail] @min-[60rem]:sticky @min-[60rem]:top-6 @min-[60rem]:self-start ${
            railOpen ? "block" : "hidden @min-[60rem]:block"
          }`}
        >
          <section
            aria-label="Storage and download limits"
            className="space-y-5 rounded-lg border border-border bg-surface p-4"
          >
            <LibraryStorageCard
              stats={stats}
              onDeleteWatched={() => {
                deleteFiles.reset();
                setDeleteScope("watched");
              }}
              onDeleteUnwatched={() => {
                deleteFiles.reset();
                setDeleteScope("unwatched");
              }}
            />
            <div aria-hidden="true" className="border-t border-border" />
            <LimitsPanel onError={setActionError} />
          </section>
        </div>
        <div className="order-1 min-w-0 space-y-6 @min-[60rem]:order-none @min-[60rem]:[grid-area:main]">
          <LibraryMigrationCard />
          {loadError ? (
            <ErrorState
              message={loadError.message || "Could not load downloads."}
              detail={apiErrorDetail(loadError)}
              onRetry={() =>
                void queryClient.invalidateQueries({ queryKey: ["downloads"] })
              }
            />
          ) : isEmpty ? (
            <EmptyState title="No downloads yet" />
          ) : (
            <>
              <div className="flex flex-wrap items-center gap-x-2 gap-y-2">
              <SegmentedControl
                ghost
                compact
                className="flex min-w-0 max-w-full overflow-x-auto max-sm:[mask-image:linear-gradient(to_right,black_calc(100%-28px),transparent)]"
                ariaLabel="Filter downloads by state"
                value={tab}
                onChange={(value) => setTab(value as DownloadsTab)}
                options={[
                  {
                    value: "all",
                    label: (
                      <>
                        All{" "}
                        <span className="cf-numeric max-sm:hidden">
                          · {totalJobCount}
                        </span>
                      </>
                    ),
                  },
                  {
                    value: "in-progress",
                    label: (
                      <>
                        In progress{" "}
                        <span className="cf-numeric max-sm:hidden">
                          · {inProgressJobs.length}
                        </span>
                      </>
                    ),
                  },
                  {
                    value: "paused",
                    label: (
                      <>
                        Paused{" "}
                        <span className="cf-numeric max-sm:hidden">
                          · {pausedJobs.length}
                        </span>
                      </>
                    ),
                  },
                  {
                    value: "finished",
                    label: (
                      <>
                        Finished{" "}
                        <span className="cf-numeric max-sm:hidden">
                          · {displayedFinishedJobs.length}
                        </span>
                      </>
                    ),
                  },
                ]}
              />
                {aggregateSpeedBps > 0 || remainingBytes > 0 ? (
                  <span className="text-meta text-muted tabular-nums">
                    {aggregateSpeedBps > 0 ? `${formatSpeed(aggregateSpeedBps)}` : null}
                    {aggregateSpeedBps > 0 && remainingBytes > 0 ? " · " : null}
                    {remainingBytes > 0
                      ? `${formatBytes(remainingBytes)} left`
                      : null}
                  </span>
                ) : null}
                <div className="ml-auto flex flex-wrap items-center gap-2">
                {!hasPausable && hasResumable ? (
                  <Button
                    variant="primary"
                    size="sm"
                    loading={resumeAll.isPending}
                    disabled={resumeAll.isPending}
                    className="px-2.5"
                    onClick={handleResumeAll}
                    icon={
                      <Play
                        aria-hidden="true"
                        className="size-4 shrink-0 fill-current"
                      />
                    }
                  >
                    <span className="sm:hidden">Resume all</span>
                    <span className="hidden sm:inline">
                      Resume all ({pausedJobs.length})
                    </span>
                  </Button>
                ) : hasPausable ? (
                  <Button
                    variant="secondary"
                    size="sm"
                    loading={pauseAll.isPending}
                    disabled={pauseAll.isPending}
                    className="px-2.5"
                    onClick={handlePauseAll}
                    icon={<Pause aria-hidden="true" className="size-4" />}
                  >
                    Pause all ({inProgressJobs.length})
                  </Button>
                ) : null}
                {finishedJobs.length > 0 ? (
                  <Button
                    variant="ghost"
                    size="sm"
                    loading={clearFinished.isPending}
                    disabled={clearFinished.isPending}
                    className="px-2.5"
                    onClick={handleClearFinished}
                  >
                    Clear finished
                  </Button>
                ) : null}
                </div>
              </div>
              {tab === "all" ? (
                <>
                  {inProgressJobs.length > 0 ? (
                    <section aria-label="In progress" className="space-y-3">
                      <SectionHeading
                        title="In progress"
                        count={inProgressJobs.length}
                      />
                      <QueueReorderList
                        jobs={inProgressJobs}
                        grid={inProgressGrid}
                        onCommitOrder={handleGroupReorder}
                        renderJob={renderJob}
                      />
                    </section>
                  ) : null}

                  {pausedJobs.length > 0 ? (
                    <section aria-label="Paused" className="space-y-3">
                      <SectionHeading title="Paused" count={pausedJobs.length} />
                      <QueueReorderList
                        jobs={pausedJobs}
                        grid={pausedGrid}
                        onCommitOrder={handleGroupReorder}
                        renderJob={renderJob}
                      />
                    </section>
                  ) : null}

                  {displayedFinishedJobs.length > 0 ? (
                    <section aria-label="Finished" className="space-y-3">
                      <SectionHeading
                        title="Finished"
                        count={displayedFinishedJobs.length}
                      />
                      <ul
                        ref={finishedGrid.ref}
                        onKeyDown={finishedGrid.onKeyDown}
                        onFocus={finishedGrid.onFocus}
                        className="space-y-3"
                      >
                        <AnimatePresence initial={false}>
                          {displayedFinishedJobs.map((job) =>
                            renderJob(job),
                          )}
                        </AnimatePresence>
                      </ul>
                    </section>
                  ) : null}
                </>
              ) : (
                <section aria-label={tabHeading} className="space-y-3">
                  <SectionHeading title={tabHeading} count={tabJobs.length} />
                  {tabJobs.length > 0 ? (
                    tab === "finished" ? (
                      <ul
                        ref={tabGrid.ref}
                        onKeyDown={tabGrid.onKeyDown}
                        onFocus={tabGrid.onFocus}
                        className="space-y-3"
                      >
                        <AnimatePresence initial={false}>
                          {tabJobs.map((job) => renderJob(job))}
                        </AnimatePresence>
                      </ul>
                    ) : (
                      <QueueReorderList
                        jobs={tabJobs}
                        grid={tabGrid}
                        onCommitOrder={handleGroupReorder}
                        renderJob={renderJob}
                      />
                    )
                  ) : (
                    <div className="space-y-3">
                      <p className="text-sm text-muted">{tabEmptyText}</p>
                      <Button variant="secondary" size="sm" to="/browse">
                        Browse archive
                      </Button>
                    </div>
                  )}
                </section>
              )}
            </>
          )}
        </div>
      </div>

      <DeleteFilesDialog
        open={deleteScope !== null}
        onClose={() => setDeleteScope(null)}
        scope={deleteScope ?? "watched"}
        count={
          deleteScope === "unwatched"
            ? unwatchedDownloadedCount
            : watchedDownloadedCount
        }
        bytes={
          deleteScope === "unwatched"
            ? unwatchedDownloadedBytes
            : watchedDownloadedBytes
        }
        triggerId={
          deleteScope === "unwatched"
            ? "delete-unwatched-files-trigger"
            : "delete-watched-files-trigger"
        }
        pending={deleteFiles.isPending}
        error={deleteFilesError}
        onConfirm={handleConfirmDeleteFiles}
      />

      <DialogShell
        open={pendingCancelJob != null}
        onClose={() => setPendingCancelJob(null)}
        pending={cancelJob.isPending}
        title="Cancel this download?"
        description={
          pendingCancelJob ? (
            <>
              <span className="block font-medium text-text">
                {serverHeading(pendingCancelJob).heading}
              </span>
              <span className="mt-1 block">
                The partial file ({formatBytes(pendingCancelJob.bytes_downloaded)}) will
                be deleted. Your library entry and watch history stay.
              </span>
            </>
          ) : undefined
        }
      >
        <div className="flex flex-wrap justify-end gap-2">
          <Button
            variant="secondary"
            disabled={cancelJob.isPending}
            onClick={() => setPendingCancelJob(null)}
          >
            Keep downloading
          </Button>
          <Button
            variant="danger"
            loading={cancelJob.isPending}
            onClick={() => {
              if (!pendingCancelJob) return;
              cancelJob.mutate(pendingCancelJob.id, {
                onSuccess: () => setPendingCancelJob(null),
                onError: handleControlError,
              });
            }}
          >
            Cancel download
          </Button>
        </div>
      </DialogShell>
    </section>
  );
}
