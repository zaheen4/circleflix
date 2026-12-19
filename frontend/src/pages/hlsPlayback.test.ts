import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import Hls from "hls.js";

import { attachHlsSource, hlsPlaybackSupported } from "./hlsPlayback";

interface MockHlsInstance {
  config: { startPosition?: number } | undefined;
  loadSource: ReturnType<typeof vi.fn>;
  attachMedia: ReturnType<typeof vi.fn>;
  destroy: ReturnType<typeof vi.fn>;
  emitError: (fatal: boolean, type?: string) => void;
  recoverMediaError: ReturnType<typeof vi.fn>;
  startLoad: ReturnType<typeof vi.fn>;
  audioTracks: { name: string; lang?: string }[];
  audioTrack: number;
  emitAudioTracks: (tracks: { name: string; lang?: string }[]) => void;
  emitManifest: (tracks: { name: string; lang?: string }[]) => void;
}

vi.mock("hls.js", () => {
  class MockHls {
    static Events = {
      ERROR: "hlsError",
      AUDIO_TRACKS_UPDATED: "hlsAudioTracksUpdated",
      MANIFEST_PARSED: "hlsManifestParsed",
    };
    static ErrorTypes = {
      NETWORK_ERROR: "networkError",
      MEDIA_ERROR: "mediaError",
    };
    static isSupported = vi.fn(() => true);
    static instances: MockHls[] = [];

    loadSource = vi.fn();
    attachMedia = vi.fn();
    destroy = vi.fn();
    recoverMediaError = vi.fn();
    startLoad = vi.fn();
    audioTracks: { name: string; lang?: string }[] = [];
    audioTrack = -1;
    private handlers = new Map<
      string,
      (e: unknown, d: never) => void
    >();

    on = vi.fn(
      (
        event: string,
        handler: (e: unknown, d: never) => void,
      ) => {
        this.handlers.set(event, handler);
      },
    );

    emitError(fatal: boolean, type?: string) {
      this.handlers.get(MockHls.Events.ERROR)?.(null, { fatal, type } as never);
    }

    emitAudioTracks(tracks: { name: string; lang?: string }[]) {
      this.audioTracks = tracks;
      this.handlers.get(MockHls.Events.AUDIO_TRACKS_UPDATED)?.(
        null,
        { audioTracks: tracks } as never,
      );
    }

    emitManifest(tracks: { name: string; lang?: string }[]) {
      this.audioTracks = tracks;
      this.handlers.get(MockHls.Events.MANIFEST_PARSED)?.(
        null,
        { audioTracks: tracks, levels: [{ audioTracks: tracks }] } as never,
      );
    }

    config: { startPosition?: number } | undefined;

    constructor(config?: { startPosition?: number }) {
      this.config = config;
      MockHls.instances.push(this);
    }
  }
  return { default: MockHls };
});

const MockHls = Hls as unknown as {
  isSupported: ReturnType<typeof vi.fn>;
  instances: MockHlsInstance[];
};

function stubMediaSource(present: boolean) {
  const win = window as unknown as Record<string, unknown>;
  if (present) {
    Object.defineProperty(window, "MediaSource", {
      value: class {},
      configurable: true,
    });
  } else {
    delete win.MediaSource;
  }
}

function stubManagedMediaSource(present: boolean) {
  const win = window as unknown as Record<string, unknown>;
  if (present) {
    Object.defineProperty(window, "ManagedMediaSource", {
      value: class {},
      configurable: true,
    });
  } else {
    delete win.ManagedMediaSource;
  }
}

function makeVideo(canPlay: CanPlayTypeResult = ""): HTMLVideoElement {
  const video = document.createElement("video");
  vi.spyOn(video, "canPlayType").mockReturnValue(canPlay);
  return video;
}

/** Native-path video counting `src` assignments (retry assertions). */
function makeNativeVideo() {
  const video = makeVideo("probably");
  let srcSets = 0;
  Object.defineProperty(video, "src", {
    configurable: true,
    get() {
      return video.getAttribute("src") ?? "";
    },
    set(value: string) {
      srcSets += 1;
      video.setAttribute("src", value);
    },
  });
  return { video, srcSets: () => srcSets };
}

const PLAYLIST_URL = "/api/playback/7/hls/index.m3u8?audio=1";

