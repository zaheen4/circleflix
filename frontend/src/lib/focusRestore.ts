/**
 * Focus signatures for history-entry restoration. On Back/Forward
 * (POP) the user should land back on the control they left from,
 * not at the document top: PageShell records a signature of the
 * focused element into the current history entry (live, on
 * focusin) and App restores it with preventScroll on POP.
 *
 * Signature grammar (values encodeURIComponent-ed):
 *   key:<data-focus-key> | id:<id> |
 *   aria:<aria-label>|<href> | text:<TAG>:<text ≤60 chars>
 */

const enc = encodeURIComponent;

export function focusSignature(el: HTMLElement): string | null {
  const keyed = el.closest?.("[data-focus-key]") as HTMLElement | null;
  if (keyed?.dataset.focusKey) {
    return `key:${enc(keyed.dataset.focusKey)}`;
  }
  if (el.id) {
    return `id:${enc(el.id)}`;
  }
  const label = el.getAttribute("aria-label");
  const href = el.getAttribute("href");
  if (label || href) {
    return `aria:${enc(label ?? "")}|${enc(href ?? "")}`;
  }
  const text = (el.textContent ?? "").trim().replace(/\s+/g, " ").slice(0, 60);
  if (text) {
    return `text:${el.tagName}:${enc(text)}`;
  }
  return null;
}

function escapeAttrValue(v: string): string {
  return v.replace(/\\/g, "\\\\").replace(/"/g, '\\"');
}

/** Skip hidden/inert duplicates (responsive shells render the
 * same controls twice; only the live layer may take focus). */
function isLiveCandidate(el: Element): boolean {
  if (el.closest("[inert]")) return false;
  const check = (el as HTMLElement).checkVisibility;
  if (typeof check === "function") {
    try {
      return check.call(el);
    } catch {
      return true;
    }
  }
  return true;
}

export function findFocusTarget(
  root: ParentNode,
  signature: string,
): HTMLElement | null {
  const sep = signature.indexOf(":");
  if (sep < 0) return null;
  const kind = signature.slice(0, sep);
  const rest = signature.slice(sep + 1);
  const dec = (v: string): string => {
    try {
      return decodeURIComponent(v);
    } catch {
      return v;
    }
  };
  try {
    if (kind === "key") {
      for (const el of root.querySelectorAll(
        `[data-focus-key="${escapeAttrValue(dec(rest))}"]`,
      )) {
        if (isLiveCandidate(el)) return el as HTMLElement;
      }
      return null;
    }
    if (kind === "id") {
      const id = dec(rest);
      for (const el of root.querySelectorAll("[id]")) {
        if (el.id === id && isLiveCandidate(el)) return el as HTMLElement;
      }
      return null;
    }
    if (kind === "aria") {
      const cut = rest.indexOf("|");
      if (cut < 0) return null;
      const label = dec(rest.slice(0, cut));
      const href = dec(rest.slice(cut + 1));
      for (const el of root.querySelectorAll(
        "a,button,input,select,textarea,[tabindex]",
      )) {
        if (!isLiveCandidate(el)) continue;
        const elLabel = el.getAttribute("aria-label") ?? "";
        const elHref = el.getAttribute("href") ?? "";
        if (elLabel === label && elHref === href) {
          return el as HTMLElement;
        }
      }
      return null;
    }
    if (kind === "text") {
      const cut = rest.indexOf(":");
      if (cut < 0) return null;
      const tag = rest.slice(0, cut);
      const text = dec(rest.slice(cut + 1));
      for (const el of root.querySelectorAll(
        "a,button,input,select,textarea,[tabindex]",
      )) {
        if (!isLiveCandidate(el)) continue;
        if (el.tagName !== tag) continue;
        const elText = (el.textContent ?? "")
          .trim()
          .replace(/\s+/g, " ")
          .slice(0, 60);
        if (elText === text) return el as HTMLElement;
      }
      return null;
    }
  } catch {
    return null;
  }
  return null;
}
