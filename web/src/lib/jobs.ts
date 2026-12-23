import type { Job } from "@/lib/types";

/**
 * How a job stands, in the words a person uses. The scheduler's own states
 * end in "cleaned" (its VM is gone), which says nothing about the result.
 */
export type Outcome =
  | "waiting"
  | "starting"
  | "running"
  | "passed"
  | "failed"
  | "cancelled"
  | "skipped"
  | "refused"
  | "ended";

export const OUTCOME_LABEL: Record<Outcome, string> = {
  waiting: "Waiting",
  starting: "Starting",
  running: "Running",
  passed: "Passed",
  failed: "Failed",
  cancelled: "Cancelled",
  skipped: "Skipped",
  refused: "Refused",
  ended: "Ended",
};

export function outcome(job: Pick<Job, "state" | "conclusion">): Outcome {
  switch (job.state) {
    case "queued":
    case "waiting":
      return "waiting";
    case "routed":
    case "provisioning":
    case "runner_online":
      return "starting";
    case "running":
      return "running";
    case "refused":
      return "refused";
    case "failed":
      return "failed";
  }
  switch (job.conclusion) {
    case "success":
    case "neutral": // GitHub counts it as a pass, and so does the server (sessions.go)
      return "passed";
    case "cancelled":
      return "cancelled";
    case "skipped":
      return "skipped";
    case "":
      return "ended"; // the runner is gone, GitHub's result has not arrived
  }
  return "failed";
}

export const isLive = (job: Pick<Job, "state" | "conclusion">): boolean =>
  ["waiting", "starting", "running"].includes(outcome(job));

/** The label a workflow writes to get this profile. */
export const runsOn = (profile: string): string =>
  !profile || profile === "default" ? "tiny-ci" : `tiny-ci-${profile}`;

/** The rows a status tab shows. */
export type Tab = "all" | "live" | "failed" | "passed";
export const inTab = (job: Job, tab: Tab): boolean =>
  tab === "all" || (tab === "live" ? isLive(job) : outcome(job) === tab);

const FIELDS: Record<string, (job: Job) => string> = {
  repo: (j) => j.repo,
  job: (j) => j.jobName,
  branch: (j) => j.headBranch,
  host: (j) => j.backend ?? "",
  profile: (j) => j.profile || "default",
  event: (j) => j.event,
  status: (j) => OUTCOME_LABEL[outcome(j)],
};

/**
 * Whether a job fits a search: every word must match. A plain word matches
 * any field, `branch:main` one field, and a leading `-` leaves matches out.
 */
export function matchesQuery(job: Job, query: string): boolean {
  return query
    .toLowerCase()
    .split(/\s+/)
    .filter(Boolean)
    .every((word) => {
      const negated = word.length > 1 && word.startsWith("-");
      const term = negated ? word.slice(1) : word;
      const colon = term.indexOf(":");
      const field = colon > 0 ? FIELDS[term.slice(0, colon)] : undefined;
      const hit = field
        ? field(job).toLowerCase().includes(term.slice(colon + 1))
        : Object.values(FIELDS).some((get) => get(job).toLowerCase().includes(term));
      return hit !== negated;
    });
}

const span = (from: string | null, to: string | null): number | null =>
  from && to ? Math.max(0, Date.parse(to) - Date.parse(from)) : null;

/** The value at a percentile of an unsorted list; null when it is empty. */
export function percentile(values: number[], p: number): number | null {
  if (!values.length) return null;
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.min(sorted.length - 1, Math.floor((p / 100) * sorted.length))];
}

/** The figures over a set of jobs. */
export function summarize(jobs: Job[]) {
  const of = (o: Outcome) => jobs.filter((j) => outcome(j) === o).length;
  const passed = of("passed");
  const failed = of("failed");
  const waits = jobs.map((j) => span(j.queuedAt, j.startedAt)).filter((v) => v !== null);
  const runs = jobs.map((j) => span(j.startedAt, j.finishedAt)).filter((v) => v !== null);
  return {
    total: jobs.length,
    live: jobs.filter(isLive).length,
    passed,
    failed,
    /** Of the jobs that passed or failed; null when none did. */
    passRate: passed + failed ? (100 * passed) / (passed + failed) : null,
    waitP50: percentile(waits, 50),
    waitP95: percentile(waits, 95),
    runP50: percentile(runs, 50),
    runP95: percentile(runs, 95),
  };
}
