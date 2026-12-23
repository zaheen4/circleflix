import { Moon, Sun } from "lucide-react";
import { Tooltip as TooltipPrimitive } from "radix-ui";

import { useThemeContext } from "../lib/useTheme";

/**
 * Sidebar theme flip: pins the explicit opposite of the currently
 * effective theme (leaving "system" behind). The full three-way
 * choice lives in Settings → Appearance; this is the everyday
 * one-click surface. Wide mode shows icon + target label; rail
 * mode is icon-only with the same tooltip pattern as RailLink.
 */
export function ThemeToggle({ variant }: { variant: "wide" | "rail" }) {
  const { resolved, setPref } = useThemeContext();
  const target = resolved === "light" ? "dark" : "light";
  const label = target === "light" ? "Light" : "Dark";
  const Icon = target === "light" ? Sun : Moon;
  const ariaLabel = `Switch to ${label.toLowerCase()} theme`;
  const onClick = () => setPref(target);

  if (variant === "rail") {
    return (
      <TooltipPrimitive.Root>
        <TooltipPrimitive.Trigger asChild>
          <button
            type="button"
            onClick={onClick}
            aria-label={ariaLabel}
            className="flex min-h-11 min-w-11 items-center justify-center rounded-md text-muted transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:bg-surface2 hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
          >
            <Icon aria-hidden="true" className="size-5" />
          </button>
        </TooltipPrimitive.Trigger>
        <TooltipPrimitive.Portal>
          <TooltipPrimitive.Content
            side="right"
            sideOffset={6}
            className="cf-menu-content z-[var(--z-toast)] rounded-md border border-border bg-surface2 px-2 py-1 text-meta text-text shadow-menu"
          >
            {label}
          </TooltipPrimitive.Content>
        </TooltipPrimitive.Portal>
      </TooltipPrimitive.Root>
    );
  }

  return (
    <button
      type="button"
      onClick={onClick}
      aria-label={ariaLabel}
      className="flex min-h-11 w-full items-center gap-3 rounded-md px-3 text-sm font-medium text-muted transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:bg-surface2 hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
    >
      <Icon aria-hidden="true" className="size-5 shrink-0" />
      <span className="min-w-0 truncate">{label}</span>
    </button>
  );
}
