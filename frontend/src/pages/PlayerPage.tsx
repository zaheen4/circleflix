import {
  ArrowLeft,
  Loader2,
  MonitorPlay,
  Play,
  RotateCcw,
} from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ChangeEvent,
} from "react";
import { useNavigate, useParams, useSearchParams } from "react-router-dom";

import {
  ApiError,
  api,
  type EpisodeOut,
  type PlaybackTrackOut,
  type PlaybackTracksOut,
  type PrepareStatusOut,
  type TitleDetailOut,
} from "../api/client";
import {
  playSuccessMessage,
  saveProgressKeepalive,
  useEpisode,
  usePlaybackTracks,
  usePlayEpisode,
  useSetProgress,
  useSetWatched,
  useTitle,
} from "../api/hooks";
import { Button } from "../components/Button";
import { EmptyState } from "../components/EmptyState";
import { ErrorState } from "../components/ErrorState";
import { useToast } from "../components/Toast";
import {
  episodeCode,
  episodeDisplayName,
  formatResumeAt,
} from "../lib/format";
import { useUpNextCountdown } from "./useUpNextCountdown";

const AUTO_SAVE_MS = 10_000;

// Keep-next-ready prepare fires once playback enters its final
// stretch (or ends, whichever first) so the next episode's remux
// is warm by the time it is opened.
const KEEP_NEXT_REMAINING_SEC = 300;

interface PendingRestore {
  target: number;
  wasPlaying: boolean;
}

interface ResolvedEpisode {
  title: TitleDetailOut;
  episode: EpisodeOut;
}

interface PrepareRequest {
  episodeId: number;
  audio: number | null;
  initial: boolean;
}

const MAX_PREPARE_POLLS = 1800;
const PREPARE_TIMEOUT_ERROR =
  "Preparing this file is taking too long. Please try again.";
const PREPARE_GENERIC_ERROR =
  "Could not prepare this file for browser playback.";

/** Client mirror of the backend's browser-native test. */
export function isBrowserNativeTracks(tracks: PlaybackTracksOut): boolean {
  return (
    tracks.container === "mp4" &&
    tracks.video_codec === "h264" &&
    tracks.audio.every((track) => track.codec === "aac")
  );
}

/**
 * First downloaded episode after `currentId` in (season, number)
 * order, or null when there is none (series finale, movie).
 * A missing season counts as season 1 and a missing number sorts
 * last, mirroring the backend download-next ordering
 * (downloads.nextEpisodeLess) so both keep-next paths agree.
 * Powers the on-ended/near-end background prepare and the
 * ended-state "Play next episode" affordance.
 */
export function findNextDownloadedEpisode<
  T extends Pick<EpisodeOut, "id" | "season_number" | "number" | "status">,
>(episodes: T[], currentId: number | null): T | null {
  if (currentId == null) return null;
  const ordered = [...episodes].sort((a, b) => {
    const season = (a.season_number ?? 1) - (b.season_number ?? 1);
    if (season !== 0) return season;
    const number = (a.number ?? Infinity) - (b.number ?? Infinity);
    if (number !== 0) return number;
    return a.id - b.id;
  });
  const index = ordered.findIndex((entry) => entry.id === currentId);
  if (index < 0) return null;
  return ordered.slice(index + 1).find((entry) => entry.status === "downloaded") ?? null;
}

/**
 * Label for the ended-state next-episode button: the next episode's
 * code and display name when known, else the generic text.
 */
export function nextEpisodeLabel(
  episode: Pick<EpisodeOut, "season_number" | "number" | "name" | "filename">,
): string {
  const displayName = episodeDisplayName(episode);
  const parts = [episodeCode(episode), displayName].filter(
    (part) => part && part !== "Untitled episode",
  );
  return parts.length > 0 ? `Play next: ${parts.join(" ")}` : "Play next episode";
}

