import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { ListChecks, Search, SearchX, X } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Kbd } from "@/components/Kbd";
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput } from "@groot/ui/input-group";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { Choice } from "@/components/Choice";
import { Elapsed, StatusLabel } from "@/components/job-status";
import { Segmented } from "@/components/Segmented";
import { Summary } from "@/components/Summary";
import { TableCard } from "@/components/TableCard";
import { formatDateTime, formatDuration, fromNow } from "@/lib/format";
import { inTab, isLive, matchesQuery, summarize, type Tab } from "@/lib/jobs";
import { JOBS_LIMIT, useJobs } from "@/lib/tinyCi";
import type { Job } from "@/lib/types";
import { JobSheet } from "./JobSheet";

const TABS: { value: Tab; label: string }[] = [
  { value: "all", label: "All" },
  { value: "live", label: "Live" },
  { value: "failed", label: "Failed" },
  { value: "passed", label: "Passed" },
];
const time = (ms: number | null) => (ms === null ? "—" : formatDuration(ms));

export function Jobs() {
  const list = useJobs();
  // The search, the tab and the open job live in the address: links share them.
  const [params, setParams] = useSearchParams();
  const setParam = useCallback(
    (name: string, value: string) =>
      setParams(
        (p) => {
          if (value) p.set(name, value);
          else p.delete(name);
          return p;
        },
        { replace: true },
      ),
    [setParams],
  );
  const q = params.get("q") ?? "";
  const repo = params.get("repo") ?? "";
  const tab = TABS.find((t) => t.value === params.get("status"))?.value ?? "all";
  const raw = params.get("job");
  const openId = raw && /^\d+$/.test(raw) ? Number(raw) : null;

  const jobs = useMemo(() => list.data?.jobs ?? [], [list.data]);
  const repos = useMemo(() => [...new Set([...jobs.map((j) => j.repo), ...(repo ? [repo] : [])])].sort(), [jobs, repo]);
  const found = useMemo(() => jobs.filter((j) => (!repo || j.repo === repo) && matchesQuery(j, q)), [jobs, q, repo]);
  const rows = useMemo(() => found.filter((j) => inTab(j, tab)), [found, tab]);
  const s = useMemo(() => summarize(rows), [rows]);

  const step = useCallback(
    (delta: -1 | 1) => {
      const at = rows.findIndex((j) => j.id === openId);
      // The open job may have left the list (a filter, a new state): start from the top.
      const next = rows[at < 0 ? 0 : at + delta];
      if (next) setParam("job", String(next.id));
    },
    [rows, openId, setParam],
  );
  /** Drops the search and filters; an open job stays open. */
  const clear = () =>
    setParams(
      (p) => {
        for (const name of ["q", "repo", "status"]) p.delete(name);
        return p;
      },
      { replace: true },
    );
  const filtered = q !== "" || repo !== "" || tab !== "all";

  return (
    <PageLayout
      title="Jobs"
      description="Every job GitHub sent, newest first. Click one to see where its time went."
      maxWidth="full"
    >
      <div className="space-y-3">
        <div className="flex flex-wrap items-center gap-2">
          <SearchBox value={q} onChange={(v) => setParam("q", v)} />
          <Choice
            label="Repository"
            className="w-full sm:w-52"
            value={repo || "all"}
            onChange={(v) => setParam("repo", v === "all" ? "" : v)}
            options={[["all", "All repositories"], ...repos.map((r): [string, string] => [r, r])]}
          />
          <Segmented
            label="Status"
            value={tab}
            onChange={(v) => setParam("status", v === "all" ? "" : v)}
            options={TABS.map((t) => ({ ...t, count: found.filter((j) => inTab(j, t.value)).length }))}
          />
        </div>
        <Summary
          loading={list.isLoading}
          figures={[
            {
              label: "Jobs",
              value: s.total.toLocaleString(),
              note: filtered ? `of ${jobs.length} loaded` : jobs.length >= JOBS_LIMIT ? `newest ${JOBS_LIMIT}` : `${s.live} in progress`,
            },
            {
              label: "Failed",
              value: s.failed.toLocaleString(),
              alert: s.failed > 0,
              note: s.passRate === null ? "none finished" : `${s.passRate.toFixed(0)}% passed`,
            },
            { label: "Wait to start", value: time(s.waitP50), note: `median · p95 ${time(s.waitP95)}` },
            { label: "Run time", value: time(s.runP50), note: `median · p95 ${time(s.runP95)}` },
          ]}
        />
        <TableCard
          rows={list.data ? rows : undefined}
          rowKey={(j) => String(j.id)}
          isLoading={list.isLoading}
          error={list.error}
          onRetry={() => void list.refetch()}
          onRowClick={(j) => setParam("job", j.id === openId ? "" : String(j.id))}
          rowLabel={(j) => `Open ${j.jobName} in ${j.repo}`}
          rowClassName={(j) =>
            j.id === openId ? "bg-muted shadow-[inset_3px_0_0_var(--primary)] hover:bg-muted" : undefined
          }
          empty={
            filtered
              ? {
                  icon: SearchX,
                  title: "No jobs match",
                  description: "None of the recent jobs fit this search.",
                  action: (
                    <Button variant="outline" size="sm" onClick={clear}>
                      Clear search
                    </Button>
                  ),
                }
              : {
                  icon: ListChecks,
                  title: "No jobs yet",
                  description:
                    "Put runs-on: tiny-ci in a workflow of an installed repository, and it will show up here the moment GitHub queues it.",
                }
          }
          columns={COLUMNS}
        />
      </div>
      <JobSheet jobId={openId} onClose={() => setParam("job", "")} onStep={step} />
    </PageLayout>
  );
}

