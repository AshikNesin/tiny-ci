import { useEffect, useState } from "react";
import { Link2, Loader2, MoreHorizontal, RotateCcw, Server, Settings2, Trash2, Unplug } from "lucide-react";
import { Alert, AlertDescription } from "@groot/ui/alert";
import { Button } from "@groot/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@groot/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@groot/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@groot/ui/dropdown-menu";
import { EmptyState, ErrorState } from "@groot/ui/empty-state";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { SkeletonCard } from "@groot/ui/loading-skeleton";
import { StatusBadge } from "@groot/ui/status-badge";
import { Text } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useBackends } from "@/lib/tinyCi";
import { Switch } from "@/components/switch";
import { ProgressBar } from "@/components/progress";
import { SlotMeter } from "@/components/SlotMeter";
import { formatCents, fromNow } from "@/lib/format";
import type { AgentInfo, Backend } from "@/lib/types";
import { AddBackendDialog, JoinCommand } from "./AddBackendDialog";
import { CloudSessions } from "./CloudSessions";
import { Providers } from "./Providers";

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
      description="The machines that run your jobs: exe.dev, your Macs, external GitHub Actions providers, and cloud sessions attached for their own pull request."
      actions={<AddBackendDialog />}
      maxWidth="6xl"
    >
      {isLoading ? (
        <div className="grid gap-6 lg:grid-cols-2">
          <SkeletonCard />
          <SkeletonCard />
        </div>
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
        <div className="grid items-start gap-6 lg:grid-cols-2">
          {backends.map((backend) => (
            <BackendCard key={backend.id} backend={backend} />
          ))}
        </div>
      )}
      <Providers />
      <CloudSessions />
    </PageLayout>
  );
}

function BackendCard({ backend }: { backend: Backend }) {
  const [joinCode, setJoinCode] = useState<string | null>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);

  const toggle = useAction((enabled: boolean) => tinyCi.updateBackend(backend.id, { enabled }), {
    success: (_, enabled) => (enabled ? "Host enabled" : "Host disabled"),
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
  const isMac = backend.kind === "agent";
  const isSSHGift = backend.kind === "sshgift";

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2">
          {backend.name}
          {backend.enabled ? (
            <StatusBadge status={health.status} label={health.label} />
          ) : (
            <StatusBadge status="pending" label="disabled" />
          )}
        </CardTitle>
        <CardDescription>
          {isMac ? "Mac" : isSSHGift ? "ssh.gift (8×16, ≤10m public)" : "exe.dev"}
          {backend.arch !== "either" ? ` · ${backend.arch}` : ""}
          {backend.health.note ? ` · ${backend.health.note}` : ""}
        </CardDescription>
        <CardAction>
          <div className="flex items-center gap-1.5">
            <Switch
              checked={backend.enabled}
              disabled={toggle.isPending}
              onCheckedChange={(enabled) => void toggle.run(enabled)}
              aria-label={`${backend.name} takes jobs`}
              title={backend.enabled ? "Takes jobs" : "Takes no jobs"}
            />
            <DropdownMenu>
              <DropdownMenuTrigger
                render={<Button variant="ghost" size="icon-sm" aria-label={`More for ${backend.name}`} />}
              >
                <MoreHorizontal />
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-48">
                <DropdownMenuItem onSelect={() => setSettingsOpen(true)}>
                  <Settings2 />
                  Settings
                </DropdownMenuItem>
                {isMac ? (
                  <DropdownMenuItem disabled={newCode.isPending} onSelect={() => void newCode.run()}>
                    <Link2 />
                    New join code
                  </DropdownMenuItem>
                ) : null}
                <DropdownMenuSeparator />
                <DropdownMenuItem variant="destructive" disabled={del.isPending} onSelect={() => void del.run()}>
                  <Trash2 />
                  Delete host
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </CardAction>
      </CardHeader>
      <CardContent className="space-y-5">
        <div className="space-y-2">
          <div className="flex items-baseline justify-between gap-2">
            <span className="text-sm">
              <span className="font-semibold tabular-nums">{backend.inUse}</span>
              <span className="text-muted-foreground"> of {backend.slots} slots in use</span>
            </span>
          </div>
          <SlotMeter used={backend.inUse} total={backend.slots} muted={!backend.enabled} />
        </div>
        {isMac ? (
          <Agents agents={backend.agents} />
        ) : isSSHGift ? (
          <Text variant="meta" className="block">
            Ephemeral 8 vCPU / 16 GiB amd64 VMs (15m hard TTL). Public, opted-in, secret-free jobs with ≤10m ceiling only.
          </Text>
        ) : (
          <Spend backend={backend} />
        )}
        {joinCode ? <JoinCommand code={joinCode} /> : null}
      </CardContent>
      <HostSettings backend={backend} open={settingsOpen} onOpenChange={setSettingsOpen} />
    </Card>
  );
}

function Spend({ backend }: { backend: Backend }) {
  const pct = backend.spendCapCents ? (backend.spendCents / backend.spendCapCents) * 100 : null;
  return (
    <div className="space-y-2">
      <div className="flex items-baseline justify-between gap-2">
        <span className="text-sm">
          <span className="font-semibold tabular-nums">{formatCents(backend.spendCents)}</span>
          <span className="text-muted-foreground">
            {backend.spendCapCents ? ` of ${formatCents(backend.spendCapCents)} this month` : " this month, no cap"}
          </span>
        </span>
        {pct !== null ? (
          <Text variant="meta" className="tabular-nums">
            {Math.floor(pct)}%
          </Text>
        ) : null}
      </div>
      {pct !== null ? (
        <ProgressBar value={pct} tone={pct >= 100 ? "destructive" : pct >= 80 ? "warning" : "primary"} />
      ) : null}
      {pct !== null && pct >= 100 ? (
        <Text variant="meta" tone="destructive" className="block">
          The cap is reached: this host is skipped until next month.
        </Text>
      ) : null}
    </div>
  );
}

