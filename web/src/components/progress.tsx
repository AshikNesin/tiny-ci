import { cn } from "@groot/ui/lib/utils";

/**
 * A thin semantic progress bar (spend against cap, cache hit rate) — the
 * vendored kit has no progress primitive. Tokens only.
 */
export function ProgressBar({
  /** 0–100; values beyond the cap still fill the track. */
  value,
  tone = "primary",
  className,
}: {
  value: number;
  tone?: "primary" | "success" | "warning" | "destructive";
  className?: string;
}) {
  const pct = Math.min(100, Math.max(0, value));
  const toneClass = {
    primary: "bg-primary",
    success: "bg-success",
    warning: "bg-warning",
    destructive: "bg-destructive",
  }[tone];
  return (
    <div
      role="progressbar"
      aria-valuenow={Math.round(pct)}
      aria-valuemin={0}
      aria-valuemax={100}
      className={cn("h-1.5 w-full overflow-hidden rounded-full bg-muted", className)}
    >
      <div
        className={cn("h-full rounded-full transition-[width]", toneClass)}
        style={{ width: `${pct}%` }}
      />
    </div>
  );
}
