import { useEffect, useState } from "react";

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
          <kbd className="cf-numeric shrink-0 rounded border border-border bg-surface2 px-1.5 py-0.5 text-[11px] font-medium text-muted">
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

  return (
    <DialogShell
      open={open}
      onClose={() => setOpen(false)}
      title="Keyboard shortcuts"
      description="Player shortcuts apply while playing; navigation keys apply in grids and lists."
    >
      <div className="space-y-4">
        <section aria-label="Navigation">
          <h3 className="text-section mb-1">Navigation</h3>
          <ShortcutRows rows={NAVIGATION_ROWS} />
        </section>
        <section aria-label="Player">
          <h3 className="text-section mb-1">Player</h3>
          <ShortcutRows rows={SHORTCUT_HELP} />
        </section>
      </div>
    </DialogShell>
  );
}
