import { useEffect, useState } from "react";
import { useLocation } from "react-router-dom";

import { DialogShell } from "./dialog";
import { SHORTCUT_HELP } from "../pages/playerKeyboard";

const NAVIGATION_ROWS: { keys: string; action: string }[] = [
  { keys: "⌘K / Ctrl+K or /", action: "Search library and CircleFTP" },
  { keys: "?", action: "This shortcuts dialog" },
  { keys: "Arrow keys", action: "Move within grids and lists" },
  { keys: "Home / End", action: "First / last item in grid or list" },
  { keys: "Enter", action: "Open focused item" },
  { keys: "Esc", action: "Close dialog or menu" },
];

function ShortcutRows({ rows }: { rows: { keys: string; action: string }[] }) {
  return (
    <ul className="divide-y divide-border">
      {rows.map((row) => (
        <li key={row.keys} className="flex items-center justify-between gap-4 py-2">
          <span className="text-sm text-text">{row.action}</span>
          <kbd className="cf-numeric shrink-0 rounded border border-border bg-surface2 px-1.5 py-0.5 text-xs font-medium text-muted">
            {row.keys}
          </kbd>
        </li>
      ))}
    </ul>
  );
}

/**
 * Global "?" shortcuts dialog (GitHub/YouTube pattern): lists grid/
 * list navigation keys plus the player keymap while playing.
 * Opens on "?" anywhere not typing; Esc/backdrop close via shell,
 * focus returns to the pre-open element.
 */
export function ShortcutsDialog() {
  const [open, setOpen] = useState(false);
  const location = useLocation();
  const onPlayer = location.pathname.startsWith("/play/");

  // Settings (and anything else) can open the dialog without the "?" key.
  useEffect(() => {
    const onOpen = () => setOpen(true);
    window.addEventListener("circleflix:shortcuts", onOpen);
    return () => window.removeEventListener("circleflix:shortcuts", onOpen);
  }, []);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "?") return;
      const target = event.target as HTMLElement | null;
      const tag = target?.tagName;
      if (
        tag === "INPUT" ||
        tag === "TEXTAREA" ||
        tag === "SELECT" ||
        target?.isContentEditable
      ) {
        return;
      }
      event.preventDefault();
      setOpen(true);
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, []);

  // Player keys are useless off the player page and vice versa:
  // the route decides which section leads, the other collapses.
  const primary = onPlayer
    ? { label: "Player", rows: SHORTCUT_HELP as typeof NAVIGATION_ROWS }
    : { label: "Navigation", rows: NAVIGATION_ROWS };
  const secondary = onPlayer
    ? { label: "Navigation", rows: NAVIGATION_ROWS }
    : { label: "Player", rows: SHORTCUT_HELP as typeof NAVIGATION_ROWS };

  return (
    <DialogShell
      open={open}
      onClose={() => setOpen(false)}
      title="Keyboard shortcuts"
      description="Player shortcuts apply while playing; navigation keys apply in grids and lists."
    >
      {/* Two columns on wide dialogs so all rows fit without an
          invisible scroll; phones keep one column with a bottom fade
          that makes the clipping visible. */}
      <div className="relative">
        <div className="space-y-4 sm:grid sm:grid-cols-2 sm:gap-4 sm:space-y-0">
          <section aria-label={primary.label}>
            <h3 className="text-section mb-1">{primary.label}</h3>
            <ShortcutRows rows={primary.rows} />
          </section>
          <details className="sm:contents" open={false}>
            <summary className="cursor-pointer text-section text-muted">
              {secondary.label} shortcuts ({secondary.rows.length})
            </summary>
            <section
              aria-label={secondary.label}
              className="mt-2 sm:mt-0"
            >
              <ShortcutRows rows={secondary.rows} />
            </section>
          </details>
        </div>
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-x-0 bottom-0 h-8 bg-gradient-to-t from-surface to-transparent sm:hidden"
        />
      </div>
    </DialogShell>
  );
}
