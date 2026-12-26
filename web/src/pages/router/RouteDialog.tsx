import { useState, type ReactElement } from "react";
import { Loader2, Plus, Route as RouteIcon, X } from "lucide-react";
import { Controller, useFormContext } from "react-hook-form";
import { z } from "zod";
import { Button } from "@groot/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@groot/ui/dialog";
import { Form, FormField } from "@groot/ui/form";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@groot/ui/select";
import { Text, monoClass } from "@groot/ui/typography";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi } from "@/lib/tinyCi";
import type { Provider, RouterBackend } from "@/lib/types";
import type { Route, RouteInput } from "@/lib/types";
import { Switch } from "@/components/switch";

const schema = z.object({
  matchRepo: z.string().trim(),
  matchVisibility: z.enum(["any", "public", "private"]),
  matchProfile: z.string().trim(),
  overflowWaitSeconds: z.coerce
    .number()
    .int("Whole seconds")
    .min(0, "Cannot be negative")
    .max(3600, "At most one hour"),
  strategy: z.enum(["ordered", "round_robin"]),
});

type FormValues = z.infer<typeof schema>;
// The number fields coerce the inputs' strings (z.coerce), so the schema's
// input type is wider than FormValues; Form wants one type for both.
const formSchema = schema as unknown as z.ZodType<FormValues, FormValues>;

/** One ordered backend in the rule: the picker's backend plus its slot override. */
interface BackendRow extends RouterBackend {
  /** Set when the rule names a backend the server no longer returns. */
  missing?: boolean;
}

const toInput = (values: FormValues, rows: BackendRow[], providers: number[]): RouteInput => ({
  matchRepo: values.matchRepo,
  matchVisibility: values.matchVisibility === "any" ? "" : values.matchVisibility,
  matchProfile: values.matchProfile,
  backends: rows.map((row) => ({ backendId: row.id, slots: row.slots })),
  overflowWaitSeconds: values.overflowWaitSeconds,
  strategy: values.strategy,
  providers,
});

function StrategySelect() {
  const { control } = useFormContext<FormValues>();
  return (
    <Controller
      control={control}
      name="strategy"
      render={({ field }) => (
        <div className="space-y-2">
          <Label htmlFor="route-strategy">Strategy</Label>
          <Select value={field.value} onValueChange={field.onChange}>
            <SelectTrigger id="route-strategy" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="ordered">Ordered failover</SelectItem>
              <SelectItem value="round_robin">Round-robin</SelectItem>
            </SelectContent>
          </Select>
        </div>
      )}
    />
  );
}

/** Radix Select bound to the form the release-hub way (Controller, not FormField). */
function VisibilitySelect() {
  const { control } = useFormContext<FormValues>();
  return (
    <Controller
      control={control}
      name="matchVisibility"
      render={({ field }) => (
        <div className="space-y-2">
          <Label htmlFor="route-visibility">Visibility</Label>
          <Select value={field.value} onValueChange={field.onChange}>
            <SelectTrigger id="route-visibility" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="any">Any visibility</SelectItem>
              <SelectItem value="public">Public repositories</SelectItem>
              <SelectItem value="private">Private repositories</SelectItem>
            </SelectContent>
          </Select>
        </div>
      )}
    />
  );
}

