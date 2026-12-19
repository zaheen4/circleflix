export type HlsAttachResult =
  | {
      kind: "hls";
      destroy: () => void;
      /** Switch audio rendition by manifest ordinal; false when out of range/destroyed. */
      setAudioTrack?: (ordinal: number) => boolean;
      /** Latest manifest audio renditions (empty until parsed). */
      audioRenditions?: () => { name: string; lang?: string }[];
    }
  | { kind: "native"; destroy: () => void }
  | { kind: "unsupported" };

const NATIVE_HLS_MIME = "application/vnd.apple.mpegurl";

function nativeHlsSupported(video: HTMLVideoElement): boolean {
  return (
    video.canPlayType(NATIVE_HLS_MIME) !== "" &&
    "ManagedMediaSource" in window
  );
}

/**
 * Whether this browser might play HLS sources (native HLS, or MSE
 * might exist for hls.js). Synchronous pre-check used at stream-init
 * time, before any decision to start server-side segmenting; it
 * deliberately does not load hls.js. Attach-time `Hls.isSupported()`
 * remains authoritative — a false positive here just means attach
 * tries the library and falls back as it always has.
 */
export function hlsPlaybackSupported(video: HTMLVideoElement): boolean {
  return nativeHlsSupported(video) || "MediaSource" in window;
}

type HlsCtor = typeof import("hls.js").default;

let hlsModulePromise: Promise<HlsCtor> | null = null;

/** Lazily import hls.js (its own chunk, off the initial bundle). */
function loadHls(): Promise<HlsCtor> {
  hlsModulePromise ??= import("hls.js").then((mod) => mod.default);
  return hlsModulePromise;
}

/**
 * Attach an HLS playlist URL to a video element: via hls.js/MSE when
 * supported, else via native HLS playback when available, else
 * report unsupported without touching the element. A fatal hls.js
 * error destroys the instance and fires `onFatalError` exactly
 * once; the native path retries pre-canplay load errors a few
 * times before firing `onFatalError` once. The returned `destroy`
 * tears the attachment down and is idempotent. Async because the
 * MSE library is dynamic-imported (only attempted when MSE might
 * exist); the native path never loads it.
 */
