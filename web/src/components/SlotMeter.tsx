import { cn } from "@groot/ui/lib/utils";

/** One block per VM slot, filled while a job uses it; a plain bar past 24. */
export function SlotMeter({ used, total, muted }: { used: number; total: number; muted?: boolean }) {
  const fill = muted ? "bg-muted-foreground/40" : "bg-primary";
  return (
    <div
      role="meter"
      aria-label="Slots in use"
      // Over the limit for a while when the slots were lowered under running jobs.
      aria-valuenow={Math.min(used, total)}
      aria-valuemin={0}
      aria-valuemax={total}
      className="flex h-2 w-full gap-0.5"
    >
      {total > 24 ? (
        <div className="h-full w-full overflow-hidden rounded-full bg-foreground/10">
          <div className={cn("h-full rounded-full", fill)} style={{ width: `${Math.min(100, (100 * used) / total)}%` }} />
        </div>
      ) : (
        Array.from({ length: total }, (_, i) => (
          <div
            key={i}
            className={cn(
              "h-full min-w-0 flex-1 rounded-sm transition-colors duration-300 first:rounded-l-full last:rounded-r-full",
              i < used ? fill : "bg-foreground/10",
            )}
          />
        ))
      )}
    </div>
  );
}
