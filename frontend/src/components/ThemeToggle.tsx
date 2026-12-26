import { Monitor, Moon, Sun } from "lucide-react";
import { AnimatePresence, motion, useReducedMotion } from "motion/react";
import { flushSync } from "react-dom";
import { Tooltip as TooltipPrimitive } from "radix-ui";

import { applyTheme, type ThemePref } from "../lib/theme";
import { useThemeContext } from "../lib/useTheme";

const THEME_OPTIONS: {
  value: ThemePref;
  label: string;
  icon: typeof Moon;
}[] = [
  { value: "light", label: "Light", icon: Sun },
  { value: "dark", label: "Dark", icon: Moon },
  { value: "system", label: "System", icon: Monitor },
];

const tooltipContentClass =
  "cf-menu-content z-[var(--z-toast)] rounded-md border border-border bg-surface2 px-2 py-1 text-meta text-text shadow-menu";

/**
 * Theme switcher surfaces. Wide sidebar: a three-way segmented
 * row (Light/Dark/System, icon-only with tooltips — the choice
 * is fully visible, unlike a flip toggle). Rail and mobile
 * header: a single flip button pinning the explicit opposite of
 * the effective theme (rail gets a tooltip; mobile header has no
 * hover, so the aria-label alone states the target). All bind
 * the same ThemeProvider pref as Settings → Appearance.
 */
export function ThemeToggle({
  variant,
}: {
  variant: "wide" | "rail" | "mobile";
}) {
  const { pref, resolved, setPref } = useThemeContext();
  const reduceMotion = useReducedMotion();

  // Circular wipe from the pressed button (View Transitions when
  // available); falls back to an instant switch, and is skipped
  // entirely under reduced motion.
  const applyWithWipe = (
    event: React.MouseEvent<HTMLElement>,
    next: ThemePref,
  ) => {
    if (next === pref) return;
    const doc = document as Document & {
      startViewTransition?: (update: () => void) => {
        ready: Promise<void>;
      };
    };
    if (
      reduceMotion ||
      typeof doc.startViewTransition !== "function" ||
      typeof window.matchMedia !== "function" ||
      window.matchMedia("(prefers-reduced-motion: reduce)").matches
    ) {
      setPref(next);
      return;
    }
    const rect = event.currentTarget.getBoundingClientRect();
    const x = rect.left + rect.width / 2;
    const y = rect.top + rect.height / 2;
    const radius = Math.hypot(
      Math.max(x, window.innerWidth - x),
      Math.max(y, window.innerHeight - y),
    );
    // Apply the DOM attribute and React state synchronously so the
    // view transition's new snapshot captures the new theme.
    const transition = doc.startViewTransition(() => {
      applyTheme(next);
      flushSync(() => setPref(next));
    });
    transition.ready
      .then(() => {
        document.documentElement.animate(
          {
            clipPath: [
              `circle(0px at ${x}px ${y}px)`,
              `circle(${radius}px at ${x}px ${y}px)`,
            ],
          },
          {
            duration: 450,
            easing: "ease-out",
            pseudoElement: "::view-transition-new(root)",
          } as KeyframeAnimationOptions,
        );
      })
      .catch(() => {
        // The new theme is already applied; a failed wipe is cosmetic.
      });
  };

  // Blurred icon swap for the flip variants: the incoming icon
  // resolves from blur+scale instead of popping.
  const flipIcon = (Icon: typeof Moon, iconKey: string) =>
    reduceMotion ? (
      <Icon aria-hidden="true" className="size-5" />
    ) : (
      <AnimatePresence mode="wait" initial={false}>
        <motion.span
          key={iconKey}
          initial={{ opacity: 0, scale: 0.7, filter: "blur(3px)" }}
          animate={{ opacity: 1, scale: 1, filter: "blur(0px)" }}
          exit={{ opacity: 0, scale: 0.7, filter: "blur(3px)" }}
          transition={{ duration: 0.16 }}
          className="inline-flex"
        >
          <Icon aria-hidden="true" className="size-5" />
        </motion.span>
      </AnimatePresence>
    );

  if (variant === "wide") {
    return (
      <div
        role="group"
        aria-label="Theme"
        className="flex h-11 items-center gap-1"
      >
        {THEME_OPTIONS.map((option) => {
          const active = pref === option.value;
          const Icon = option.icon;
          return (
            <TooltipPrimitive.Root key={option.value}>
              <TooltipPrimitive.Trigger asChild>
                <button
                  type="button"
                  onClick={(event) => applyWithWipe(event, option.value)}
                  aria-pressed={active}
                  aria-label={`${option.label} theme`}
                  className={`flex h-11 flex-1 items-center justify-center rounded-md transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent-text ${
                    active
                      ? "bg-surface2 text-accent-text"
                      : "text-muted hover:bg-surface2 hover:text-text"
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
  const flipClassName =
    "flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-md text-muted transition duration-[var(--dur-hover)] ease-[var(--ease-standard)] hover:bg-surface2 hover:text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text";
  if (variant === "mobile") {
    // Mobile header: same flip as rail, but no tooltip (touch has
    // no hover; the aria-label carries the target).
    return (
      <button
        type="button"
        onClick={(event) => applyWithWipe(event, target)}
        aria-label={`Switch to ${label.toLowerCase()} theme`}
        className={flipClassName}
      >
        {flipIcon(Icon, label)}
      </button>
    );
  }
  return (
    <TooltipPrimitive.Root>
      <TooltipPrimitive.Trigger asChild>
        <button
          type="button"
          onClick={(event) => applyWithWipe(event, target)}
          aria-label={`Switch to ${label.toLowerCase()} theme`}
          className={flipClassName}
        >
          {flipIcon(Icon, label)}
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
