import { render } from "@testing-library/react";
import type { ReactNode, SVGProps } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

const motionState = vi.hoisted(() => ({
  reduce: false,
  pathProps: null as Record<string, unknown> | null,
}));

vi.mock("motion/react", () => ({
  useReducedMotion: () => motionState.reduce,
  motion: {
    svg: ({ children, ...props }: SVGProps<SVGSVGElement> & { children?: ReactNode }) => (
      <svg {...props}>{children}</svg>
    ),
    path: (props: Record<string, unknown>) => {
      motionState.pathProps = props;
      return <path data-testid="draw-check-path" />;
    },
  },
}));

import { DrawCheck } from "./DrawCheck";

describe("DrawCheck", () => {
  afterEach(() => {
    motionState.reduce = false;
    motionState.pathProps = null;
  });

  it("draws the stroke from empty when motion is allowed", () => {
    render(<DrawCheck className="size-4 text-success" />);

    const svg = document.querySelector("svg");
    expect(svg?.getAttribute("aria-hidden")).toBe("true");
    expect(svg?.getAttribute("class")).toBe("size-4 text-success");
    expect(motionState.pathProps?.initial).toEqual({ pathLength: 0 });
    expect(motionState.pathProps?.animate).toEqual({ pathLength: 1 });
  });

  it("skips the draw animation under reduced motion", () => {
    motionState.reduce = true;
    render(<DrawCheck />);

    expect(motionState.pathProps?.initial).toBe(false);
    expect(motionState.pathProps?.animate).toEqual({ pathLength: 1 });
  });
});
