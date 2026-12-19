import type { ReactNode } from "react";
import { Check, ChevronDown } from "lucide-react";
import { Select as SelectPrimitive } from "radix-ui";
import { twMerge } from "tailwind-merge";

export interface RadixSelectOption {
  value: string;
  label: ReactNode;
  disabled?: boolean;
}

export interface RadixSelectProps {
  value: string;
  onValueChange: (value: string) => void;
  options: RadixSelectOption[];
  ariaLabel?: string;
  className?: string;
  disabled?: boolean;
  placeholder?: string;
}

const triggerClass =
  "inline-flex min-h-11 w-fit items-center justify-between gap-2 rounded-md border border-border bg-surface2 px-3 py-2 text-sm text-text outline-none focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-text disabled:cursor-not-allowed disabled:opacity-50";

/**
 * Shared select on Radix Select (design spec §2.6): token-styled
 * trigger, elevated popper popup, highlighted-item states. Replaces
 * native <select> so popup motion/focus/styling match menus/dialogs.
 */
export function RadixSelect({
  value,
  onValueChange,
  options,
  ariaLabel,
  className,
  disabled = false,
  placeholder,
}: RadixSelectProps) {
  return (
    <SelectPrimitive.Root value={value} onValueChange={onValueChange} disabled={disabled}>
      <SelectPrimitive.Trigger
        aria-label={ariaLabel}
        className={twMerge(triggerClass, className)}
      >
        <SelectPrimitive.Value placeholder={placeholder} />
        <SelectPrimitive.Icon asChild>
          <ChevronDown aria-hidden="true" className="size-4 shrink-0 text-muted" />
        </SelectPrimitive.Icon>
      </SelectPrimitive.Trigger>
      <SelectPrimitive.Portal>
        <SelectPrimitive.Content
          position="popper"
          sideOffset={4}
          className="cf-menu-content z-[var(--z-menu)] max-h-72 min-w-[var(--radix-select-trigger-width)] overflow-auto rounded-lg border border-border bg-surface p-1 shadow-menu"
        >
          <SelectPrimitive.Viewport>
            {options.map((option) => (
              <SelectPrimitive.Item
                key={option.value}
                value={option.value}
                disabled={option.disabled}
                className="flex min-h-11 cursor-default items-center gap-2 rounded-md px-3 py-2 text-sm text-text outline-none data-[highlighted]:bg-surface2 data-[disabled]:opacity-50 data-[disabled]:pointer-events-none"
              >
                <SelectPrimitive.ItemText>{option.label}</SelectPrimitive.ItemText>
                <SelectPrimitive.ItemIndicator className="ml-auto">
                  <Check aria-hidden="true" className="size-4" />
                </SelectPrimitive.ItemIndicator>
              </SelectPrimitive.Item>
            ))}
          </SelectPrimitive.Viewport>
        </SelectPrimitive.Content>
      </SelectPrimitive.Portal>
    </SelectPrimitive.Root>
  );
}
