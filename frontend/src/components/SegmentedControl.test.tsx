import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";

import { SegmentedControl } from "./SegmentedControl";

beforeAll(() => {
  // jsdom has no scrollIntoView; the roving handler calls it after a
  // successful arrow move.
  Element.prototype.scrollIntoView = vi.fn();
});

afterEach(() => {
  cleanup();
});

const OPTIONS = [
  { value: "a", label: "Alpha" },
  { value: "b", label: "Beta" },
  { value: "c", label: "Gamma" },
];

/** jsdom reports zero-size rects; give the buttons a simple row layout. */
function stubRowRects(buttons: HTMLElement[]): void {
  buttons.forEach((btn, i) => {
    const left = i * 100;
    Object.defineProperty(btn, "getBoundingClientRect", {
      configurable: true,
      value: () => ({
        left,
        right: left + 90,
        top: 0,
        bottom: 40,
        width: 90,
        height: 40,
        x: left,
        y: 0,
        toJSON: () => ({}),
      }),
    });
  });
}

describe("SegmentedControl roving tabindex", () => {
  it("makes only the active option a Tab stop", () => {
    render(
      <SegmentedControl
        options={OPTIONS}
        value="b"
        onChange={() => {}}
        ariaLabel="Test"
      />,
    );
    expect(screen.getByRole("button", { name: "Alpha" }).tabIndex).toBe(-1);
    expect(screen.getByRole("button", { name: "Beta" }).tabIndex).toBe(0);
    expect(screen.getByRole("button", { name: "Gamma" }).tabIndex).toBe(-1);
  });

  it("ArrowRight moves focus and roves the Tab stop without selecting", () => {
    const onChange = vi.fn();
    render(
      <SegmentedControl
        options={OPTIONS}
        value="a"
        onChange={onChange}
        ariaLabel="Test"
      />,
    );
    const buttons = screen.getAllByRole("button");
    stubRowRects(buttons);
    buttons[0].focus();

    fireEvent.keyDown(buttons[0], { key: "ArrowRight" });

    expect(document.activeElement).toBe(buttons[1]);
    expect(buttons[1].tabIndex).toBe(0);
    expect(buttons[0].tabIndex).toBe(-1);
    // Toggle semantics: focus movement alone must not select.
    expect(onChange).not.toHaveBeenCalled();
  });

  it("ArrowLeft at the edge leaves focus untouched", () => {
    render(
      <SegmentedControl
        options={OPTIONS}
        value="a"
        onChange={() => {}}
        ariaLabel="Test"
      />,
    );
    const buttons = screen.getAllByRole("button");
    stubRowRects(buttons);
    buttons[0].focus();

    fireEvent.keyDown(buttons[0], { key: "ArrowLeft" });

    expect(document.activeElement).toBe(buttons[0]);
  });

  it("click still selects", () => {
    const onChange = vi.fn();
    render(
      <SegmentedControl
        options={OPTIONS}
        value="a"
        onChange={onChange}
        ariaLabel="Test"
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Gamma" }));
    expect(onChange).toHaveBeenCalledWith("c");
  });
});
