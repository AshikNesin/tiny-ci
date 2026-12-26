import { useEffect, useState, type ReactNode } from "react";
import { ChevronDown, ChevronUp, ExternalLink, Info, Link2, X } from "lucide-react";
import { Dialog as DialogPrimitive } from "radix-ui";
import { toast } from "sonner";
import { Button } from "@groot/ui/button";
import { ErrorState } from "@groot/ui/empty-state";
import { Skeleton } from "@groot/ui/loading-skeleton";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { Section } from "@groot/shell/components/layout/Section";
import { jobStateDot, jobStateLabel } from "@/components/badges";
import { writeClipboard } from "@/components/copy";
import { StatusLabel, useNow } from "@/components/job-status";
import { formatDateTime, formatDuration, formatTime } from "@/lib/format";
import { isLive, runsOn } from "@/lib/jobs";
import { useJob } from "@/lib/tinyCi";
import type { JobDetail } from "@/lib/types";

/**
 * One job, in a panel beside the list. The list stays usable: click another
 * row, or press j and k to walk through them.
 */
export function JobSheet({
  jobId,
  onClose,
  onStep,
}: {
  jobId: number | null;
  onClose: () => void;
  onStep: (delta: -1 | 1) => void;
}) {
  // Keep showing the last job while the panel slides out.
  const [shown, setShown] = useState(jobId);
  useEffect(() => {
    if (jobId !== null) setShown(jobId);
  }, [jobId]);
  const { data, isError, refetch } = useJob(shown, jobId !== null);
  const job = data?.job;

  useEffect(() => {
    if (jobId === null) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey) return;
      if (e.target instanceof Element && e.target.closest("input, textarea, [contenteditable]")) return;
      if (e.key === "j") onStep(1);
      if (e.key === "k") onStep(-1);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [jobId, onStep]);

  return (
    <DialogPrimitive.Root open={jobId !== null} onOpenChange={(open) => !open && onClose()} modal={false}>
      <DialogPrimitive.Portal>
        <DialogPrimitive.Content
          aria-describedby={undefined}
          // A click on the list is not a reason to close.
          onInteractOutside={(e) => e.preventDefault()}
          onOpenAutoFocus={(e) => e.preventDefault()}
          className={cn(
            "fixed inset-y-0 right-0 z-40 flex w-full max-w-xl flex-col border-l bg-background shadow-2xl shadow-black/20 outline-none",
            "data-[state=open]:animate-in data-[state=open]:slide-in-from-right data-[state=open]:duration-300",
            "data-[state=closed]:animate-out data-[state=closed]:slide-out-to-right data-[state=closed]:duration-200",
            "motion-reduce:animate-none",
          )}
        >
          <header className="border-b px-5 py-3.5">
            <div className="flex items-center gap-1">
              <DialogPrimitive.Title className="min-w-0 flex-1 truncate text-base font-semibold">
                {job ? job.jobName : "Job"}
              </DialogPrimitive.Title>
              <Button variant="ghost" size="icon-sm" title="Newer job (k)" aria-label="Newer job" onClick={() => onStep(-1)}>
                <ChevronUp />
              </Button>
              <Button variant="ghost" size="icon-sm" title="Older job (j)" aria-label="Older job" onClick={() => onStep(1)}>
                <ChevronDown />
              </Button>
              <Button
                variant="ghost"
                size="icon-sm"
                title="Copy a link to this job"
                aria-label="Copy a link to this job"
                onClick={() =>
                  void writeClipboard(`${window.location.origin}/jobs?job=${shown}`).then(() => toast.success("Link copied"))
                }
              >
                <Link2 />
              </Button>
              <DialogPrimitive.Close asChild>
                <Button variant="ghost" size="icon-sm" title="Close (Esc)" aria-label="Close">
                  <X />
                </Button>
              </DialogPrimitive.Close>
            </div>
            <Text variant="meta" className="block truncate">
              {job ? `${job.repo} · queued ${formatDateTime(job.queuedAt)}` : "\u00a0"}
            </Text>
          </header>
          <div className="min-h-0 flex-1 overflow-y-auto px-5 py-5">
            {job ? (
              <Body key={job.id} job={job} />
            ) : isError ? (
              <ErrorState
                title="Could not load this job"
                description="It may have been removed, or the control plane did not answer."
                action={
                  <Button variant="outline" size="sm" onClick={() => void refetch()}>
                    Retry
                  </Button>
                }
              />
            ) : (
              <div className="space-y-4">
                <Skeleton className="h-24 rounded-xl" />
                <Skeleton className="h-48 rounded-xl" />
              </div>
            )}
          </div>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}

function Body({ job }: { job: JobDetail }) {
  const facts: [string, ReactNode, boolean?][] = [
    ["Host", job.backend ?? "None yet"],
    ["Asked for", `runs-on: ${job.labels.join(", ") || runsOn(job.profile)}`, true],
    ...(job.runnerLabel ? [["Routed to", job.runnerLabel, true] as [string, ReactNode, boolean]] : []),
    ["Branch", job.headBranch || "—", true],
    ["Event", job.event ? job.event.replaceAll("_", " ") : "—"],
    ...(job.forkFullName ? [["Fork", job.forkFullName, true] as [string, ReactNode, boolean]] : []),
    ["Machine", job.instance?.externalId || job.runnerName || "None created", Boolean(job.instance || job.runnerName)],
    ...(job.instance?.exitCode != null ? [["Runner exit code", job.instance.exitCode] as [string, ReactNode]] : []),
    ["Cache", job.cacheHit === null ? (job.cacheMode === "none" ? "None" : "Not used") : job.cacheHit ? "Hit" : "Miss"],
    ...(job.attempts ? [["Placement retries", job.attempts] as [string, ReactNode]] : []),
    ["GitHub job", job.githubJobId, true],
  ];
  return (
    <div className="space-y-7">
      <div className="flex items-center justify-between gap-2">
        <StatusLabel job={job} className="font-medium" />
        {job.htmlUrl ? (
          <Button variant="outline" size="sm" render={<a href={job.htmlUrl} target="_blank" rel="noreferrer" />}>
            <ExternalLink />
            Open on GitHub
          </Button>
        ) : null}
      </div>
      {job.note && (isLive(job) || job.state === "refused" || job.state === "failed") ? (
        <div className="flex gap-2.5 rounded-xl bg-muted px-3 py-2.5">
          <Info className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
          <Text className="min-w-0 break-words">{job.note}</Text>
        </div>
      ) : null}

      <Phases job={job} />

      <Section title="Details">
        <dl className="divide-y rounded-xl border">
          {facts.map(([label, value, mono]) => (
            <div key={label} className="flex items-baseline gap-4 px-3.5 py-2">
              <dt className="w-32 shrink-0 text-sm text-muted-foreground">{label}</dt>
              <dd className={cn("min-w-0 flex-1 text-sm break-words", mono && "font-mono text-xs")}>{value}</dd>
            </div>
          ))}
        </dl>
      </Section>

      <Section title="What happened">
        {job.events.length ? (
          <ol className="relative space-y-3.5 before:absolute before:top-2 before:bottom-2 before:left-[3px] before:w-px before:bg-border">
            {job.events.map((e, i) => (
              <li key={i} className="relative flex gap-3">
                <span className={cn("mt-1.5 size-[7px] shrink-0 rounded-full ring-4 ring-background", jobStateDot(e.state))} />
                <div className="min-w-0 flex-1">
                  <span className="text-sm">{jobStateLabel(e.state)}</span>
                  {e.note ? (
                    <Text variant="meta" className="block break-words">
                      {e.note}
                    </Text>
                  ) : null}
                </div>
                <Text variant="meta" className="shrink-0 tabular-nums" title={formatDateTime(e.at)}>
                  {formatTime(e.at)}
                </Text>
              </li>
            ))}
          </ol>
        ) : (
          <Text tone="muted">No events recorded yet.</Text>
        )}
      </Section>
    </div>
  );
}

/**
 * Where the time went: waiting for a host, starting the VM, waiting for
 * GitHub to hand the job over, running. After a requeue the last attempt
 * counts, and what came before it is waiting.
 */
function phases(job: JobDetail, now: number) {
  if (!job.queuedAt) return [];
  const live = isLive(job);
  const start = Date.parse(job.queuedAt);
  const end = job.finishedAt ? Date.parse(job.finishedAt) : live ? now : null;
  const began = job.startedAt ? Date.parse(job.startedAt) : null;
  const limit = began ?? end ?? start;
  const last = (state: string) =>
    job.events.filter((e) => e.state === state && Date.parse(e.at) <= limit).map((e) => Date.parse(e.at)).at(-1);
  // A job that went back to the queue is waiting again, whatever was tried before.
  const placed = job.state === "queued" || job.state === "waiting" ? undefined : last("provisioning");
  const online = placed === undefined ? undefined : last("runner_online");
  const marks = [
    { label: "Waiting for a host", from: start, to: placed ?? limit, fill: "bg-foreground/15" },
    ...(placed !== undefined
      ? [{ label: "Starting the machine", from: placed, to: online !== undefined && online >= placed ? online : limit, fill: "bg-foreground/30" }]
      : []),
    ...(online !== undefined && placed !== undefined && online >= placed
      ? [{ label: "GitHub handing over", from: online, to: limit, fill: "bg-foreground/50" }]
      : []),
    ...(began !== null && end !== null ? [{ label: "Running", from: began, to: end, fill: "bg-primary" }] : []),
  ];
  return marks.map((m) => ({ ...m, ms: Math.max(0, m.to - m.from) }));
}

function Phases({ job }: { job: JobDetail }) {
  const now = useNow(isLive(job));
  const list = phases(job, now);
  const total = list.reduce((sum, p) => sum + p.ms, 0);
  if (!list.length) return null;
  return (
    <Section title="Where the time went" meta={formatDuration(total)}>
      <div className="flex h-2.5 gap-0.5 overflow-hidden rounded-full" aria-hidden>
        {list.map((p) => (
          <div key={p.label} className={cn("min-w-0.5", p.fill)} style={{ flexGrow: Math.max(p.ms, total / 200, 1) }} />
        ))}
      </div>
      <dl className="mt-3 grid gap-x-6 gap-y-1.5 sm:grid-cols-2">
        {list.map((p) => (
          <div key={p.label} className="flex items-center gap-2 text-sm">
            <span className={cn("size-2 shrink-0 rounded-sm", p.fill)} />
            <dt className="text-muted-foreground">{p.label}</dt>
            <dd className="ml-auto tabular-nums">{formatDuration(p.ms)}</dd>
          </div>
        ))}
      </dl>
    </Section>
  );
}
