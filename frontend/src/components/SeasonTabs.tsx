interface SeasonTabsProps {
  seasons: number[];
  active: number;
  onChange: (season: number) => void;
  counts?: Record<number, number>;
}

export function SeasonTabs({ seasons, active, onChange, counts }: SeasonTabsProps) {
  if (seasons.length <= 1) return null;
  return (
    <div role="tablist" aria-label="Seasons" className="flex flex-wrap gap-2">
      {seasons.map((season) => {
        const isActive = season === active;
        const count = counts?.[season];
        return (
          <button
            key={season}
            type="button"
            role="tab"
            aria-selected={isActive}
            onClick={() => onChange(season)}
            className={`rounded-md border px-3 py-2 text-sm font-medium transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent ${
              isActive
                ? "border-accent bg-accent text-bg"
                : "border-border bg-surface text-muted hover:bg-surface2 hover:text-text"
            }`}
          >
            Season {season}
            {count != null ? (
              <span className={isActive ? "text-bg/80" : "text-muted"}> · {count}</span>
            ) : null}
          </button>
        );
      })}
    </div>
  );
}
