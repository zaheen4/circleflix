import Hls from "hls.js";

export type HlsAttachResult =
  | { kind: "hls"; destroy: () => void }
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
 * Whether this browser can play HLS sources at all (MSE via hls.js,
 * or native HLS). Decided at stream-init time, before any decision
 * to start the server-side HLS segmenting.
 */
export function hlsPlaybackSupported(video: HTMLVideoElement): boolean {
  return Hls.isSupported() || nativeHlsSupported(video);
}

/**
 * Attach an HLS playlist URL to a video element: via hls.js/MSE when
 * supported, else via native HLS playback when available, else
 * report unsupported without touching the element. A fatal hls.js
 * error destroys the instance and fires `onFatalError` exactly
 * once. The returned `destroy` tears the attachment down and is
 * idempotent.
 */
export function attachHlsSource(
  video: HTMLVideoElement,
  url: string,
  callbacks: { onFatalError?: () => void },
): HlsAttachResult {
  if (Hls.isSupported()) {
    const hls = new Hls();
    let destroyed = false;
    let fatalFired = false;
    const destroy = () => {
      if (destroyed) return;
      destroyed = true;
      hls.destroy();
    };
    hls.on(Hls.Events.ERROR, (_event, data) => {
      if (destroyed || fatalFired) return;
      if (data?.fatal) {
        fatalFired = true;
        destroy();
        callbacks.onFatalError?.();
      }
    });
    hls.loadSource(url);
    hls.attachMedia(video);
    return { kind: "hls", destroy };
  }
  if (nativeHlsSupported(video)) {
    video.src = url;
    let destroyed = false;
    return {
      kind: "native",
      destroy: () => {
        if (destroyed) return;
        destroyed = true;
        video.removeAttribute("src");
      },
    };
  }
  return { kind: "unsupported" };
}
