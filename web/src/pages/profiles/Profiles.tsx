import { Boxes, Pencil, RotateCcw, Trash2 } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Card } from "@groot/ui/card";
import { EmptyState, ErrorState } from "@groot/ui/empty-state";
import { SkeletonTable } from "@groot/ui/loading-skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@groot/ui/table";
import { StatusBadge } from "@groot/ui/status-badge";
import { Text, monoClass } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useProfiles } from "@/lib/tinyCi";
import { formatMemory, fromNow } from "@/lib/format";
import type { Profile } from "@/lib/types";
import { ProfileDialog } from "./ProfileDialog";

export function Profiles() {
  const { data, isLoading, isError, refetch } = useProfiles();
  const profiles = data?.profiles ?? [];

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
      description="Named machine shapes workflows ask for with runs-on: tiny-ci (the default profile) or runs-on: tiny-ci-<name>. The dashboard decides where each one runs."
      actions={<ProfileDialog />}
      maxWidth="6xl"
    >
      <Card className="overflow-hidden p-0">
        {isLoading ? (
          <SkeletonTable columns={6} rows={4} />
        ) : isError ? (
          <ErrorState
            title="Failed to load profiles"
            description="The control plane did not answer. Check it is running, then retry."
            action={
              <Button variant="outline" size="sm" onClick={() => void refetch()}>
                <RotateCcw />
                Retry
              </Button>
            }
          />
        ) : !profiles.length ? (
          <EmptyState
            icon={Boxes}
            title="No profiles yet"
            description="The plain tiny-ci label needs one too: add a default shape plus any bigger builders."
            action={<ProfileDialog />}
          />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead>Description</TableHead>
                <TableHead>Arch</TableHead>
                <TableHead>Shape</TableHead>
                <TableHead>Max job</TableHead>
                <TableHead>Image</TableHead>
                <TableHead className="w-24" aria-label="Actions" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {profiles.map((profile) => (
                <ProfileRow key={profile.name} profile={profile} onDelete={del.run} deleting={del.isPending} />
              ))}
            </TableBody>
          </Table>
        )}
      </Card>
    </PageLayout>
  );
}

function ProfileRow({
  profile,
  onDelete,
  deleting,
}: {
  profile: Profile;
  onDelete: (name: string) => void;
  deleting: boolean;
}) {
  return (
    <TableRow>
      <TableCell>
        <span className="font-mono text-sm">{profile.name}</span>
        <Text variant="meta" className="block">
          runs-on: {profile.name === "default" ? "tiny-ci (or tiny-ci-default)" : `tiny-ci-${profile.name}`}
        </Text>
      </TableCell>
      <TableCell className="max-w-56">
        <span className="block truncate">{profile.description || "—"}</span>
      </TableCell>
      <TableCell>
        <Text variant="code" tone="muted">
          {profile.arch}
        </Text>
      </TableCell>
      <TableCell className="whitespace-nowrap tabular-nums">
        {profile.cpu} vCPU · {formatMemory(profile.memoryMb)} · {profile.diskGb} GB
      </TableCell>
      <TableCell className="whitespace-nowrap tabular-nums">{profile.maxJobMinutes}m</TableCell>
      <TableCell>
        {profile.builtAt ? (
          <div className="flex flex-col">
            <Text variant="code" tone="muted">
              {profile.runnerVersion || "runner"}
            </Text>
            <Text variant="meta" title={profile.builtAt}>
              built {fromNow(profile.builtAt)}
            </Text>
          </div>
        ) : (
          <StatusBadge status="pending" label="never built" />
        )}
        {profile.image ? (
          <Text variant="meta" className="block max-w-48 truncate" title={profile.image}>
            {profile.image}
          </Text>
        ) : null}
      </TableCell>
      <TableCell>
        <div className="flex justify-end gap-0.5">
          <ProfileDialog
            profile={profile}
            trigger={
              <Button variant="ghost" size="icon-sm" aria-label={`Edit ${profile.name}`} title="Edit">
                <Pencil />
              </Button>
            }
          />
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={`Delete ${profile.name}`}
            title="Delete"
            disabled={deleting}
            className="text-muted-foreground hover:text-destructive"
            onClick={() => onDelete(profile.name)}
          >
            <Trash2 />
          </Button>
        </div>
      </TableCell>
    </TableRow>
  );
}
