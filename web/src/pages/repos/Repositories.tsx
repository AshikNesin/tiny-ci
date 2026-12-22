import { useEffect, useState } from "react";
import { BookMarked, Loader2, RotateCcw, Save } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Card } from "@groot/ui/card";
import { EmptyState, ErrorState } from "@groot/ui/empty-state";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { SkeletonTable } from "@groot/ui/loading-skeleton";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@groot/ui/select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@groot/ui/table";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useRepos } from "@/lib/tinyCi";
import { Switch } from "@/components/switch";
import { VisibilityBadge } from "@/components/badges";
import { parseList } from "@/lib/format";
import type { ForkPolicy, RepoInput, RepoRow } from "@/lib/types";

const FORK_POLICIES: Record<ForkPolicy, { label: string; short: string; desc: string }> = {
  sandbox: {
    label: "Sandbox",
    short: "exe.dev only, read-only cache",
    desc: "Fork PRs run on exe.dev only, with a read-only cache and a strict 15-minute limit.",
  },
  refuse: {
    label: "Refuse",
    short: "no VM is created",
    desc: "No VM is created; the job stays queued and the dashboard shows “refused: fork PR”.",
  },
  allow: {
    label: "Allow",
    short: "like any other job",
    desc: "Fork PRs are treated like any other job in this repository.",
  },
};

interface Draft {
  forkPolicy: ForkPolicy;
  allowHost: boolean;
  allowSessions: boolean;
  cacheWriteBranches: string;
  allowedProfiles: string;
  concurrencyLimit: string;
}

const toDraft = (repo: RepoRow): Draft => ({
  forkPolicy: repo.forkPolicy,
  allowHost: repo.allowHost,
  allowSessions: repo.allowSessions,
  cacheWriteBranches: (repo.cacheWriteBranches ?? []).join(", "),
  allowedProfiles: (repo.allowedProfiles ?? []).join(", "),
  concurrencyLimit: repo.concurrencyLimit ? String(repo.concurrencyLimit) : "",
});

/** Only the fields that actually changed — PATCH sends nothing else. */
function diff(repo: RepoRow, draft: Draft): RepoInput {
  const patch: RepoInput = {};
  if (draft.forkPolicy !== repo.forkPolicy) patch.forkPolicy = draft.forkPolicy;
  if (draft.allowHost !== repo.allowHost) patch.allowHost = draft.allowHost;
  if (draft.allowSessions !== repo.allowSessions) patch.allowSessions = draft.allowSessions;
  if (parseList(draft.cacheWriteBranches).join(",") !== (repo.cacheWriteBranches ?? []).join(","))
    patch.cacheWriteBranches = parseList(draft.cacheWriteBranches);
  if (parseList(draft.allowedProfiles).join(",") !== (repo.allowedProfiles ?? []).join(","))
    patch.allowedProfiles = parseList(draft.allowedProfiles);
  const concurrency = draft.concurrencyLimit.trim() ? Number(draft.concurrencyLimit) : 0;
  if (concurrency !== repo.concurrencyLimit) patch.concurrencyLimit = concurrency;
  return patch;
}

export function Repositories() {
  const { data, isLoading, isError, refetch } = useRepos();
  const repos = data?.repos ?? [];

  return (
    <PageLayout
      title="Repositories"
      description="Installed repositories and how much tiny-ci trusts them: fork policy, host access, cache writes, limits."
      maxWidth="7xl"
    >
      <Card className="overflow-hidden p-0">
        {isLoading ? (
          <SkeletonTable columns={8} rows={4} />
        ) : isError ? (
          <ErrorState
            title="Failed to load repositories"
            description="The control plane did not answer. Check it is running, then retry."
            action={
              <Button variant="outline" size="sm" onClick={() => void refetch()}>
                <RotateCcw />
                Retry
              </Button>
            }
          />
        ) : !repos.length ? (
          <EmptyState
            icon={BookMarked}
            title="No repositories yet"
            description="Install the GitHub App from Settings on at least one repository and push a workflow that asks for runs-on: tiny-ci."
          />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Repository</TableHead>
                <TableHead>Fork policy</TableHead>
                <TableHead>On Mac</TableHead>
                <TableHead>Cloud sessions</TableHead>
                <TableHead>Cache write branches</TableHead>
                <TableHead>Allowed profiles</TableHead>
                <TableHead>Concurrency</TableHead>
                <TableHead className="w-20" aria-label="Actions" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {repos.map((repo) => (
                <RepoRow key={repo.id} repo={repo} />
              ))}
            </TableBody>
          </Table>
        )}
      </Card>

      <Text variant="meta" className="block">
        {repos.length} installed. Fork policy defaults to sandbox for public repositories and
        refuse for private ones.
      </Text>
    </PageLayout>
  );
}

