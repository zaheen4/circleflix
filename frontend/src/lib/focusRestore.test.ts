import { describe, expect, it } from "vitest";

import { findFocusTarget, focusSignature } from "./focusRestore";

function el(
  tag: string,
  attrs: Record<string, string> = {},
  text = "",
): HTMLElement {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    node.setAttribute(k, v);
  }
  node.textContent = text;
  return node;
}

describe("focusSignature", () => {
  it("prefers data-focus-key from the closest keyed ancestor", () => {
    const wrap = el("div", { "data-focus-key": "ep-42" });
    const btn = el("button", { "aria-label": "Play episode" }, "Play");
    wrap.appendChild(btn);
    document.body.appendChild(wrap);
    expect(focusSignature(btn)).toBe("key:ep-42");
    wrap.remove();
  });

  it("falls back to id, then aria-label+href, then text", () => {
    expect(focusSignature(el("div", { id: "hero" }))).toBe("id:hero");
    const link = el("a", { href: "/title/3", "aria-label": "View Show" }, "Show");
    expect(focusSignature(link)).toBe("aria:View%20Show|%2Ftitle%2F3");
    expect(focusSignature(el("button", {}, "Save changes"))).toBe(
      "text:BUTTON:Save%20changes",
    );
    expect(focusSignature(el("div"))).toBeNull();
  });
});

describe("findFocusTarget", () => {
  it("round-trips each signature kind", () => {
    const root = document.createElement("div");
    const keyed = el("button", { "data-focus-key": "a|b" }, "K");
    const byId = el("section", { id: "settings-library" });
    const link = el("a", { href: "/title/3", "aria-label": "View Show" }, "Show");
    const btn = el("button", {}, "Save changes");
    root.append(keyed, byId, link, btn);
    document.body.appendChild(root);

    expect(findFocusTarget(root, focusSignature(keyed) as string)).toBe(keyed);
    expect(findFocusTarget(root, focusSignature(byId) as string)).toBe(byId);
    expect(findFocusTarget(root, focusSignature(link) as string)).toBe(link);
    expect(findFocusTarget(root, focusSignature(btn) as string)).toBe(btn);
    root.remove();
  });

  it("returns null for malformed or unmatched signatures", () => {
    const root = document.createElement("div");
    root.appendChild(el("button", {}, "Hi"));
    expect(findFocusTarget(root, "nonsense")).toBeNull();
    expect(findFocusTarget(root, "aria:Nope|/nope")).toBeNull();
    expect(findFocusTarget(root, "id:missing")).toBeNull();
  });
});
