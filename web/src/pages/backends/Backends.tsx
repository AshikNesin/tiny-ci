import { useState } from "react";
import { KeyRound, Loader2, RotateCcw, Server, Trash2, Unplug } from "lucide-react";
import { Alert, AlertDescription } from "@groot/ui/alert";
import { Button } from "@groot/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@groot/ui/card";
import { EmptyState, ErrorState } from "@groot/ui/empty-state";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { SkeletonCard } from "@groot/ui/loading-skeleton";
import { StatusBadge } from "@groot/ui/status-badge";
import { DataField, DataFields } from "@groot/ui/display";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { Section } from "@groot/shell/components/layout/Section";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useBackends } from "@/lib/tinyCi";
import { Switch } from "@/components/switch";
import { ProgressBar } from "@/components/progress";
import { ArchBadge, BackendKindBadge } from "@/components/badges";
import { formatCents, fromNow } from "@/lib/format";
import type { AgentInfo, Backend } from "@/lib/types";
import { AddBackendDialog, JoinCommand } from "./AddBackendDialog";
import { CloudSessions } from "./CloudSessions";

const HEALTH_BADGE = {
  ok: { status: "success", label: "healthy" },
  degraded: { status: "warning", label: "degraded" },
  offline: { status: "failed", label: "offline" },
} as const;

const VM_TOOL_BADGE = {
  ok: { status: "success", label: "VM tool ok" },
  missing: { status: "warning", label: "VM tool missing" },
  broken: { status: "failed", label: "VM tool broken" },
  unknown: { status: "pending", label: "VM tool unknown" },
} as const;

export function Backends() {
  const { data, isLoading, isError, refetch } = useBackends();
  const backends = data?.backends ?? [];

  return (
    <PageLayout
      title="Hosts"
      description="Where job VMs are booted: exe.dev sandboxes and Mac minis running the agent."
      actions={<AddBackendDialog />}
      maxWidth="6xl"
    >
      {isLoading ? (
        <>
          <SkeletonCard />
          <SkeletonCard />
        </>
      ) : isError ? (
        <Card className="p-0">
          <ErrorState
            title="Failed to load hosts"
            description="The control plane did not answer. Check it is running, then retry."
            action={
              <Button variant="outline" size="sm" onClick={() => void refetch()}>
                <RotateCcw />
                Retry
              </Button>
            }
          />
        </Card>
      ) : !backends.length ? (
        <Card className="p-0">
          <EmptyState
            icon={Server}
            title="No hosts yet"
            description="Add an exe.dev account or connect a Mac with tiny-ci agent, then route jobs to it."
            action={<AddBackendDialog />}
          />
        </Card>
      ) : (
        backends.map((backend) => <BackendCard key={backend.id} backend={backend} />)
      )}
      <CloudSessions />
    </PageLayout>
  );
}

