import { useState } from "react";
import { Cloud, KeyRound, Loader2, Plus, Trash2 } from "lucide-react";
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
import { Checkbox } from "@groot/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@groot/ui/dialog";
import { Input } from "@groot/ui/input";
import { Label } from "@groot/ui/label";
import { StatusBadge } from "@groot/ui/status-badge";
import { Text } from "@groot/ui/typography";
import { Section } from "@groot/shell/components/layout/Section";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useRepos, useSessions } from "@/lib/tinyCi";
import { CopyField } from "@/components/copy";
import { formatDateTime, fromNow } from "@/lib/format";
import type { CloudSession, SessionKey } from "@/lib/types";

/** Coding agents' own machines, attached to run their pull request's jobs. */
export function CloudSessions() {
  const { data, isLoading, isError } = useSessions();
  const sessions = data?.sessions ?? [];
  const sessionKeys = data?.keys ?? [];

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <Cloud className="size-4" /> Cloud sessions
        </CardTitle>
        <CardDescription>
          A Claude cloud session can run its own pull request&apos;s jobs on its own machine.
        </CardDescription>
        <CardAction>
          <NewKeyDialog />
        </CardAction>
      </CardHeader>
      <CardContent className="space-y-6">
        {isError ? (
          <Alert>
            <AlertDescription>Could not load the cloud sessions.</AlertDescription>
          </Alert>
        ) : isLoading ? (
          <Text variant="meta">Loading…</Text>
        ) : (
          <>
            <Section title="Attached now" meta={`${sessions.length}`}>
              {sessions.length ? (
                <ul className="divide-y rounded-xl border">
                  {sessions.map((s) => (
                    <SessionItem key={s.id} session={s} />
                  ))}
                </ul>
              ) : (
                <Text variant="meta" className="block">
                  None. A session attaches with <code>tiny-ci session start</code> on its pull
                  request&apos;s branch.
                </Text>
              )}
            </Section>
            <Section title="Session keys" meta={`${sessionKeys.length}`}>
              {sessionKeys.length ? (
                <ul className="divide-y rounded-xl border">
                  {sessionKeys.map((k) => (
                    <KeyItem key={k.id} sessionKey={k} />
                  ))}
                </ul>
              ) : (
                <Text variant="meta" className="block">
                  No keys yet. A key lets a machine attach for the repositories you choose, and
                  nothing else.
                </Text>
              )}
            </Section>
          </>
        )}
      </CardContent>
    </Card>
  );
}

function SessionItem({ session }: { session: CloudSession }) {
  const badge = !session.online
    ? ({ status: "warning", label: "reconnecting" } as const)
    : session.busy
      ? ({ status: "running", label: "running a job" } as const)
      : ({ status: "success", label: "ready" } as const);
  return (
    <li className="flex flex-wrap items-center gap-x-4 gap-y-1.5 px-4 py-2.5">
      <span className="min-w-0 break-all font-mono text-sm">{session.repo}</span>
      <Text variant="code" tone="muted" className="min-w-0 break-all">
        {session.branch}
      </Text>
      <Text variant="meta" title={formatDateTime(session.attachedAt)}>
        attached {fromNow(session.attachedAt)} with {session.keyName}
      </Text>
      <div className="ml-auto">
        <StatusBadge status={badge.status} label={badge.label} />
      </div>
    </li>
  );
}

function KeyItem({ sessionKey }: { sessionKey: SessionKey }) {
  const revoke = useAction(() => tinyCi.revokeSessionKey(sessionKey.id), {
    confirm: {
      title: `Revoke ${sessionKey.name}?`,
      description:
        "Sessions attached with this key are detached at once, and their waiting jobs run on your other hosts. This cannot be undone.",
      confirmLabel: "Revoke key",
      destructive: true,
    },
    success: `Revoked ${sessionKey.name}`,
    errorTitle: "Could not revoke the key",
    fallback: "Unable to revoke the session key",
    invalidate: [keys.sessions],
  });
  return (
    <li className="flex flex-wrap items-center gap-x-4 gap-y-1.5 px-4 py-2.5">
      <span className="text-sm font-medium">{sessionKey.name}</span>
      <Text variant="code" tone="muted" className="min-w-0 break-all">
        {sessionKey.repos.join(", ") || "no repositories left"}
      </Text>
      <Text variant="meta">
        {sessionKey.lastUsedAt ? `used ${fromNow(sessionKey.lastUsedAt)}` : "never used"}
      </Text>
      <Button
        variant="ghost"
        size="icon-sm"
        className="ml-auto text-muted-foreground hover:text-destructive"
        aria-label={`Revoke ${sessionKey.name}`}
        title="Revoke"
        disabled={revoke.isPending}
        onClick={() => void revoke.run()}
      >
        {revoke.isPending ? <Loader2 className="animate-spin" /> : <Trash2 />}
      </Button>
    </li>
  );
}

