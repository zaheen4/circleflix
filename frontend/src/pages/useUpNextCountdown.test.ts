import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { useUpNextCountdown } from "./useUpNextCountdown";

type Props = {
  enabled: boolean;
  episodeKey: string | number | null;
  seconds?: number;
  onFire: () => void;
};

function renderCountdown(initialProps: Props) {
  return renderHook((props: Props) => useUpNextCountdown(props), {
    initialProps,
  });
}

function advance(ms: number) {
  act(() => {
    vi.advanceTimersByTime(ms);
  });
}

describe("useUpNextCountdown", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
  });

  it("fires once after the default 10 seconds", () => {
    const onFire = vi.fn();
    const { result } = renderCountdown({
      enabled: true,
      episodeKey: "1->2",
      onFire,
    });

    expect(result.current.remaining).toBe(10);

    advance(9_000);
    expect(result.current.remaining).toBe(1);
    expect(onFire).not.toHaveBeenCalled();

    advance(1_000);
    expect(onFire).toHaveBeenCalledTimes(1);
    expect(result.current.remaining).toBeNull();

    advance(20_000);
    expect(onFire).toHaveBeenCalledTimes(1);
    expect(result.current.remaining).toBeNull();
  });

  it("cancel prevents the callback from firing", () => {
    const onFire = vi.fn();
    const { result } = renderCountdown({
      enabled: true,
      episodeKey: "1->2",
      onFire,
    });

    advance(3_000);
    expect(result.current.remaining).toBe(7);

    act(() => {
      result.current.cancel();
    });
    expect(result.current.remaining).toBeNull();

    advance(20_000);
    expect(onFire).not.toHaveBeenCalled();
    expect(result.current.remaining).toBeNull();
  });

  it("changing episodeKey restarts at full seconds", () => {
    const onFire = vi.fn();
    const { result, rerender } = renderCountdown({
      enabled: true,
      episodeKey: "1->2",
      onFire,
    });

    advance(6_000);
    expect(result.current.remaining).toBe(4);

    rerender({ enabled: true, episodeKey: "1->3", onFire });
    expect(result.current.remaining).toBe(10);

    advance(9_000);
    expect(result.current.remaining).toBe(1);
    expect(onFire).not.toHaveBeenCalled();

    advance(1_000);
    expect(onFire).toHaveBeenCalledTimes(1);
    expect(result.current.remaining).toBeNull();
  });

  it("does not fire while disabled", () => {
    const onFire = vi.fn();
    const { result } = renderCountdown({
      enabled: false,
      episodeKey: "1->2",
      onFire,
    });

    expect(result.current.remaining).toBeNull();

    advance(20_000);
    expect(onFire).not.toHaveBeenCalled();
    expect(result.current.remaining).toBeNull();
  });

  it("respects a custom seconds value", () => {
    const onFire = vi.fn();
    const { result } = renderCountdown({
      enabled: true,
      episodeKey: "1->2",
      seconds: 3,
      onFire,
    });

    expect(result.current.remaining).toBe(3);

    advance(2_000);
    expect(result.current.remaining).toBe(1);
    expect(onFire).not.toHaveBeenCalled();

    advance(1_000);
    expect(onFire).toHaveBeenCalledTimes(1);
    expect(result.current.remaining).toBeNull();
  });

  it("does not fire when episodeKey is null", () => {
    const onFire = vi.fn();
    const { result } = renderCountdown({
      enabled: true,
      episodeKey: null,
      onFire,
    });

    expect(result.current.remaining).toBeNull();

    advance(20_000);
    expect(onFire).not.toHaveBeenCalled();
    expect(result.current.remaining).toBeNull();
  });

  it("restarts when enabled flips from false to true", () => {
    const onFire = vi.fn();
    const { result, rerender } = renderCountdown({
      enabled: false,
      episodeKey: "1->2",
      onFire,
    });

    advance(20_000);
    expect(onFire).not.toHaveBeenCalled();

    rerender({ enabled: true, episodeKey: "1->2", onFire });
    expect(result.current.remaining).toBe(10);

    advance(10_000);
    expect(onFire).toHaveBeenCalledTimes(1);
    expect(result.current.remaining).toBeNull();
  });

  it("cleans up on unmount so the callback never fires", () => {
    const onFire = vi.fn();
    const { result, unmount } = renderCountdown({
      enabled: true,
      episodeKey: "1->2",
      onFire,
    });

    advance(3_000);
    expect(result.current.remaining).toBe(7);

    unmount();
    advance(20_000);
    expect(onFire).not.toHaveBeenCalled();
  });
});