function BackendCard({ backend }: { backend: Backend }) {
  const [token, setToken] = useState("");
  const [joinCode, setJoinCode] = useState<string | null>(null);
  const [slots, setSlots] = useState(String(backend.slots));
  const slotsValue = Number(slots);
  const slotsValid = Number.isInteger(slotsValue) && slotsValue >= 1 && slotsValue <= 64;
  // An online agent reports its own limit (agent.json); the lower one wins.
  const agentLimit = Math.max(0, ...backend.agents.filter((a) => a.online).map((a) => a.slots));

  const patch = useAction((v: { enabled?: boolean; token?: string; slots?: number }) => tinyCi.updateBackend(backend.id, v), {
    success: (_, v) =>
      v.token
        ? "Token saved"
        : v.slots !== undefined
          ? `Slots set to ${v.slots}`
          : v.enabled
            ? "Host enabled"
            : "Host disabled",
    errorTitle: "Could not update the host",
    fallback: "Unable to update the host",
    invalidate: [keys.backends, keys.router],
  });
  const del = useAction(() => tinyCi.deleteBackend(backend.id), {
    confirm: {
      title: `Delete ${backend.name}?`,
      description:
        "Jobs waiting for this host overflow to the next one in their rule. Cached data it stores stays until cleared. This cannot be undone.",
      confirmLabel: "Delete host",
      destructive: true,
    },
    success: `Deleted ${backend.name}`,
    errorTitle: "Could not delete the host",
    fallback: "Unable to delete the host",
    invalidate: [keys.backends, keys.router],
  });
  const newCode = useAction(() => tinyCi.newJoinCode(backend.id), {
    success: "New join code ready",
    errorTitle: "Could not create a join code",
    fallback: "Unable to create a join code",
    onSuccess: (res) => setJoinCode(res.code),
  });

  const health = HEALTH_BADGE[backend.health.state] ?? HEALTH_BADGE.offline;
  const spendPct = backend.spendCapCents
    ? (backend.spendCents / backend.spendCapCents) * 100
    : null;

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2">
          {backend.name}
          <BackendKindBadge kind={backend.kind} />
          <ArchBadge arch={backend.arch} />
          {!backend.enabled ? (
            <StatusBadge status="pending" label="disabled" />
          ) : (
            <StatusBadge status={health.status} label={health.label} />
          )}
        </CardTitle>
        <CardDescription>
          {backend.health.note || (backend.kind === "exedev" ? "exe.dev connection" : "Mac mini agent")}
          {" · "}
          {backend.inUse}/{backend.slots} VMs
        </CardDescription>
        <CardAction>
          <div className="flex items-center gap-2">
            <Label
              htmlFor={`backend-enabled-${backend.id}`}
              className="text-xs text-muted-foreground"
            >
              Enabled
            </Label>
            <Switch
              id={`backend-enabled-${backend.id}`}
              checked={backend.enabled}
              disabled={patch.isPending}
              onCheckedChange={(enabled) => void patch.run({ enabled })}
            />
          </div>
        </CardAction>
      </CardHeader>
      <CardContent className="space-y-4">
        <form
          className="space-y-2"
          onSubmit={(e) => {
            e.preventDefault();
            if (!slotsValid || slotsValue === backend.slots) return;
            void patch.run({ slots: slotsValue });
          }}
        >
          <Label htmlFor={`backend-slots-${backend.id}`}>Slots</Label>
          <div className="flex gap-2">
            <Input
              id={`backend-slots-${backend.id}`}
              type="number"
              inputMode="numeric"
              min={1}
              max={64}
              className="w-24 tabular-nums"
              value={slots}
              onChange={(e) => setSlots(e.target.value)}
            />
            <Button
              type="submit"
              variant="outline"
              disabled={!slotsValid || slotsValue === backend.slots || patch.isPending}
            >
              {patch.isPending ? <Loader2 className="animate-spin" /> : null}
              Save
            </Button>
          </div>
          <Text variant="meta" className="block">
            {backend.kind === "exedev"
              ? "How many exe.dev VMs may run at once."
              : agentLimit > 0 && agentLimit < backend.slots
                ? `The Mac's agent allows only ${agentLimit}, so ${agentLimit} are used. Raise "slots" in ~/.config/tiny-ci/agent.json on the Mac and restart the agent.`
                : "How many job VMs may run at once on this Mac. The agent's own limit (slots in ~/.config/tiny-ci/agent.json) can lower it."}
          </Text>
        </form>
        {backend.kind === "exedev" ? (
          <>
            <DataFields>
              <DataField label="Running VMs">
                {backend.inUse} / {backend.slots}
              </DataField>
              <DataField label="Month-to-date spend">{formatCents(backend.spendCents)}</DataField>
              <DataField label="Spend cap">
                {backend.spendCapCents ? formatCents(backend.spendCapCents) : "None"}
              </DataField>
              <DataField label="Architecture">{backend.arch}</DataField>
            </DataFields>
            {spendPct !== null ? (
              <div className="space-y-1.5">
                <ProgressBar
                  value={spendPct}
                  tone={spendPct >= 100 ? "destructive" : spendPct >= 80 ? "warning" : "primary"}
                />
                <Text variant="meta" className="block">
                  {Math.floor(spendPct)}% of the monthly cap used
                  {spendPct >= 100 ? " — the host is skipped until next month" : ""}
                </Text>
              </div>
            ) : null}
            <form
              className="space-y-2"
              onSubmit={(e) => {
                e.preventDefault();
                if (!token.trim()) return;
                void patch.run({ token: token.trim() }).then(() => setToken(""));
              }}
            >
              <Label htmlFor={`backend-token-${backend.id}`}>exe.dev API token</Label>
              <div className="flex gap-2">
                <Input
                  id={`backend-token-${backend.id}`}
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="Reconnect with a new token…"
                  className="font-mono"
                  value={token}
                  onChange={(e) => setToken(e.target.value)}
                />
                <Button type="submit" variant="outline" disabled={!token.trim() || patch.isPending}>
                  {patch.isPending ? <Loader2 className="animate-spin" /> : <KeyRound />}
                  Reconnect
                </Button>
              </div>
              <Text variant="meta" className="block">
                Paste a fresh scoped token if the connection breaks or the old one was revoked.
              </Text>
            </form>
          </>
        ) : (
          <>
            <Agents agents={backend.agents} />
            <div className="space-y-2">
              {joinCode ? (
                <JoinCommand code={joinCode} />
              ) : (
                <div className="flex items-center justify-between gap-2">
                  <Text variant="meta" className="block">
                    Onboard another Mac, or re-onboard this one after a reinstall.
                  </Text>
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={newCode.isPending}
                    onClick={() => void newCode.run()}
                  >
                    {newCode.isPending ? <Loader2 className="animate-spin" /> : undefined}
                    New join code
                  </Button>
                </div>
              )}
            </div>
          </>
        )}
      </CardContent>
      <CardFooter className="justify-end py-3">
        <Button
          variant="ghost"
          size="sm"
          className="text-muted-foreground hover:text-destructive"
          disabled={del.isPending}
          onClick={() => void del.run()}
        >
          {del.isPending ? <Loader2 className="animate-spin" /> : <Trash2 />}
          Delete host
        </Button>
      </CardFooter>
    </Card>
  );
}