/** Add or edit one routing rule: the match, the ordered backends, the overflow wait. */
export function RouteDialog({
  route,
  backends,
  providers = [],
  trigger,
}: {
  route?: Route;
  backends: RouterBackend[];
  providers?: Provider[];
  trigger?: ReactElement;
}) {
  const editing = route !== undefined;
  const [open, setOpen] = useState(false);
  const [rows, setRows] = useState<BackendRow[]>([]);
  const [picked, setPicked] = useState<number[]>([]);

  const defaultValues: FormValues = {
    matchRepo: route?.matchRepo ?? "",
    // "" (any visibility) maps to the "any" sentinel the Select uses.
    matchVisibility: (route?.matchVisibility || "any") as FormValues["matchVisibility"],
    matchProfile: route?.matchProfile ?? "",
    overflowWaitSeconds: route?.overflowWaitSeconds ?? 60,
    strategy: route?.strategy ?? "ordered",
  };

  const save = useAction(
    (input: RouteInput) =>
      editing ? tinyCi.updateRoute(route.id, input) : tinyCi.createRoute(input),
    {
      success: editing ? "Rule saved" : "Rule added",
      errorTitle: editing ? "Could not save the rule" : "Could not add the rule",
      fallback: "Unable to save the routing rule",
      invalidate: [keys.router],
      onSuccess: () => setOpen(false),
    },
  );

  const addRow = () => {
    const used = new Set(rows.map((r) => r.id));
    const next = backends.find((b) => !used.has(b.id));
    if (!next) return;
    setRows((rs) => [...rs, { ...next, slots: 0 }]);
  };

  const onOpen = (next: boolean) => {
    setOpen(next);
    if (next) {
      // Reset the backend rows from the rule; a new rule starts with the
      // first backend so it can be saved straight away.
      if (!route) {
        setRows(backends.length ? [{ ...backends[0], slots: 0 }] : []);
        setPicked([]);
        return;
      }
      setPicked(route.providers ?? []);
      setRows(
        route.backends.map((rb) => {
          const backend = backends.find((b) => b.id === rb.backendId);
          return backend
            ? { ...backend, slots: rb.slots }
            : {
                id: rb.backendId,
                name: `#${rb.backendId}`,
                kind: "agent" as const,
                arch: "either" as const,
                slots: rb.slots,
                missing: true,
              };
        }),
      );
    }
  };

  return (
    <Dialog open={open} onOpenChange={onOpen}>
      <DialogTrigger
        render={
          trigger ?? (
            <Button>
              <Plus />
              Add rule
            </Button>
          )
        }
      />
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <RouteIcon className="size-4" /> {editing ? "Edit rule" : "Add rule"}
          </DialogTitle>
          <DialogDescription>
            The first matching rule wins. Within a rule, hosts are tried in order until one has
            a free slot.
          </DialogDescription>
        </DialogHeader>
        <Form
          schema={formSchema}
          defaultValues={defaultValues}
          onSubmit={async (values) => {
            if (!rows.length && !picked.length) return;
            await save.run(toInput(values, rows, picked));
          }}
          className="space-y-4"
        >
          <div className="grid gap-4 sm:grid-cols-2">
            <FormField
              name="matchRepo"
              label="Repository"
              description="Exact name or glob."
              hint={
                <>
                  <span className={monoClass}>owner/name</span> or{" "}
                  <span className={monoClass}>owner/*</span>; empty matches any repository.
                </>
              }
            >
              <Input placeholder="any repository" autoComplete="off" spellCheck={false} className="font-mono" />
            </FormField>
            <FormField name="matchProfile" label="Profile" hint="Empty matches any profile.">
              <Input placeholder="any profile" autoComplete="off" spellCheck={false} className="font-mono" />
            </FormField>
          </div>
          <VisibilitySelect />
          <StrategySelect />

          <div className="space-y-2">
            <div className="flex items-center justify-between">
              <Label>Hosts, in order</Label>
              <Button type="button" variant="outline" size="sm" onClick={addRow} disabled={!backends.length}>
                <Plus />
                Add host
              </Button>
            </div>
            {!backends.length ? (
              <Text tone="muted" className="block">
                Add a host first: a rule needs somewhere to send jobs.
              </Text>
            ) : !rows.length ? (
              <Text tone="muted" className="block">
                Add at least one host to this rule.
              </Text>
            ) : (
              <div className="space-y-2">
                {rows.map((row, i) => (
                  <div key={row.id} className="flex items-center gap-2">
                    <span className="w-5 text-center text-xs text-muted-foreground tabular-nums">
                      {i + 1}
                    </span>
                    <Select
                      value={String(row.id)}
                      onValueChange={(value) =>
                        setRows((rs) =>
                          rs.map((r, idx) =>
                            idx === i
                              ? { ...(backends.find((b) => b.id === Number(value)) ?? r), slots: r.slots }
                              : r,
                          ),
                        )
                      }
                    >
                      <SelectTrigger className="flex-1" aria-label={`Host ${i + 1}`}>
                        <SelectValue placeholder="Choose a host" />
                      </SelectTrigger>
                      <SelectContent>
                        {backends.map((b) => (
                          <SelectItem key={b.id} value={String(b.id)}>
                            {b.name} ·{" "}
                            {b.kind === "exedev" ? "exe.dev" : b.kind === "sshgift" ? "ssh.gift" : "Mac"} ·{" "}
                            {b.arch} · {b.slots} slots
                          </SelectItem>
                        ))}
                        {row.missing ? (
                          <SelectItem value={String(row.id)}>#{row.id} (removed)</SelectItem>
                        ) : null}
                      </SelectContent>
                    </Select>
                    <Input
                      type="number"
                      min={0}
                      value={row.slots}
                      placeholder="default"
                      aria-label={`Slot override for ${row.name}`}
                      className="w-24"
                      onChange={(e) =>
                        setRows((rs) =>
                          rs.map((r, idx) =>
                            idx === i ? { ...r, slots: Math.max(0, Number(e.target.value) || 0) } : r,
                          ),
                        )
                      }
                    />
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label={`Remove ${row.name}`}
                      onClick={() => setRows((rs) => rs.filter((_, idx) => idx !== i))}
                      className="text-muted-foreground hover:text-destructive"
                    >
                      <X />
                    </Button>
                  </div>
                ))}
                <Text variant="meta" className="block">
                  Slots override the host's own limit for this rule; 0 keeps the host
                  default.
                </Text>
              </div>
            )}
          </div>

          {providers.length ? (
            <div className="space-y-2">
              <Label>Providers for relay jobs</Label>
              <Text variant="meta" className="block">
                Leave every switch off to let a relay use any enabled provider. Direct
                runs-on: tiny-ci jobs still use hosts only.
              </Text>
              <ul className="divide-y rounded-xl border">
                {providers.map((p) => (
                  <li key={p.id} className="flex items-center justify-between gap-3 px-3 py-2">
                    <span className="text-sm">
                      {p.name}
                      {!p.enabled ? <span className="text-muted-foreground"> · off</span> : null}
                    </span>
                    <Switch
                      checked={picked.includes(p.id)}
                      onCheckedChange={(on) =>
                        setPicked((ids) => (on ? [...ids, p.id] : ids.filter((id) => id !== p.id)))
                      }
                      aria-label={`${p.name} in this rule`}
                    />
                  </li>
                ))}
              </ul>
            </div>
          ) : null}

          <FormField
            name="overflowWaitSeconds"
            label="Overflow wait (seconds)"
            description="How long the job waits for the first host before trying the next."
            hint="0 overflows immediately."
          >
            <Input type="number" min={0} />
          </FormField>

          <Button
            type="submit"
            size="lg"
            className="w-full"
            disabled={save.isPending || (!rows.length && !picked.length)}
          >
            {save.isPending ? <Loader2 className="animate-spin" /> : editing ? undefined : <Plus />}
            {save.isPending ? "Saving…" : editing ? "Save rule" : "Add rule"}
          </Button>
        </Form>
      </DialogContent>
    </Dialog>
  );
}
