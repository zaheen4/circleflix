import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  API_TIMEOUT_MS,
  api,
  subscribeDownloads,
} from "./client";

class FakeEventSource {
  static instances: FakeEventSource[] = [];

  closed = false;
  private handler: ((event: { data: string }) => void) | null = null;

  constructor(readonly url: string) {
    FakeEventSource.instances.push(this);
  }

  addEventListener(
    _type: string,
    handler: (event: { data: string }) => void,
  ): void {
    this.handler = handler;
  }

  close(): void {
    this.closed = true;
  }

  emit(data: string): void {
    this.handler?.({ data });
  }
}

function setHidden(hidden: boolean): void {
  Object.defineProperty(document, "hidden", {
    value: hidden,
    configurable: true,
  });
  document.dispatchEvent(new Event("visibilitychange"));
}

describe("api timeout", () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.stubGlobal(
      "fetch",
      vi.fn((_url: string, init?: RequestInit) => {
        return new Promise((_resolve, reject) => {
          init?.signal?.addEventListener(
            "abort",
            () => reject(init.signal?.reason),
            { once: true },
          );
        });
      }),
    );
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("aborts a hung request after API_TIMEOUT_MS", async () => {
    const pending = api("/api/settings");
    const assertion = expect(pending).rejects.toMatchObject({
      name: "TimeoutError",
    });
    await vi.advanceTimersByTimeAsync(API_TIMEOUT_MS);
    await assertion;
  });

  it("honours a larger per-request timeoutMs override", async () => {
    const pending = api("/api/settings/library/pick", {
      method: "POST",
      timeoutMs: 190_000,
    });
    const assertion = expect(pending).rejects.toMatchObject({
      name: "TimeoutError",
    });
    // The default budget expiring must not kill this request.
    await vi.advanceTimersByTimeAsync(API_TIMEOUT_MS);
    let settled = false;
    void pending.then(
      () => { settled = true; },
      () => { settled = true; },
    );
    await Promise.resolve();
    expect(settled).toBe(false);
    await vi.advanceTimersByTimeAsync(190_000 - API_TIMEOUT_MS);
    await assertion;
  });

  it("passes the caller signal through before the timeout", async () => {
    const caller = new AbortController();
    const pending = api("/api/settings", { signal: caller.signal });
    const assertion = expect(pending).rejects.toMatchObject({
      name: "AbortError",
    });
    caller.abort(new DOMException("user cancelled", "AbortError"));
    await assertion;
  });
});

describe("subscribeDownloads visibility", () => {
  beforeEach(() => {
    FakeEventSource.instances = [];
    vi.stubGlobal("EventSource", FakeEventSource);
    setHidden(false);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    setHidden(false);
  });

  it("does not connect while hidden, connects when visible", () => {
    setHidden(true);
    const unsubscribe = subscribeDownloads(() => {});
    expect(FakeEventSource.instances).toHaveLength(0);

    setHidden(false);
    expect(FakeEventSource.instances).toHaveLength(1);
    expect(FakeEventSource.instances[0].url).toBe("/api/downloads/stream");

    setHidden(true);
    expect(FakeEventSource.instances[0].closed).toBe(true);

    unsubscribe();
    setHidden(false);
    expect(FakeEventSource.instances).toHaveLength(1);
  });

  it("delivers snapshots while visible", () => {
    const onSnapshot = vi.fn();
    const unsubscribe = subscribeDownloads(onSnapshot);
    FakeEventSource.instances[0].emit('[{"id":1}]');
    expect(onSnapshot).toHaveBeenCalledWith([{ id: 1 }]);
    unsubscribe();
    expect(FakeEventSource.instances[0].closed).toBe(true);
  });
});