/** The Mac mini agents behind an agent backend, with health per machine. */
function Agents({ agents }: { agents: AgentInfo[] }) {
  if (!agents.length)
    return (
      <Alert>
        <Unplug className="text-warning" />
        <AlertDescription>
          No Mac has joined yet. Generate a join code and run it on the machine.
        </AlertDescription>
      </Alert>
    );
  return (
    <Section title="Agents" meta={`${agents.length}`}>
      <ul className="divide-y rounded-xl border">
        {agents.map((agent) => (
          <AgentRow key={agent.id} agent={agent} />
        ))}
      </ul>
    </Section>
  );
}

function AgentRow({ agent }: { agent: AgentInfo }) {
  const tool = VM_TOOL_BADGE[agent.vmTool] ?? VM_TOOL_BADGE.unknown;
  return (
    <li className="flex flex-wrap items-center gap-x-4 gap-y-1.5 px-4 py-2.5">
      <span
        className={cn(
          "size-2 shrink-0 rounded-full",
          agent.online ? "bg-success animate-pulse" : "bg-muted-foreground",
        )}
        title={agent.online ? "Online" : "Offline"}
      />
      <span className="min-w-32 text-sm font-medium">{agent.name}</span>
      <Text variant="meta" title={agent.lastSeenAt ?? undefined}>
        {agent.online ? "online" : `last seen ${fromNow(agent.lastSeenAt)}`}
      </Text>
      <Text variant="meta" className="tabular-nums">
        {agent.inUse}/{agent.slots} slots
      </Text>
      <Text variant="code" tone="muted">
        {agent.version}
      </Text>
      <div className="ml-auto">
        <StatusBadge status={tool.status} label={tool.label} />
      </div>
    </li>
  );
}