export function formatPrepareEta(etaSeconds: number | null): string | null {
  if (etaSeconds == null || !Number.isFinite(etaSeconds)) return null;
  const seconds = Math.max(0, Math.round(etaSeconds));
  if (seconds < 60) return `about ${seconds}s left`;
  return `about ${Math.round(seconds / 60)}m left`;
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

function streamUrl(
  episodeId: number,
  audio: number | null,
  defaultAudio: number | null,
): string {
  const base = `/api/playback/${episodeId}/stream.mp4`;
  return audio != null && audio !== defaultAudio
    ? `${base}?audio=${audio}`
    : base;
}

function mimeSupported(mime: string): boolean {
  try {
    if (
      typeof MediaSource !== "undefined" &&
      MediaSource.isTypeSupported?.(mime)
    ) {
      return true;
    }
  } catch {
    // Fall through to canPlayType.
  }
  try {
    return document.createElement("video").canPlayType(mime) !== "";
  } catch {
    return false;
  }
}

/**
 * Returns a display label when the reported video codec family is one
 * this browser cannot decode (probed before any stream is attached);
 * null means attempt playback (supported, or unknown/null codec —
 * the remux may still produce a playable file).
 */
function unsupportedVideoCodecLabel(videoCodec: string | null): string | null {
  const normalized = videoCodec?.trim().toLowerCase() ?? "";
  if (!normalized) return null;
  const candidates: Record<string, { label: string; mimes: string[] }> = {
    h264: {
      label: "H.264",
      mimes: [
        'video/mp4; codecs="avc1.640028"',
        'video/mp4; codecs="avc1.42E01E"',
        "video/mp4",
      ],
    },
    hevc: {
      label: "HEVC",
      mimes: [
        'video/mp4; codecs="hvc1.1.6.L153.B0"',
        'video/mp4; codecs="hev1.1.6.L153.B0"',
        'video/mp4; codecs="hvc1"',
        'video/mp4; codecs="hev1"',
      ],
    },
    av1: {
      label: "AV1",
      mimes: [
        'video/mp4; codecs="av01.0.05M.08"',
        'video/mp4; codecs="av01.0.04M.08"',
      ],
    },
    vp9: {
      label: "VP9",
      mimes: ['video/webm; codecs="vp9"', 'video/mp4; codecs="vp09.00.10.08"'],
    },
    vp8: { label: "VP8", mimes: ['video/webm; codecs="vp8"'] },
  };
  const family =
    normalized === "avc" || normalized === "h264"
      ? "h264"
      : normalized === "hevc" || normalized === "h265"
        ? "hevc"
        : normalized === "av1"
          ? "av1"
          : normalized === "vp9" || normalized === "vp09"
            ? "vp9"
            : normalized === "vp8" || normalized === "vp08"
              ? "vp8"
              : null;
  if (!family) return null;
  const { label, mimes } = candidates[family];
  return mimes.some(mimeSupported) ? null : label;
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

function languageName(language: string | null): string | null {
  if (!language) return null;
  const trimmed = language.trim();
  if (!trimmed) return null;
  return LANGUAGE_NAMES[trimmed.toLowerCase()] ?? trimmed;
}

function trackLabel(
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

function srclangFor(language: string | null): string {
  if (language && /^[A-Za-z]{2,3}([_-][A-Za-z0-9]+)*$/.test(language.trim())) {
    return language.trim().replace("_", "-");
  }
  return "und";
}

function videoErrorDetail(code: number, message: string): string {
  // MediaError.message is engine-specific: Firefox surfaces raw codes
  // like "NS_ERROR_DOM_MEDIA_METADATA_ERR (0x806e0006)", which mean
  // nothing to users next to the plain-language detail. Drop coded
  // messages; keep human-readable ones (e.g. Chrome's).
  const cleaned = message.trim();
  const isCoded =
    /(^|\s)(NS_ERROR|DOM_EXCEPTION|MEDIA_[A-Z_]+)/.test(cleaned) ||
    /\(0x[0-9a-f]+\)$/i.test(cleaned);
  const suffix = cleaned && !isCoded ? ` ${cleaned}` : "";
  switch (code) {
    case 2:
      return `The browser couldn't load the video stream.${suffix}`;
    case 3:
      return `This file's video or audio couldn't be decoded in the browser.${suffix}`;
    case 4:
      return `This file's format or codec isn't supported in the browser.${suffix}`;
    default:
      return `The video failed to load (error ${code}).${suffix}`;
  }
}

const selectClassName =
  "mt-1 block min-h-11 w-full rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text focus-visible:outline-2 focus-visible:outline-accent sm:w-auto";

/**
 * Built-in browser player: native controls over the seekable
 * file-mode stream (`/stream.mp4`, Range-served), subtitle/audio track
 * selectors, and reuse of the existing progress/watched/external-play
 * APIs. The served file's timeline is the content timeline, so the
 * element time is the position everywhere: native seeking needs no
 * reload, resume is a plain `currentTime` seek on loadedmetadata, and
 * an audio switch only re-requests the file with `?audio=` and
 * restores `currentTime` frame-accurately. Progress saves are
 * suppressed until each restore seek has landed, unsupported video
 * codecs are gated before a stream is attached, and only
 * server-convertible subtitle tracks are offered.
 */
export function PlayerPage() {
  const { episodeId: episodeIdParam } = useParams<{ episodeId: string }>();
  const [searchParams] = useSearchParams();
  const navigate = useNavigate();
  const toast = useToast();
  const queryClient = useQueryClient();

  const episodeId = episodeIdParam ? Number(episodeIdParam) : null;
  const episodeIdValid = episodeId != null && Number.isFinite(episodeId);
  const titleParam = searchParams.get("title") ?? searchParams.get("title_id");
  const titleId = titleParam ? Number(titleParam) : null;
  const titleIdValid = titleId != null && Number.isFinite(titleId);

  const episodeQuery = useEpisode(episodeIdValid ? episodeId : null);
  // Direct links carry no ?title=; fall back to the episode's own
  // title_id once the episode itself has resolved.
  const titleQuery = useTitle(
    titleIdValid ? titleId : (episodeQuery.data?.title_id ?? null),
  );
  const tracksQuery = usePlaybackTracks(episodeIdValid ? episodeId : null);
  const setProgress = useSetProgress();
  const setWatched = useSetWatched();
  const playEpisode = usePlayEpisode();

  const resolved = useMemo<ResolvedEpisode | null>(() => {
    if (!episodeIdValid) return null;
    if (titleQuery.data) {
      const episode =
        titleQuery.data.episodes.find((entry) => entry.id === episodeId) ?? null;
      if (episode) return { title: titleQuery.data, episode };
    }
    const cached = queryClient.getQueriesData<TitleDetailOut>({
      queryKey: ["title"],
    });
    for (const [, title] of cached) {
      if (!title) continue;
      const episode = title.episodes.find((entry) => entry.id === episodeId);
      if (episode) return { title, episode };
    }
    return null;
  }, [episodeId, episodeIdValid, queryClient, titleQuery.data]);
  // Direct /play/:id loads (no ?title=, cold query cache) resolve the
  // episode through its own endpoint so resume state is never guessed.
  const episode = resolved?.episode ?? episodeQuery.data ?? null;
  const title = resolved?.title ?? null;
  const nextEpisode = useMemo(
    () => (title ? findNextDownloadedEpisode(title.episodes, episodeId) : null),
    [title, episodeId],
  );

  const tracks = tracksQuery.data;
  const defaultAudioIndex =
    tracks?.audio.find((track) => track.default)?.index ??
    tracks?.audio[0]?.index ??
    null;

  // Capture the saved resume position once, before any of our own
  // periodic saves refetch the title and move progress_seconds.
  const resumeRef = useRef<number | null>(null);
  if (resumeRef.current == null && episode) {
    resumeRef.current = episode.progress_seconds > 0 ? episode.progress_seconds : 0;
  }

  const videoRef = useRef<HTMLVideoElement | null>(null);
  const pendingRestoreRef = useRef<PendingRestore | null>(null);
  // Saves are suppressed until the mount's restore seek (resume, or an
  // audio-switch restore) has actually landed; otherwise a pause or
  // pagehide at currentTime=0 during load would overwrite the saved
  // progress with 0. Starts false; the init effect flips it true when
  // no restore is needed, and seeked/canplay flip it after a restore.
  const resumeAppliedRef = useRef(false);
  const lastSavedRef = useRef(-1);
  const lastSaveAtRef = useRef(0);
  const endedRef = useRef(false);
  const watchedSentRef = useRef(false);
  const streamInitForRef = useRef<number | null>(null);
  const selectedSubRef = useRef<string>("off");

  const [streamState, setStreamState] = useState<{
    audio: number | null;
    key: number;
  }>({ audio: null, key: 0 });
  const [streamInitialized, setStreamInitialized] = useState(false);
  const [isPreparing, setIsPreparing] = useState(true);
  const [isPaused, setIsPaused] = useState(true);
  const [isEnded, setIsEnded] = useState(false);
  const [videoError, setVideoError] = useState<string | null>(null);
  const [codecError, setCodecError] = useState<string | null>(null);
  const [prepareError, setPrepareError] = useState<string | null>(null);
  const [prepareRequest, setPrepareRequest] = useState<PrepareRequest | null>(
    null,
  );
  const [prepareStatus, setPrepareStatus] = useState<PrepareStatusOut | null>(
    null,
  );
  const [actionError, setActionError] = useState<string | null>(null);
  const [selectedSub, setSelectedSub] = useState<string>("off");

  // Auto-advance to the next episode when the title opted in via
  // auto_download_next; replay (handlePlay) clears isEnded below,
  // which disables the countdown through `enabled`.
  const upNext = useUpNextCountdown({
    enabled: isEnded && !!nextEpisode && !!title?.auto_download_next,
    episodeKey: nextEpisode ? `${episodeId}->${nextEpisode.id}` : null,
    onFire: () => {
      if (nextEpisode && title)
        navigate(`/play/${nextEpisode.id}?title=${title.id}`);
    },
  });

  // Stream init (and therefore any progress save) waits until the
  // episode — and with it the saved resume position — is resolved.
  // Initializing against resume 0 would overwrite saved progress.
  const episodeResolutionPending =
    episodeIdValid && !episode && episodeQuery.isPending;
  const episodeResolutionFailed =
    episodeIdValid && !episode && episodeQuery.isError;

  // Only server-convertible subtitle tracks can be offered/rendered;
  // pre-flag responses (convertible undefined) count as convertible.
  const selectableSubtitles = useMemo(
    () => tracks?.subtitles.filter((track) => track.convertible !== false) ?? [],
    [tracks],
  );

  useEffect(() => {
    if (!episodeIdValid || !tracks || episodeResolutionPending) return;
    if (episodeId == null) return;
    if (streamInitForRef.current === episodeId) return;
    // Never initialize (or mark resume applied) before the episode's
    // saved position has been captured.
    if (resumeRef.current == null) return;
    streamInitForRef.current = episodeId;
    const unsupportedCodec = unsupportedVideoCodecLabel(tracks.video_codec);
    if (unsupportedCodec) {
      setCodecError(
        `Your browser can't decode ${unsupportedCodec} video, so this file can't play in the browser.`,
      );
      return;
    }
    const resume = resumeRef.current ?? 0;
    const defaultSub = tracks.subtitles.find(
      (track) => track.default && track.convertible !== false,
    );
    const subValue = defaultSub ? String(defaultSub.index) : "off";
    selectedSubRef.current = subValue;
    setSelectedSub(subValue);
    if (resume > 0) {
      pendingRestoreRef.current = { target: resume, wasPlaying: false };
      resumeAppliedRef.current = false;
    } else {
      resumeAppliedRef.current = true;
    }
    if (isBrowserNativeTracks(tracks)) {
      setStreamState({ audio: defaultAudioIndex, key: 0 });
      setIsPreparing(true);
      setStreamInitialized(true);
    } else {
      // Non-native files are remuxed in the background first; the
      // polling effect mounts the player once preparation is done.
      setPrepareError(null);
      setPrepareStatus(null);
      setIsPreparing(true);
      setPrepareRequest({
        episodeId,
        audio: defaultAudioIndex,
        initial: true,
      });
    }
  }, [
    defaultAudioIndex,
    episodeResolutionPending,
    episodeId,
    episodeIdValid,
    tracks,
  ]);

  // Background remux preparation: POST starts (or reuses) the server
  // remux, then status is polled on a setTimeout chain. Done mounts
  // (first play) or remounts the stream (audio switch) so the usual
  // loadedmetadata restore applies; errors surface through
  // prepareError. Transient poll failures keep polling.
  useEffect(() => {
    if (!prepareRequest) return;
    const { episodeId: prepareEpisodeId, audio, initial } = prepareRequest;
    let cancelled = false;
    let timeout: ReturnType<typeof setTimeout> | undefined;
    let polls = 0;

    const complete = () => {
      setPrepareStatus(null);
      setPrepareRequest(null);
      setIsPreparing(true);
      setStreamState((prev) => ({ audio, key: prev.key + 1 }));
      if (initial) setStreamInitialized(true);
    };

    const fail = (message: string) => {
      setPrepareStatus(null);
      setPrepareRequest(null);
      setIsPreparing(false);
      if (initial) {
        setPrepareError(message);
      } else {
        // Audio-switch preparation failed: keep the current stream
        // playing and surface the failure inline instead.
        pendingRestoreRef.current = null;
        resumeAppliedRef.current = true;
        setActionError(message);
      }
    };

    // Returns true when polling should continue.
    const handleStatus = (status: PrepareStatusOut): boolean => {
      if (status.state === "done") {
        complete();
        return false;
      }
      if (status.state === "error") {
        fail(status.error ?? PREPARE_GENERIC_ERROR);
        return false;
      }
      if (status.state === "cancelled") {
        fail(status.error ?? "Preparing this file was cancelled.");
        return false;
      }
      setPrepareStatus(status);
      return true;
    };

    const tick = async () => {
      if (cancelled) return;
      polls += 1;
      if (polls > MAX_PREPARE_POLLS) {
        fail(PREPARE_TIMEOUT_ERROR);
        return;
      }
      try {
        const status = await api<PrepareStatusOut>(
          `/api/playback/${prepareEpisodeId}/prepare-status${
            audio != null ? `?audio=${audio}` : ""
          }`,
        );
        if (cancelled) return;
        if (!handleStatus(status)) return;
      } catch {
        if (cancelled) return;
        // Transient fetch failure: keep polling.
      }
      if (!cancelled) {
        timeout = setTimeout(() => void tick(), 1000);
      }
    };

    void (async () => {
      let started: PrepareStatusOut;
      try {
        started = await api<PrepareStatusOut>(
          `/api/playback/${prepareEpisodeId}/prepare${
            audio != null ? `?audio=${audio}` : ""
          }`,
          { method: "POST" },
        );
      } catch (error) {
        if (cancelled) return;
        const detail = error instanceof ApiError ? error.detail : "";
        fail(
          detail && !/^Request failed with status \d+$/.test(detail)
            ? detail
            : PREPARE_GENERIC_ERROR,
        );
        return;
      }
      if (cancelled) return;
      if (!handleStatus(started)) return;
      timeout = setTimeout(() => void tick(), 1000);
    })();

    return () => {
      cancelled = true;
      if (timeout !== undefined) clearTimeout(timeout);
    };
  }, [prepareRequest]);

  const currentPosition = useCallback((): number => {
    return videoRef.current?.currentTime ?? 0;
  }, []);

  const saveProgress = useCallback(
    (position: number) => {
      if (!episodeIdValid || endedRef.current) return;
      // Never overwrite saved progress before this mount's resume (or
      // audio-restore) seek has landed — currentTime is still 0 then.
      if (!resumeAppliedRef.current) return;
      const rounded = Math.floor(position);
      if (!Number.isFinite(rounded) || rounded < 0) return;
      if (rounded === lastSavedRef.current) return;
      lastSavedRef.current = rounded;
      lastSaveAtRef.current = performance.now();
      setProgress.mutate(
        { episodeId, progressSeconds: rounded },
        {
          onError: () => {
            if (lastSavedRef.current === rounded) lastSavedRef.current = -1;
          },
        },
      );
    },
    [episodeId, episodeIdValid, setProgress],
  );

  // Leave-time save: pagehide/beforeunload plus unmount (SPA navigation
  // shows neither event). Same endpoint as useSetProgress, keepalive.
  useEffect(() => {
    if (!episodeIdValid) return;
    const save = () => {
      if (endedRef.current) return;
      if (!resumeAppliedRef.current) return;
      const position = Math.floor(videoRef.current?.currentTime ?? 0);
      if (!Number.isFinite(position) || position < 0) return;
      if (position === lastSavedRef.current) return;
      lastSavedRef.current = position;
      saveProgressKeepalive(episodeId, position);
    };
    const onHide = () => save();
    window.addEventListener("pagehide", onHide);
    window.addEventListener("beforeunload", onHide);
    return () => {
      window.removeEventListener("pagehide", onHide);
      window.removeEventListener("beforeunload", onHide);
      save();
    };
  }, [episodeId, episodeIdValid]);

  /** Reload the file stream for a new audio track (or retry), restoring
   * the current position once the new source's metadata arrives. */
  const reloadStream = useCallback(
    (target: number, options: { audio?: number | null; wasPlaying?: boolean } = {}) => {
      if (!episodeIdValid) return;
      pendingRestoreRef.current = {
        target,
        wasPlaying: options.wasPlaying ?? false,
      };
      // Suppress saves until the restore seek lands on the new source.
      resumeAppliedRef.current = false;
      setVideoError(null);
      setPrepareError(null);
      setPrepareRequest(null);
      setPrepareStatus(null);
      setIsPreparing(true);
      setStreamState((prev) => ({
        audio: options.audio !== undefined ? options.audio : prev.audio,
        key: prev.key + 1,
      }));
    },
    [episodeIdValid],
  );

  const applySubtitleSelection = useCallback(() => {
    const video = videoRef.current;
    if (!video) return;
    const selected = selectedSubRef.current;
    Array.from(video.textTracks).forEach((textTrack, index) => {
      const subtitle = selectableSubtitles[index];
      if (!subtitle) return;
      textTrack.mode =
        selected === "off"
          ? "disabled"
          : String(subtitle.index) === selected
            ? "showing"
            : "hidden";
    });
  }, [selectableSubtitles]);

  useEffect(() => {
    selectedSubRef.current = selectedSub;
    applySubtitleSelection();
  }, [applySubtitleSelection, selectedSub]);

  // Space/K toggles playback outside interactive controls. A focused
  // <video> keeps its native space handling, so we never double-toggle.
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== " " && event.key !== "k" && event.key !== "K") return;
      // Never hijack modified shortcuts (Ctrl/Cmd/Alt+K) or key-repeat.
      if (
        event.repeat ||
        event.ctrlKey ||
        event.metaKey ||
        event.altKey
      ) {
        return;
      }
      const target = event.target as HTMLElement | null;
      if (
        target &&
        (target.tagName === "INPUT" ||
          target.tagName === "SELECT" ||
          target.tagName === "TEXTAREA" ||
          target.tagName === "BUTTON" ||
          target.tagName === "A" ||
          target.isContentEditable ||
          target === videoRef.current)
      ) {
        return;
      }
      const video = videoRef.current;
      if (!video) return;
      event.preventDefault();
      if (video.paused || video.ended) {
        void video.play().catch(() => {});
      } else {
        video.pause();
      }
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, []);

  const handleExternalPlay = () => {
    if (!episodeIdValid) return;
    setActionError(null);
    playEpisode.mutate(episodeId, {
      onSuccess: (result) => toast.success(playSuccessMessage(result)),
      onError: (error) => {
        const detail =
          error instanceof ApiError
            ? error.detail
            : error.message || "Could not play this episode in your player.";
        setActionError(detail);
        toast.error(detail);
      },
    });
  };

  const togglePlayback = () => {
    const video = videoRef.current;
    if (!video) return;
    if (video.paused || video.ended) {
      void video.play().catch(() => {});
    } else {
      video.pause();
    }
  };

  // A restore counts as applied only once its seek has landed (the
  // seeked event, or canplay with no seek still in flight); saves stay
  // suppressed until then so a pause at currentTime=0 during the seek
  // cannot overwrite the saved position.
  const markRestoreAppliedIfLanded = useCallback(() => {
    const video = videoRef.current;
    if (!pendingRestoreRef.current || !video || video.seeking) return;
    pendingRestoreRef.current = null;
    resumeAppliedRef.current = true;
  }, []);

  const handleLoadedMetadata = () => {
    const video = videoRef.current;
    if (!video) return;
    applySubtitleSelection();
    const pending = pendingRestoreRef.current;
    if (!pending) {
      resumeAppliedRef.current = true;
      return;
    }
    if (Math.abs(video.currentTime - pending.target) > 0.05) {
      try {
        video.currentTime = pending.target;
      } catch {
        // Seeking to the restore point is best-effort.
      }
      // Pending stays set until the seek lands (seeked/canplay).
    } else {
      pendingRestoreRef.current = null;
      resumeAppliedRef.current = true;
    }
    if (pending.wasPlaying) {
      void video.play().catch(() => {});
    }
  };

  const handleSeeked = () => {
    markRestoreAppliedIfLanded();
  };

  const handleCanPlay = () => {
    setIsPreparing(false);
    markRestoreAppliedIfLanded();
  };

  // Keep-next-ready (opt-in via the title's auto_download_next
  // toggle, the same opt-in that queues the next download): start
  // the browser prepare for the next downloaded episode in the
  // background exactly once. Fire-and-forget — failures are
  // swallowed; opening that episode runs the normal prepare flow.
  const nextPrepareFiredRef = useRef<number | null>(null);
  const fireNextPrepare = () => {
    if (!nextEpisode || !title?.auto_download_next) return;
    if (nextPrepareFiredRef.current === nextEpisode.id) return;
    nextPrepareFiredRef.current = nextEpisode.id;
    void api<PrepareStatusOut>(`/api/playback/${nextEpisode.id}/prepare`, {
      method: "POST",
    }).catch(() => undefined);
  };

  const handleTimeUpdate = () => {
    const video = videoRef.current;
    if (!video) return;
    if (performance.now() - lastSaveAtRef.current >= AUTO_SAVE_MS) {
      saveProgress(video.currentTime);
    }
    const remaining = video.duration - video.currentTime;
    if (
      Number.isFinite(remaining) &&
      remaining > 0 &&
      remaining <= KEEP_NEXT_REMAINING_SEC
    ) {
      fireNextPrepare();
    }
  };

  const handlePause = () => {
    setIsPaused(true);
    if (!endedRef.current) {
      saveProgress(currentPosition());
    }
  };

  const handlePlay = () => {
    setIsPaused(false);
    setIsEnded(false);
    setIsPreparing(false);
    endedRef.current = false;
  };

  // On-ended backstop for the near-end trigger in handleTimeUpdate:
  // short episodes (or seek-to-end) may never cross the remaining-
  // time threshold while playing.
  useEffect(() => {
    if (isEnded) fireNextPrepare();
  }, [isEnded]);

  const handleEnded = () => {
    setIsEnded(true);
    setIsPaused(true);
    endedRef.current = true;
    if (!episodeIdValid || watchedSentRef.current) return;
    watchedSentRef.current = true;
    setWatched.mutate(
      { episodeId, watched: true },
      {
        onSuccess: () => toast.success("Finished — marked watched"),
        onError: (error) => {
          watchedSentRef.current = false;
          const detail =
            error instanceof ApiError
              ? error.detail
              : error.message || "Could not mark this episode watched.";
          setActionError(detail);
          toast.error(detail);
        },
      },
    );
  };

  const handleVideoError = () => {
    const video = videoRef.current;
    const mediaError = video?.error;
    if (!mediaError || mediaError.code === 1) return;
    // A stream that reached its end can still surface a late load
    // error; the ended/replay state is the correct surface then.
    if (endedRef.current) return;
    setIsPreparing(false);
    setVideoError(videoErrorDetail(mediaError.code, mediaError.message));
  };

  const handleAudioChange = (event: ChangeEvent<HTMLSelectElement>) => {
    const index = Number(event.target.value);
    if (!Number.isFinite(index)) return;
    if (!episodeIdValid || episodeId == null) return;
    const video = videoRef.current;
    const targetPosition = video ? video.currentTime : 0;
    const wasPlaying = !!video && !video.paused && !video.ended;
    // Native files reload directly only for the default track; every
    // other switch goes through background preparation first.
    if (
      tracks &&
      isBrowserNativeTracks(tracks) &&
      index === defaultAudioIndex
    ) {
      reloadStream(targetPosition, { audio: index, wasPlaying });
      return;
    }
    pendingRestoreRef.current = { target: targetPosition, wasPlaying };
    resumeAppliedRef.current = false;
    setVideoError(null);
    setPrepareError(null);
    setPrepareStatus(null);
    setIsPreparing(true);
    setPrepareRequest({ episodeId, audio: index, initial: false });
  };

  const handleSubtitleChange = (event: ChangeEvent<HTMLSelectElement>) => {
    setSelectedSub(event.target.value);
  };

  const handleRetry = () => {
    reloadStream(currentPosition(), { wasPlaying: false });
  };

  if (!episodeIdValid) {
    return (
      <section>
        <EmptyState
          title="Episode not found"
          message="This link is invalid."
          action={
            <Button variant="secondary" to="/">
              Go home
            </Button>
          }
        />
      </section>
    );
  }

  // Missing ffmpeg/ffprobe is a prerequisite problem, not a codec
  // problem: the backend names the tool in the 503 detail, and the UI
  // shows install guidance instead of a codec-style failure + Retry.
  const tracksErrorRawDetail =
    tracksQuery.isError && tracksQuery.error instanceof ApiError
      ? tracksQuery.error.detail
      : null;
  const missingTool = tracksErrorRawDetail?.includes("not available on this host")
    ? tracksErrorRawDetail.includes("ffprobe")
      ? "ffprobe"
      : "ffmpeg"
    : null;
  // Server fallback detail is already plain language; only map the
  // not-found status, and never surface raw HTTP status text.
  const tracksErrorDetail =
    tracksQuery.isError && !missingTool
      ? tracksQuery.error instanceof ApiError &&
        tracksQuery.error.status === 404
        ? "This episode couldn't be found."
        : tracksErrorRawDetail ||
          "The track list couldn't be loaded. Please try again."
      : null;
  const resolutionDetail = episodeResolutionFailed
    ? "This episode couldn't be found."
    : null;
  const fatalDetail =
    codecError ??
    prepareError ??
    resolutionDetail ??
    videoError ??
    tracksErrorDetail;
  const preparePercent =
    prepareStatus?.percent != null
      ? Math.min(100, Math.max(0, Math.round(prepareStatus.percent)))
      : null;
  const prepareEta = formatPrepareEta(prepareStatus?.eta_seconds ?? null);
  const showPlayer =
    streamInitialized && tracks && !fatalDetail && !missingTool;

  const code =
    episode && title?.kind === "tv" ? episodeCode(episode) : "";
  const episodeLabel = episode ? episodeDisplayName(episode) : "Now playing";
  const resume = resumeRef.current ?? 0;
  const watched = isEnded || episode?.watched_at != null;
  const backTo =
    title != null
      ? `/title/${title.id}?episode=${episodeId}`
      : episode
        ? `/title/${episode.title_id}?episode=${episodeId}`
        : titleIdValid
          ? `/title/${titleId}?episode=${episodeId}`
          : null;

  const handleRetryPrepare = () => {
    if (!episodeIdValid || episodeId == null) return;
    setPrepareError(null);
    setPrepareStatus(null);
    setIsPreparing(true);
    setPrepareRequest({ episodeId, audio: defaultAudioIndex, initial: true });
  };

  const handleCancelPrepare = () => {
    if (episodeIdValid && episodeId != null) {
      const targetAudio = prepareRequest?.audio;
      void api<PrepareStatusOut>(
        `/api/playback/${episodeId}/prepare${
          targetAudio != null ? `?audio=${targetAudio}` : ""
        }`,
        { method: "DELETE" },
      ).catch(() => {});
    }
    const wasInitialized = streamInitialized;
    setPrepareRequest(null);
    setPrepareStatus(null);
    if (wasInitialized) {
      // Audio switch while already playing: keep the current stream
      // and position untouched, just drop the pending switch.
      pendingRestoreRef.current = null;
      resumeAppliedRef.current = true;
      setIsPreparing(false);
    } else if (backTo) {
      navigate(backTo);
    } else {
      navigate(-1);
    }
  };

  const statusParts = [
    watched
      ? "Watched"
      : resume > 0
        ? `Resuming at ${formatResumeAt(resume)}`
        : null,
  ].filter((part): part is string => Boolean(part));

  return (
    <section className="space-y-5">
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0 space-y-1">
          {title?.name ? (
            <p className="text-xs font-medium tracking-wide text-accent uppercase">
              {title.name}
            </p>
          ) : null}
          <h1 className="text-2xl font-semibold break-words text-text sm:text-3xl">
            {code ? <span className="text-muted">{code} · </span> : null}
            {episodeLabel}
          </h1>
          {episode?.filename ? (
            <p
              className="truncate text-xs text-muted"
              title={episode.filename}
            >
              {episode.filename}
            </p>
          ) : null}
        </div>
        {backTo ? (
          <Button
            variant="ghost"
            size="sm"
            to={backTo}
            icon={<ArrowLeft aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0"
          >
            Back to title
          </Button>
        ) : (
          <Button
            variant="ghost"
            size="sm"
            onClick={() => navigate(-1)}
            icon={<ArrowLeft aria-hidden="true" className="size-4 shrink-0" />}
            className="shrink-0"
          >
            Back
          </Button>
        )}
      </div>

      {missingTool ? (
        <div className="rounded-xl border border-border bg-surface">
          <ErrorState
            message="Browser player isn't available"
            detail={`This install is missing ${missingTool}, which the built-in browser player needs to play this file. External players work without it.`}
          />
          <div className="-mt-6 flex flex-col items-center gap-2 px-6 pb-8">
            <Button
              variant="primary"
              loading={playEpisode.isPending}
              onClick={handleExternalPlay}
              icon={
                <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
              }
              aria-label="Play in your player"
            >
              {playEpisode.isPending ? "Starting…" : "Play in your player"}
            </Button>
            {actionError ? (
              <p role="alert" className="max-w-md text-center text-xs text-danger">
                {actionError}
              </p>
            ) : null}
          </div>
        </div>
      ) : fatalDetail ? (
        <div className="rounded-xl border border-border bg-surface">
          <ErrorState
            message={
              resolutionDetail
                ? "Couldn't load this episode"
                : "Couldn't play this file in the browser"
            }
            detail={fatalDetail}
            onRetry={
              !codecError && videoError
                ? handleRetry
                : prepareError
                  ? handleRetryPrepare
                  : tracksErrorDetail
                    ? () => void tracksQuery.refetch()
                    : undefined
            }
          />
          {resolutionDetail ? null : (
            <div className="-mt-6 flex flex-col items-center gap-2 px-6 pb-8">
              <Button
                variant="primary"
                loading={playEpisode.isPending}
                onClick={handleExternalPlay}
                icon={
                  <Play aria-hidden="true" className="size-4 shrink-0 fill-current" />
                }
                aria-label="Play in your player"
              >
                {playEpisode.isPending ? "Starting…" : "Play in your player"}
              </Button>
              {actionError ? (
                <p role="alert" className="max-w-md text-center text-xs text-danger">
                  {actionError}
                </p>
              ) : null}
            </div>
          )}
        </div>
      ) : showPlayer ? (
        <div className="relative aspect-video w-full overflow-hidden rounded-xl border border-border bg-black lg:mx-auto lg:max-w-5xl">
          <video
            key={`${episodeId}:${streamState.key}`}
            ref={videoRef}
            aria-label={episodeLabel}
            className="h-full w-full bg-black"
            src={streamUrl(episodeId, streamState.audio, defaultAudioIndex)}
            controls
            playsInline
            preload="metadata"
            onLoadedMetadata={handleLoadedMetadata}
            onCanPlay={handleCanPlay}
            onSeeked={handleSeeked}
            onTimeUpdate={handleTimeUpdate}
            onPause={handlePause}
            onPlay={handlePlay}
            onEnded={handleEnded}
            onError={handleVideoError}
          >
            {selectableSubtitles.map((subtitle, subtitleIdx) => (
              <track
                key={subtitle.index}
                kind="subtitles"
                label={trackLabel(subtitle, "Subtitle", subtitleIdx + 1)}
                src={`/api/playback/${episodeId}/subtitles/${subtitle.index}.vtt`}
                srcLang={srclangFor(subtitle.language)}
                default={String(subtitle.index) === selectedSub}
              />
            ))}
          </video>
          {isPreparing ? (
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
              <PrepareProgress percent={preparePercent} eta={prepareEta} />
              {prepareRequest ? (
                <Button
                  variant="secondary"
                  size="sm"
                  className="pointer-events-auto"
                  onClick={handleCancelPrepare}
                >
                  Cancel
                </Button>
              ) : null}
            </div>
          ) : isPaused ? (
            <button
              type="button"
              tabIndex={-1}
              aria-hidden="true"
              onClick={togglePlayback}
              aria-label={isEnded ? "Replay" : "Play"}
              className="absolute top-1/2 left-1/2 flex size-16 min-h-16 min-w-16 -translate-x-1/2 -translate-y-1/2 items-center justify-center rounded-full bg-black/60 text-white transition hover:bg-black/75 focus-visible:outline-2 focus-visible:outline-accent"
            >
              {isEnded ? (
                <RotateCcw aria-hidden="true" className="size-8" />
              ) : (
                <Play aria-hidden="true" className="size-8 fill-current" />
              )}
            </button>
          ) : null}
        </div>
      ) : prepareRequest ? (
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
          <PrepareProgress percent={preparePercent} eta={prepareEta} />
          <Button variant="secondary" size="sm" onClick={handleCancelPrepare}>
            Cancel
          </Button>
        </div>
      ) : (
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
      )}

      {tracks && streamInitialized && !fatalDetail ? (
        <div className="flex flex-wrap items-end gap-3">
          {tracks.audio.length > 1 ? (
            <label className="min-w-44 flex-1 text-xs text-muted sm:flex-none">
              Audio
              <select
                value={streamState.audio ?? defaultAudioIndex ?? tracks.audio[0].index}
                onChange={handleAudioChange}
                className={selectClassName}
              >
                {tracks.audio.map((track, audioIdx) => (
                  <option key={track.index} value={track.index}>
                    {trackLabel(track, "Audio", audioIdx + 1)}
                    {track.default ? " (default)" : ""}
                  </option>
                ))}
              </select>
            </label>
          ) : null}
          {selectableSubtitles.length > 0 ? (
            <label className="min-w-44 flex-1 text-xs text-muted sm:flex-none">
              Subtitles
              <select
                value={selectedSub}
                onChange={handleSubtitleChange}
                className={selectClassName}
              >
                <option value="off">Off</option>
                {selectableSubtitles.map((track, subtitleIdx) => (
                  <option key={track.index} value={track.index}>
                    {trackLabel(track, "Subtitle", subtitleIdx + 1)}
                    {track.default ? " (default)" : ""}
                  </option>
                ))}
              </select>
            </label>
          ) : null}
          <div className="flex w-full flex-wrap items-center gap-3 sm:ml-auto sm:w-auto">
            {statusParts.length > 0 ? (
              <p className="text-xs text-muted">{statusParts.join(" · ")}</p>
            ) : null}
            {upNext.remaining != null && nextEpisode ? (
              <div className="flex w-full flex-wrap items-center gap-3 sm:w-auto">
                <p className="text-sm text-text">
                  {nextEpisodeLabel(nextEpisode)} · playing in{" "}
                  {upNext.remaining}s
                </p>
                <Button
                  variant="secondary"
                  size="sm"
                  className="min-h-11"
                  onClick={upNext.cancel}
                >
                  Cancel
                </Button>
              </div>
            ) : null}
            {isEnded && nextEpisode && title ? (
              <Button
                size="sm"
                onClick={() => navigate(`/play/${nextEpisode.id}?title=${title.id}`)}
                className="w-full shrink-0 sm:w-auto"
              >
                {nextEpisodeLabel(nextEpisode)}
              </Button>
            ) : null}
            <Button
              variant="secondary"
              size="sm"
              loading={playEpisode.isPending}
              onClick={handleExternalPlay}
              icon={<MonitorPlay aria-hidden="true" className="size-4 shrink-0" />}
              className="w-full shrink-0 sm:w-auto"
              aria-label="Play in your player (external player)"
            >
              {playEpisode.isPending ? "Starting…" : "External player"}
            </Button>
          </div>
        </div>
      ) : null}

      {actionError && !fatalDetail && !missingTool ? (
        <p role="alert" className="text-xs text-danger">
          {actionError}
        </p>
      ) : null}

      {showPlayer ? (
        <p className="text-xs text-muted">
          Space or K toggles playback. Progress saves automatically while you
          watch.
        </p>
      ) : null}
    </section>
  );
}
