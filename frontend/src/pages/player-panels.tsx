import {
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
} from "lucide-react";
import {
  useEffect,
  useRef,
  useState,
  type ChangeEvent,
  type PointerEvent,
  type RefObject,
} from "react";

import type { PlaybackTrackOut } from "../api/client";
import { Button } from "../components/Button";
import { ErrorState } from "../components/ErrorState";
import { formatResumeAt } from "../lib/format";
import { PLAYBACK_RATES, SHORTCUT_HELP } from "./playerKeyboard";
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
  return (
    <>
      {countdownRemaining != null && countdownLabel ? (
        <div className="flex flex-wrap items-center gap-3">
          <p className="text-sm text-text">
            {countdownLabel} · playing in {countdownRemaining}s
          </p>
          <Button
            variant="secondary"
            size="sm"
            className="min-h-11"
            onClick={onCancelCountdown}
          >
            Cancel
          </Button>
        </div>
      ) : null}
      {playNextLabel ? (
        <Button
          size="sm"
          onClick={onPlayNext}
          className="w-full shrink-0 sm:w-auto"
        >
          {playNextLabel}
        </Button>
      ) : null}
    </>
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
}: {
  chapters: PlayerChapter[];
  onSeek: (absoluteSeconds: number) => void;
  onClose: () => void;
}) {
  return (
    <div
      role="dialog"
      aria-label="Chapters"
      className="absolute inset-x-3 bottom-32 z-20 max-h-[calc(100%-9rem)] space-y-3 overflow-y-auto rounded-xl border border-border bg-surface p-4 shadow-xl sm:left-3 sm:right-auto sm:w-80"
    >
      <ul className="space-y-2">
        {chapters.map((chapter) => (
          <li key={chapter.index}>
            <Button
              variant="secondary"
              size="sm"
              className="min-h-11 w-full justify-start"
              onClick={() => onSeek(chapter.start_seconds)}
            >
              <span className="tabular-nums">
                {formatPlayerTime(chapter.start_seconds)}
              </span>
              <span>{chapter.title ?? `Chapter ${chapter.index + 1}`}</span>
            </Button>
          </li>
        ))}
      </ul>
      <div className="flex justify-end">
        <Button variant="secondary" size="sm" className="min-h-11" onClick={onClose}>
          Close
        </Button>
      </div>
    </div>
  );
}

