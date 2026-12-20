import {
  Check,
  ChevronsLeft,
  ChevronsRight,
  Minus,
  Plus,
  List,
  Loader2,
  Maximize,
  Minimize,
  Camera,
  MonitorPlay,
  Pause,
  PictureInPicture2,
  Play,
  RotateCcw,
  SkipBack,
  SkipForward,
  Settings as SettingsIcon,
  Volume2,
  VolumeX,
  X,
} from "lucide-react";
import {
  useId,
  useEffect,
  useRef,
  useState,
  type ChangeEvent,
  type CSSProperties,
  type PointerEvent,
  type ReactNode,
  type RefObject,
} from "react";

import { AnimatePresence, motion } from "motion/react";
import { Tooltip as TooltipPrimitive } from "radix-ui";

import type { PlaybackTrackOut } from "../api/client";
import { Button } from "../components/Button";
import { ErrorState } from "../components/ErrorState";
import { formatResumeAt } from "../lib/format";
import { PLAYBACK_RATES, SHORTCUT_HELP } from "./playerKeyboard";
import { DUR, EASE, SPRING } from "../lib/motion";
import { languageName } from "./playerTimeline";
import { previewStyle, type StoryboardCue } from "./trickplay";

/** Transport clock: `m:ss` under an hour, `h:mm:ss` above. */
export function formatPlayerTime(totalSeconds: number): string {
  if (!Number.isFinite(totalSeconds) || totalSeconds < 0) return "0:00";
  const seconds = Math.floor(totalSeconds);
  const pad = (n: number) => String(n).padStart(2, "0");
  const secs = seconds % 60;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}:${pad(secs)}`;
  const hours = Math.floor(seconds / 3600);
  return `${hours}:${pad(Math.floor(seconds / 60) % 60)}:${pad(secs)}`;
}

export function PrepareProgress({
  percent,
  eta,
}: {
  percent: number | null;
  eta: string | null;
}) {
  if (percent == null) return null;
  return (
    <div className="w-full max-w-sm space-y-1.5 px-6">
      <div
        role="progressbar"
        aria-label="Preparing playback"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={percent}
        className="h-2 w-full overflow-hidden rounded-full bg-surface2"
      >
        <div className="h-full bg-accent" style={{ width: `${percent}%` }} />
      </div>
      <p className="text-center text-xs">
        {percent}%{eta ? ` · ${eta}` : ""}
      </p>
    </div>
  );
}

export function PrepareOverlay({
  percent,
  eta,
  onCancel,
}: {
  percent: number | null;
  eta: string | null;
  onCancel: () => void;
}) {
  return (
    <div
      role="status"
      aria-busy="true"
      className="flex aspect-video w-full flex-col items-center justify-center gap-3 rounded-xl border border-border bg-surface px-6 text-sm text-muted"
    >
      <Loader2
        aria-hidden="true"
        className="size-8 animate-spin text-accent motion-reduce:animate-none"
      />
      <h2 className="text-sm font-medium text-text">Preparing playback…</h2>
      <p className="max-w-sm text-center text-xs">
        First play prepares a browser-friendly copy of this file. Long
        episodes can take a moment.
      </p>
      <PrepareProgress percent={percent} eta={eta} />
      <Button variant="secondary" size="sm" onClick={onCancel}>
        Cancel
      </Button>
    </div>
  );
}

export function LoadingPlayer() {
  return (
    <div
      role="status"
      aria-busy="true"
      className="flex aspect-video w-full flex-col items-center justify-center gap-3 rounded-xl border border-border bg-surface text-sm text-muted"
    >
      <Loader2
        aria-hidden="true"
        className="size-8 animate-spin text-accent motion-reduce:animate-none"
      />
      Loading player…
    </div>
  );
}

export function UpNextBar({
  countdownRemaining,
  countdownLabel,
  onCancelCountdown,
  playNextLabel,
  onPlayNext,
}: {
  countdownRemaining: number | null;
  countdownLabel: string | null;
  onCancelCountdown: () => void;
  playNextLabel: string | null;
  onPlayNext: () => void;
}) {
  // Dismiss hides the card for the current ended/next pairing; a new
  // pairing (different labels) resets it. Dismissing while armed
  // also cancels the auto-advance countdown.
  const [dismissed, setDismissed] = useState(false);
  useEffect(() => {
    setDismissed(false);
  }, [countdownLabel, playNextLabel]);

  const armed = countdownRemaining != null;
  const episodeLabel = countdownLabel ?? playNextLabel;
  const visible =
    !dismissed && episodeLabel != null && (armed || playNextLabel != null);
  const dismiss = () => {
    setDismissed(true);
    if (armed) onCancelCountdown();
  };

  // Countdown ring total mirrors useUpNextCountdown's default (10s).
  const ringR = 9;
  const ringC = 2 * Math.PI * ringR;
  const ringFraction = armed
    ? Math.max(0, Math.min(1, countdownRemaining / 10))
    : 0;

  return (
    <AnimatePresence>
      {visible ? (
        <motion.div
          key="up-next"
          role="status"
          aria-label={`Up next: ${episodeLabel}`}
          initial={{ opacity: 0, y: 12, scale: 0.97 }}
          animate={{ opacity: 1, y: 0, scale: 1 }}
          exit={{
            opacity: 0,
            scale: 0.97,
            transition: { duration: DUR.exit, ease: EASE.exit },
          }}
          transition={SPRING.toast}
          style={{ transformOrigin: "bottom right" }}
          className="absolute right-3 bottom-6 z-[var(--z-menu)] w-[min(320px,calc(100vw-2rem))] rounded-lg border border-border bg-surface p-3 shadow-dialog sm:right-4 sm:bottom-full sm:mb-3"
        >
          <div className="flex items-start gap-3">
            <div className="min-w-0 flex-1 space-y-1">
              <p className="text-eyebrow text-accent uppercase">Up next</p>
              <p
                className="truncate text-sm font-medium text-text"
                title={episodeLabel}
              >
                {episodeLabel}
              </p>
              {armed ? (
                <p className="cf-numeric text-xs text-muted">
                  Playing in {countdownRemaining}s
                </p>
              ) : null}
            </div>
            {armed ? (
              <span aria-hidden="true" className="relative mt-0.5 size-6 shrink-0">
                <svg viewBox="0 0 24 24" className="size-6 -rotate-90">
                  <circle
                    cx="12"
                    cy="12"
                    r={ringR}
                    fill="none"
                    stroke="var(--color-border-strong)"
                    strokeWidth="2.5"
                  />
                  <circle
                    cx="12"
                    cy="12"
                    r={ringR}
                    fill="none"
                    stroke="var(--color-accent)"
                    strokeWidth="2.5"
                    strokeLinecap="round"
                    strokeDasharray={ringC}
                    strokeDashoffset={ringC * (1 - ringFraction)}
                    className="transition-[stroke-dashoffset] duration-300 ease-linear motion-reduce:transition-none"
                  />
                </svg>
              </span>
            ) : null}
            <Button
              variant="ghost"
              size="sm"
              className="min-h-11 min-w-11 shrink-0 px-2"
              icon={<X aria-hidden="true" className="size-4 shrink-0" />}
              aria-label="Dismiss up next"
              onClick={dismiss}
            >
              <span className="sr-only">Dismiss</span>
            </Button>
          </div>
          <div className="mt-3 flex items-center gap-2">
            <Button
              variant="primary"
              size="sm"
              className="min-h-11 flex-1"
              icon={
                <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
              }
              onClick={onPlayNext}
            >
              Play next
            </Button>
            {armed ? (
              <Button
                variant="ghost"
                size="sm"
                className="min-h-11"
                onClick={dismiss}
              >
                Cancel
              </Button>
            ) : null}
          </div>
        </motion.div>
      ) : null}
    </AnimatePresence>
  );
}

export interface PlayerChapter {
  index: number;
  start_seconds: number;
  title: string | null;
}

export function ChaptersPanel({
  chapters,
  onSeek,
  onClose,
  panelRef,
  currentSeconds,
}: {
  chapters: PlayerChapter[];
  onSeek: (absoluteSeconds: number) => void;
  onClose: () => void;
  panelRef?: RefObject<HTMLDivElement | null>;
  currentSeconds?: number;
}) {
  const currentChapterIndex = chapters.reduce(
    (found, chapter, idx) =>
      currentSeconds != null && chapter.start_seconds <= currentSeconds
        ? idx
        : found,
    -1,
  );
  return (
    <motion.div
      ref={panelRef}
      role="dialog"
      aria-label="Chapters"
      style={{ transformOrigin: "bottom left" }}
      initial={{ opacity: 0, scale: 0.97, y: 4 }}
      animate={{ opacity: 1, scale: 1, y: 0 }}
      exit={{
        opacity: 0,
        scale: 0.97,
        transition: { duration: DUR.exit, ease: EASE.exit },
      }}
      transition={SPRING.dialog}
      className="absolute inset-x-3 bottom-24 z-30 max-h-[calc(100%-9rem)] space-y-3 overflow-y-auto rounded-lg border border-border bg-surface p-4 shadow-dialog sm:left-3 sm:right-auto sm:w-80 max-sm:fixed max-sm:inset-x-3 max-sm:bottom-24 max-sm:top-auto max-sm:max-h-[70dvh] max-sm:w-auto"
    >
      <ul className="space-y-2">
        {chapters.map((chapter, chapterPos) => (
          <li key={chapter.index}>
            <Button
              variant="ghost"
              size="sm"
              className={`min-h-11 w-full justify-start ${
                chapterPos === currentChapterIndex
                  ? "bg-accent-soft font-medium text-text hover:bg-accent-soft"
                  : ""
              }`}
              onClick={() => onSeek(chapter.start_seconds)}
            >
              <span className="cf-numeric">
                {formatPlayerTime(chapter.start_seconds)}
              </span>
              <span>
                {chapter.title &&
                !/^\d{1,2}:\d{2}(:\d{2})?(\.\d+)?$/.test(chapter.title.trim())
                  ? chapter.title
                  : `Chapter ${chapterPos + 1}`}
              </span>
              {chapterPos === currentChapterIndex ? (
                <Check aria-hidden="true" className="ml-auto size-4 shrink-0" />
              ) : null}
            </Button>
          </li>
        ))}
      </ul>
      <div className="flex justify-end">
        <Button variant="secondary" size="sm" className="min-h-11" onClick={onClose}>
          Close
        </Button>
      </div>
    </motion.div>
  );
}

export function ShortcutsPanel({
  onClose,
  panelRef,
}: {
  onClose: () => void;
  panelRef?: RefObject<HTMLDivElement | null>;
}) {
  return (
    <div className="absolute inset-0 z-30 flex items-center justify-center p-3">
      <div
        aria-hidden="true"
        className="absolute inset-0"
        onPointerDown={(event) => {
          event.stopPropagation();
          onClose();
        }}
        onClick={(event) => event.stopPropagation()}
      />
      <motion.div
        ref={panelRef}
        role="dialog"
        aria-label="Keyboard shortcuts"
        style={{ transformOrigin: "center" }}
        initial={{ opacity: 0, scale: 0.97, y: 4 }}
        animate={{ opacity: 1, scale: 1, y: 0 }}
        exit={{
          opacity: 0,
          scale: 0.97,
          transition: { duration: DUR.exit, ease: EASE.exit },
        }}
        transition={SPRING.dialog}
        className="relative max-h-full w-full max-w-xl space-y-3 overflow-y-auto rounded-lg border border-border bg-surface p-4 shadow-dialog"
      >
        <div className="flex items-center justify-between gap-3">
          <h2 className="text-sm font-semibold text-text">Keyboard shortcuts</h2>
          <Button
            variant="ghost"
            size="sm"
            className="min-h-11 min-w-11 px-2"
            onClick={onClose}
            aria-label="Close keyboard shortcuts"
            icon={<X aria-hidden="true" className="size-5 shrink-0" />}
          >
            <span className="sr-only">Close</span>
          </Button>
        </div>
        <ul className="space-y-2">
          {SHORTCUT_HELP.map((row) => (
            <li
              key={row.keys}
              className="flex flex-wrap items-center gap-2 text-sm text-text"
            >
              <kbd className="rounded border border-border bg-surface2 px-1.5 py-0.5 font-mono text-xs text-text">
                {row.keys}
              </kbd>
              <span>{row.action}</span>
            </li>
          ))}
        </ul>
      </motion.div>
    </div>
  );
}

export function ResumePrompt({
  target,
  onResume,
  onStartOver,
}: {
  /** Absolute saved position (seconds), displayed in the prompt. */
  target: number;
  onResume: () => void;
  onStartOver: () => void;
}) {
  return (
    <div
      role="dialog"
      aria-label="Resume playback"
      className="absolute inset-0 z-20 flex items-center justify-center bg-black/60 px-4"
    >
      <div className="w-full max-w-sm space-y-3 rounded-xl border border-border bg-surface px-5 py-4 text-center">
        <p className="text-sm font-medium text-text">
          Resume from {formatResumeAt(target)}?
        </p>
        <div className="flex flex-wrap items-center justify-center gap-3">
          <Button variant="primary" size="sm" className="min-h-11" onClick={onResume}>
            Resume
          </Button>
          <Button
            variant="secondary"
            size="sm"
            className="min-h-11"
            onClick={onStartOver}
          >
            Start over
          </Button>
        </div>
      </div>
    </div>
  );
}

// LANGUAGE_NAMES/languageName now live in playerTimeline.ts.

export function trackLabel(
  track: PlaybackTrackOut,
  kind: "Audio" | "Subtitle",
  ordinal: number,
): string {
  const parts = [track.title, languageName(track.language)]
    .map((part) => part?.trim())
    .filter((part): part is string => Boolean(part));
  const unique = [...new Set(parts)];
  return unique.length > 0 ? unique.join(" · ") : `${kind} ${ordinal}`;
}

// Cue size multipliers (unitless): theme.css scales them by vmin
// so subtitles grow with the video instead of staying at a fixed
// pixel size.
export const SUBTITLE_SIZES = [
  { value: "small", label: "Small", cue: "0.85" },
  { value: "default", label: "Default", cue: "1" },
  { value: "large", label: "Large", cue: "1.3" },
] as const;

// Flat radio rows (YouTube-style settings lists): no nested popup
// layer inside the panel, so select interactions can never close
// or be clipped by the panel that hosts them.
function subtitleShortLabel(track: PlaybackTrackOut, ordinal: number): string {
  const base = track.language?.trim()
    ? track.language.trim().toUpperCase()
    : track.title?.trim() || `CC${ordinal}`;
  return track.title && /sdh/i.test(track.title) && !/sdh/i.test(base)
    ? `${base} SDH`
    : base;
}

/**
 * Compact in-panel segmented control: label left, options right.
 * Single-level by design — no nested popups or submenus, so the
 * panel height never changes and no layering can misfire.
 */
function SettingsSegmentedRow({
  label,
  ariaLabel,
  options,
  value,
  onChange,
}: {
  label: string;
  ariaLabel: string;
  options: { value: string; label: string; ariaLabel?: string }[];
  value: string;
  onChange: (value: string) => void;
}) {
  return (
    <div className="flex items-center justify-between gap-3">
      <span className="text-sm text-text">{label}</span>
      <div
        role="radiogroup"
        aria-label={ariaLabel}
        className="flex max-w-[62%] overflow-x-auto rounded-md bg-surface2 p-0.5"
      >
        {options.map((option) => {
          const checked = value === option.value;
          return (
            <button
              key={option.value}
              type="button"
              role="radio"
              aria-checked={checked}
              aria-label={option.ariaLabel ?? option.label}
              onClick={() => onChange(option.value)}
              className={`min-h-11 min-w-11 shrink-0 cursor-pointer rounded px-2.5 text-xs outline-none transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text ${
                checked
                  ? "bg-accent-soft font-semibold text-text shadow-[inset_0_0_0_1px_var(--color-accent)]"
                  : "text-muted hover:text-text"
              }`}
            >
              {option.label}
            </button>
          );
        })}
      </div>
    </div>
  );
}

export function SettingsPopover({
  popoverRef,
  audioTracks,
  audioValue,
  onAudioChange,
  subtitles,
  selectedSub,
  onSubtitleChange,
  subtitleSize,
  onSubtitleSizeChange,
  currentRate,
  onSpeedChange,
  externalPending,
  onExternalPlay,
  saveFramePending,
  onSaveFrame,
  shortcutsExpanded,
  onToggleShortcuts,
  onClose,
  showPrevious = false,
  onPrevious,
  showNext = false,
  onNext,
  pipAvailable = false,
  onTogglePip,
}: {
  popoverRef: RefObject<HTMLDivElement | null>;
  audioTracks: PlaybackTrackOut[];
  audioValue: number;
  onAudioChange: (value: string) => void;
  subtitles: PlaybackTrackOut[];
  selectedSub: string;
  onSubtitleChange: (value: string) => void;
  subtitleSize: string;
  onSubtitleSizeChange: (value: string) => void;
  currentRate: number;
  onSpeedChange: (value: string) => void;
  externalPending: boolean;
  onExternalPlay: () => void;
  saveFramePending: boolean;
  onSaveFrame: () => void;
  shortcutsExpanded: boolean;
  onToggleShortcuts: () => void;
  onClose: () => void;
  showPrevious?: boolean;
  onPrevious?: () => void;
  showNext?: boolean;
  onNext?: () => void;
  pipAvailable?: boolean;
  onTogglePip?: () => void;
}) {
  const speedIndex = PLAYBACK_RATES.indexOf(currentRate);
  const cycleSpeed = (direction: 1 | -1) => {
    const next =
      PLAYBACK_RATES[
        Math.min(Math.max(speedIndex + direction, 0), PLAYBACK_RATES.length - 1)
      ];
    if (next !== undefined) onSpeedChange(String(next));
  };
  return (
    <motion.div
      ref={popoverRef}
      role="dialog"
      aria-label="Player settings"
      style={{ transformOrigin: "bottom right" }}
      initial={{ opacity: 0, scale: 0.97, y: 4 }}
      animate={{ opacity: 1, scale: 1, y: 0 }}
      exit={{
        opacity: 0,
        scale: 0.97,
        transition: { duration: DUR.exit, ease: EASE.exit },
      }}
      transition={SPRING.dialog}
      className="absolute inset-x-3 bottom-24 z-30 max-h-[calc(100%-9rem)] space-y-3 overflow-y-auto rounded-lg border border-border bg-surface p-4 shadow-dialog sm:left-auto sm:right-3 sm:w-80 max-sm:fixed max-sm:inset-x-3 max-sm:bottom-24 max-sm:top-auto max-sm:max-h-[70dvh] max-sm:w-auto"
    >
      <div className="flex items-center justify-between gap-3">
        <h2 className="text-sm font-semibold text-text">Player settings</h2>
        <Button
          variant="ghost"
          size="sm"
          className="min-h-11 min-w-11 px-2"
          onClick={onClose}
          aria-label="Close player settings"
          icon={<X aria-hidden="true" className="size-5 shrink-0" />}
        >
          <span className="sr-only">Close</span>
        </Button>
      </div>
      {audioTracks.length > 1 ? (
        <SettingsSegmentedRow
          label="Audio"
          ariaLabel="Audio"
          value={String(audioValue)}
          onChange={onAudioChange}
          options={audioTracks.map((track, audioIdx) => ({
            value: String(track.index),
            label:
              languageName(track.language) ??
              track.title ??
              `Audio ${audioIdx + 1}`,
            ariaLabel: `${trackLabel(track, "Audio", audioIdx + 1)}${track.default ? " (default)" : ""}`,
          }))}
        />
      ) : null}
      {subtitles.length > 0 ? (
        <SettingsSegmentedRow
          label="Subtitles"
          ariaLabel="Subtitles"
          value={selectedSub}
          onChange={onSubtitleChange}
          options={[
            { value: "off", label: "Off" },
            ...subtitles.map((track, subtitleIdx) => ({
              value: String(track.index),
              label: subtitleShortLabel(track, subtitleIdx + 1),
              ariaLabel: `${trackLabel(track, "Subtitle", subtitleIdx + 1)}${track.default ? " (default)" : ""}`,
            })),
          ]}
        />
      ) : null}
      {subtitles.length > 0 ? (
        <SettingsSegmentedRow
          label="Subtitle size"
          ariaLabel="Subtitle size"
          value={subtitleSize}
          onChange={onSubtitleSizeChange}
          options={SUBTITLE_SIZES.map((size) => ({
            value: size.value,
            label: size.label,
            ariaLabel: size.label,
          }))}
        />
      ) : null}
      <div className="flex items-center justify-between gap-3">
        <span className="text-sm text-text">Playback speed</span>
        <div className="flex items-center gap-1">
          <Button
            variant="ghost"
            size="sm"
            className="min-h-11 min-w-11 px-2"
            icon={<Minus aria-hidden="true" className="size-5 shrink-0" />}
            aria-label="Decrease playback speed"
            disabled={speedIndex <= 0}
            onClick={() => cycleSpeed(-1)}
          >
            <span className="sr-only">Decrease playback speed</span>
          </Button>
          <span className="cf-numeric w-12 text-center text-sm font-medium text-text">
            {currentRate}x
          </span>
          <Button
            variant="ghost"
            size="sm"
            className="min-h-11 min-w-11 px-2"
            icon={<Plus aria-hidden="true" className="size-5 shrink-0" />}
            aria-label="Increase playback speed"
            disabled={speedIndex >= PLAYBACK_RATES.length - 1}
            onClick={() => cycleSpeed(1)}
          >
            <span className="sr-only">Increase playback speed</span>
          </Button>
        </div>
      </div>
      {showPrevious || showNext || pipAvailable ? (
        <div className="flex gap-2 lg:hidden">
          {showPrevious ? (
            <Button
              variant="secondary"
              size="sm"
              className="flex-1"
              onClick={onPrevious}
              icon={<SkipBack aria-hidden="true" className="size-4 shrink-0" />}
            >
              Previous
            </Button>
          ) : null}
          {showNext ? (
            <Button
              variant="secondary"
              size="sm"
              className="flex-1"
              onClick={onNext}
              icon={<SkipForward aria-hidden="true" className="size-4 shrink-0" />}
            >
              Next
            </Button>
          ) : null}
          {pipAvailable ? (
            <Button
              variant="secondary"
              size="sm"
              className="flex-1"
              onClick={onTogglePip}
              icon={
                <PictureInPicture2 aria-hidden="true" className="size-4 shrink-0" />
              }
            >
              PiP
            </Button>
          ) : null}
        </div>
      ) : null}
      <Button
        variant="secondary"
        size="sm"
        loading={externalPending}
        onClick={onExternalPlay}
        icon={<MonitorPlay aria-hidden="true" className="size-4 shrink-0" />}
        className="w-full"
        aria-label="Play in your player (external player)"
      >
        {externalPending ? "Starting…" : "External player"}
      </Button>
      <Button
        variant="secondary"
        size="sm"
        loading={saveFramePending}
        onClick={onSaveFrame}
        icon={<Camera aria-hidden="true" className="size-4 shrink-0" />}
        className="w-full"
        aria-label="Save frame as image"
      >
        {saveFramePending ? "Saving…" : "Save frame"}
      </Button>
      <Button
        variant="secondary"
        size="sm"
        onClick={onToggleShortcuts}
        aria-expanded={shortcutsExpanded}
        className="w-full"
      >
        Shortcuts
      </Button>
    </motion.div>
  );
}

function TransportTip({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  return (
    <TooltipPrimitive.Root>
      <TooltipPrimitive.Trigger asChild>{children}</TooltipPrimitive.Trigger>
      <TooltipPrimitive.Portal>
        <TooltipPrimitive.Content
          side="top"
          sideOffset={6}
          className="cf-menu-content z-[var(--z-toast)] rounded-md border border-border bg-surface2 px-2 py-1 text-meta text-text shadow-menu"
        >
          {label}
        </TooltipPrimitive.Content>
      </TooltipPrimitive.Portal>
    </TooltipPrimitive.Root>
  );
}

/**
 * Industry-standard ±10s glyphs (Netflix/Disney+/Plex/Jellyfin):
 * circular arrow with the numeral inside, no text beside the icon.
 * Arc paths follow Lucide's rotate icons; the "10" rides inside.
 */
function SeekBack10Icon({ className }: { className?: string }) {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      className={className}
    >
      <path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8" />
      <path d="M3 3v5h5" />
      <text
        x="12"
        y="12.5"
        textAnchor="middle"
        dominantBaseline="central"
        fontSize="6.5"
        fontWeight="700"
        fill="currentColor"
        stroke="none"
      >
        10
      </text>
    </svg>
  );
}

function SeekForward10Icon({ className }: { className?: string }) {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      className={className}
    >
      <path d="M21 12a9 9 0 1 1-9-9c2.52 0 4.93 1 6.74 2.74L21 8" />
      <path d="M21 3v5h-5" />
      <text
        x="12"
        y="12.5"
        textAnchor="middle"
        dominantBaseline="central"
        fontSize="6.5"
        fontWeight="700"
        fill="currentColor"
        stroke="none"
      >
        10
      </text>
    </svg>
  );
}

export function TransportBar({
  showPrevious,
  onPrevious,
  isPaused,
  onTogglePlayback,
  onSeekBy,
  showNext,
  onNext,
  muted,
  volumeValue,
  onToggleMute,
  onVolumeInput,
  currentSeconds,
  durationSeconds,
  chaptersDisabled,
  showChapters,
  onToggleChapters,
  chaptersTriggerRef,
  settingsTriggerRef,
  showSettings,
  onToggleSettings,
  pipAvailable,
  onTogglePip,
  onToggleFullscreen,
  isFullscreen = false,
}: {
  showPrevious: boolean;
  onPrevious: () => void;
  isPaused: boolean;
  onTogglePlayback: () => void;
  onSeekBy: (seconds: number) => void;
  showNext: boolean;
  onNext: () => void;
  muted: boolean;
  volumeValue: number;
  onToggleMute: () => void;
  onVolumeInput: (event: ChangeEvent<HTMLInputElement>) => void;
  currentSeconds: number;
  durationSeconds: number;
  chaptersDisabled: boolean;
  chaptersTriggerRef?: RefObject<HTMLSpanElement | null>;
  showChapters: boolean;
  onToggleChapters: () => void;
  settingsTriggerRef: RefObject<HTMLSpanElement | null>;
  showSettings: boolean;
  onToggleSettings: () => void;
  pipAvailable: boolean;
  onTogglePip: () => void;
  onToggleFullscreen: () => void;
  isFullscreen?: boolean;
}) {
  return (
    <div className="flex flex-wrap items-center gap-2">
      {showPrevious ? (
        <TransportTip label="Previous episode (Shift+N)">
          <Button
            variant="ghost"
            size="sm"
            className="min-h-11 min-w-11 text-text max-lg:hidden"
            onClick={onPrevious}
            icon={<SkipBack aria-hidden="true" className="size-5 shrink-0" />}
            aria-label="Previous episode (Shift+N)"
          >
            <span className="sr-only">Previous episode (Shift+N)</span>
          </Button>
        </TransportTip>
      ) : null}
      <TransportTip label={isPaused ? "Play (Space)" : "Pause (Space)"}>
        <Button
          variant="ghost"
          size="sm"
          className="min-h-11 min-w-11 text-text max-lg:order-1"
          onClick={onTogglePlayback}
          icon={
            isPaused ? (
              <Play aria-hidden="true" className="size-5 shrink-0 fill-current" />
            ) : (
              <Pause aria-hidden="true" className="size-5 shrink-0" />
            )
          }
          aria-label={isPaused ? "Play" : "Pause"}
        >
          <span className="sr-only">{isPaused ? "Play" : "Pause"}</span>
        </Button>
      </TransportTip>
      <Button
        variant="ghost"
        size="sm"
        className="min-h-11 min-w-11 text-text max-lg:order-2"
        onClick={() => onSeekBy(-10)}
        icon={<SeekBack10Icon className="size-6 shrink-0" />}
        aria-label="Back 10 seconds (Left/J)"
        title="Back 10 seconds (Left/J)"
      >
        <span className="sr-only">Back 10 seconds</span>
      </Button>
      <Button
        variant="ghost"
        size="sm"
        className="min-h-11 min-w-11 text-text max-lg:order-3"
        onClick={() => onSeekBy(10)}
        icon={<SeekForward10Icon className="size-6 shrink-0" />}
        aria-label="Forward 10 seconds (Right/L)"
        title="Forward 10 seconds (Right/L)"
      >
        <span className="sr-only">Forward 10 seconds</span>
      </Button>
      {/* Forced row break only at phone widths: wider narrow windows
          fit one row, and an unconditional break stranded a hole
          after the time chip (user screenshot). */}
      <div aria-hidden="true" className="basis-full sm:hidden max-sm:order-5" />
      {showNext ? (
        <TransportTip label="Next episode (N)">
          <Button
            variant="ghost"
            size="sm"
            className="min-h-11 min-w-11 text-text max-lg:hidden"
            onClick={onNext}
            icon={
              <SkipForward aria-hidden="true" className="size-5 shrink-0" />
            }
            aria-label="Next episode (N)"
          >
            <span className="sr-only">Next episode (N)</span>
          </Button>
        </TransportTip>
      ) : null}
      <TransportTip label={muted ? "Unmute (M)" : "Mute (M)"}>
        <Button
          variant="ghost"
          size="sm"
          className="min-h-11 min-w-11 text-text max-lg:order-6"
          onClick={onToggleMute}
          icon={
            muted ? (
              <VolumeX aria-hidden="true" className="size-5 shrink-0" />
            ) : (
              <Volume2 aria-hidden="true" className="size-5 shrink-0" />
            )
          }
          aria-label={muted ? "Unmute (M)" : "Mute (M)"}
        >
          <span className="sr-only">{muted ? "Unmute (M)" : "Mute (M)"}</span>
        </Button>
      </TransportTip>
      <input
        type="range"
        min={0}
        max={1}
        step={0.05}
        value={volumeValue}
        onChange={onVolumeInput}
        aria-label="Volume"
        style={{ "--vol-pct": `${Math.round(volumeValue * 100)}%` } as CSSProperties}
        className="cf-range cf-range-volume hidden h-11 w-24 cursor-pointer lg:block"
      />
      <span className="cf-numeric order-none rounded bg-black/70 px-2 py-1 text-xs whitespace-nowrap text-text max-lg:order-4">
        {formatPlayerTime(currentSeconds)} /{" "}
        {durationSeconds > 0 ? formatPlayerTime(durationSeconds) : "--:--"}
      </span>
      <div className="ml-auto flex items-center gap-2 max-lg:order-7">
        <span ref={chaptersTriggerRef} className="flex">
          <TransportTip label="Chapters">
            <Button
              variant="ghost"
              size="sm"
              className="min-h-11 min-w-11 text-text"
              onClick={onToggleChapters}
              icon={<List aria-hidden="true" className="size-5 shrink-0" />}
              aria-label="Chapters"
              aria-expanded={showChapters}
              disabled={chaptersDisabled}
            >
              <span className="sr-only">Chapters</span>
            </Button>
          </TransportTip>
        </span>
        <span ref={settingsTriggerRef} className="flex">
          <TransportTip label="Player settings">
            <Button
              variant="ghost"
              size="sm"
              className="min-h-11 min-w-11 text-text"
              onClick={onToggleSettings}
              icon={
                <SettingsIcon aria-hidden="true" className="size-5 shrink-0" />
              }
              aria-label="Player settings"
              aria-expanded={showSettings}
            >
              <span className="sr-only">Player settings</span>
            </Button>
          </TransportTip>
        </span>
        {pipAvailable ? (
          <TransportTip label="Picture in picture (I)">
            <Button
              variant="ghost"
              size="sm"
              className="min-h-11 min-w-11 text-text max-lg:hidden"
              onClick={onTogglePip}
              icon={
                <PictureInPicture2 aria-hidden="true" className="size-5 shrink-0" />
              }
              aria-label="Picture in picture (I)"
            >
              <span className="sr-only">Picture in picture (I)</span>
            </Button>
          </TransportTip>
        ) : null}
        <TransportTip
          label={isFullscreen ? "Exit fullscreen (Esc)" : "Fullscreen (F)"}
        >
          <Button
            variant="ghost"
            size="sm"
            className="min-h-11 min-w-11 text-text"
            onClick={onToggleFullscreen}
            icon={
              isFullscreen ? (
                <Minimize aria-hidden="true" className="size-5 shrink-0" />
              ) : (
                <Maximize aria-hidden="true" className="size-5 shrink-0" />
              )
            }
            aria-label={isFullscreen ? "Exit fullscreen" : "Fullscreen (F)"}
          >
            <span className="sr-only">
              {isFullscreen ? "Exit fullscreen" : "Fullscreen (F)"}
            </span>
          </Button>
        </TransportTip>
      </div>
    </div>
  );
}

export interface ChapterMarker {
  index: number;
  pct: number;
}

export interface SeekbarPreviews {
  storyboard: { cue: StoryboardCue; pct: number; abs: number } | null;
  frame: { url: string; pct: number; abs: number } | null;
}

export function Seekbar({
  onPointerMove,
  onPointerLeave,
  bufferedSegment,
  chapterMarkers,
  seekMin,
  seekMax,
  seekValue,
  seekValueText,
  onSeekCommit,
  previews,
}: {
  onPointerMove: (event: PointerEvent<HTMLDivElement>) => void;
  onPointerLeave: () => void;
  /** Encoded/buffered window as percentages of the full timeline. */
  bufferedSegment: { leftPct: number; widthPct: number };
  chapterMarkers: ChapterMarker[];
  seekMin: number;
  seekMax: number;
  seekValue: number;
  seekValueText: string;
  /** Commit a scrubbed position (absolute seconds), once, on release. */
  onSeekCommit: (value: number) => void;
  previews: SeekbarPreviews;
}) {
  const { storyboard: storyboardPreview, frame: framePreview } = previews;
  // Scrubbing is commit-on-release: input events during a drag only
  // move the thumb (local state); the native change event — fired
  // once on pointer release, and per press for keyboard steps —
  // commits exactly one seek. Seeking per input event would fire a
  // segment encode for every intermediate drag position.
  const seekInputRef = useRef<HTMLInputElement | null>(null);
  const [scrubValue, setScrubValue] = useState<number | null>(null);
  useEffect(() => {
    const input = seekInputRef.current;
    if (!input) return;
    const onChange = () => {
      onSeekCommit(Number(input.value));
      // Keep showing the committed position until the element's
      // own time catches up (seek landing lags the commit by
      // segment fetch + decode); clearing here made the thumb
      // snap back to the pre-seek position and then jump — the
      // rubberband. The catch-up effect below releases it.
    };
    input.addEventListener("change", onChange);
    return () => input.removeEventListener("change", onChange);
  }, [onSeekCommit]);
  // Release the optimistic scrub value once the element position
  // arrives at it (within a small tolerance for sub-second
  // landing jitter), with a hard timeout so a failed seek cannot
  // wedge the thumb forever.
  useEffect(() => {
    if (scrubValue == null) return;
    if (Math.abs(seekValue - scrubValue) <= 1.5) {
      setScrubValue(null);
      return;
    }
    const timer = setTimeout(() => setScrubValue(null), 15000);
    return () => clearTimeout(timer);
  }, [scrubValue, seekValue]);
  return (
    <div className="flex items-center gap-3">
      <div
        className="relative flex h-11 flex-1 items-center"
        onPointerMove={onPointerMove}
        onPointerLeave={onPointerLeave}
      >
        <div className="absolute left-0 h-1.5 w-full overflow-hidden rounded-full bg-surface2">
          <div
            className="absolute h-full bg-text/40"
            style={{
              left: `${bufferedSegment.leftPct}%`,
              width: `${bufferedSegment.widthPct}%`,
            }}
          />
        </div>
        {chapterMarkers.map((marker) => (
          <div
            key={marker.index}
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 h-3 w-[2px] -translate-y-1/2 bg-text/80"
            style={{ left: `${marker.pct}%` }}
          />
        ))}
        <input
          ref={seekInputRef}
          type="range"
          min={seekMin}
          max={seekMax}
          step={1}
          value={scrubValue ?? seekValue}
          aria-label="Seek"
          aria-valuetext={scrubValue != null ? formatPlayerTime(scrubValue) : seekValueText}
          onInput={(event) => setScrubValue(Number(event.currentTarget.value))}
          onKeyDown={(event) => {
            // A focused seek slider must seek like the rest of the
            // player (±10s), not the native 1s step: the global key
            // map deliberately yields arrows on ranges, so handle
            // them here instead of letting the native step run.
            const base = scrubValue ?? seekValue;
            if (event.key === "ArrowRight" || event.key === "ArrowUp") {
              event.preventDefault();
              const target = Math.min(seekMax, base + 10);
              // Optimistic scrub value: rapid presses must accumulate
              // from the last commit, not the lagging element time.
              setScrubValue(target);
              onSeekCommit(target);
            } else if (
              event.key === "ArrowLeft" ||
              event.key === "ArrowDown"
            ) {
              event.preventDefault();
              const target = Math.max(seekMin, base - 10);
              setScrubValue(target);
              onSeekCommit(target);
            }
          }}
          className="cf-range absolute inset-0 h-full w-full cursor-pointer"
        />
        {storyboardPreview ? (
          <div
            aria-hidden="true"
            className="pointer-events-none absolute -top-24 z-10 -translate-x-1/2"
            style={{
              left: `clamp(80px, ${storyboardPreview.pct}%, calc(100% - 80px))`,
            }}
          >
            <div
              className="overflow-hidden rounded-md shadow-menu ring-1 ring-white/10"
              style={{
                width: 160,
                height: Math.round(
                  (160 / storyboardPreview.cue.w) * storyboardPreview.cue.h,
                ),
              }}
            >
              <div
                className="h-full w-full"
                style={previewStyle(storyboardPreview.cue)}
              />
            </div>
            <p className="cf-numeric mx-auto mt-1 w-fit rounded bg-black/70 px-2 py-0.5 text-center text-xs text-text">
              {formatPlayerTime(storyboardPreview.abs)}
            </p>
          </div>
        ) : null}
        {framePreview ? (
          <div
            aria-hidden="true"
            className="pointer-events-none absolute -top-24 z-10 -translate-x-1/2"
            style={{
              left: `clamp(80px, ${framePreview.pct}%, calc(100% - 80px))`,
            }}
          >
            <div
              className="overflow-hidden rounded-md shadow-menu ring-1 ring-white/10"
              style={{ width: 160, height: 90 }}
            >
              <img
                src={framePreview.url}
                alt=""
                className="h-full w-full object-cover"
              />
            </div>
            <p className="cf-numeric mx-auto mt-1 w-fit rounded bg-black/70 px-2 py-0.5 text-center text-xs text-text">
              {formatPlayerTime(framePreview.abs)}
            </p>
          </div>
        ) : null}
      </div>
    </div>
  );
}

export function PreparingChip({
  percent,
  eta,
  showCancel,
  onCancel,
}: {
  percent: number | null;
  eta: string | null;
  showCancel: boolean;
  onCancel: () => void;
}) {
  const [elapsed, setElapsed] = useState(0);
  useEffect(() => {
    const timer = setInterval(() => setElapsed((value) => value + 1), 1000);
    return () => clearInterval(timer);
  }, []);
  return (
    <div
      role="status"
      aria-busy="true"
      className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center gap-3 bg-black/60 text-white"
    >
      <Loader2
        aria-hidden="true"
        className="size-8 animate-spin text-accent motion-reduce:animate-none"
      />
      <p className="text-sm font-medium">Preparing playback…</p>
      <p className="max-w-sm text-center text-xs text-white/80">
        First play prepares a browser-friendly copy of this file.
        Long episodes can take a moment.
      </p>
      <PrepareProgress percent={percent} eta={eta} />
      <p className="cf-numeric text-xs text-white/70">
        Elapsed {formatPlayerTime(elapsed)}
      </p>
      {showCancel ? (
        <Button
          variant="secondary"
          size="sm"
          className="pointer-events-auto"
          onClick={onCancel}
        >
          Cancel
        </Button>
      ) : null}
    </div>
  );
}

export interface SeekFeedbackState {
  side: "left" | "right";
  totalSeconds: number;
  burst: number;
}

/**
 * Tap/button/keyboard seek feedback (YouTube/Netflix pattern): a
 * ripple circle with direction chevrons on the side that was tapped,
 * plus the accumulated ±Ns total for rapid repeats. Re-keyed per
 * burst so repeat seeks restart the animation; the caller clears
 * the state after the burst settles.
 */
export function SeekFeedback({
  feedback,
}: {
  feedback: SeekFeedbackState | null;
}) {
  return (
    <>
      <span aria-live="polite" className="sr-only">
        {feedback
          ? `Seeked ${feedback.totalSeconds > 0 ? "+" : ""}${feedback.totalSeconds} seconds`
          : ""}
      </span>
      <AnimatePresence>
        {feedback ? (
          <motion.div
            key={feedback.burst}
            aria-hidden="true"
            initial={{ opacity: 0, scale: 0.8 }}
            animate={{ opacity: 1, scale: 1 }}
            exit={{
              opacity: 0,
              scale: 1.06,
              transition: { duration: DUR.exit, ease: EASE.exit },
            }}
            transition={SPRING.toast}
            className={`pointer-events-none absolute top-1/2 z-20 flex -translate-y-1/2 flex-col items-center ${
              feedback.side === "left" ? "left-[7%]" : "right-[7%]"
            }`}
          >
            <div className="flex size-20 items-center justify-center rounded-full bg-white/15 ring-1 ring-white/25 sm:size-24">
              {feedback.side === "left" ? (
                <ChevronsLeft className="size-9 text-white drop-shadow" />
              ) : (
                <ChevronsRight className="size-9 text-white drop-shadow" />
              )}
            </div>
            <p className="cf-numeric -mt-3 rounded-full bg-black/55 px-2.5 py-0.5 text-sm font-semibold text-white">
              {feedback.totalSeconds > 0 ? "+" : ""}
              {feedback.totalSeconds}s
            </p>
          </motion.div>
        ) : null}
      </AnimatePresence>
    </>
  );
}

// Hidden below sm: the two-row phone chrome + seekbar fill most of
// the short 16:9 stage, so the disc overlapped the time chip and
// duplicated the transport Play button. Stage taps still toggle
// playback (PlayerPage stage onClick), so nothing is lost.
export function CenterPlayButton({
  isEnded,
  onClick,
}: {
  isEnded: boolean;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-label={isEnded ? "Replay" : "Play"}
      className="absolute top-1/2 left-1/2 flex size-16 min-h-16 min-w-16 -translate-x-1/2 -translate-y-1/2 items-center justify-center rounded-full bg-black/60 text-white transition hover:bg-black/75 focus-visible:shadow-[var(--focus-ring)] focus-visible:outline-none max-sm:hidden"
    >
      {isEnded ? (
        <RotateCcw aria-hidden="true" className="size-8" />
      ) : (
        <Play aria-hidden="true" className="size-8 fill-current" />
      )}
    </button>
  );
}

function ExternalPlayBlock({
  externalPending,
  onExternalPlay,
  actionError,
}: {
  externalPending: boolean;
  onExternalPlay: () => void;
  actionError: string | null;
}) {
  return (
    <div className="-mt-6 flex flex-col items-center gap-2 px-6 pb-8">
      <Button
        variant="primary"
        loading={externalPending}
        onClick={onExternalPlay}
        icon={<Play aria-hidden="true" className="size-4 shrink-0 fill-current" />}
        aria-label="Play in your player"
      >
        {externalPending ? "Starting…" : "Play in your player"}
      </Button>
      {actionError ? (
        <p role="alert" className="max-w-md text-center text-xs text-danger">
          {actionError}
        </p>
      ) : null}
    </div>
  );
}

export function MissingToolPanel({
  tool,
  externalPending,
  onExternalPlay,
  actionError,
}: {
  tool: string;
  externalPending: boolean;
  onExternalPlay: () => void;
  actionError: string | null;
}) {
  return (
    <div className="rounded-xl border border-border bg-surface">
      <ErrorState
        message="Browser player isn't available"
        detail={`This install is missing ${tool}, which the built-in browser player needs to play this file. External players work without it.`}
      />
      <ExternalPlayBlock
        externalPending={externalPending}
        onExternalPlay={onExternalPlay}
        actionError={actionError}
      />
    </div>
  );
}

export function FatalErrorPanel({
  message,
  detail,
  onRetry,
  showExternal,
  externalPending,
  onExternalPlay,
  actionError,
}: {
  message: string;
  detail: string;
  onRetry: (() => void) | undefined;
  showExternal: boolean;
  externalPending: boolean;
  onExternalPlay: () => void;
  actionError: string | null;
}) {
  return (
    <div className="rounded-xl border border-border bg-surface">
      <ErrorState message={message} detail={detail} onRetry={onRetry} />
      {showExternal ? (
        <ExternalPlayBlock
          externalPending={externalPending}
          onExternalPlay={onExternalPlay}
          actionError={actionError}
        />
      ) : null}
    </div>
  );
}
