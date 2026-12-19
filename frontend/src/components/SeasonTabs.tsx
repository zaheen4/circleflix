import { SegmentedControl } from "./SegmentedControl";

interface SeasonTabsProps {
  seasons: number[];
  active: number;
  onChange: (season: number) => void;
  counts?: Record<number, number>;
}

export function SeasonTabs({ seasons, active, onChange, counts }: SeasonTabsProps) {
  if (seasons.length <= 1) return null;
  return (
    <SegmentedControl
      ghost
      ariaLabel="Seasons"
      className="flex-wrap"
      value={String(active)}
      onChange={(value) => onChange(Number(value))}
      options={seasons.map((season) => {
        const count = counts?.[season];
        return {
          value: String(season),
          label: (
            <>
              Season {season}
              {count != null ? (
                <span className="opacity-70"> · {count}</span>
              ) : null}
            </>
          ),
        };
      })}
    />
  );
}
