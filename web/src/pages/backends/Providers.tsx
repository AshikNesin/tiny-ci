import { useEffect, useState } from "react";
import { Cloud, Loader2, Plus, Trash2 } from "lucide-react";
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
import { EmptyState } from "@groot/ui/empty-state";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { StatusBadge } from "@groot/ui/status-badge";
import { Text } from "@groot/ui/typography";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useProviders } from "@/lib/tinyCi";
import { Switch } from "@/components/switch";
import { ProgressBar } from "@/components/progress";
import type { Provider } from "@/lib/types";

/** External drop-in GitHub Actions providers the relay can hand a job to. */
export function Providers() {
  const { data, isLoading } = useProviders();
  const providers = data?.providers ?? [];

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h2 className="text-lg font-semibold">External providers</h2>
          <Text variant="meta" className="block">
            Drop-in <span className="font-mono">runs-on</span> clouds. Presets start disabled; turn one
            on after you install its GitHub App. The relay skips a provider that is off, full, or past
            its monthly cap.
          </Text>
        </div>
        <AddProviderDialog />
      </div>
      {isLoading ? null : !providers.length ? (
        <Card className="p-0">
          <EmptyState
            icon={Cloud}
            title="No providers yet"
            description="Presets are seeded on first start. Add a custom provider if you use a label that is not listed."
            action={<AddProviderDialog />}
          />
        </Card>
      ) : (
        <div className="grid items-start gap-4 lg:grid-cols-2">
          {providers.map((p) => (
            <ProviderCard key={p.id} provider={p} />
          ))}
        </div>
      )}
    </div>
  );
}

function ProviderCard({ provider }: { provider: Provider }) {
  const [open, setOpen] = useState(false);
  const toggle = useAction((enabled: boolean) => tinyCi.updateProvider(provider.id, { enabled }), {
    success: (_, enabled) => (enabled ? `${provider.name} enabled` : `${provider.name} disabled`),
    errorTitle: "Could not update the provider",
    fallback: "Unable to update the provider",
    invalidate: [keys.providers, keys.router],
  });
  const del = useAction(() => tinyCi.deleteProvider(provider.id), {
    confirm: {
      title: `Delete ${provider.name}?`,
      description: "Relay jobs will stop considering this provider. This cannot be undone.",
      confirmLabel: "Delete provider",
      destructive: true,
    },
    success: `Deleted ${provider.name}`,
    errorTitle: "Could not delete the provider",
    fallback: "Unable to delete the provider",
    invalidate: [keys.providers, keys.router],
  });
  const pct = provider.monthlyMinuteCap ? (provider.usageMinutes / provider.monthlyMinuteCap) * 100 : null;
  const labels = Object.entries(provider.labels);

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2">
          {provider.name}
          {provider.enabled ? (
            <StatusBadge status="success" label="on" />
          ) : (
            <StatusBadge status="pending" label="off" />
          )}
        </CardTitle>
        <CardDescription>
          {provider.concurrencyLimit ? `${provider.inUse} of ${provider.concurrencyLimit} concurrent` : `${provider.inUse} running`}
          {provider.dailyStartCap ? ` · ${provider.usageDayStarts}/${provider.dailyStartCap} starts today` : ""}
        </CardDescription>
        <CardAction>
          <div className="flex items-center gap-1.5">
            <Switch
              checked={provider.enabled}
              disabled={toggle.isPending}
              onCheckedChange={(enabled) => void toggle.run(enabled)}
              aria-label={`${provider.name} takes jobs`}
            />
            <Button variant="ghost" size="sm" onClick={() => setOpen(true)}>
              Edit
            </Button>
            {!provider.preset ? (
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={`Delete ${provider.name}`}
                disabled={del.isPending}
                onClick={() => void del.run()}
              >
                <Trash2 />
              </Button>
            ) : null}
          </div>
        </CardAction>
      </CardHeader>
      <CardContent className="space-y-3">
        <div className="flex items-baseline justify-between gap-2">
          <span className="text-sm">
            <span className="font-semibold tabular-nums">{provider.usageMinutes}</span>
            <span className="text-muted-foreground">
              {provider.monthlyMinuteCap ? ` of ${provider.monthlyMinuteCap} min this month` : " min this month, no cap"}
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
        <Text variant="meta" className="block truncate" title={labels.map(([k, v]) => `${k}=${v}`).join(", ")}>
          {labels.length ? labels.map(([, v]) => v).join(" · ") : "no labels"}
        </Text>
      </CardContent>
      <ProviderSettings provider={provider} open={open} onOpenChange={setOpen} />
    </Card>
  );
}

