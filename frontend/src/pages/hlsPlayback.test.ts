import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import Hls from "hls.js";

import { attachHlsSource, hlsPlaybackSupported } from "./hlsPlayback";

interface MockHlsInstance {
  loadSource: ReturnType<typeof vi.fn>;
  attachMedia: ReturnType<typeof vi.fn>;
  destroy: ReturnType<typeof vi.fn>;
  emitError: (fatal: boolean) => void;
}

vi.mock("hls.js", () => {
  class MockHls {
    static Events = { ERROR: "hlsError" };
    static isSupported = vi.fn(() => true);
    static instances: MockHls[] = [];

    loadSource = vi.fn();
    attachMedia = vi.fn();
    destroy = vi.fn();
    private errorHandler:
      | ((event: unknown, data: { fatal?: boolean }) => void)
      | null = null;

    on = vi.fn(
      (
        event: string,
        handler: (e: unknown, d: { fatal?: boolean }) => void,
      ) => {
        if (event === MockHls.Events.ERROR) this.errorHandler = handler;
      },
    );

    emitError(fatal: boolean) {
      this.errorHandler?.(null, { fatal });
    }

    constructor() {
      MockHls.instances.push(this);
    }
  }
  return { default: MockHls };
});

const MockHls = Hls as unknown as {
  isSupported: ReturnType<typeof vi.fn>;
  instances: MockHlsInstance[];
};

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

const PLAYLIST_URL = "/api/playback/7/hls/index.m3u8?audio=1";

describe("attachHlsSource", () => {
  beforeEach(() => {
    MockHls.instances.length = 0;
    MockHls.isSupported.mockReturnValue(true);
    stubManagedMediaSource(false);
  });

  afterEach(() => {
    stubManagedMediaSource(false);
    vi.restoreAllMocks();
  });

  it("attaches via hls.js when MSE is supported", () => {
    const video = makeVideo();
    const result = attachHlsSource(video, PLAYLIST_URL, {});

    expect(result.kind).toBe("hls");
    expect(MockHls.instances).toHaveLength(1);
    expect(MockHls.instances[0].loadSource).toHaveBeenCalledWith(PLAYLIST_URL);
    expect(MockHls.instances[0].attachMedia).toHaveBeenCalledWith(video);
  });

  it("fires onFatalError exactly once on a fatal error and destroys the instance", () => {
    const onFatalError = vi.fn();
    const result = attachHlsSource(makeVideo(), PLAYLIST_URL, {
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

  it("ignores non-fatal errors", () => {
    const onFatalError = vi.fn();
    attachHlsSource(makeVideo(), PLAYLIST_URL, { onFatalError });
    const instance = MockHls.instances[0];

    instance.emitError(false);

    expect(onFatalError).not.toHaveBeenCalled();
    expect(instance.destroy).not.toHaveBeenCalled();
  });

  it("destroy is idempotent", () => {
    const result = attachHlsSource(makeVideo(), PLAYLIST_URL, {});
    const instance = MockHls.instances[0];

    if (result.kind === "unsupported") throw new Error("expected hls attach");
    result.destroy();
    result.destroy();

    expect(instance.destroy).toHaveBeenCalledTimes(1);
  });

  it("returns unsupported without touching the video when neither MSE nor native HLS is available", () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    const video = makeVideo("");

    const result = attachHlsSource(video, PLAYLIST_URL, {});

    expect(result).toEqual({ kind: "unsupported" });
    expect(video.getAttribute("src")).toBeNull();
    expect(MockHls.instances).toHaveLength(0);
  });

  it("attaches natively by setting src when ManagedMediaSource is present", () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    const video = makeVideo("probably");

    const result = attachHlsSource(video, PLAYLIST_URL, {});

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
});

describe("hlsPlaybackSupported", () => {
  beforeEach(() => {
    MockHls.isSupported.mockReturnValue(true);
    stubManagedMediaSource(false);
  });

  afterEach(() => {
    stubManagedMediaSource(false);
    vi.restoreAllMocks();
  });

  it("is true when MSE is supported", () => {
    expect(hlsPlaybackSupported(makeVideo(""))).toBe(true);
  });

  it("is true on the native path (canPlayType + ManagedMediaSource)", () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    expect(hlsPlaybackSupported(makeVideo("maybe"))).toBe(true);
  });

  it("is false when MSE is unsupported and canPlayType is empty", () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(true);
    expect(hlsPlaybackSupported(makeVideo(""))).toBe(false);
  });

  it("is false when native playback is possible but ManagedMediaSource is absent", () => {
    MockHls.isSupported.mockReturnValue(false);
    stubManagedMediaSource(false);
    expect(hlsPlaybackSupported(makeVideo("probably"))).toBe(false);
  });
});
