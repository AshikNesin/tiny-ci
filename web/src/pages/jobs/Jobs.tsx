import { useMemo, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Activity, CheckCircle, Clock, ExternalLink, ListChecks, RotateCcw, XCircle } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Card } from "@groot/ui/card";
import { EmptyState, ErrorState } from "@groot/ui/empty-state";
import { Skeleton, SkeletonTable } from "@groot/ui/loading-skeleton";
import { StatTile } from "@groot/ui/stat-tile";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@groot/ui/table";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { JobStateBadge, ProfileBadge } from "@/components/badges";
import { useJobs } from "@/lib/tinyCi";
import { formatElapsed } from "@/lib/format";
import type { Job, JobState } from "@/lib/types";
import { cacheCell, JobDetailDialog } from "./JobDetailDialog";

/** Filter buckets over the live list. */
const BUCKETS = [
  { id: "all", label: "All", states: null },
  { id: "queued", label: "Queued", states: ["queued", "waiting"] },
  { id: "running", label: "Running", states: ["routed", "provisioning", "runner_online", "running"] },
  { id: "done", label: "Done", states: ["completed", "cleaned", "refused"] },
  { id: "failed", label: "Failed", states: ["failed"] },
] as const;
type BucketId = (typeof BUCKETS)[number]["id"];

const inBucket = (job: Job, states: readonly JobState[] | null): boolean => {
  if (states === null) return true;
  if (states.includes(job.state)) return true;
  // A completed job with a bad conclusion counts as failed, not just done.
  if (states.includes("failed" as JobState))
    return ["failure", "timed_out", "startup_failure"].includes(job.conclusion);
  return false;
};

export function Jobs() {
  const { data, isLoading, isError, refetch } = useJobs();
  const [bucket, setBucket] = useState<BucketId>("all");
  const [params] = useSearchParams();

  const jobs = useMemo(() => data?.jobs ?? [], [data]);
  const visible = useMemo(() => {
    const states = BUCKETS.find((b) => b.id === bucket)?.states ?? null;
    return jobs.filter((job) => inBucket(job, states));
  }, [jobs, bucket]);

  // /jobs?job=<id> opens the detail dialog (⌘K and shared links use it).
  const openJob = params.get("job");
  const openJobId = openJob && /^\d+$/.test(openJob) ? Number(openJob) : null;

  const stats = [
    { label: "Queued", value: data?.stats.queued, icon: <Clock className="size-3.5" /> },
    { label: "Running", value: data?.stats.active, icon: <Activity className="size-3.5" /> },
    { label: "Succeeded", value: data?.stats.succeeded, icon: <CheckCircle className="size-3.5" /> },
    {
      label: "Failed",
      value: data?.stats.failed,
      icon: <XCircle className="size-3.5" />,
      valueClassName: data?.stats.failed ? "text-destructive" : undefined,
    },
  ];

  const counts = useMemo(() => {
    const by = Object.fromEntries(BUCKETS.map((b) => [b.id, 0])) as Record<BucketId, number>;
    for (const job of jobs) {
      for (const b of BUCKETS) if (inBucket(job, b.states)) by[b.id] += 1;
    }
    return by;
  }, [jobs]);

  return (
    <PageLayout
      title="Jobs"
      description="Live queue: where each runs-on: tiny-ci job went, how long it waited and ran, and what its cache did."
      maxWidth="6xl"
    >
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {stats.map((s) =>
          isLoading ? (
            <Skeleton key={s.label} className="h-[74px] rounded-2xl" />
          ) : (
            <StatTile
              key={s.label}
              label={s.label}
              value={s.value ?? 0}
              icon={s.icon}
              valueClassName={s.valueClassName}
            />
          ),
        )}
      </div>

      <Card className="overflow-hidden p-0">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b px-4 py-2.5">
          <div className="flex flex-wrap gap-1">
            {BUCKETS.map((b) => (
              <Button
                key={b.id}
                variant={bucket === b.id ? "secondary" : "ghost"}
                size="sm"
                onClick={() => setBucket(b.id)}
                aria-pressed={bucket === b.id}
              >
                {b.label}
                <span
                  className={cn(
                    "text-xs tabular-nums",
                    bucket === b.id ? "text-secondary-foreground" : "text-muted-foreground",
                  )}
                >
                  {counts[b.id]}
                </span>
              </Button>
            ))}
          </div>
          <Text variant="meta">{jobs.length} recent jobs</Text>
        </div>

        {isLoading ? (
          <SkeletonTable columns={8} rows={6} />
        ) : isError ? (
          <ErrorState
            title="Failed to load jobs"
            description="The control plane did not answer. Check it is running, then retry."
            action={
              <Button variant="outline" size="sm" onClick={() => void refetch()}>
                <RotateCcw />
                Retry
              </Button>
            }
          />
        ) : !jobs.length ? (
          <EmptyState
            icon={ListChecks}
            title="No jobs yet"
            description="Put runs-on: tiny-ci in a workflow of an installed repository, and it will show up here the moment GitHub queues it."
          />
        ) : !visible.length ? (
          <EmptyState
            icon={ListChecks}
            title="Nothing in this view"
            description="No recent job is in this state. Switch back to All to see the full list."
          />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Repository</TableHead>
                <TableHead>Job</TableHead>
                <TableHead>Profile</TableHead>
                <TableHead>State</TableHead>
                <TableHead>Backend</TableHead>
                <TableHead className="text-right">Wait</TableHead>
                <TableHead className="text-right">Run</TableHead>
                <TableHead>Cache</TableHead>
                <TableHead>Conclusion</TableHead>
                <TableHead className="w-10" aria-label="Open on GitHub" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {visible.map((job) => (
                <JobRow key={job.id} job={job} />
              ))}
            </TableBody>
          </Table>
        )}
      </Card>

      {openJobId !== null ? <JobDetailDialog jobId={openJobId} /> : null}
    </PageLayout>
  );
}

