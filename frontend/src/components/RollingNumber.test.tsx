import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

const animateMock = vi.hoisted(() => vi.fn());

vi.mock("motion/react", () => ({
  animate: animateMock,
  useReducedMotion: () => false,
}));

import { RollingNumber } from "./RollingNumber";

describe("RollingNumber", () => {
  afterEach(() => {
    cleanup();
    animateMock.mockReset();
  });

  it("resumes an interrupted roll from the displayed value", () => {
    const format = (n: number) => String(Math.round(n));
    const stopFirst = vi.fn();
    animateMock.mockReturnValueOnce({ stop: stopFirst });

    const { rerender } = render(
      <RollingNumber value={0} format={format} />,
    );
    expect(screen.getByText("0")).toBeTruthy();

    rerender(<RollingNumber value={100} format={format} />);
    expect(animateMock).toHaveBeenCalledTimes(1);
    expect(animateMock.mock.calls[0][0]).toBe(0);
    expect(animateMock.mock.calls[0][1]).toBe(100);

    const onUpdate = animateMock.mock.calls[0][2].onUpdate as (v: number) => void;
    act(() => onUpdate(40));
    expect(screen.getByText("40")).toBeTruthy();

    const stopSecond = vi.fn();
    animateMock.mockReturnValueOnce({ stop: stopSecond });
    rerender(<RollingNumber value={200} format={format} />);
    expect(stopFirst).toHaveBeenCalledTimes(1);
    expect(animateMock).toHaveBeenCalledTimes(2);
    expect(animateMock.mock.calls[1][0]).toBe(40);
    expect(animateMock.mock.calls[1][1]).toBe(200);
  });
});
