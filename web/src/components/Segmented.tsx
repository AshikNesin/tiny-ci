import { cn } from "@groot/ui/lib/utils";

/** A small set of views to pick one from, with an optional count on each. */
export function Segmented<T extends string>({
  label,
  value,
  onChange,
  options,
}: {
  label: string;
  value: T;
  onChange: (value: T) => void;
  options: { value: T; label: string; count?: number }[];
}) {
  return (
    <div role="group" aria-label={label} className="flex h-9 shrink-0 items-center rounded-xl bg-muted p-0.5">
      {options.map((o) => (
        <button
          key={o.value}
          type="button"
          aria-pressed={value === o.value}
          onClick={() => onChange(o.value)}
          className={cn(
            "inline-flex h-8 items-center gap-1.5 rounded-[10px] px-2.5 text-sm text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring sm:px-3",
            value === o.value && "bg-background font-medium text-foreground shadow-sm ring-1 ring-border",
          )}
        >
          {o.label}
          {o.count !== undefined ? (
            <span className="text-xs font-normal text-muted-foreground tabular-nums">{o.count}</span>
          ) : null}
        </button>
      ))}
    </div>
  );
}