/** What rarely changes: the slot count and, for exe.dev, the token. */
function HostSettings({
  backend,
  open,
  onOpenChange,
}: {
  backend: Backend;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const [slots, setSlots] = useState(String(backend.slots));
  const [token, setToken] = useState("");
  // Start from what is saved each time it opens, not from an abandoned edit.
  useEffect(() => {
    if (!open) return;
    setSlots(String(backend.slots));
    setToken("");
  }, [open]);
  const slotsValue = Number(slots);
  const slotsValid = Number.isInteger(slotsValue) && slotsValue >= 1 && slotsValue <= 64;
  // An online agent reports its own limit (agent.json); the lower one wins.
  const agentLimit = Math.max(0, ...backend.agents.filter((a) => a.online).map((a) => a.slots));
  const patch: { slots?: number; token?: string } = {
    ...(slotsValue !== backend.slots ? { slots: slotsValue } : {}),
    ...(token.trim() ? { token: token.trim() } : {}),
  };
  const save = useAction((v: { slots?: number; token?: string }) => tinyCi.updateBackend(backend.id, v), {
    success: `Saved ${backend.name}`,
    errorTitle: "Could not update the host",
    fallback: "Unable to update the host",
    invalidate: [keys.backends, keys.router],
    onSuccess: () => onOpenChange(false),
  });

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{backend.name}</DialogTitle>
          <DialogDescription>
            {backend.kind === "exedev" ? "exe.dev" : backend.kind === "sshgift" ? "ssh.gift" : "Mac"} host settings
          </DialogDescription>
        </DialogHeader>
        <form
          className="space-y-5"
          onSubmit={(e) => {
            e.preventDefault();
            if (slotsValid && Object.keys(patch).length) void save.run(patch);
          }}
        >
          <div className="space-y-2">
            <Label htmlFor={`backend-slots-${backend.id}`}>Slots</Label>
            <Input
              id={`backend-slots-${backend.id}`}
              type="number"
              inputMode="numeric"
              min={1}
              max={64}
              className="w-28 tabular-nums"
              value={slots}
              onChange={(e) => setSlots(e.target.value)}
            />
            <Text variant="meta" className="block">
              {backend.kind === "exedev"
                ? "How many exe.dev VMs may run at once."
                : backend.kind === "sshgift"
                  ? "How many concurrent 8 vCPU / 16 GiB ssh.gift VMs may run at once."
                  : agentLimit > 0 && agentLimit < backend.slots
                    ? `The Mac's agent allows only ${agentLimit}, so ${agentLimit} are used. Raise "slots" in ~/.config/tiny-ci/agent.json on the Mac and restart the agent.`
                    : "How many job VMs may run at once on this Mac. The agent's own limit (slots in ~/.config/tiny-ci/agent.json) can lower it."}
            </Text>
          </div>
          {backend.kind === "exedev" ? (
            <div className="space-y-2">
              <Label htmlFor={`backend-token-${backend.id}`}>exe.dev API token</Label>
              <Input
                id={`backend-token-${backend.id}`}
                type="password"
                autoComplete="off"
                spellCheck={false}
                placeholder={backend.hasToken ? "Saved. Paste a new one to replace it" : "Paste a scoped token"}
                className="font-mono"
                value={token}
                onChange={(e) => setToken(e.target.value)}
              />
              <Text variant="meta" className="block">
                Paste a fresh scoped token if the connection breaks or the old one was revoked.
              </Text>
            </div>
          ) : null}
          <Button
            type="submit"
            size="lg"
            className="w-full"
            disabled={!slotsValid || !Object.keys(patch).length || save.isPending}
          >
            {save.isPending ? <Loader2 className="animate-spin" /> : null}
            Save
          </Button>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** The Mac mini agents behind an agent backend, with health per machine. */
function Agents({ agents }: { agents: AgentInfo[] }) {
  if (!agents.length)
    return (
      <Alert>
        <Unplug className="text-warning" />
        <AlertDescription>
          No Mac has joined yet. Pick “New join code” in this card's menu and run it on the machine.
        </AlertDescription>
      </Alert>
    );
  return (
    <ul className="divide-y rounded-xl border">
        {agents.map((agent) => (
          <AgentRow key={agent.id} agent={agent} />
        ))}
      </ul>
  );
}

function AgentRow({ agent }: { agent: AgentInfo }) {
  const tool = VM_TOOL_BADGE[agent.vmTool] ?? VM_TOOL_BADGE.unknown;
  return (
    <li className="flex flex-wrap items-center gap-x-4 gap-y-1.5 px-4 py-2.5">
      <span
        className={cn(
          "size-2 shrink-0 rounded-full",
          agent.online ? "bg-success" : "bg-muted-foreground",
        )}
        title={agent.online ? "Online" : "Offline"}
      />
      <span className="text-sm font-medium">{agent.name}</span>
      <Text variant="meta" title={agent.lastSeenAt ?? undefined}>
        {agent.online ? `${agent.inUse} of ${agent.slots} slots` : `last seen ${fromNow(agent.lastSeenAt)}`}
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