const COLUMNS: { header: string; className?: string; cell: (j: Job) => React.ReactNode }[] = [
  { header: "Status", className: "w-32", cell: (j) => <StatusLabel job={j} /> },
  {
    header: "Job",
    className: "max-w-72",
    cell: (j) => (
      <>
        <span className="block truncate font-medium">{j.jobName}</span>
        <Text variant="meta" className="block truncate">
          {j.repo}
        </Text>
      </>
    ),
  },
  {
    header: "Branch",
    className: "max-w-56",
    cell: (j) =>
      j.headBranch ? (
        <>
          <Text variant="code" className="block truncate" title={j.headBranch}>
            {j.headBranch}
          </Text>
          <Text variant="meta" className="block truncate">
            {j.forkFullName ? `fork ${j.forkFullName}` : j.event.replaceAll("_", " ")}
          </Text>
        </>
      ) : (
        <Text variant="meta">—</Text>
      ),
  },
  {
    header: "Host",
    className: "max-w-64",
    cell: (j) => (
      <>
        <span className="block truncate">{j.backend ?? <Text variant="meta">—</Text>}</span>
        {j.runnerLabel ? (
          <Text variant="code" tone="muted" className="block truncate" title={j.runnerLabel}>
            {j.runnerLabel}
          </Text>
        ) : null}
        {/* Why it waits: "Mac mini full, overflow in 40s". Finished jobs keep theirs for the side panel. */}
        <Text variant="meta" className="block truncate" title={isLive(j) ? j.note : undefined}>
          {(isLive(j) && j.note) || j.profile || "default"}
        </Text>
      </>
    ),
  },
  {
    header: "Wait",
    className: "w-20 text-right tabular-nums",
    cell: (j) => <Elapsed from={j.queuedAt} to={j.startedAt ?? j.finishedAt} live={isLive(j)} />,
  },
  {
    header: "Run",
    className: "w-24 text-right tabular-nums",
    cell: (j) => (j.startedAt ? <Elapsed from={j.startedAt} to={j.finishedAt} live={isLive(j)} /> : "—"),
  },
  {
    header: "Queued",
    className: "w-36 text-right",
    cell: (j) => (
      <Text variant="meta" title={formatDateTime(j.queuedAt)}>
        {fromNow(j.queuedAt)}
      </Text>
    ),
  },
];

/** The search field: applied after a short pause, focused by "/". */
function SearchBox({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const [draft, setDraft] = useState(value);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => setDraft((d) => (d.trim() === value ? d : value)), [value]);
  useEffect(() => {
    if (draft.trim() === value) return;
    const t = window.setTimeout(() => onChange(draft.trim()), 200);
    return () => window.clearTimeout(t);
  }, [draft, value, onChange]);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "/" || e.metaKey || e.ctrlKey || e.altKey) return;
      if (e.target instanceof Element && e.target.closest("input, textarea, [contenteditable]")) return;
      e.preventDefault();
      input.current?.focus();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);
  return (
    <InputGroup className="w-full min-w-0 sm:w-auto sm:min-w-72 sm:flex-1">
      <InputGroupAddon>
        <Search className="size-4" />
      </InputGroupAddon>
      <InputGroupInput
        ref={input}
        value={draft}
        onChange={(e) => setDraft(e.target.value)}
        aria-label="Search jobs"
        placeholder="Search, or branch:main  host:mac  -job:lint"
        autoComplete="off"
        spellCheck={false}
      />
      <InputGroupAddon align="inline-end">
        {draft ? (
          <InputGroupButton
            size="icon-xs"
            aria-label="Clear search"
            onClick={() => {
              setDraft("");
              onChange("");
            }}
          >
            <X />
          </InputGroupButton>
        ) : (
          <Kbd>/</Kbd>
        )}
      </InputGroupAddon>
    </InputGroup>
  );
}
