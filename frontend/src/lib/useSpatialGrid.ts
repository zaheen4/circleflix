import { useCallback, useRef, type KeyboardEvent as ReactKeyboardEvent } from "react";

/**
 * Roving-tabindex + spatial arrow navigation for composite widgets
 * (poster grids, episode/download lists), following the WAI-ARIA APG
 * roving-tabindex pattern and Chrome's spatial-navigation guidance:
 * geometry-derived candidates, edge-based direction filtering,
 * perpendicular-overlap preference, and native scrolling preserved
 * when no candidate exists in the pressed direction. Mouse/touch
 * behavior is untouched.
 */

const CANDIDATE_SELECTOR = 'a[href], button:not([disabled])';

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  return (
    target.isContentEditable ||
    target.matches('input, textarea, select, [role="slider"], [type="range"]')
  );
}

function visibleCandidates(container: HTMLElement): HTMLElement[] {
  const visible = (el: HTMLElement) => {
    const rect = el.getBoundingClientRect();
    if (rect.width === 0 || rect.height === 0) return false;
    // checkVisibility excludes display:none / visibility:hidden subtrees.
    return typeof el.checkVisibility !== "function" || el.checkVisibility();
  };
  // Containers whose cards carry [data-rove] primaries (poster/job
  // title links) rove only among those, leaving secondary controls
  // (pause/cancel/grip/menu) in the natural Tab order. Containers
  // without any [data-rove] keep the legacy all-controls roving.
  const primaries = Array.from(
    container.querySelectorAll<HTMLElement>("[data-rove]"),
  ).filter(visible);
  if (primaries.length > 0) return primaries;
  return Array.from(container.querySelectorAll<HTMLElement>(CANDIDATE_SELECTOR)).filter(visible);
}

function setRoving(container: HTMLElement, active: HTMLElement) {
  for (const el of visibleCandidates(container)) {
    el.tabIndex = el === active ? 0 : -1;
  }
}

function pickDirectional(
  current: HTMLElement,
  candidates: HTMLElement[],
  key: string,
): HTMLElement | null {
  const cur = current.getBoundingClientRect();
  const horizontal = key === "ArrowRight" || key === "ArrowLeft";
  type Scored = { el: HTMLElement; gap: number; centerOffset: number; overlaps: boolean };
  const scored: Scored[] = [];
  for (const el of candidates) {
    if (el === current) continue;
    const r = el.getBoundingClientRect();
    let inDirection: boolean;
    let gap: number;
    let overlap: number;
    let centerOffset: number;
    if (key === "ArrowRight") {
      inDirection = r.left >= cur.right - 1;
      gap = Math.max(0, r.left - cur.right);
      overlap = Math.min(cur.bottom, r.bottom) - Math.max(cur.top, r.top);
      centerOffset = Math.abs((r.top + r.height / 2) - (cur.top + cur.height / 2));
    } else if (key === "ArrowLeft") {
      inDirection = r.right <= cur.left + 1;
      gap = Math.max(0, cur.left - r.right);
      overlap = Math.min(cur.bottom, r.bottom) - Math.max(cur.top, r.top);
      centerOffset = Math.abs((r.top + r.height / 2) - (cur.top + cur.height / 2));
    } else if (key === "ArrowDown") {
      inDirection = r.top >= cur.bottom - 1;
      gap = Math.max(0, r.top - cur.bottom);
      overlap = Math.min(cur.right, r.right) - Math.max(cur.left, r.left);
      centerOffset = Math.abs((r.left + r.width / 2) - (cur.left + cur.width / 2));
    } else {
      inDirection = r.bottom <= cur.top + 1;
      gap = Math.max(0, cur.bottom - r.top);
      overlap = Math.min(cur.right, r.right) - Math.max(cur.left, r.left);
      centerOffset = Math.abs((r.left + r.width / 2) - (cur.left + cur.width / 2));
    }
    void horizontal;
    if (!inDirection) continue;
    scored.push({ el, gap, centerOffset, overlaps: overlap > 0 });
  }
  if (scored.length === 0) return null;
  const overlapping = scored.filter((s) => s.overlaps);
  const pool = overlapping.length > 0 ? overlapping : scored;
  pool.sort((a, b) => {
    const byGap = a.gap - b.gap;
    if (byGap !== 0) return byGap;
    return a.centerOffset - b.centerOffset;
  });
  // Fallback pool had no overlaps: weight perpendicular distance.
  if (overlapping.length === 0) {
    pool.sort(
      (a, b) =>
        a.gap + 2 * a.centerOffset - (b.gap + 2 * b.centerOffset),
    );
  }
  return pool[0].el;
}

export function useSpatialGrid<T extends HTMLElement>() {
  const ref = useRef<T | null>(null);

  const refCallback = useCallback((el: T | null) => {
    ref.current = el;
  }, []);

  const onFocusIn = useCallback((event: { target: EventTarget }) => {
    const container = ref.current;
    if (!container) return;
    if (!(event.target instanceof HTMLElement) || !container.contains(event.target)) return;
    // Only primaries participate in roving; focus landing on a
    // secondary control leaves tabindex state untouched.
    if (!visibleCandidates(container).includes(event.target)) return;
    setRoving(container, event.target);
  }, []);

  const onKeyDown = useCallback((event: ReactKeyboardEvent) => {
    if (event.metaKey || event.ctrlKey || event.altKey) return;
    if (isEditableTarget(event.target)) return;
    const key = event.key;
    if (
      key !== "ArrowRight" &&
      key !== "ArrowLeft" &&
      key !== "ArrowDown" &&
      key !== "ArrowUp" &&
      key !== "Home" &&
      key !== "End"
    ) {
      return;
    }
    const container = ref.current;
    if (!container) return;
    const current = document.activeElement;
    if (!(current instanceof HTMLElement) || !container.contains(current)) return;
    const candidates = visibleCandidates(container);
    if (candidates.length === 0) return;
    let target: HTMLElement | null = null;
    if (key === "Home" || key === "End") {
      // Row-scoped: first/last candidate sharing the current row band.
      const cur = current.getBoundingClientRect();
      const row = candidates.filter((el) => {
        const r = el.getBoundingClientRect();
        return Math.min(cur.bottom, r.bottom) - Math.max(cur.top, r.top) > 0 || el === current;
      });
      const pool = row.length > 0 ? row : candidates;
      target = key === "Home" ? pool[0] : pool[pool.length - 1];
    }
    else target = pickDirectional(current, candidates, key);
    if (!target) return; // Preserve native scrolling at boundaries.
    event.preventDefault();
    setRoving(container, target);
    target.focus();
    target.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, []);

  return { ref: refCallback, onKeyDown, onFocus: onFocusIn };
}
