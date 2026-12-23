import { Monitor, Moon, Sun } from "lucide-react";
import { Tooltip as TooltipPrimitive } from "radix-ui";

import type { ThemePref } from "../lib/theme";
import { useThemeContext } from "../lib/useTheme";

const THEME_OPTIONS: {
  value: ThemePref;
  label: string;
  icon: typeof Moon;
}[] = [
  { value: "dark", label: "Dark", icon: Moon },
  { value: "light", label: "Light", icon: Sun },
  { value: "system", label: "System", icon: Monitor },
];

const tooltipContentClass =
  "cf-menu-content z-[var(--z-toast)] rounded-md border border-border bg-surface2 px-2 py-1 text-meta text-text shadow-menu";

/**
 * Sidebar theme switcher. Wide sidebar: a three-way segmented row
 * (Dark/Light/System, icon-only with tooltips — the choice is
 * fully visible, unlike a flip toggle). Rail: a single flip
 * button pinning the explicit opposite of the effective theme,
 * tooltip + aria-label state the target. Both bind the same
 * ThemeProvider pref as Settings → Appearance.
 */
export function ThemeToggle({ variant }: { variant: "wide" | "rail" }) {
  const { pref, resolved, setPref } = useThemeContext();

  if (variant === "wide") {
    return (
      <div
        role="group"
        aria-label="Theme"
        className="mt-1 flex items-center gap-1 rounded-lg border border-border bg-surface2 p-1"
      >
        {THEME_OPTIONS.map((option) => {
          const active = pref === option.value;
          const Icon = option.icon;
          return (
            <TooltipPrimitive.Root key={option.value}>
              <TooltipPrimitive.Trigger asChild>
                <button
                  type="button"
                  onClick={() => setPref(option.value)}
                  aria-pressed={active}
                  aria-label={`${option.label} theme`}
                  className={`flex min-h-11 flex-1 items-center justify-center rounded-md transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent-text ${
                    active
                      ? "bg-accent text-on-accent"
                      : "text-muted hover:bg-surface hover:text-text"
                  }`}
                >
                  <Icon aria-hidden="true" className="size-5" />
                </button>
              </TooltipPrimitive.Trigger>
              <TooltipPrimitive.Portal>
                <TooltipPrimitive.Content
                  side="top"
                  sideOffset={6}
                  className={tooltipContentClass}
                >
                  {option.label}
                </TooltipPrimitive.Content>
              </TooltipPrimitive.Portal>
            </TooltipPrimitive.Root>
          );
        })}
      </div>
    );
  }

  const target = resolved === "light" ? "dark" : "light";
  const label = target === "light" ? "Light" : "Dark";
  const Icon = target === "light" ? Sun : Moon;
  return (
    <TooltipPrimitive.Root>
      <TooltipPrimitive.Trigger asChild>
        <button
          type="button"
          onClick={() => setPref(target)}
          aria-label={`Switch to ${label.toLowerCase()} theme`}
          className="flex min-h-11 min-w-11 items-center justify-center rounded-md text-muted transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:bg-surface2 hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text"
        >
          <Icon aria-hidden="true" className="size-5" />
        </button>
      </TooltipPrimitive.Trigger>
      <TooltipPrimitive.Portal>
        <TooltipPrimitive.Content
          side="right"
          sideOffset={6}
          className={tooltipContentClass}
        >
          {label}
        </TooltipPrimitive.Content>
      </TooltipPrimitive.Portal>
    </TooltipPrimitive.Root>
  );
}
