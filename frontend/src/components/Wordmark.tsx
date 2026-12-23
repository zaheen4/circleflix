/**
 * CircleFlix lockup: aperture-ring mark + wordmark where "Flix"
 * is set in the serif italic display face in the accent text
 * colour — the one place the serif still appears, as a brand
 * signature against the sans UI. Mark strokes/fills use
 * accent-text so they read in both themes.
 */
export function Wordmark({
  className = "",
  markClassName = "size-[1.75em]",
}: {
  className?: string;
  markClassName?: string;
}) {
  return (
    <span className={`inline-flex items-center gap-2.5 ${className}`}>
      {/* Optical alignment: flex centers the line box, but the
          glyphs' visual centre (cap height) sits above it, so
          nudge the mark down to the cap-height centre. */}
      <LogoMark className={`${markClassName} shrink-0 translate-y-[0.14em]`} />
      <span>
        Circle
        <span className="font-display text-[1.08em] font-semibold tracking-normal text-accent-text italic">
          Flix
        </span>
      </span>
    </span>
  );
}

/** Standalone 3c mark (aperture ring + play) for icon-only spots
 * such as the collapsed rail logo. */
export function LogoMark({ className = "" }: { className?: string }) {
  return (
    <svg aria-hidden="true" viewBox="0 0 256 256" className={className}>
      <circle
        cx="128"
        cy="128"
        r="89"
        fill="none"
        stroke="var(--color-accent-text)"
        strokeWidth="21"
        strokeDasharray="490 70"
        strokeLinecap="round"
        transform="rotate(-45 128 128)"
      />
      <polygon points="102,82 102,174 186,128" fill="var(--color-accent-text)" />
    </svg>
  );
}
