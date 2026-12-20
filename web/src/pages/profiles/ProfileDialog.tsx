import { useState, type ReactElement } from "react";
import { Boxes, Loader2, Pencil, Plus } from "lucide-react";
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
import { monoClass } from "@groot/ui/typography";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi } from "@/lib/tinyCi";
import type { Profile, ProfileInput } from "@/lib/types";

const schema = z.object({
  name: z.string().regex(/^[a-z0-9][a-z0-9-]{0,63}$/, "Lowercase letters, digits and dashes"),
  description: z.string(),
  arch: z.enum(["either", "arm64", "amd64"]),
  cpu: z.coerce.number().int().min(1, "At least 1 vCPU").max(16, "Up to 16 vCPU"),
  memoryMb: z.coerce.number().int().min(1024, "At least 1 GB").max(65536, "Up to 64 GB"),
  diskGb: z.coerce.number().int().min(1, "At least 1 GB").max(256, "Up to 256 GB"),
  maxJobMinutes: z.coerce
    .number()
    .int()
    .min(1, "At least 1 minute")
    .max(360, "GitHub's ceiling is 6 hours"),
  image: z.string(),
});

type FormValues = z.infer<typeof schema>;
// The number fields coerce the inputs' strings (z.coerce), so the schema's
// input type is wider than FormValues; Form wants one type for both.
const formSchema = schema as unknown as z.ZodType<FormValues, FormValues>;

function ArchSelect() {
  const { control } = useFormContext<FormValues>();
  return (
    <Controller
      control={control}
      name="arch"
      render={({ field }) => (
        <div className="space-y-2">
          <Label htmlFor="profile-arch">Architecture</Label>
          <Select value={field.value} onValueChange={field.onChange}>
            <SelectTrigger id="profile-arch" className="w-full">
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

/** What saving a profile answers: the created name, or `ok` on update. */
interface ProfileSaveResult {
  name?: string;
  ok?: boolean;
}

/** Add or edit a machine shape. The name is fixed once workflows use it. */
export function ProfileDialog({
  profile,
  trigger,
}: {
  profile?: Profile;
  trigger?: ReactElement;
}) {
  const editing = profile !== undefined;
  const [open, setOpen] = useState(false);

  const save = useAction(
    (v: FormValues): Promise<ProfileSaveResult> => {
      const input: ProfileInput = {
        description: v.description,
        arch: v.arch,
        cpu: v.cpu,
        memoryMb: v.memoryMb,
        diskGb: v.diskGb,
        maxJobMinutes: v.maxJobMinutes,
        image: v.image,
      };
      return editing
        ? tinyCi.updateProfile(profile.name, input)
        : tinyCi.createProfile(v.name, input);
    },
    {
      success: (_, v) =>
        editing
          ? "Profile saved"
          : {
              title: "Profile created",
              description: `Workflows can now ask for runs-on: ` + (v.name === "default" ? "tiny-ci (or tiny-ci-default)" : `tiny-ci-${v.name}`) + ".",
            },
      errorTitle: editing ? "Could not save the profile" : "Could not create the profile",
      fallback: "Unable to save the profile",
      invalidate: [keys.profiles, keys.router],
      onSuccess: () => setOpen(false),
    },
  );

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger
        render={
          trigger ?? (
            <Button>
              <Plus />
              Add profile
            </Button>
          )
        }
      />
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Boxes className="size-4" />
            {editing ? `Edit ${profile.name}` : "Add profile"}
          </DialogTitle>
          <DialogDescription>
            A named machine shape workflows ask for with{" "}
            <span className={monoClass}>runs-on: tiny-ci</span> (the default profile) or{" "}
            <span className={monoClass}>runs-on: tiny-ci-&lt;name&gt;</span>. Labels never name a
            backend: routing decides where a profile runs.
          </DialogDescription>
        </DialogHeader>
        <Form
          schema={formSchema}
          defaultValues={{
            name: profile?.name ?? "",
            description: profile?.description ?? "",
            arch: profile?.arch ?? "either",
            cpu: profile?.cpu ?? 4,
            memoryMb: profile?.memoryMb ?? 8192,
            diskGb: profile?.diskGb ?? 20,
            maxJobMinutes: profile?.maxJobMinutes ?? 60,
            image: profile?.image ?? "",
          }}
          onSubmit={async (v) => {
            await save.run(v);
          }}
          className="space-y-4"
        >
          <FormField
            name="name"
            label="Name"
            description={editing ? "Workflows match on the name, so it cannot change." : undefined}
            hint={
              editing ? undefined : (
                <>
                  Workflows ask for <span className={monoClass}>tiny-ci-&#123;name&#125;</span>. The default
                  profile is plain <span className={monoClass}>tiny-ci</span>.
                </>
              )
            }
          >
            <Input
              placeholder="large"
              autoFocus
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              disabled={editing}
            />
          </FormField>
          <FormField name="description" label="Description">
            <Input placeholder="8 vCPU builder for Go and Docker" autoComplete="off" />
          </FormField>
          <ArchSelect />
          <div className="grid gap-4 sm:grid-cols-2">
            <FormField name="cpu" label="vCPU">
              <Input type="number" min={1} max={16} />
            </FormField>
            <FormField name="memoryMb" label="Memory (MB)">
              <Input type="number" min={1024} max={65536} step={1024} />
            </FormField>
            <FormField name="diskGb" label="Disk (GB)">
              <Input type="number" min={1} max={256} />
            </FormField>
            <FormField name="maxJobMinutes" label="Max job minutes" hint="The reaper enforces this.">
              <Input type="number" min={1} max={360} />
            </FormField>
          </div>
          <FormField
            name="image"
            label="Base image"
            description="What each host's warm image is built from."
            hint="A container image reference; empty uses the default runner image."
          >
            <Input
              placeholder="ghcr.io/actions/actions-runner:latest"
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
            />
          </FormField>
          <Button type="submit" size="lg" className="w-full" disabled={save.isPending}>
            {save.isPending ? <Loader2 className="animate-spin" /> : editing ? <Pencil /> : <Plus />}
            {save.isPending ? "Saving…" : editing ? "Save profile" : "Add profile"}
          </Button>
        </Form>
      </DialogContent>
    </Dialog>
  );
}
