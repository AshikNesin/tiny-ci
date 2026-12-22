import { useEffect, useState } from "react";
import { Ban, Check, Clock, LoaderCircle, Minus, X } from "lucide-react";
import { cn } from "@groot/ui/lib/utils";
import { formatElapsed } from "@/lib/format";
import { OUTCOME_LABEL, outcome, type Outcome } from "@/lib/jobs";
import type { Job } from "@/lib/types";

const ICON = {
  waiting: Clock,
  starting: LoaderCircle,
  running: LoaderCircle,
  passed: Check,
  failed: X,
  cancelled: Minus,
  skipped: Minus,
  refused: Ban,
  ended: Minus,
} satisfies Record<Outcome, unknown>;

/** Solid round icons for results, open ones while a job is still moving. */
const LOOK: Record<Outcome, string> = {
  waiting: "text-warning",
  starting: "text-muted-foreground motion-safe:animate-spin",
  running: "text-info motion-safe:animate-spin",
  passed: "bg-success text-background",
  failed: "bg-destructive text-background",
  cancelled: "bg-muted-foreground text-background",
  skipped: "bg-muted-foreground text-background",
  refused: "bg-muted-foreground text-background",
  ended: "bg-muted-foreground text-background",
};

type Status = Pick<Job, "state" | "conclusion">;

export function StatusIcon({ job, className }: { job: Status; className?: string }) {
  const o = outcome(job);
  const Icon = ICON[o];
  const solid = LOOK[o].startsWith("bg-");
  return (
    <span
      aria-hidden
      className={cn("inline-grid size-4 shrink-0 place-items-center rounded-full", LOOK[o], className)}
    >
      <Icon className={solid ? "size-2.5" : "size-4"} strokeWidth={solid ? 3.5 : 2} />
    </span>
  );
}

/** The icon with its word: a result is never told by colour alone. */
export function StatusLabel({ job, className }: { job: Status; className?: string }) {
  return (
    <span className={cn("inline-flex items-center gap-2 text-sm whitespace-nowrap", className)}>
      <StatusIcon job={job} />
      {OUTCOME_LABEL[outcome(job)]}
    </span>
  );
}

/** The current time, once a second while `on`: running clocks tick between polls. */
export function useNow(on: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!on) return;
    setNow(Date.now());
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [on]);
  return now;
}

/** Time from one moment to another, ticking while the second has not come. */
export function Elapsed({ from, to, live }: { from: string | null; to: string | null; live: boolean }) {
  useNow(live && !to && from !== null);
  if (!to && !live) return <>—</>;
  return <>{formatElapsed(from, to)}</>;
}
