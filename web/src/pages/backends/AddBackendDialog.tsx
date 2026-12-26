import { useState, type ReactElement } from "react";
import { Loader2, Plus, Server, Terminal } from "lucide-react";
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
import { cn } from "@groot/ui/lib/utils";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi } from "@/lib/tinyCi";
import { CopyButton } from "@/components/copy";

const schema = z
  .object({
    kind: z.enum(["exedev", "sshgift", "agent"]),
    name: z.string().min(1, "Give the host a name"),
    slots: z.coerce.number().int().min(1, "At least one slot").max(64, "Too many slots"),
    arch: z.enum(["either", "arm64", "amd64"]),
    spendCapDollars: z.coerce.number().min(0, "Cannot be negative"),
    token: z.string(),
  })
  .superRefine((v, ctx) => {
    if (v.kind === "exedev" && !v.token.trim()) {
      ctx.addIssue({ code: "custom", path: ["token"], message: "Paste your exe.dev API token" });
    }
  });

type FormValues = z.infer<typeof schema>;
// The number fields coerce the inputs' strings (z.coerce), so the schema's
// input type is wider than FormValues; Form wants one type for both.
const formSchema = schema as unknown as z.ZodType<FormValues, FormValues>;

function KindSelect() {
  const { control, watch } = useFormContext<FormValues>();
  const kind = watch("kind");
  return (
    <Controller
      control={control}
      name="kind"
      render={({ field }) => (
        <div className="space-y-2">
          <Label htmlFor="backend-kind">Kind</Label>
          <Select value={field.value} onValueChange={field.onChange}>
            <SelectTrigger id="backend-kind" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="exedev">exe.dev sandbox</SelectItem>
              <SelectItem value="sshgift">ssh.gift (ephemeral 8×16, ≤10m public)</SelectItem>
              <SelectItem value="agent">Mac mini</SelectItem>
            </SelectContent>
          </Select>
          <Text variant="meta" className="block">
            {kind === "exedev"
              ? "Fresh VMs created through exe.dev's API, billed by the second."
              : kind === "sshgift"
                ? "Free on-demand 8 vCPU / 16 GiB amd64 VMs on ssh.gift (15m hard TTL). Public, opted-in, secret-free jobs with ≤10m profiles only; never sends your credentials."
                : "A Mac running tiny-ci agent; it dials out, no inbound ports."}
          </Text>
        </div>
      )}
    />
  );
}

function ArchSelect() {
  const { control, watch } = useFormContext<FormValues>();
  if (watch("kind") === "sshgift") {
    return (
      <div className="space-y-2">
        <Label>Architecture</Label>
        <Input value="amd64 (fixed)" disabled />
      </div>
    );
  }
  return (
    <Controller
      control={control}
      name="arch"
      render={({ field }) => (
        <div className="space-y-2">
          <Label htmlFor="backend-arch">Architecture</Label>
          <Select value={field.value} onValueChange={field.onChange}>
            <SelectTrigger id="backend-arch" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="either">Either — overflow freely</SelectItem>
              <SelectItem value="arm64">arm64</SelectItem>
              <SelectItem value="amd64">amd64</SelectItem>
            </SelectContent>
          </Select>
        </div>
      )}
    />
  );
}

function SpendCapField() {
  const { watch } = useFormContext<FormValues>();
  if (watch("kind") !== "exedev") return null;
  return (
    <FormField
      name="spendCapDollars"
      label="Spend cap (USD / month)"
      hint="0 = no cap. When the cap is reached the host is skipped."
    >
      <Input type="number" min={0} step="1" placeholder="50" />
    </FormField>
  );
}

/** exe.dev token, only shown for an exe.dev backend. */
function TokenField() {
  const { control, watch } = useFormContext<FormValues>();
  const kind = watch("kind");
  if (kind !== "exedev") return null;
  return (
    <Controller
      control={control}
      name="token"
      render={({ field, fieldState }) => (
        <div className="space-y-2">
          <Label htmlFor="backend-token">exe.dev API token</Label>
          <Input
            id="backend-token"
            type="password"
            autoComplete="off"
            spellCheck={false}
            placeholder="exd_…"
            className="font-mono"
            value={field.value}
            onChange={field.onChange}
            aria-invalid={fieldState.invalid}
          />
          <Text variant="meta" className="block">
            Scoped to creating and destroying VMs. Stored sealed.
          </Text>
          {fieldState.error ? (
            <p className="text-xs text-destructive">{fieldState.error.message}</p>
          ) : null}
        </div>
      )}
    />
  );
}

