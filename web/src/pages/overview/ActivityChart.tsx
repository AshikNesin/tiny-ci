import { useMemo, useState } from "react";
import dayjs from "dayjs";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { outcome } from "@/lib/jobs";
import type { Job } from "@/lib/types";

const HOUR = 3_600_000;
/** Bucket width and axis format per range. */
export const RANGES = {
  "6h": { label: "Last 6 hours", span: 6 * HOUR, bucket: HOUR / 4, tick: "HH:mm", every: 4 },
  "24h": { label: "Last 24 hours", span: 24 * HOUR, bucket: HOUR, tick: "HH:mm", every: 4 },
  "7d": { label: "Last 7 days", span: 7 * 24 * HOUR, bucket: 6 * HOUR, tick: "ddd D", every: 4 },
} as const;
export type Range = keyof typeof RANGES;

/**
 * Passed is neutral and failed is the only colour: red against green is hard
 * to tell apart with the common colour-vision deficiencies, and a failure is
 * what the eye should land on.
 */
const SERIES = [
  { key: "failed", label: "Failed", fill: "bg-destructive" },
  { key: "other", label: "Other", fill: "bg-foreground/25" },
  { key: "passed", label: "Passed", fill: "bg-foreground/75" },
] as const;
type Bucket = { start: number; passed: number; failed: number; other: number; total: number };

/** The bucket edges sit on round local times, so 14:00 is a bar and not 13:47. */
function bucketize(jobs: Job[], range: Range, now: number): Bucket[] {
  const { span, bucket } = RANGES[range];
  const offset = new Date(now).getTimezoneOffset() * 60_000;
  const last = Math.floor((now - offset) / bucket) * bucket + offset;
  // One more than fits the span: the newest bucket is only partly over.
  const n = span / bucket + 1;
  const buckets = Array.from({ length: n }, (_, i) => ({
    start: last - (n - 1 - i) * bucket,
    passed: 0,
    failed: 0,
    other: 0,
    total: 0,
  }));
  for (const job of jobs) {
    if (!job.queuedAt) continue;
    const b = buckets[Math.floor((Date.parse(job.queuedAt) - buckets[0].start) / bucket)];
    if (!b) continue;
    const o = outcome(job);
    b[o === "passed" || o === "failed" ? o : "other"] += 1;
    b.total += 1;
  }
  return buckets;
}

/** The next round number at or above the tallest bar, with a whole number halfway. */
function niceMax(v: number): number {
  if (v <= 4) return 4;
  const step = 10 ** Math.floor(Math.log10(v));
  return [1, 2, 3, 4, 6, 8, 10].map((m) => m * step).find((m) => m >= v) ?? v;
}

export function ActivityChart({ jobs, range, now }: { jobs: Job[]; range: Range; now: number }) {
  const buckets = useMemo(() => bucketize(jobs, range, now), [jobs, range, now]);
  const [hover, setHover] = useState<number | null>(null);
  const { bucket, tick, every } = RANGES[range];
  const max = niceMax(Math.max(...buckets.map((b) => b.total)));
  const name = (b: Bucket) =>
    `${dayjs(b.start).format("ddd D MMM, HH:mm")} – ${dayjs(b.start + bucket).format("HH:mm")}`;
  const active = hover === null ? null : buckets[hover];

  return (
    <figure>
      <div className="relative ml-7 h-40" onMouseLeave={() => setHover(null)}>
        {[max, max / 2, 0].map((v) => (
          <div
            key={v}
            className={cn("absolute inset-x-0 border-t", v === 0 ? "border-foreground/20" : "border-border")}
            style={{ bottom: `${(100 * v) / max}%` }}
          >
            <span className="absolute -left-7 w-5 -translate-y-1/2 text-right text-xs text-muted-foreground tabular-nums">
              {v}
            </span>
          </div>
        ))}
        <div className="absolute inset-0 flex">
          {buckets.map((b, i) => (
            // The whole column is the target, not the bar.
            <div
              key={b.start}
              onMouseEnter={() => setHover(i)}
              onClick={() => setHover(i)}
              className={cn("flex min-w-0 flex-1 justify-center rounded-sm", hover === i && "bg-foreground/5")}
            >
              <div className="flex h-full w-3/5 max-w-6 min-w-1 flex-col justify-end gap-0.5">
                {SERIES.map(({ key, fill }, s) =>
                  b[key] ? (
                    <div
                      key={key}
                      className={cn(fill, SERIES.slice(0, s).every((x) => !b[x.key]) && "rounded-t")}
                      style={{ height: `${(100 * b[key]) / max}%` }}
                    />
                  ) : null,
                )}
              </div>
            </div>
          ))}
        </div>
        {active && hover !== null ? (
          <div
            className="pointer-events-none absolute top-1 z-10 w-max rounded-xl border bg-popover px-3 py-2 text-xs text-popover-foreground shadow-lg"
            // Beside the column, on the side with room.
            style={
              hover < buckets.length / 2
                ? { left: `calc(${(100 * (hover + 1)) / buckets.length}% + 4px)` }
                : { right: `calc(${(100 * (buckets.length - hover)) / buckets.length}% + 4px)` }
            }
          >
            <p className="font-medium">{name(active)}</p>
            {active.total ? (
              <ul className="mt-1.5 space-y-1">
                {[...SERIES].reverse().map(({ key, label, fill }) => (
                  <li key={key} className="flex items-center gap-2 text-muted-foreground">
                    <span className={cn("size-2 rounded-sm", fill)} />
                    {label}
                    <span className="ml-auto pl-6 text-foreground tabular-nums">{active[key]}</span>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="mt-1 text-muted-foreground">No jobs</p>
            )}
          </div>
        ) : null}
      </div>
      <div className="mt-2 ml-7 flex" aria-hidden>
        {buckets.map((b, i) => (
          <span key={b.start} className="relative h-4 min-w-0 flex-1">
            {i % every === 0 ? (
              <span className="absolute left-1/2 -translate-x-1/2 text-xs whitespace-nowrap text-muted-foreground tabular-nums">
                {dayjs(b.start).format(tick)}
              </span>
            ) : null}
          </span>
        ))}
      </div>
      <figcaption className="mt-3 ml-7 flex flex-wrap gap-x-4 gap-y-1">
        {[...SERIES].reverse().map(({ key, label, fill }) => (
          <Text key={key} variant="meta" className="inline-flex items-center gap-1.5">
            <span className={cn("size-2 rounded-sm", fill)} />
            {label}
            {key === "other" ? " (cancelled, refused or still going)" : ""}
          </Text>
        ))}
      </figcaption>
      <table className="sr-only">
        <caption>Jobs over time</caption>
        <thead>
          <tr>
            <th>Time</th>
            <th>Passed</th>
            <th>Failed</th>
            <th>Other</th>
          </tr>
        </thead>
        <tbody>
          {buckets
            .filter((b) => b.total)
            .map((b) => (
              <tr key={b.start}>
                <td>{name(b)}</td>
                <td>{b.passed}</td>
                <td>{b.failed}</td>
                <td>{b.other}</td>
              </tr>
            ))}
        </tbody>
      </table>
    </figure>
  );
}
