import { Boxes, Pencil, Trash2 } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Text, monoClass } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useProfiles } from "@/lib/tinyCi";
import { formatMemory, fromNow } from "@/lib/format";
import { runsOn } from "@/lib/jobs";
import { TableCard } from "@/components/TableCard";
import { ProfileDialog } from "./ProfileDialog";

export function Profiles() {
  const { data, isLoading, error, refetch } = useProfiles();

  const del = useAction((name: string) => tinyCi.deleteProfile(name), {
    confirm: (name) => ({
      title: `Delete the ${name} profile?`,
      description: (
        <>
          Workflows using <span className={monoClass}>runs-on: {name === "default" ? "tiny-ci (or tiny-ci-default)" : `tiny-ci-${name}`}</span> stop matching
          and those jobs stay queued. This cannot be undone.
        </>
      ),
      confirmLabel: "Delete profile",
      destructive: true,
    }),
    success: (_, name) => `Deleted ${name}`,
    errorTitle: "Could not delete the profile",
    fallback: "Unable to delete the profile",
    invalidate: [keys.profiles, keys.router],
  });

  return (
    <PageLayout
      title="Profiles"
      description="The machine shapes a workflow can ask for. The router decides which host runs each one."
      actions={<ProfileDialog />}
      maxWidth="6xl"
    >
      <TableCard
        rows={data?.profiles}
        rowKey={(p) => p.name}
        isLoading={isLoading}
        error={error}
        onRetry={() => void refetch()}
        empty={{
          icon: Boxes,
          title: "No profiles yet",
          description: "The plain tiny-ci label needs one too: add a default shape plus any bigger builders.",
          action: <ProfileDialog />,
        }}
        columns={[
          {
            header: "Profile",
            className: "max-w-80",
            cell: (p) => (
              <>
                <span className="font-medium">{p.name}</span>
                <Text variant="meta" className="block min-w-48 whitespace-normal">
                  {p.description || "No description"}
                </Text>
              </>
            ),
          },
          { header: "In a workflow", cell: (p) => <Text variant="code">runs-on: {runsOn(p.name)}</Text> },
          {
            header: "Machine",
            className: "whitespace-nowrap tabular-nums",
            cell: (p) => (
              <>
                {p.cpu} vCPU · {formatMemory(p.memoryMb)} · {p.diskGb} GB disk
                <Text variant="meta" className="block">
                  {p.arch === "either" ? "arm64 or amd64" : p.arch}
                </Text>
              </>
            ),
          },
          { header: "Time limit", className: "whitespace-nowrap tabular-nums", cell: (p) => `${p.maxJobMinutes} min` },
          {
            header: "Image",
            className: "max-w-56",
            cell: (p) => (
              <>
                <span className="block" title={p.builtAt ?? undefined}>
                  {p.builtAt ? `Built ${fromNow(p.builtAt)}` : "Never built"}
                </span>
                <Text variant="meta" className="block truncate" title={p.image || undefined}>
                  {[p.runnerVersion, p.image].filter(Boolean).join(" · ") || "—"}
                </Text>
              </>
            ),
          },
          {
            header: <span className="sr-only">Actions</span>,
            className: "w-24",
            cell: (p) => (
              <div className="flex justify-end gap-0.5">
                <ProfileDialog
                  profile={p}
                  trigger={
                    <Button variant="ghost" size="icon-sm" aria-label={`Edit ${p.name}`} title="Edit">
                      <Pencil />
                    </Button>
                  }
                />
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={`Delete ${p.name}`}
                  title="Delete"
                  disabled={del.isPending}
                  className="text-muted-foreground hover:text-destructive"
                  onClick={() => void del.run(p.name)}
                >
                  <Trash2 />
                </Button>
              </div>
            ),
          },
        ]}
      />
    </PageLayout>
  );
}