describe("attachHlsSource", () => {
  beforeEach(() => {
    MockHls.instances.length = 0;
    MockHls.isSupported.mockReturnValue(true);
    stubManagedMediaSource(false);
    stubMediaSource(true);
  });

  afterEach(() => {
    stubManagedMediaSource(false);
    stubMediaSource(false);
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("attaches via hls.js when MSE is supported", async () => {
    const video = makeVideo();
    const result = await attachHlsSource(video, PLAYLIST_URL, {});

    expect(result.kind).toBe("hls");
    expect(MockHls.instances).toHaveLength(1);
    expect(MockHls.instances[0].loadSource).toHaveBeenCalledWith(PLAYLIST_URL);
    expect(MockHls.instances[0].attachMedia).toHaveBeenCalledWith(video);
  });

  it("pins startPosition to the element position at attach time", async () => {
    const video = makeVideo();
    video.currentTime = 215;
    await attachHlsSource(video, PLAYLIST_URL, {});
    expect(MockHls.instances[0].config?.startPosition).toBe(215);

    MockHls.instances.length = 0;
    await attachHlsSource(makeVideo(), PLAYLIST_URL, {});
    expect(MockHls.instances[0].config?.startPosition).toBe(0);
  });

  it("fires onFatalError exactly once on a fatal error and destroys the instance", async () => {
    const onFatalError = vi.fn();
    const result = await attachHlsSource(makeVideo(), PLAYLIST_URL, {
      onFatalError,
    });
    const instance = MockHls.instances[0];

    instance.emitError(true);
    instance.emitError(true);

    expect(onFatalError).toHaveBeenCalledTimes(1);
    expect(instance.destroy).toHaveBeenCalledTimes(1);

    // The returned destroy stays idempotent after a fatal error.
    if (result.kind !== "unsupported") result.destroy();
    expect(instance.destroy).toHaveBeenCalledTimes(1);
  });

  it("recovers once from a fatal media error before firing onFatalError", async () => {
    const onFatalError = vi.fn();
    await attachHlsSource(makeVideo(), PLAYLIST_URL, { onFatalError });
    const instance = MockHls.instances[0];

    instance.emitError(true, "mediaError");
    expect(instance.recoverMediaError).toHaveBeenCalledTimes(1);
    expect(onFatalError).not.toHaveBeenCalled();
    expect(instance.destroy).not.toHaveBeenCalled();

    instance.emitError(true, "mediaError");
    expect(onFatalError).toHaveBeenCalledTimes(1);
    expect(instance.destroy).toHaveBeenCalledTimes(1);
  });

  it("ignores non-fatal errors", async () => {
    const onFatalError = vi.fn();
    await attachHlsSource(makeVideo(), PLAYLIST_URL, { onFatalError });
    const instance = MockHls.instances[0];

    instance.emitError(false);

    expect(onFatalError).not.toHaveBeenCalled();
    expect(instance.destroy).not.toHaveBeenCalled();
  });

  it("destroy is idempotent", async () => {
    const result = await attachHlsSource(makeVideo(), PLAYLIST_URL, {});
    const instance = MockHls.instances[0];

    if (result.kind === "unsupported") throw new Error("expected hls attach");
    result.destroy();
    result.destroy();

    expect(instance.destroy).toHaveBeenCalledTimes(1);
  });

  it("tracks audio renditions from AUDIO_TRACKS_UPDATED and MANIFEST_PARSED", async () => {
    const result = await attachHlsSource(makeVideo(), PLAYLIST_URL, {});
    if (result.kind !== "hls") throw new Error("expected hls attach");
    const instance = MockHls.instances[0];

    expect(result.audioRenditions?.()).toEqual([]);
    instance.emitManifest([{ name: "Hindi", lang: "hi" }]);
    expect(result.audioRenditions?.()).toEqual([{ name: "Hindi", lang: "hi" }]);
    instance.emitAudioTracks([
      { name: "Hindi", lang: "hi" },
      { name: "English", lang: "en" },
      { name: "Commentary" },
    ]);
    expect(result.audioRenditions?.()).toEqual([
      { name: "Hindi", lang: "hi" },
      { name: "English", lang: "en" },
      { name: "Commentary" },
    ]);
    // Returned lists are copies: mutating one must not corrupt state.
    result.audioRenditions?.().pop();
    expect(result.audioRenditions?.()).toHaveLength(3);
  });

  it("setAudioTrack switches by ordinal and refuses out-of-range/destroyed", async () => {
    const result = await attachHlsSource(makeVideo(), PLAYLIST_URL, {});
    if (result.kind !== "hls") throw new Error("expected hls attach");
    const instance = MockHls.instances[0];

    // Nothing parsed yet: refuse without touching the instance.
    expect(result.setAudioTrack?.(0)).toBe(false);
    expect(instance.audioTrack).toBe(-1);

    instance.emitAudioTracks([
      { name: "Hindi", lang: "hi" },
      { name: "English", lang: "en" },
    ]);
    expect(result.setAudioTrack?.(1)).toBe(true);
    expect(instance.audioTrack).toBe(1);
    expect(result.setAudioTrack?.(2)).toBe(false);
    expect(result.setAudioTrack?.(-1)).toBe(false);
    expect(instance.audioTrack).toBe(1);

    result.destroy();
    expect(result.audioRenditions?.()).toEqual([]);
    expect(result.setAudioTrack?.(0)).toBe(false);
  });

  it("returns unsupported without touching the video when neither MSE nor native HLS is available", async () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    const video = makeVideo("");

    const result = await attachHlsSource(video, PLAYLIST_URL, {});

    expect(result).toEqual({ kind: "unsupported" });
    expect(video.getAttribute("src")).toBeNull();
    expect(MockHls.instances).toHaveLength(0);
  });

  it("attaches natively by setting src when ManagedMediaSource is present", async () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    const video = makeVideo("probably");

    const result = await attachHlsSource(video, PLAYLIST_URL, {});

    expect(result.kind).toBe("native");
    expect(video.getAttribute("src")).toBe(PLAYLIST_URL);
    expect(MockHls.instances).toHaveLength(0);

    if (result.kind === "unsupported") throw new Error("expected native attach");
    result.destroy();
    expect(video.getAttribute("src")).toBeNull();
    expect(video.src).toBe("");
    // Idempotent: a second destroy is a no-op.
    result.destroy();
    expect(video.getAttribute("src")).toBeNull();
  });

  it("retries native src up to 3 times on pre-canplay errors, then fires onFatalError once", async () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    vi.useFakeTimers();
    const onFatalError = vi.fn();
    const { video, srcSets } = makeNativeVideo();

    const result = await attachHlsSource(video, PLAYLIST_URL, { onFatalError });
    expect(result.kind).toBe("native");
    expect(srcSets()).toBe(1);

    for (let attempt = 1; attempt <= 3; attempt += 1) {
      video.dispatchEvent(new Event("error"));
      expect(onFatalError).not.toHaveBeenCalled();
      vi.advanceTimersByTime(600);
      expect(srcSets()).toBe(1 + attempt);
      expect(video.getAttribute("src")).toBe(PLAYLIST_URL);
    }

    video.dispatchEvent(new Event("error"));
    expect(onFatalError).toHaveBeenCalledTimes(1);
    expect(srcSets()).toBe(4);

    // Further errors do not refire.
    video.dispatchEvent(new Event("error"));
    expect(onFatalError).toHaveBeenCalledTimes(1);
  });

  it("does not retry or fire onFatalError on errors after canplay", async () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    vi.useFakeTimers();
    const onFatalError = vi.fn();
    const { video, srcSets } = makeNativeVideo();

    await attachHlsSource(video, PLAYLIST_URL, { onFatalError });
    video.dispatchEvent(new Event("canplay"));
    video.dispatchEvent(new Event("error"));
    vi.advanceTimersByTime(5_000);

    expect(srcSets()).toBe(1);
    expect(onFatalError).not.toHaveBeenCalled();
  });

  it("cancels a pending native retry when canplay arrives first", async () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    vi.useFakeTimers();
    const onFatalError = vi.fn();
    const { video, srcSets } = makeNativeVideo();

    await attachHlsSource(video, PLAYLIST_URL, { onFatalError });
    video.dispatchEvent(new Event("error"));
    video.dispatchEvent(new Event("canplay"));
    vi.advanceTimersByTime(5_000);

    expect(srcSets()).toBe(1);
    expect(onFatalError).not.toHaveBeenCalled();
  });

  it("attaches natively without loading hls.js when MediaSource is absent", async () => {
    // Even with the (mocked) library reporting support, no MSE
    // capability means the import is never attempted: no instance
    // is created and the native path serves the attach.
    stubMediaSource(false);
    stubManagedMediaSource(true);
    const video = makeVideo("probably");

    const result = await attachHlsSource(video, PLAYLIST_URL, {});

    expect(result.kind).toBe("native");
    expect(MockHls.instances).toHaveLength(0);
    expect(video.getAttribute("src")).toBe(PLAYLIST_URL);
  });

  it("destroy during a pending native retry cancels the timer and clears src", async () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    vi.useFakeTimers();
    const onFatalError = vi.fn();
    const { video, srcSets } = makeNativeVideo();

    const result = await attachHlsSource(video, PLAYLIST_URL, { onFatalError });
    if (result.kind === "unsupported") throw new Error("expected native attach");
    video.dispatchEvent(new Event("error"));
    result.destroy();
    vi.advanceTimersByTime(5_000);

    expect(srcSets()).toBe(1);
    expect(video.getAttribute("src")).toBeNull();
    expect(onFatalError).not.toHaveBeenCalled();

    // Listeners are gone: late errors are inert.
    video.dispatchEvent(new Event("error"));
    vi.advanceTimersByTime(5_000);
    expect(srcSets()).toBe(1);
    expect(onFatalError).not.toHaveBeenCalled();
  });
});

describe("hlsPlaybackSupported", () => {
  beforeEach(() => {
    MockHls.isSupported.mockReturnValue(true);
    stubManagedMediaSource(false);
    stubMediaSource(false);
  });

  afterEach(() => {
    stubManagedMediaSource(false);
    stubMediaSource(false);
    vi.restoreAllMocks();
  });

  it("is true when MediaSource exists (MSE might exist), without consulting hls.js", () => {
    MockHls.isSupported.mockReturnValue(false);
    stubMediaSource(true);
    expect(hlsPlaybackSupported(makeVideo(""))).toBe(true);
  });

  it("is true on the native path (canPlayType + ManagedMediaSource)", () => {
    stubManagedMediaSource(true);
    expect(hlsPlaybackSupported(makeVideo("maybe"))).toBe(true);
  });

  it("is false when canPlayType is empty and MediaSource is absent", () => {
    stubManagedMediaSource(true);
    expect(hlsPlaybackSupported(makeVideo(""))).toBe(false);
  });

  it("is false when native playback is possible but ManagedMediaSource is absent", () => {
    expect(hlsPlaybackSupported(makeVideo("probably"))).toBe(false);
  });
});
