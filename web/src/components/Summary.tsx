import type { ReactNode } from "react";
import { statClass, Text } from "@groot/ui/typography";
import { Skeleton } from "@groot/ui/loading-skeleton";
import { cn } from "@groot/ui/lib/utils";

export interface Figure {
  label: string;
  value: ReactNode;
  /** One line under the value: what it is out of, or its neighbour. */
  note?: ReactNode;
  alert?: boolean;
}

/** One strip of figures over what is on screen. */
export function Summary({ figures, loading }: { figures: Figure[]; loading?: boolean }) {
  if (loading) return <Skeleton className="h-[90px] rounded-2xl" />;
  return (
    <dl className="grid grid-cols-2 gap-px overflow-hidden rounded-2xl border bg-border lg:grid-cols-4">
      {figures.map((f) => (
        <div key={f.label} className="min-w-0 bg-card px-4 py-3">
          <dt className="text-xs text-muted-foreground">{f.label}</dt>
          <dd className={cn(statClass, "mt-0.5", f.alert && "text-destructive")}>{f.value}</dd>
          <Text variant="meta" className="block truncate tabular-nums">
            {f.note ?? "\u00a0"}
          </Text>
        </div>
      ))}
    </dl>
  );
}
