import { Check } from "lucide-react";
import { Checkbox as CheckboxPrimitive } from "radix-ui";

export interface CheckboxProps {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  ariaLabel?: string;
  id?: string;
  disabled?: boolean;
}

/**
 * Shared token-styled checkbox (Radix): 20px box, accent fill with a
 * check when on — matches the Select/menu/dialog primitives instead
 * of the browser-native box.
 */
export function Checkbox({
  checked,
  onCheckedChange,
  ariaLabel,
  id,
  disabled = false,
}: CheckboxProps) {
  return (
    <CheckboxPrimitive.Root
      id={id}
      checked={checked}
      onCheckedChange={(value) => onCheckedChange(value === true)}
      aria-label={ariaLabel}
      disabled={disabled}
      className="peer flex size-5 shrink-0 items-center justify-center rounded-[4px] border border-border-strong bg-surface2 text-on-accent outline-none transition-colors duration-[var(--dur-hover)] ease-[var(--ease-standard)] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-text disabled:cursor-not-allowed disabled:opacity-65 data-[state=checked]:border-accent-text data-[state=checked]:bg-accent"
    >
      <CheckboxPrimitive.Indicator>
        <Check aria-hidden="true" className="size-3.5" strokeWidth={3} />
      </CheckboxPrimitive.Indicator>
    </CheckboxPrimitive.Root>
  );
}
