import { useMemo, useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { ArrowRight, CheckCircle2, Circle, CircleAlert, Cloud, Moon, PartyPopper } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "@groot/ui/card";
import { ErrorState } from "@groot/ui/empty-state";
import { Skeleton } from "@groot/ui/loading-skeleton";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { Elapsed, StatusIcon, useNow } from "@/components/job-status";
import { Segmented } from "@/components/Segmented";
import { SlotMeter } from "@/components/SlotMeter";
import { Summary } from "@/components/Summary";
import { formatDuration, fromNow } from "@/lib/format";
import { isLive, OUTCOME_LABEL, outcome, summarize } from "@/lib/jobs";
import { HISTORY_LIMIT, useBackends, useGithub, useJobHistory, useJobs, useSessions } from "@/lib/tinyCi";
import type { Job } from "@/lib/types";
import { ActivityChart, RANGES, type Range } from "./ActivityChart";

const time = (ms: number | null) => (ms === null ? "—" : formatDuration(ms));

export function Overview() {
  const [range, setRange] = useState<Range>("24h");
  const history = useJobHistory();
  const { data: current } = useJobs();
  const live = (current?.stats.queued ?? 0) + (current?.stats.active ?? 0);
  // A minute's precision is enough here, and keeps the chart from redrawing.
  const now = Math.floor(useNow(true) / 60_000) * 60_000;
  const all = history.data?.jobs;
  const since = now - RANGES[range].span;
  const jobs = useMemo(
    () => (all ?? []).filter((j) => j.queuedAt && Date.parse(j.queuedAt) >= since),
    [all, since],
  );
  const s = useMemo(() => summarize(jobs), [jobs]);
  // The list is capped: say so when the range reaches past its oldest job.
  const capped = (all?.length ?? 0) >= HISTORY_LIMIT && jobs.length === all?.length;

  return (
    <PageLayout
      title="Overview"
      description="How your jobs are doing, and what your hosts are busy with."
      maxWidth="6xl"
      actions={
        <Segmented
          label="Time range"
          value={range}
          onChange={setRange}
          options={(Object.keys(RANGES) as Range[]).map((r) => ({ value: r, label: r }))}
        />
      }
    >
      <GetStarted hasJobs={(all?.length ?? 0) > 0} ready={history.isSuccess} />
      {history.isError && !all ? (
        <Card className="p-0">
          <ErrorState
            title="Could not load the overview"
            description="The control plane did not answer. Check it is running, then retry."
            action={
              <Button variant="outline" size="sm" onClick={() => void history.refetch()}>
                Retry
              </Button>
            }
          />
        </Card>
      ) : (
        <>
          <Summary
            loading={history.isLoading}
            figures={[
              { label: "Jobs", value: s.total.toLocaleString(), note: capped ? `newest ${HISTORY_LIMIT} only` : `${live} in progress` },
              {
                label: "Pass rate",
                value: s.passRate === null ? "—" : `${s.passRate.toFixed(s.passRate === 100 ? 0 : 1)}%`,
                note: `${s.failed} failed`,
              },
              { label: "Wait to start", value: time(s.waitP50), note: `median · p95 ${time(s.waitP95)}` },
              { label: "Run time", value: time(s.runP50), note: `median · p95 ${time(s.runP95)}` },
            ]}
          />
          <Card>
            <CardHeader>
              <CardTitle>Jobs over time</CardTitle>
              <CardAction>
                <Text variant="meta">{RANGES[range].label}</Text>
              </CardAction>
            </CardHeader>
            <CardContent>
              {history.isLoading ? (
                <Skeleton className="h-52 rounded-xl" />
              ) : (
                <ActivityChart jobs={jobs} range={range} now={now} />
              )}
            </CardContent>
          </Card>
        </>
      )}
      <div className="grid gap-6 lg:grid-cols-2">
        <Now />
        <Hosts />
      </div>
      <Failures jobs={jobs} loading={history.isLoading} />
    </PageLayout>
  );
}

/** A card whose rows run edge to edge, with a link to the page they come from. */
function ListCard({ title, to, link, children }: { title: string; to: string; link: string; children: ReactNode }) {
  return (
    <Card className="gap-0 overflow-hidden pb-0">
      <CardHeader className="border-b pb-3">
        <CardTitle>{title}</CardTitle>
        <CardAction>
          <Link
            to={to}
            className="inline-flex items-center gap-1 rounded-md text-xs text-muted-foreground outline-none hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring"
          >
            {link}
            <ArrowRight className="size-3" />
          </Link>
        </CardAction>
      </CardHeader>
      {children}
    </Card>
  );
}

function Quiet({ icon: Icon, children }: { icon: typeof Moon; children: ReactNode }) {
  return (
    <div className="flex flex-1 flex-col items-center justify-center gap-2 px-4 py-10 text-center">
      <Icon className="size-5 text-muted-foreground" />
      <Text tone="muted">{children}</Text>
    </div>
  );
}

const rowClass =
  "flex items-center gap-3 px-4 py-2.5 outline-none transition-colors hover:bg-muted/50 focus-visible:bg-muted/50";

function JobLine({ job, end, note }: { job: Job; end: ReactNode; note: ReactNode }) {
  return (
    <li>
      <Link to={`/jobs?job=${job.id}`} className={rowClass}>
        <StatusIcon job={job} />
        <span className="sr-only">{OUTCOME_LABEL[outcome(job)]}</span>
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm">
            <span className="font-medium">{job.jobName}</span>{" "}
            <span className="text-muted-foreground">{job.repo}</span>
          </span>
          <Text variant="meta" className="block truncate">
            {note}
          </Text>
        </span>
        <Text variant="meta" className="shrink-0 tabular-nums">
          {end}
        </Text>
      </Link>
    </li>
  );
}

/** What is waiting or running this second. */
function Now() {
  const { data, isLoading, isError } = useJobs();
  const live = (data?.jobs ?? []).filter(isLive);
  const shown = live.slice(0, 6);
  return (
    <ListCard title="Right now" to="/jobs?status=live" link={live.length > shown.length ? `All ${live.length}` : "All jobs"}>
      {isLoading ? (
        <Skeleton className="m-4 h-32 rounded-xl" />
      ) : isError && !data ? (
        <Quiet icon={CircleAlert}>Could not load the jobs. Trying again.</Quiet>
      ) : shown.length ? (
        <ul className="divide-y">
          {shown.map((job) => (
            <JobLine
              key={job.id}
              job={job}
              note={
                outcome(job) === "waiting"
                  ? job.note || "Waiting for a host"
                  : `${outcome(job) === "running" ? "Running on" : "Starting on"} ${job.backend ?? "a host"}`
              }
              end={<Elapsed from={job.startedAt ?? job.queuedAt} to={null} live />}
            />
          ))}
        </ul>
      ) : (
        <Quiet icon={Moon}>All quiet. Nothing is waiting or running.</Quiet>
      )}
    </ListCard>
  );
}

/** How full each host is, cloud sessions included. */
function Hosts() {
  const { data, isLoading, isError } = useBackends();
  const { data: cloud } = useSessions();
  const hosts = data?.backends ?? [];
  const sessions = cloud?.sessions ?? [];
  return (
    <ListCard title="Hosts" to="/hosts" link="Manage">
      {isLoading ? (
        <Skeleton className="m-4 h-32 rounded-xl" />
      ) : isError && !data ? (
        <Quiet icon={CircleAlert}>Could not load the hosts. Trying again.</Quiet>
      ) : hosts.length || sessions.length ? (
        <ul className="divide-y">
          {hosts.map((h) => {
            const trouble = !h.enabled ? "Disabled" : h.health.state === "ok" ? "" : h.health.note || h.health.state;
            return (
              <li key={h.id} className="space-y-2 px-4 py-3">
                <div className="flex items-center gap-2">
                  <span
                    className={cn(
                      "size-2 shrink-0 rounded-full",
                      !h.enabled
                        ? "bg-muted-foreground"
                        : { ok: "bg-success", degraded: "bg-warning", offline: "bg-destructive" }[h.health.state],
                    )}
                  />
                  <span className="truncate text-sm font-medium">{h.name}</span>
                  {trouble ? (
                    <Text variant="meta" className="truncate">
                      {trouble}
                    </Text>
                  ) : null}
                  <Text variant="meta" className="ml-auto shrink-0 tabular-nums">
                    {h.inUse} of {h.slots} in use
                  </Text>
                </div>
                <SlotMeter used={h.inUse} total={h.slots} muted={!h.enabled} />
              </li>
            );
          })}
          {sessions.map((c) => (
            <li key={`s${c.id}`} className="flex items-center gap-2 px-4 py-3">
              <Cloud className="size-3.5 shrink-0 text-muted-foreground" />
              <span className="truncate text-sm font-medium">{c.branch}</span>
              <Text variant="meta" className="ml-auto shrink-0">
                {!c.online ? "reconnecting" : c.busy ? "running a job" : "ready"}
              </Text>
            </li>
          ))}
        </ul>
      ) : (
        <Quiet icon={Moon}>No hosts yet.</Quiet>
      )}
    </ListCard>
  );
}

function Failures({ jobs, loading }: { jobs: Job[]; loading: boolean }) {
  const failed = jobs.filter((j) => outcome(j) === "failed");
  if (loading || !jobs.length) return null;
  return (
    <ListCard title="Recent failures" to="/jobs?status=failed" link={failed.length > 5 ? `All ${failed.length}` : "All jobs"}>
      {failed.length ? (
        <ul className="divide-y">
          {failed.slice(0, 5).map((job) => (
            <JobLine
              key={job.id}
              job={job}
              note={[job.headBranch, job.backend].filter(Boolean).join(" · ")}
              end={fromNow(job.finishedAt ?? job.queuedAt)}
            />
          ))}
        </ul>
      ) : (
        <Quiet icon={PartyPopper}>Nothing failed in this period.</Quiet>
      )}
    </ListCard>
  );
}

/** The first-run checklist; gone once every step is done. */
function GetStarted({ hasJobs, ready }: { hasJobs: boolean; ready: boolean }) {
  const { data: github } = useGithub();
  const { data: hosts } = useBackends();
  if (!github || !hosts || !ready) return null;
  const steps = [
    {
      done: github.status.connected,
      title: "Connect GitHub",
      help: "tiny-ci registers its own GitHub App, and you pick the repositories it may serve.",
      action: { label: "Connect GitHub", to: "/settings/github" },
    },
    {
      done: hosts.backends.length > 0,
      title: "Add a host",
      help: "An exe.dev account or a Mac: the place job VMs are started.",
      action: { label: "Add a host", to: "/hosts" },
    },
    {
      done: hasJobs,
      title: "Run a job",
      help: "Put runs-on: tiny-ci in a workflow and push. The job appears here the moment GitHub queues it.",
    },
  ];
  if (steps.every((s) => s.done)) return null;
  const next = steps.findIndex((s) => !s.done);
  return (
    <Card>
      <CardHeader>
        <CardTitle>Get started</CardTitle>
      </CardHeader>
      <CardContent>
        <ol className="space-y-3">
          {steps.map((s, i) => (
            <li key={s.title} className="flex gap-3">
              {s.done ? (
                <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-success" />
              ) : (
                <Circle className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
              )}
              <div className="min-w-0 flex-1 space-y-2">
                <p className={cn("text-sm font-medium", s.done && "text-muted-foreground line-through")}>{s.title}</p>
                {i === next ? (
                  <>
                    <Text variant="meta" className="block">
                      {s.help}
                    </Text>
                    {s.action ? (
                      <Button size="sm" render={<Link to={s.action.to} />}>
                        {s.action.label}
                      </Button>
                    ) : null}
                  </>
                ) : null}
              </div>
            </li>
          ))}
        </ol>
      </CardContent>
    </Card>
  );
}