export function ShortcutsPanel({ onClose }: { onClose: () => void }) {
  return (
    <div
      role="dialog"
      aria-label="Keyboard shortcuts"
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

const LANGUAGE_NAMES: Record<string, string> = {
  eng: "English",
  spa: "Spanish",
  fre: "French",
  fra: "French",
  ger: "German",
  deu: "German",
  ita: "Italian",
  por: "Portuguese",
  jpn: "Japanese",
  kor: "Korean",
  chi: "Chinese",
  zho: "Chinese",
  rus: "Russian",
  ara: "Arabic",
  hin: "Hindi",
  dut: "Dutch",
  nld: "Dutch",
  swe: "Swedish",
  nor: "Norwegian",
  dan: "Danish",
  fin: "Finnish",
  pol: "Polish",
  tur: "Turkish",
  ukr: "Ukrainian",
};

export function languageName(language: string | null): string | null {
  if (!language) return null;
  const trimmed = language.trim();
  if (!trimmed) return null;
  return LANGUAGE_NAMES[trimmed.toLowerCase()] ?? trimmed;
}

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

export const SUBTITLE_SIZES = [
  { value: "small", label: "Small", cue: "0.85em" },
  { value: "default", label: "Default", cue: "1em" },
  { value: "large", label: "Large", cue: "1.3em" },
] as const;

const selectClassName =
  "mt-1 block min-h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent sm:w-auto";

export function SettingsPopover({
  popoverRef,
  audioLangValue,
  audioLangOptions,
  onAudioLangChange,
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
  audioLangValue: string;
  audioLangOptions: { value: string; label: string }[];
  onAudioLangChange: (event: ChangeEvent<HTMLSelectElement>) => void;
  audioTracks: PlaybackTrackOut[];
  audioValue: number;
  onAudioChange: (event: ChangeEvent<HTMLSelectElement>) => void;
  subtitles: PlaybackTrackOut[];
  selectedSub: string;
  onSubtitleChange: (event: ChangeEvent<HTMLSelectElement>) => void;
  subtitleSize: string;
  onSubtitleSizeChange: (event: ChangeEvent<HTMLSelectElement>) => void;
  currentRate: number;
  onSpeedChange: (event: ChangeEvent<HTMLSelectElement>) => void;
  externalPending: boolean;
  onExternalPlay: () => void;
  saveFramePending: boolean;
  onSaveFrame: () => void;
  shortcutsExpanded: boolean;
  onToggleShortcuts: () => void;
}) {
  return (
    <div
      ref={popoverRef}
      role="dialog"
      aria-label="Player settings"
      className="absolute inset-x-3 bottom-32 z-20 max-h-[calc(100%-9rem)] space-y-3 overflow-y-auto rounded-xl border border-border bg-surface p-4 shadow-xl sm:left-auto sm:right-3 sm:w-80"
    >
      <label className="block text-xs text-muted">
        Preferred audio language
        <select
          value={audioLangValue}
          onChange={onAudioLangChange}
          aria-label="Preferred audio language"
          className={selectClassName}
        >
          {audioLangOptions.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
      </label>
      {audioTracks.length > 1 ? (
        <label className="block text-xs text-muted">
          Audio
          <select
            value={audioValue}
            onChange={onAudioChange}
            className={selectClassName}
          >
            {audioTracks.map((track, audioIdx) => (
              <option key={track.index} value={track.index}>
                {trackLabel(track, "Audio", audioIdx + 1)}
                {track.default ? " (default)" : ""}
              </option>
            ))}
          </select>
        </label>
      ) : null}
      {subtitles.length > 0 ? (
        <label className="block text-xs text-muted">
          Subtitles
          <select
            value={selectedSub}
            onChange={onSubtitleChange}
            className={selectClassName}
          >
            <option value="off">Off</option>
            {subtitles.map((track, subtitleIdx) => (
              <option key={track.index} value={track.index}>
                {trackLabel(track, "Subtitle", subtitleIdx + 1)}
                {track.default ? " (default)" : ""}
              </option>
            ))}
          </select>
        </label>
      ) : null}
      {subtitles.length > 0 ? (
        <label className="block text-xs text-muted">
          Subtitle size
          <select
            value={subtitleSize}
            onChange={onSubtitleSizeChange}
            className={selectClassName}
          >
            {SUBTITLE_SIZES.map((size) => (
              <option key={size.value} value={size.value}>
                {size.label}
              </option>
            ))}
          </select>
        </label>
      ) : null}
      <label className="block text-xs text-muted">
        Playback speed
        <select
          value={currentRate}
          onChange={onSpeedChange}
          aria-label="Playback speed"
          className={selectClassName}
        >
          {PLAYBACK_RATES.map((rate) => (
            <option key={rate} value={rate}>
              {`${rate}x`}
            </option>
          ))}
        </select>
      </label>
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
    </div>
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
      <span className="text-xs whitespace-nowrap text-muted tabular-nums">
        {formatPlayerTime(currentSeconds)} /{" "}
        {formatPlayerTime(durationSeconds)}
      </span>
      <div className="ml-auto flex items-center gap-2">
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
  // commits exactly one seek. Seeking per input event would restart
  // bucket segmenting for every intermediate drag position.
  const seekInputRef = useRef<HTMLInputElement | null>(null);
  const [scrubValue, setScrubValue] = useState<number | null>(null);
  useEffect(() => {
    const input = seekInputRef.current;
    if (!input) return;
    const onChange = () => {
      onSeekCommit(Number(input.value));
      setScrubValue(null);
    };
    input.addEventListener("change", onChange);
    return () => input.removeEventListener("change", onChange);
  }, [onSeekCommit]);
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
          aria-valuetext={seekValueText}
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