/** Create a key; it is shown once, in the same dialog. */
function NewKeyDialog() {
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("Claude cloud");
  const [repoIds, setRepoIds] = useState<number[]>([]);
  const [created, setCreated] = useState<string | null>(null);
  const { data } = useRepos();
  const repos = data?.repos ?? [];

  const create = useAction(
    (v: { name: string; repoIds: number[] }) => tinyCi.createSessionKey(v),
    {
      success: "Session key created",
      errorTitle: "Could not create the key",
      fallback: "Unable to create the session key",
      invalidate: [keys.sessions],
      onSuccess: (res) => setCreated(res.key),
    },
  );
  const onOpenChange = (next: boolean) => {
    setOpen(next);
    if (!next) {
      setCreated(null);
      setRepoIds([]);
    }
  };
  const switchedOff = repos.filter((r) => repoIds.includes(r.id) && !r.allowSessions);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogTrigger
        render={
          <Button variant="outline" size="sm">
            <Plus />
            New key
          </Button>
        }
      />
      <DialogContent>
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <KeyRound className="size-4" /> New session key
          </DialogTitle>
          <DialogDescription>
            Lets a cloud session attach for these repositories and read their job results.
          </DialogDescription>
        </DialogHeader>
        {created ? (
          <div className="space-y-4">
            <CopyField value={created} what="Session key" />
            <Text variant="meta" className="block">
              Copy it now: it is not shown again. Save it in the cloud environment as a network
              secret for <code>{window.location.host}</code>, type Bearer.
            </Text>
            <Button className="w-full" size="lg" onClick={() => onOpenChange(false)}>
              Done
            </Button>
          </div>
        ) : (
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault();
              if (name.trim() && repoIds.length) void create.run({ name: name.trim(), repoIds });
            }}
          >
            <div className="space-y-2">
              <Label htmlFor="session-key-name">Name</Label>
              <Input
                id="session-key-name"
                value={name}
                maxLength={60}
                autoComplete="off"
                onChange={(e) => setName(e.target.value)}
              />
            </div>
            <fieldset className="space-y-2">
              <legend className="text-sm font-medium">Repositories</legend>
              <div className="max-h-60 space-y-2 overflow-y-auto rounded-xl border p-3">
                {repos.map((repo) => (
                  <Label key={repo.id} className="flex items-center gap-2 font-mono text-sm">
                    <Checkbox
                      checked={repoIds.includes(repo.id)}
                      onCheckedChange={(on) =>
                        setRepoIds((ids) =>
                          on ? [...ids, repo.id] : ids.filter((id) => id !== repo.id),
                        )
                      }
                    />
                    {repo.fullName}
                  </Label>
                ))}
                {!repos.length ? <Text variant="meta">No repositories installed yet.</Text> : null}
              </div>
            </fieldset>
            {switchedOff.length ? (
              <Text variant="meta" tone="warning" className="block">
                Also turn on “Cloud sessions” on the Repositories page for{" "}
                {switchedOff.map((r) => r.fullName).join(", ")}.
              </Text>
            ) : null}
            <Button
              type="submit"
              size="lg"
              className="w-full"
              disabled={!name.trim() || !repoIds.length || create.isPending}
            >
              {create.isPending ? <Loader2 className="animate-spin" /> : <Plus />}
              Create key
            </Button>
          </form>
        )}
      </DialogContent>
    </Dialog>
  );
}