/** The join command an agent backend is onboarded with. */
export function JoinCommand({ code, className }: { code: string; className?: string }) {
  const command = `tiny-ci agent join ${code} --server ${window.location.origin} --install`;
  return (
    <div className={className}>
      <div className="flex items-center gap-2 rounded-xl bg-muted/50 p-3">
        <Terminal className="size-4 shrink-0 text-muted-foreground" />
        <code className={cn(monoClass, "break-all")}>{command}</code>
        <CopyButton text={command} what="Join command" label="Copy join command" className="ml-auto" />
      </div>
      <Text variant="meta" className="mt-1.5 block">
        Run this once on the Mac, within 15 minutes. It installs a launchd service for the
        current user and the machine appears here when it connects.
      </Text>
    </div>
  );
}

const DEFAULTS: FormValues = {
  kind: "exedev",
  name: "",
  slots: 3,
  arch: "either",
  spendCapDollars: 0,
  token: "",
};

/**
 * Add a backend. An agent backend ends on a join code: the dialog switches to
 * showing the command to run on the Mac instead of just closing.
 */
export function AddBackendDialog({ trigger }: { trigger?: ReactElement }) {
  const [open, setOpen] = useState(false);
  const [joinCode, setJoinCode] = useState<string | null>(null);

  const create = useAction(
    (v: { kind: "exedev" | "sshgift" | "agent"; name: string; slots: number; arch: "either" | "arm64" | "amd64"; spendCapCents: number; token?: string }) =>
      tinyCi.createBackend({
        name: v.name,
        kind: v.kind,
        slots: v.slots,
        arch: v.kind === "sshgift" ? "amd64" : v.arch,
        spendCapCents: v.kind === "exedev" ? v.spendCapCents : 0,
        token: v.kind === "exedev" ? v.token || undefined : undefined,
      }),
    {
      success: (_, v) =>
        v.kind === "agent"
          ? {
              title: "Mac host added",
              description: "Run the join command on the Mac to connect it.",
            }
          : v.kind === "sshgift"
            ? {
                title: "ssh.gift host added",
                description: `${v.name} will run opted-in ≤10m public jobs on 8×16 VMs.`,
              }
            : { title: "exe.dev host added", description: `${v.name} is ready to run jobs.` },
      errorTitle: "Could not add the host",
      fallback: "Unable to add the host",
      invalidate: [keys.backends, keys.router],
      onSuccess: (res, v) => {
        if (v.kind === "agent" && res.joinCode) setJoinCode(res.joinCode);
        else setOpen(false);
      },
    },
  );

  const onOpenChange = (next: boolean) => {
    setOpen(next);
    if (!next) setJoinCode(null);
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogTrigger
        render={
          trigger ?? (
            <Button>
              <Plus />
              Add host
            </Button>
          )
        }
      />
      <DialogContent>
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Server className="size-4" /> Add host
          </DialogTitle>
          <DialogDescription>
            A place tiny-ci can boot job VMs: an exe.dev account or a Mac running the agent.
          </DialogDescription>
        </DialogHeader>

        {joinCode ? (
          <div className="space-y-4">
            <Text className="block">
              Host created. Run this on the Mac to connect it:
            </Text>
            <JoinCommand code={joinCode} />
            <Button className="w-full" size="lg" onClick={() => onOpenChange(false)}>
              Done
            </Button>
          </div>
        ) : (
          <Form
            schema={formSchema}
            defaultValues={DEFAULTS}
            onSubmit={async (v) => {
              await create.run({
                kind: v.kind,
                name: v.name.trim(),
                slots: v.slots,
                arch: v.arch,
                spendCapCents: Math.round(v.spendCapDollars * 100),
                token: v.token.trim() || undefined,
              });
            }}
            className="space-y-4"
          >
            <KindSelect />
            <FormField name="name" label="Name">
              <Input placeholder="mac-mini" autoFocus autoComplete="off" spellCheck={false} />
            </FormField>
            <div className="grid gap-4 sm:grid-cols-2">
              <FormField name="slots" label="Slots" hint="Concurrent job VMs.">
                <Input type="number" min={1} max={64} />
              </FormField>
              <ArchSelect />
            </div>
            <SpendCapField />
            <TokenField />
            <Button type="submit" size="lg" className="w-full" disabled={create.isPending}>
              {create.isPending ? <Loader2 className="animate-spin" /> : <Plus />}
              {create.isPending ? "Adding…" : "Add host"}
            </Button>
          </Form>
        )}
      </DialogContent>
    </Dialog>
  );
}