export async function attachHlsSource(
  video: HTMLVideoElement,
  url: string,
  callbacks: { onFatalError?: () => void },
): Promise<HlsAttachResult> {
  if ("MediaSource" in window) {
    try {
      const Hls = await loadHls();
      if (Hls.isSupported()) {
        // Pin the start fragment to the element's current position
        // (callers pre-seek to a pending restore target before attach):
        // for live/growing playlists the default startPosition=-1
        // makes hls.js seek to its live-sync position mid-load, which
        // wedges the element in `seeking` in Chromium.
        const hls = new Hls({
          startPosition: video.currentTime > 0 ? video.currentTime : 0,
          // Segment boundaries carry sub-second presentation jitter
          // from trimming; tolerate holes up to 0.5s instead of
          // stalling into a fatal append error (seen in Firefox).
          maxBufferHole: 0.5,
          // The server 503s the playlist until the segmenter's first
          // segment is flushed (slow under CPU load): retry the
          // manifest/level loads patiently instead of treating the
          // startup race as fatal and falling back to a full remux.
          manifestLoadPolicy: {
            default: {
              maxTimeToFirstByteMs: 10000,
              maxLoadTimeMs: 120000,
              timeoutRetry: {
                maxNumRetry: 6,
                retryDelayMs: 300,
                maxRetryDelayMs: 2000,
                backoff: "exponential",
              },
              errorRetry: {
                maxNumRetry: 8,
                retryDelayMs: 300,
                maxRetryDelayMs: 2000,
                backoff: "exponential",
              },
            },
          },
          playlistLoadPolicy: {
            default: {
              maxTimeToFirstByteMs: 10000,
              maxLoadTimeMs: 120000,
              timeoutRetry: {
                maxNumRetry: 6,
                retryDelayMs: 300,
                maxRetryDelayMs: 2000,
                backoff: "exponential",
              },
              errorRetry: {
                maxNumRetry: 8,
                retryDelayMs: 300,
                maxRetryDelayMs: 2000,
                backoff: "exponential",
              },
            },
          },
          // Segments encode on demand server-side (bounded wait,
          // then 503): a seek to an unencoded region must ride out
          // retries instead of going fatal mid-playback when the
          // encode outlasts a short default retry budget.
          fragLoadPolicy: {
            default: {
              maxTimeToFirstByteMs: 15000,
              maxLoadTimeMs: 120000,
              timeoutRetry: {
                maxNumRetry: 8,
                retryDelayMs: 400,
                maxRetryDelayMs: 4000,
                backoff: "exponential",
              },
              errorRetry: {
                maxNumRetry: 10,
                retryDelayMs: 400,
                maxRetryDelayMs: 4000,
                backoff: "exponential",
              },
            },
          },
        });
        let destroyed = false;
        let fatalFired = false;
        let renditions: { name: string; lang?: string }[] = [];
        const toRenditions = (
          tracks: { name?: string; lang?: string }[],
        ): { name: string; lang?: string }[] =>
          tracks.map((track) => ({
            name: track.name ?? "",
            ...(track.lang ? { lang: track.lang } : {}),
          }));
        const destroy = () => {
          if (destroyed) return;
          destroyed = true;
          renditions = [];
          hls.destroy();
        };
        hls.on(Hls.Events.AUDIO_TRACKS_UPDATED, (_event, data) => {
          if (destroyed) return;
          renditions = toRenditions(data.audioTracks ?? []);
        });
        hls.on(Hls.Events.MANIFEST_PARSED, (_event, data) => {
          if (destroyed) return;
          const tracks = data.audioTracks;
          if (tracks) renditions = toRenditions(tracks);
        });
        const setAudioTrack = (ordinal: number): boolean => {
          if (destroyed) return false;
          if (!Number.isInteger(ordinal) || ordinal < 0) return false;
          if (ordinal >= renditions.length) return false;
          if (ordinal >= (hls.audioTracks?.length ?? 0)) return false;
          hls.audioTrack = ordinal;
          return true;
        };
        let recoveredMedia = false;
        let recoveredNetwork = false;
        hls.on(Hls.Events.ERROR, (_event, data) => {
          if (destroyed || fatalFired) return;
          if (!data?.fatal) return;
          // Recover once before tearing down: media append errors
          // at segment boundaries (notably Firefox) often clear by
          // recreating the SourceBuffers, and network fatals after
          // a seek usually clear by restarting the load. Only a
          // second fatal of the same class falls through to the
          // caller's mp4 fallback / error panel.
          if (
            data.type === Hls.ErrorTypes?.MEDIA_ERROR &&
            !recoveredMedia
          ) {
            recoveredMedia = true;
            hls.recoverMediaError();
            return;
          }
          if (
            data.type === Hls.ErrorTypes?.NETWORK_ERROR &&
            !recoveredNetwork
          ) {
            recoveredNetwork = true;
            hls.startLoad();
            return;
          }
          fatalFired = true;
          destroy();
          callbacks.onFatalError?.();
        });
        hls.loadSource(url);
        hls.attachMedia(video);
        return {
          kind: "hls",
          destroy,
          setAudioTrack,
          audioRenditions: () => renditions.map((r) => ({ ...r })),
        };
      }
    } catch {
      // Library load failed: fall through to native handling.
    }
  }
  if (nativeHlsSupported(video)) {
    // Native playback has no built-in playlist retry: the server
    // 503s until the first segment exists, which surfaces here as
    // an element error. Retry the src a few times before first
    // canplay; after canplay, later errors belong to the caller's
    // existing handling and must not fire onFatalError.
    const MAX_RETRIES = 3;
    const RETRY_DELAY_MS = 600;
    let destroyed = false;
    let canPlayed = false;
    let fatalFired = false;
    let retries = 0;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;
    const clearRetryTimer = () => {
      if (retryTimer != null) {
        clearTimeout(retryTimer);
        retryTimer = null;
      }
    };
    const onCanPlay = () => {
      canPlayed = true;
      clearRetryTimer();
    };
    const onError = () => {
      if (destroyed || canPlayed || fatalFired) return;
      if (retries < MAX_RETRIES) {
        if (retryTimer != null) return;
        retries += 1;
        retryTimer = setTimeout(() => {
          retryTimer = null;
          if (destroyed || canPlayed) return;
          video.src = url;
        }, RETRY_DELAY_MS);
      } else {
        fatalFired = true;
        callbacks.onFatalError?.();
      }
    };
    video.addEventListener("canplay", onCanPlay);
    video.addEventListener("error", onError);
    video.src = url;
    return {
      kind: "native",
      destroy: () => {
        if (destroyed) return;
        destroyed = true;
        clearRetryTimer();
        video.removeEventListener("canplay", onCanPlay);
        video.removeEventListener("error", onError);
        video.removeAttribute("src");
      },
    };
  }
  return { kind: "unsupported" };
}
