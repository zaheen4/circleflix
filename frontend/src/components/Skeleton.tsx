interface SkeletonProps {
  className?: string;
}

export function Skeleton({ className = "" }: SkeletonProps) {
  return (
    <div
      aria-hidden="true"
      className={`cf-skeleton rounded-md bg-surface2 ${className}`}
    />
  );
}
