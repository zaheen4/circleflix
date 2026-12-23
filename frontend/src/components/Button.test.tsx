import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { Button } from "./Button";

describe("Button aria-pressed styling", () => {
  it("tints a pressed secondary button", () => {
    render(
      <Button variant="secondary" size="sm" aria-pressed>
        On
      </Button>,
    );
    const btn = screen.getByRole("button", { name: "On" });
    expect(btn.getAttribute("aria-pressed")).toBe("true");
    expect(btn.className).toContain("aria-pressed:bg-accent/15");
    expect(btn.className).toContain("aria-pressed:text-accent-text");
  });

  it("leaves an unpressed secondary button untinted", () => {
    render(
      <Button variant="secondary" size="sm" aria-pressed={false}>
        Off
      </Button>,
    );
    const btn = screen.getByRole("button", { name: "Off" });
    expect(btn.getAttribute("aria-pressed")).toBe("false");
    // The pressed utilities are present but inert without the
    // attribute; the resting classes must not include the tint.
    expect(btn.className).toContain("bg-surface2");
    expect(btn.className).not.toContain("bg-accent ");
  });
});
