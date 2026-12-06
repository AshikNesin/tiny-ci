import { useSearchParams } from "react-router-dom";
import { ExternalLink } from "lucide-react";
import { Button } from "@groot/ui/button";
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@groot/ui/dialog";
import { Skeleton } from "@groot/ui/loading-skeleton";
import { StatusBadge } from "@groot/ui/status-badge";
import { DataField, DataFields } from "@groot/ui/display";
import { monoClass, Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { JobStateBadge, jobStateDot, jobStateLabel } from "@/components/badges";
import { useJob } from "@/lib/tinyCi";
import { formatDateTime, formatElapsed } from "@/lib/format";
import type { Job, JobDetail } from "@/lib/types";

const runsOn = (job: Job) => (job.profile ? `tiny-ci-${job.profile}` : "tiny-ci");

/**
 * The job the ⌘K palette (or a shared link) picked: `/jobs?job=<id>`. Takes
 * the id, not the row, so it never remounts while the live list refetches
 * behind it; it polls its own detail every 2s.
 */
export function JobDetailDialog({ jobId }: { jobId: number }) {
  const [params, setParams] = useSearchParams();
  const { data, isLoading } = useJob(jobId);
  const close = () => {
    params.delete("job");
    setParams(params, { replace: true });
  };
  const job = data?.job;

  return (
    <Dialog open onOpenChange={(next) => !next && close()}>
      <DialogContent size="lg">
        <DialogHeader>
          {job ? (
            <>
              <DialogTitle className="flex min-w-0 items-center gap-2">
                <span className={cn(monoClass, "truncate")}>{job.repo}</span>
                <span className="truncate text-muted-foreground">· {job.jobName}</span>
              </DialogTitle>
              <DialogDescription>
                Job #{job.githubJobId} of run {job.runId} · asked for{" "}
                <span className={monoClass}>runs-on: {runsOn(job)}</span>
              </DialogDescription>
            </>
          ) : (
            <>
              <DialogTitle>
                <Skeleton className="h-6 w-64 rounded-lg" />
              </DialogTitle>
              <DialogDescription>
                <Skeleton className="h-4 w-48 rounded-lg" />
              </DialogDescription>
            </>
          )}
        </DialogHeader>

        {isLoading || !job ? (
          <div className="space-y-3">
            <Skeleton className="h-24 rounded-xl" />
            <Skeleton className="h-40 rounded-xl" />
          </div>
        ) : (
          <JobDetailBody detail={job} />
        )}
      </DialogContent>
    </Dialog>
  );
}

function JobDetailBody({ detail }: { detail: JobDetail }) {
  return (
    <DialogBody className="space-y-6">
      <div className="flex flex-wrap items-center gap-2">
        <JobStateBadge state={detail.state} conclusion={detail.conclusion} />
        {detail.conclusion ? (
          <Text variant="code" tone={detail.conclusion === "success" ? "success" : "destructive"}>
            {detail.conclusion}
          </Text>
        ) : null}
        {detail.backend ? (
          <StatusBadge status="info" label={detail.backend} showDot={false} />
        ) : null}
        {detail.htmlUrl ? (
          <Button variant="ghost" size="sm" className="ml-auto" asChild>
            <a href={detail.htmlUrl} target="_blank" rel="noreferrer">
              <ExternalLink />
              Open on GitHub
            </a>
          </Button>
        ) : null}
      </div>

      {detail.note ? (
        <Text variant="meta" className="block rounded-xl bg-muted/50 px-3 py-2">
          {detail.note}
        </Text>
      ) : null}

      <DataFields>
        <DataField label="Wait">
          {formatElapsed(detail.queuedAt, detail.startedAt ?? detail.finishedAt)}
        </DataField>
        <DataField label="Run">{formatElapsed(detail.startedAt, detail.finishedAt)}</DataField>
        <DataField label="Branch">
          <span className={monoClass}>{detail.headBranch || "—"}</span>
        </DataField>
        <DataField label="Event">
          <span className={monoClass}>{detail.event || "—"}</span>
        </DataField>
        <DataField label="Fork">
          {detail.forkFullName ? <span className={monoClass}>{detail.forkFullName}</span> : "No"}
        </DataField>
        <DataField label="Attempts">{detail.attempts}</DataField>
        <DataField label="Cache">{cacheCell(detail.cacheMode, detail.cacheHit)}</DataField>
        <DataField label="Runner">
          <span className={monoClass}>{detail.runnerName || "—"}</span>
        </DataField>
      </DataFields>

      <div>
        <Text variant="title" className="mb-3 block">
          Timeline
        </Text>
        {detail.events.length ? (
          <ol className="relative space-y-4 border-l border-border pl-5">
            {detail.events.map((event, i) => (
              <li key={`${event.at}-${event.state}-${i}`} className="relative">
                <span
                  className={cn(
                    "absolute top-1.5 -left-[25px] size-2 rounded-full",
                    jobStateDot(event.state),
                  )}
                />
                <div className="flex flex-wrap items-baseline gap-x-2">
                  <span className="text-sm font-medium text-foreground">
                    {jobStateLabel(event.state)}
                  </span>
                  <Text variant="meta" title={formatDateTime(event.at)} className="tabular-nums">
                    {formatDateTime(event.at)}
                  </Text>
                </div>
                {event.note ? (
                  <Text variant="meta" className="block">
                    {event.note}
                  </Text>
                ) : null}
              </li>
            ))}
          </ol>
        ) : (
          <Text tone="muted" className="block">
            No events recorded yet.
          </Text>
        )}
      </div>

      <div className="grid gap-6 sm:grid-cols-2">
        <div>
          <Text variant="title" className="mb-3 block">
            Instance
          </Text>
          {detail.instance ? (
            <DataFields columns={2}>
              <DataField label="External id">
                <span className={monoClass}>{detail.instance.externalId || "—"}</span>
              </DataField>
              <DataField label="State">
                <span className={monoClass}>{detail.instance.state}</span>
              </DataField>
              <DataField label="Exit code">
                {detail.instance.exitCode === null ? "—" : detail.instance.exitCode}
              </DataField>
              <DataField label="Created">
                <Text variant="meta" title={formatDateTime(detail.instance.createdAt)}>
                  {formatDateTime(detail.instance.createdAt)}
                </Text>
              </DataField>
            </DataFields>
          ) : (
            <Text tone="muted" className="block">
              No VM was created for this job.
            </Text>
          )}
        </div>
        <div>
          <Text variant="title" className="mb-3 block">
            Labels
          </Text>
          {detail.labels.length ? (
            <div className="flex flex-wrap gap-1.5">
              {detail.labels.map((label) => (
                <Text key={label} variant="code" className="rounded-md bg-muted px-1.5 py-0.5">
                  {label}
                </Text>
              ))}
            </div>
          ) : (
            <Text tone="muted" className="block">
              None.
            </Text>
          )}
        </div>
      </div>
    </DialogBody>
  );
}

/**
 * The cache outcome, in one place. The contract types `cacheHit` as
 * `boolean | null`, but the wire sends 1/0 when the job mounted a cache (and
 * null when it never did) — read both so a hit never renders as a dash.
 */
function cacheOutcome(hit: Job["cacheHit"]): "hit" | "miss" | "unknown" {
  const value = hit as boolean | number | null | undefined;
  if (value === true || value === 1) return "hit";
  if (value === false || value === 0) return "miss";
  return "unknown";
}

/** "hit" / "miss" / "read-only" / "—": the cache column, from the outcome. */
export function cacheCell(mode: Job["cacheMode"], hit: Job["cacheHit"]) {
  switch (cacheOutcome(hit)) {
    case "hit":
      return (
        <Text variant="code" tone="success">
          hit
        </Text>
      );
    case "miss":
      return (
        <Text variant="code" tone="muted">
          miss
        </Text>
      );
    default:
      if (mode === "read-only")
        return (
          <Text variant="code" tone="muted">
            read-only
          </Text>
        );
      return <Text variant="meta">—</Text>;
  }
}