function JobRow({ job }: { job: Job }) {
  const [params, setParams] = useSearchParams();
  const open = () => {
    params.set("job", String(job.id));
    setParams(params, { replace: true });
  };

  return (
    <TableRow
      onClick={open}
      className="cursor-pointer"
      title="Open job details"
    >
      <TableCell className="max-w-64">
        <div className="flex min-w-0 flex-col">
          <span className="truncate font-mono text-sm">{job.repo}</span>
          {/* The PRD's wait/refusal reason: "Mac mini full, overflow in 40s". */}
          {job.note ? (
            <Text variant="meta" className="block truncate" title={job.note}>
              {job.note}
            </Text>
          ) : null}
        </div>
      </TableCell>
      <TableCell className="max-w-56">
        <span className="block truncate">{job.jobName}</span>
      </TableCell>
      <TableCell>
        <ProfileBadge profile={job.profile} />
      </TableCell>
      <TableCell>
        <JobStateBadge state={job.state} conclusion={job.conclusion} />
      </TableCell>
      <TableCell>
        {job.backend ? <span className="text-sm">{job.backend}</span> : <Text variant="meta">—</Text>}
      </TableCell>
      <TableCell className="text-right tabular-nums">
        {formatElapsed(job.queuedAt, job.startedAt ?? job.finishedAt)}
      </TableCell>
      <TableCell className="text-right tabular-nums">
        {formatElapsed(job.startedAt, job.finishedAt)}
      </TableCell>
      <TableCell>{cacheCell(job.cacheMode, job.cacheHit)}</TableCell>
      <TableCell>
        {job.conclusion ? (
          <Text variant="code" tone={job.conclusion === "success" ? "success" : "destructive"}>
            {job.conclusion}
          </Text>
        ) : (
          <Text variant="meta">—</Text>
        )}
      </TableCell>
      <TableCell>
        {job.htmlUrl ? (
          <a
            href={job.htmlUrl}
            target="_blank"
            rel="noreferrer"
            onClick={(e) => e.stopPropagation()}
            className="inline-flex size-7 items-center justify-center rounded-lg text-muted-foreground hover:bg-muted hover:text-foreground"
            aria-label={`Open ${job.repo} ${job.jobName} on GitHub`}
            title="Open on GitHub"
          >
            <ExternalLink className="size-4" />
          </a>
        ) : null}
      </TableCell>
    </TableRow>
  );
}