function ProviderSettings({
  provider,
  open,
  onOpenChange,
}: {
  provider: Provider;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const [cap, setCap] = useState(String(provider.monthlyMinuteCap));
  const [concurrency, setConcurrency] = useState(String(provider.concurrencyLimit));
  const [labels, setLabels] = useState(JSON.stringify(provider.labels, null, 2));
  useEffect(() => {
    if (!open) return;
    setCap(String(provider.monthlyMinuteCap));
    setConcurrency(String(provider.concurrencyLimit));
    setLabels(JSON.stringify(provider.labels, null, 2));
  }, [open, provider]);
  const save = useAction(
    (input: { monthlyMinuteCap: number; concurrencyLimit: number; labels: Record<string, string> }) =>
      tinyCi.updateProvider(provider.id, input),
    {
      success: `Saved ${provider.name}`,
      errorTitle: "Could not update the provider",
      fallback: "Unable to update the provider",
      invalidate: [keys.providers, keys.router],
      onSuccess: () => onOpenChange(false),
    },
  );
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{provider.name}</DialogTitle>
          <DialogDescription>Monthly cap, concurrency, and the runs-on labels for each OS/arch/size.</DialogDescription>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault();
            let parsed: Record<string, string>;
            try {
              parsed = JSON.parse(labels) as Record<string, string>;
            } catch {
              return;
            }
            void save.run({
              monthlyMinuteCap: Math.max(0, Number(cap) || 0),
              concurrencyLimit: Math.max(0, Number(concurrency) || 0),
              labels: parsed,
            });
          }}
        >
          <div className="grid gap-4 sm:grid-cols-2">
            <div className="space-y-2">
              <Label htmlFor={`cap-${provider.id}`}>Monthly minute cap</Label>
              <Input id={`cap-${provider.id}`} type="number" min={0} value={cap} onChange={(e) => setCap(e.target.value)} />
            </div>
            <div className="space-y-2">
              <Label htmlFor={`conc-${provider.id}`}>Concurrency</Label>
              <Input
                id={`conc-${provider.id}`}
                type="number"
                min={0}
                value={concurrency}
                onChange={(e) => setConcurrency(e.target.value)}
              />
            </div>
          </div>
          <div className="space-y-2">
            <Label htmlFor={`labels-${provider.id}`}>Labels (JSON)</Label>
            <textarea
              id={`labels-${provider.id}`}
              className="min-h-32 w-full rounded-lg border bg-background px-3 py-2 font-mono text-xs"
              value={labels}
              onChange={(e) => setLabels(e.target.value)}
            />
            <Text variant="meta" className="block">
              Keys are os/arch/cpus, for example linux/x64/2.
            </Text>
          </div>
          <Button type="submit" size="lg" className="w-full" disabled={save.isPending}>
            {save.isPending ? <Loader2 className="animate-spin" /> : null}
            Save
          </Button>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function AddProviderDialog() {
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [label, setLabel] = useState("");
  const [cap, setCap] = useState("0");
  const save = useAction(
    () =>
      tinyCi.createProvider({
        name: name.trim(),
        labels: { "linux/x64/2": label.trim() },
        monthlyMinuteCap: Math.max(0, Number(cap) || 0),
        enabled: false,
      }),
    {
      success: "Provider added",
      errorTitle: "Could not add the provider",
      fallback: "Unable to add the provider",
      invalidate: [keys.providers, keys.router],
      onSuccess: () => {
        setOpen(false);
        setName("");
        setLabel("");
      },
    },
  );
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <Button onClick={() => setOpen(true)}>
        <Plus />
        Add provider
      </Button>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Add a custom provider</DialogTitle>
          <DialogDescription>Any drop-in runs-on cloud. It starts disabled.</DialogDescription>
        </DialogHeader>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault();
            if (name.trim() && label.trim()) void save.run();
          }}
        >
          <div className="space-y-2">
            <Label htmlFor="provider-name">Name</Label>
            <Input id="provider-name" value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          <div className="space-y-2">
            <Label htmlFor="provider-label">Linux x64 runs-on label</Label>
            <Input id="provider-label" className="font-mono" value={label} onChange={(e) => setLabel(e.target.value)} />
          </div>
          <div className="space-y-2">
            <Label htmlFor="provider-cap">Monthly minute cap (0 = none)</Label>
            <Input id="provider-cap" type="number" min={0} value={cap} onChange={(e) => setCap(e.target.value)} />
          </div>
          <Button type="submit" size="lg" className="w-full" disabled={save.isPending || !name.trim() || !label.trim()}>
            {save.isPending ? <Loader2 className="animate-spin" /> : null}
            Add provider
          </Button>
        </form>
      </DialogContent>
    </Dialog>
  );
}
