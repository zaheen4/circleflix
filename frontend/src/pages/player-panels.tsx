import {
  Check,
  List,
  Loader2,
  Maximize,
  Camera,
  MonitorPlay,
  Pause,
  PictureInPicture2,
  Play,
  RotateCcw,
  RotateCw,
  SkipBack,
  SkipForward,
  SlidersHorizontal,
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
  type PointerEvent,
  type ReactNode,
  type RefObject,
} from "react";

import { AnimatePresence, motion } from "motion/react";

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
}: {
  chapters: PlayerChapter[];
  onSeek: (absoluteSeconds: number) => void;
  onClose: () => void;
  panelRef?: RefObject<HTMLDivElement | null>;
}) {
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
      className="absolute inset-x-3 bottom-32 z-20 max-h-[calc(100%-9rem)] space-y-3 overflow-y-auto rounded-xl border border-border bg-surface p-4 shadow-xl sm:left-3 sm:right-auto sm:w-80 max-sm:fixed max-sm:inset-x-3 max-sm:bottom-20 max-sm:top-auto max-sm:max-h-[70dvh] max-sm:w-auto"
    >
      <ul className="space-y-2">
        {chapters.map((chapter, chapterPos) => (
          <li key={chapter.index}>
            <Button
              variant="ghost"
              size="sm"
              className="min-h-11 w-full justify-start"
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
      className="space-y-3 rounded-xl border border-border bg-surface p-4"
    >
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
      <div className="flex justify-end">
        <Button variant="secondary" size="sm" className="min-h-11" onClick={onClose}>
          Close
        </Button>
      </div>
    </motion.div>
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
function SettingsRadioRow({
  label,
  checked,
  onSelect,
}: {
  label: string;
  checked: boolean;
  onSelect: () => void;
}) {
  return (
    <button
      type="button"
      role="radio"
      aria-checked={checked}
      onClick={onSelect}
      className={`flex min-h-11 w-full cursor-pointer items-center gap-2 rounded-md px-3 py-2 text-left text-sm outline-none transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text ${
        checked
          ? "bg-surface2 font-medium text-text shadow-[inset_2px_0_0_var(--color-accent)]"
          : "text-muted hover:bg-surface2 hover:text-text"
      }`}
    >
      <span className="min-w-0 flex-1 truncate">{label}</span>
      {checked ? <Check aria-hidden="true" className="size-4 shrink-0" /> : null}
    </button>
  );
}

function SettingsRadioGroup({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  const headingId = useId();
  return (
    <div>
      <p id={headingId} className="mb-1 text-xs font-medium text-muted">
        {label}
      </p>
      <div
        role="radiogroup"
        aria-labelledby={headingId}
        className="max-h-44 space-y-0.5 overflow-y-auto"
      >
        {children}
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
}) {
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
      className="absolute inset-x-3 bottom-32 z-20 max-h-[calc(100%-9rem)] space-y-3 overflow-y-auto rounded-xl border border-border bg-surface p-4 shadow-xl sm:left-auto sm:right-3 sm:w-80 max-sm:fixed max-sm:inset-x-3 max-sm:bottom-20 max-sm:top-auto max-sm:max-h-[70dvh] max-sm:w-auto"
    >
      {audioTracks.length > 1 ? (
        <SettingsRadioGroup label="Audio">
          {audioTracks.map((track, audioIdx) => (
            <SettingsRadioRow
              key={track.index}
              label={`${trackLabel(track, "Audio", audioIdx + 1)}${track.default ? " (default)" : ""}`}
              checked={String(audioValue) === String(track.index)}
              onSelect={() => onAudioChange(String(track.index))}
            />
          ))}
        </SettingsRadioGroup>
      ) : null}
      {subtitles.length > 0 ? (
        <SettingsRadioGroup label="Subtitles">
          <SettingsRadioRow
            label="Off"
            checked={selectedSub === "off"}
            onSelect={() => onSubtitleChange("off")}
          />
          {subtitles.map((track, subtitleIdx) => (
            <SettingsRadioRow
              key={track.index}
              label={`${trackLabel(track, "Subtitle", subtitleIdx + 1)}${track.default ? " (default)" : ""}`}
              checked={selectedSub === String(track.index)}
              onSelect={() => onSubtitleChange(String(track.index))}
            />
          ))}
        </SettingsRadioGroup>
      ) : null}
      {subtitles.length > 0 ? (
        <SettingsRadioGroup label="Subtitle size">
          {SUBTITLE_SIZES.map((size) => (
            <SettingsRadioRow
              key={size.value}
              label={size.label}
              checked={subtitleSize === size.value}
              onSelect={() => onSubtitleSizeChange(size.value)}
            />
          ))}
        </SettingsRadioGroup>
      ) : null}
      <SettingsRadioGroup label="Playback speed">
        {PLAYBACK_RATES.map((rate) => (
          <SettingsRadioRow
            key={rate}
            label={`${rate}x`}
            checked={String(currentRate) === String(rate)}
            onSelect={() => onSpeedChange(String(rate))}
          />
        ))}
      </SettingsRadioGroup>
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
}) {
  return (
    <div className="flex flex-wrap items-center gap-2">
      {showPrevious ? (
        <Button
          variant="secondary"
          size="sm"
          className="min-h-11 min-w-11"
          onClick={onPrevious}
          icon={<SkipBack aria-hidden="true" className="size-4 shrink-0" />}
          aria-label="Previous episode (Shift+N)"
          title="Previous episode (Shift+N)"
        >
          <span className="sr-only">Previous episode (Shift+N)</span>
        </Button>
      ) : null}
      <Button
        variant="secondary"
        size="sm"
        className="min-h-11 min-w-11"
        onClick={onTogglePlayback}
        icon={
          isPaused ? (
            <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
          ) : (
            <Pause aria-hidden="true" className="size-4 shrink-0" />
          )
        }
        aria-label={isPaused ? "Play" : "Pause"}
        title="Play/Pause (Space)"
      >
        <span className="sr-only">{isPaused ? "Play" : "Pause"}</span>
      </Button>
      <Button
        variant="secondary"
        size="sm"
        className="min-h-11 min-w-11"
        onClick={() => onSeekBy(-10)}
        icon={<RotateCcw aria-hidden="true" className="size-4 shrink-0" />}
        aria-label="Back 10 seconds (Left/J)"
        title="Back 10 seconds (Left/J)"
      >
        -10s
      </Button>
      <Button
        variant="secondary"
        size="sm"
        className="min-h-11 min-w-11"
        onClick={() => onSeekBy(10)}
        icon={<RotateCw aria-hidden="true" className="size-4 shrink-0" />}
        aria-label="Forward 10 seconds (Right/L)"
        title="Forward 10 seconds (Right/L)"
      >
        +10s
      </Button>
      {showNext ? (
        <Button
          variant="secondary"
          size="sm"
          className="min-h-11 min-w-11"
          onClick={onNext}
          icon={
            <SkipForward aria-hidden="true" className="size-4 shrink-0" />
          }
          aria-label="Next episode (N)"
          title="Next episode (N)"
        >
          <span className="sr-only">Next episode (N)</span>
        </Button>
      ) : null}
      <Button
        variant="secondary"
        size="sm"
        className="min-h-11 min-w-11"
        onClick={onToggleMute}
        icon={
          muted ? (
            <VolumeX aria-hidden="true" className="size-4 shrink-0" />
          ) : (
            <Volume2 aria-hidden="true" className="size-4 shrink-0" />
          )
        }
        aria-label={muted ? "Unmute (M)" : "Mute (M)"}
        title={muted ? "Unmute (M)" : "Mute (M)"}
      >
        <span className="sr-only">{muted ? "Unmute (M)" : "Mute (M)"}</span>
      </Button>
      <input
        type="range"
        min={0}
        max={1}
        step={0.05}
        value={volumeValue}
        onChange={onVolumeInput}
        aria-label="Volume"
        className="hidden h-11 w-24 cursor-pointer accent-accent sm:block"
      />
      <span className="cf-numeric text-xs whitespace-nowrap text-muted">
        {formatPlayerTime(currentSeconds)} /{" "}
        {durationSeconds > 0 ? formatPlayerTime(durationSeconds) : "--:--"}
      </span>
      <div className="ml-auto flex items-center gap-2">
        <span ref={chaptersTriggerRef} className="flex">
          <Button
            variant="secondary"
            size="sm"
            className="min-h-11 min-w-11"
            onClick={onToggleChapters}
            icon={<List aria-hidden="true" className="size-4 shrink-0" />}
            aria-label="Chapters"
            title="Chapters"
            aria-expanded={showChapters}
            disabled={chaptersDisabled}
          >
            <span className="sr-only">Chapters</span>
          </Button>
        </span>
        <span ref={settingsTriggerRef} className="flex">
          <Button
            variant="secondary"
            size="sm"
            className="min-h-11 min-w-11"
            onClick={onToggleSettings}
            icon={
              <SlidersHorizontal aria-hidden="true" className="size-4 shrink-0" />
            }
            aria-label="Player settings"
            title="Player settings"
            aria-expanded={showSettings}
          >
            <span className="sr-only">Player settings</span>
          </Button>
        </span>
        {pipAvailable ? (
          <Button
            variant="secondary"
            size="sm"
            className="min-h-11 min-w-11"
            onClick={onTogglePip}
            icon={
              <PictureInPicture2 aria-hidden="true" className="size-4 shrink-0" />
            }
            aria-label="Picture in picture (I)"
            title="Picture in picture (I)"
          >
            <span className="sr-only">Picture in picture (I)</span>
          </Button>
        ) : null}
        <Button
          variant="secondary"
          size="sm"
          className="min-h-11 min-w-11"
          onClick={onToggleFullscreen}
          icon={<Maximize aria-hidden="true" className="size-4 shrink-0" />}
          aria-label="Fullscreen (F)"
          title="Fullscreen (F)"
        >
          <span className="sr-only">Fullscreen (F)</span>
        </Button>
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
            className="absolute h-full bg-muted/40"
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
            className="pointer-events-none absolute top-1/2 h-3 w-px -translate-y-1/2 bg-text/60"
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
          className="absolute inset-0 h-full w-full cursor-pointer accent-accent"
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
              className="overflow-hidden rounded-md border border-border bg-surface"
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
            <p className="mt-1 text-center text-xs text-muted tabular-nums">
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
              className="overflow-hidden rounded-md border border-border bg-surface"
              style={{ width: 160, height: 90 }}
            >
              <img
                src={framePreview.url}
                alt=""
                className="h-full w-full object-cover"
              />
            </div>
            <p className="mt-1 text-center text-xs text-muted tabular-nums">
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
      tabIndex={-1}
      aria-hidden="true"
      onClick={onClick}
      aria-label={isEnded ? "Replay" : "Play"}
      className="absolute top-1/2 left-1/2 flex size-16 min-h-16 min-w-16 -translate-x-1/2 -translate-y-1/2 items-center justify-center rounded-full bg-black/60 text-white transition hover:bg-black/75 focus-visible:outline-2 focus-visible:outline-accent"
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
