import { useState, type ReactNode } from "react";
import { BookMarked, Loader2, TriangleAlert } from "lucide-react";
import { Button } from "@groot/ui/button";
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@groot/ui/dialog";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@groot/ui/select";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { VisibilityBadge } from "@/components/badges";
import { Switch } from "@/components/switch";
import { TableCard } from "@/components/TableCard";
import { parseList } from "@/lib/format";
import { keys, tinyCi, useRepos } from "@/lib/tinyCi";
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
  allowSshgift: boolean;
  allowSessions: boolean;
  cacheWriteBranches: string;
  allowedProfiles: string;
  concurrencyLimit: string;
}

const toDraft = (repo: RepoRow): Draft => ({
  forkPolicy: repo.forkPolicy,
  allowHost: repo.allowHost,
  allowSshgift: repo.allowSshgift,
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
  if (draft.allowSshgift !== repo.allowSshgift) patch.allowSshgift = draft.allowSshgift;
  if (draft.allowSessions !== repo.allowSessions) patch.allowSessions = draft.allowSessions;
  if (parseList(draft.cacheWriteBranches).join(",") !== (repo.cacheWriteBranches ?? []).join(","))
    patch.cacheWriteBranches = parseList(draft.cacheWriteBranches);
  if (parseList(draft.allowedProfiles).join(",") !== (repo.allowedProfiles ?? []).join(","))
    patch.allowedProfiles = parseList(draft.allowedProfiles);
  const concurrency = draft.concurrencyLimit.trim() ? Number(draft.concurrencyLimit) : 0;
  if (concurrency !== repo.concurrencyLimit) patch.concurrencyLimit = concurrency;
  return patch;
}

/**
 * The server's rule (hostAllowed in srv/router.go): private repositories may
 * use the Mac, public ones only with their switch on.
 */
const mayUseMac = (repo: Pick<RepoRow, "visibility" | "allowHost">): boolean =>
  repo.visibility !== "public" || repo.allowHost;

/** What keeps a repository off the Mac although it may use it; '' when nothing does. */
const macWarning = (repo: RepoRow): string =>
  repo.forkSeenAt && repo.forkPolicy !== "allow"
    ? "It runs fork pull requests, so its jobs are kept off the Mac. Set the fork policy to Allow to use the Mac again."
    : repo.allowHost
      ? repo.hostRouteWarning
      : "";

export function Repositories() {
  const list = useRepos();
  const [editing, setEditing] = useState<number | null>(null);
  const repos = list.data?.repos;
  const repo = repos?.find((r) => r.id === editing);

  return (
    <PageLayout
      title="Repositories"
      description="What each repository may do: where it runs, how forks are treated, and its limits. Click one to change it."
      maxWidth="6xl"
    >
      <TableCard
        rows={repos}
        rowKey={(r) => String(r.id)}
        isLoading={list.isLoading}
        error={list.error}
        onRetry={() => void list.refetch()}
        onRowClick={(r) => setEditing(r.id)}
        empty={{
          icon: BookMarked,
          title: "No repositories yet",
          description:
            "Install the GitHub App from Settings on at least one repository and push a workflow that asks for runs-on: tiny-ci.",
        }}
        columns={[
          {
            header: "Repository",
            className: "max-w-80",
            cell: (r) => (
              <>
                <span className="flex items-center gap-2">
                  <span className="truncate font-medium">{r.fullName}</span>
                  <VisibilityBadge visibility={r.visibility} />
                </span>
                <Text variant="meta" className="block truncate">
                  default branch {r.defaultBranch || "—"}
                </Text>
              </>
            ),
          },
          {
            header: "May run on",
            cell: (r) => {
              const warning = macWarning(r);
              return (
                <span className="flex flex-wrap items-center gap-1.5">
                  <Place>exe.dev</Place>
                  {mayUseMac(r) ? (
                    <Place title={warning || undefined}>
                      {warning ? <TriangleAlert className="size-3 text-warning" aria-label="Warning" /> : null}
                      Mac
                    </Place>
                  ) : null}
                  {r.allowSshgift && r.visibility === "public" ? (
                    <Place title="Public, secret-free jobs with ≤10m ceiling only">ssh.gift</Place>
                  ) : null}
                  {r.allowSessions ? <Place>Cloud sessions</Place> : null}
                </span>
              );
            },
          },
          {
            header: "Fork pull requests",
            cell: (r) => (
              <>
                <span className="block">{FORK_POLICIES[r.forkPolicy].label}</span>
                <Text variant="meta" className="block whitespace-nowrap">
                  {FORK_POLICIES[r.forkPolicy].short}
                </Text>
              </>
            ),
          },
          {
            header: "Limits",
            cell: (r) => (
              <Text tone="muted" className="whitespace-nowrap">
                {[
                  r.concurrencyLimit ? `${r.concurrencyLimit} at once` : "",
                  r.allowedProfiles?.length ? r.allowedProfiles.join(", ") : "",
                ]
                  .filter(Boolean)
                  .join(" · ") || "None"}
              </Text>
            ),
          },
          {
            header: <span className="sr-only">Actions</span>,
            className: "w-16 text-right",
            cell: (r) => (
              <Button variant="ghost" size="sm" aria-label={`Edit ${r.fullName}`} onClick={() => setEditing(r.id)}>
                Edit
              </Button>
            ),
          },
        ]}
      />
      {repo ? <RepoDialog key={repo.id} repo={repo} onClose={() => setEditing(null)} /> : null}
    </PageLayout>
  );
}

function Place({ children, title }: { children: ReactNode; title?: string }) {
  return (
    <span
      title={title}
      className="inline-flex h-6 items-center gap-1 rounded-md border bg-background px-2 text-xs whitespace-nowrap"
    >
      {children}
    </span>
  );
}

/** A switch with its name and what turning it on means. */
function Toggle({
  id,
  label,
  help,
  warning,
  checked,
  disabled,
  onChange,
}: {
  id: string;
  label: string;
  help: string;
  warning?: string;
  checked: boolean;
  disabled?: boolean;
  onChange: (on: boolean) => void;
}) {
  return (
    <div className="flex items-start gap-4 px-3.5 py-3">
      <div className="min-w-0 flex-1 space-y-1">
        <Label htmlFor={id}>{label}</Label>
        <Text variant="meta" className="block">
          {help}
        </Text>
        {warning ? (
          <Text variant="meta" tone="warning" className="block">
            {warning}
          </Text>
        ) : null}
      </div>
      <Switch id={id} checked={checked} disabled={disabled} onCheckedChange={onChange} />
    </div>
  );
}

function RepoDialog({ repo, onClose }: { repo: RepoRow; onClose: () => void }) {
  // The draft starts from the saved row and is not reset by a background refresh.
  const [draft, setDraft] = useState<Draft>(() => toDraft(repo));
  const set = (patch: Partial<Draft>) => setDraft((d) => ({ ...d, ...patch }));

  const save = useAction((v: { patch: RepoInput }) => tinyCi.updateRepo(repo.id, v.patch), {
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
        : v.patch.allowSshgift === true
          ? {
              title: "Allow this public repo on ssh.gift?",
              description:
                "ssh.gift is a public third-party SSH VM host with no SLA. Only enable this for public repositories whose ≤10m workflows carry NO repository secrets, deploy keys, or write tokens. Private repos, releases, deployments, and pull_request_target are always blocked automatically.",
              confirmLabel: "Allow on ssh.gift",
              destructive: true,
            }
          : null,
    success: `Saved ${repo.fullName}`,
    errorTitle: "Could not save the repository",
    fallback: "Unable to save the repository settings",
    invalidate: [keys.repos],
    onSuccess: onClose,
  });
  const patch = diff(repo, draft);
  const dirty = Object.keys(patch).length > 0;

  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle className="truncate pr-8 leading-normal">{repo.fullName}</DialogTitle>
          <DialogDescription>
            {repo.visibility === "public" ? "Public" : "Private"} repository, default branch {repo.defaultBranch || "—"}
          </DialogDescription>
        </DialogHeader>
        <form
          className="contents"
          onSubmit={(e) => {
            e.preventDefault();
            if (dirty) void save.run({ patch });
          }}
        >
          <DialogBody className="space-y-5">
            <div className="divide-y rounded-xl border">
              <Toggle
                id="repo-allow-host"
                label={repo.visibility === "public" ? "Run on the Mac" : "Stay on the Mac if made public"}
                help={
                  repo.visibility === "public"
                    ? "Lets a routing rule send its jobs to your Mac. The rules still decide."
                    : "Private repositories may already use your Mac when a routing rule says so. A public one may not, unless this is on."
                }
                warning={mayUseMac({ ...repo, allowHost: draft.allowHost }) ? macWarning({ ...repo, forkPolicy: draft.forkPolicy, allowHost: draft.allowHost }) : ""}
                checked={draft.allowHost}
                onChange={(allowHost) => set({ allowHost })}
              />
              <Toggle
                id="repo-allow-sshgift"
                label="Run short jobs on ssh.gift"
                help={
                  repo.visibility === "public"
                    ? "Lets routing rules send ≤10m amd64 jobs to free 8×16 ssh.gift VMs. Only enable when ≤10m workflows carry zero repository secrets or write tokens."
                    : "Blocked for private repositories: private code and credentials never leave your own hosts."
                }
                warning={
                  draft.allowSshgift && repo.visibility === "public"
                    ? "Public third-party host: keep secret-bearing or release workflows on >10m profiles or your own hosts."
                    : ""
                }
                checked={repo.visibility === "public" && draft.allowSshgift}
                disabled={repo.visibility !== "public"}
                onChange={(allowSshgift) => set({ allowSshgift })}
              />
              <Toggle
                id="repo-allow-sessions"
                label="Run in cloud sessions"
                help="A coding agent's cloud session may run its own pull request's jobs. The agent controls that machine, so keep a merge queue or another required check on your own hosts."
                warning={
                  draft.allowSessions && repo.visibility === "public"
                    ? "Public repository: leave this off until the checklist in docs/cloud-sessions.md is done."
                    : ""
                }
                checked={draft.allowSessions}
                onChange={(allowSessions) => set({ allowSessions })}
              />
            </div>

            <div className="space-y-2">
              <Label htmlFor="repo-fork-policy">Fork pull requests</Label>
              <Select value={draft.forkPolicy} onValueChange={(v) => set({ forkPolicy: v as ForkPolicy })}>
                <SelectTrigger id="repo-fork-policy" className="w-full">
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
              <Text variant="meta" className="block">
                {FORK_POLICIES[draft.forkPolicy].desc}
              </Text>
            </div>

            <div className="grid gap-5 sm:grid-cols-2">
              <TextField
                id="repo-concurrency"
                label="Jobs at once"
                help="Empty means no limit."
                type="number"
                placeholder="No limit"
                value={draft.concurrencyLimit}
                onChange={(concurrencyLimit) => set({ concurrencyLimit })}
              />
              <TextField
                id="repo-profiles"
                label="Allowed profiles"
                help="Comma-separated. Empty means any."
                placeholder="Any"
                value={draft.allowedProfiles}
                onChange={(allowedProfiles) => set({ allowedProfiles })}
              />
            </div>
            <TextField
              id="repo-cache-branches"
              label="Branches that may write the cache"
              help="Comma-separated names or patterns such as release/*. Empty means the default branch only. Forks never write."
              placeholder={repo.defaultBranch || "default branch"}
              value={draft.cacheWriteBranches}
              onChange={(cacheWriteBranches) => set({ cacheWriteBranches })}
            />
          </DialogBody>
          <Button type="submit" size="lg" className="w-full shrink-0" disabled={!dirty || save.isPending}>
            {save.isPending ? <Loader2 className="animate-spin" /> : null}
            {dirty ? "Save changes" : "No changes"}
          </Button>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function TextField({
  id,
  label,
  help,
  type = "text",
  placeholder,
  value,
  onChange,
}: {
  id: string;
  label: string;
  help: string;
  type?: "text" | "number";
  placeholder: string;
  value: string;
  onChange: (value: string) => void;
}) {
  return (
    <div className="space-y-2">
      <Label htmlFor={id}>{label}</Label>
      <Input
        id={id}
        type={type}
        min={type === "number" ? 0 : undefined}
        placeholder={placeholder}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        className={type === "number" ? "tabular-nums" : "font-mono"}
        autoComplete="off"
        spellCheck={false}
      />
      <Text variant="meta" className="block">
        {help}
      </Text>
    </div>
  );
}