function RepoRow({ repo }: { repo: RepoRow }) {
  const [draft, setDraft] = useState<Draft>(() => toDraft(repo));
  // The server row is the source of truth: a refetch resets the draft, and
  // structural sharing keeps the object identity stable between no-op polls.
  useEffect(() => setDraft(toDraft(repo)), [repo]);

  const save = useAction(
    (v: { patch: RepoInput }) => tinyCi.updateRepo(repo.id, v.patch),
    {
      confirm: (v) =>
        // SEC-1: an explicit warning before a public repo may run on the Mac.
        v.patch.allowHost === true && repo.visibility === "public"
          ? {
              title: "Allow this public repo on your Mac?",
              description:
                "Public repositories default to exe.dev only. Turning this on means code from anyone who opens a pull request runs in a VM on your home network — VM-isolated and LAN-blocked, but on your hardware. GitHub’s “require approval for outside collaborators” stays your first line of defence.",
              confirmLabel: "Allow on Mac",
              destructive: true,
            }
          : null,
      success: `Saved ${repo.fullName}`,
      errorTitle: "Could not save the repository",
      fallback: "Unable to save the repository settings",
      invalidate: [keys.repos],
    },
  );

  const patch = diff(repo, draft);
  const dirty = Object.keys(patch).length > 0;

  return (
    <TableRow>
      <TableCell>
        <div className="flex flex-col gap-1">
          <div className="flex items-center gap-2">
            <span className="font-mono text-sm">{repo.fullName}</span>
            <VisibilityBadge visibility={repo.visibility} />
          </div>
          <Text variant="meta">default branch {repo.defaultBranch || "—"}</Text>
        </div>
      </TableCell>
      <TableCell>
        <Select
          value={draft.forkPolicy}
          onValueChange={(value) => setDraft((d) => ({ ...d, forkPolicy: value as ForkPolicy }))}
        >
          <SelectTrigger
            className="w-32"
            aria-label={`Fork policy for ${repo.fullName}`}
            title={FORK_POLICIES[draft.forkPolicy].desc}
          >
            {/* The trigger shows the short label; the list explains each. */}
            <SelectValue>{FORK_POLICIES[draft.forkPolicy].label}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            {(Object.keys(FORK_POLICIES) as ForkPolicy[]).map((policy) => (
              <SelectItem key={policy} value={policy}>
                {FORK_POLICIES[policy].label} — {FORK_POLICIES[policy].short}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </TableCell>
      <TableCell>
        <div className="flex items-center gap-2">
          <Switch
            id={`allow-host-${repo.id}`}
            checked={draft.allowHost}
            onCheckedChange={(allowHost) => setDraft((d) => ({ ...d, allowHost }))}
            aria-label={`Allow ${repo.fullName} on the Mac mini`}
          />
          <Label htmlFor={`allow-host-${repo.id}`} className="text-xs text-muted-foreground">
            {draft.allowHost ? "allowed" : "not on Mac"}
          </Label>
        </div>
        {repo.forkSeenAt && draft.forkPolicy !== "allow" ? (
          <Text
            variant="meta"
            tone="warning"
            className="mt-1 block"
            title="A fork PR's author chooses its runs-on labels, so any Mac runner started for this repo could pick up a fork PR job. Its jobs run on exe.dev; set the fork policy to Allow to use the Mac again."
          >
            runs fork PRs: kept off the Mac
          </Text>
        ) : repo.hostRouteWarning && draft.allowHost ? (
          <Text
            variant="meta"
            tone="warning"
            className="mt-1 block max-w-64 whitespace-normal"
            title={`The first routing rule that matches a job decides where it runs; this switch only makes the Mac eligible.`}
          >
            {repo.hostRouteWarning}
          </Text>
        ) : null}
      </TableCell>
      <TableCell>
        <div
          className="flex items-center gap-2"
          title="Lets a coding agent's cloud session run its own pull request's jobs. A pass there comes from a machine the agent controls, so keep a merge queue (or another required check on your own hosts) as the gate."
        >
          <Switch
            id={`allow-sessions-${repo.id}`}
            checked={draft.allowSessions}
            onCheckedChange={(allowSessions) => setDraft((d) => ({ ...d, allowSessions }))}
            aria-label={`Allow cloud sessions for ${repo.fullName}`}
          />
          <Label htmlFor={`allow-sessions-${repo.id}`} className="text-xs text-muted-foreground">
            {draft.allowSessions ? "allowed" : "off"}
          </Label>
        </div>
      </TableCell>
      <TableCell>
        <Input
          aria-label={`Cache write branches for ${repo.fullName}`}
          placeholder={repo.defaultBranch || "default branch"}
          value={draft.cacheWriteBranches}
          onChange={(e) => setDraft((d) => ({ ...d, cacheWriteBranches: e.target.value }))}
          className="w-36 font-mono"
          autoComplete="off"
          spellCheck={false}
          title="Only jobs on these branches (and not from forks) may write the repo cache. Comma-separated names or globs such as release/*. Empty = the default branch only."
        />
      </TableCell>
      <TableCell>
        <Input
          aria-label={`Allowed profiles for ${repo.fullName}`}
          placeholder="any"
          value={draft.allowedProfiles}
          onChange={(e) => setDraft((d) => ({ ...d, allowedProfiles: e.target.value }))}
          className="w-28 font-mono"
          autoComplete="off"
          spellCheck={false}
          title="Restrict which tiny-ci-<profile> labels this repo may use. Empty = any."
        />
      </TableCell>
      <TableCell>
        <Input
          type="number"
          min={0}
          aria-label={`Concurrency limit for ${repo.fullName}`}
          placeholder="unlimited"
          value={draft.concurrencyLimit}
          onChange={(e) => setDraft((d) => ({ ...d, concurrencyLimit: e.target.value }))}
          className="w-28 tabular-nums"
          title="At most this many VMs for this repository at once. 0 = unlimited."
        />
      </TableCell>
      <TableCell>
        <div className="flex justify-end">
          {dirty ? (
            <Button
              size="sm"
              disabled={save.isPending}
              onClick={() => void save.run({ patch })}
              aria-label={`Save ${repo.fullName}`}
            >
              {save.isPending ? <Loader2 className="animate-spin" /> : <Save />}
              Save
            </Button>
          ) : (
            <Text variant="meta">saved</Text>
          )}
        </div>
      </TableCell>
    </TableRow>
  );
}
