import { useEffect, useRef, useState } from "react";
import { ChevronDown } from "lucide-react";
import { useLocation } from "react-router-dom";

import { DialogShell } from "./dialog";
import { SHORTCUT_HELP } from "../pages/playerKeyboard";

const NAVIGATION_ROWS: { keys: string; action: string }[] = [
  { keys: "⌘K or /", action: "Search library and CircleFTP" },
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
  const [secondaryOpen, setSecondaryOpen] = useState(false);
  const location = useLocation();
  const onPlayer = location.pathname.startsWith("/play/");
  const onPlayerRef = useRef(onPlayer);
  onPlayerRef.current = onPlayer;

  // Settings (and anything else) can open the dialog without the "?" key.
  useEffect(() => {
    const onOpen = () => setOpen((v) => !v);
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
      // On the player page usePlayerShortcuts owns "?" and
      // dispatches the toggle event; handling it here too would
      // toggle twice (net no-op).
      if (onPlayerRef.current) return;
      event.preventDefault();
      setOpen((v) => !v);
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
      className="max-w-2xl"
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
          <button
            type="button"
            aria-expanded={secondaryOpen}
            onClick={() => setSecondaryOpen((v) => !v)}
            className="flex min-h-11 w-full items-center gap-1.5 rounded-md border border-border bg-surface2 px-3 text-section text-muted outline-none hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent sm:hidden"
          >
            <ChevronDown
              aria-hidden="true"
              className={`size-4 transition-transform duration-[var(--dur-hover)] motion-reduce:transition-none ${secondaryOpen ? "rotate-180" : ""}`}
            />
            {secondary.label} shortcuts ({secondary.rows.length})
          </button>
          <section
            aria-label={secondary.label}
            className={secondaryOpen ? "block sm:block" : "hidden sm:block"}
          >
            <h3 className="text-section mb-1 max-sm:hidden">{secondary.label}</h3>
            <ShortcutRows rows={secondary.rows} />
          </section>
        </div>
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-x-0 bottom-0 h-8 bg-gradient-to-t from-surface to-transparent sm:hidden"
        />
      </div>
    </DialogShell>
  );
}
