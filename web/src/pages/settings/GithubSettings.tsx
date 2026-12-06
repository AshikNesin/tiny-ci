import { useSearchParams } from "react-router-dom";
import { Cable, ExternalLink, GitBranch, Loader2, TriangleAlert, Unplug } from "lucide-react";
import { Alert, AlertDescription, AlertTitle } from "@groot/ui/alert";
import { Button } from "@groot/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@groot/ui/card";
import { SkeletonList } from "@groot/ui/loading-skeleton";
import { StatusBadge } from "@groot/ui/status-badge";
import { DataField, DataFields } from "@groot/ui/display";
import { Text, monoClass } from "@groot/ui/typography";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useGithub, type GithubStatusInfo } from "@/lib/tinyCi";

/**
 * GitHub's manifest flow takes a form POST from the browser: build the form
 * and submit it, so GitHub shows its "Create GitHub App" screen with the
 * manifest filled in. Nothing is pasted.
 */
function submitManifest(url: string, manifest: object) {
  const form = document.createElement("form");
  form.method = "post";
  form.action = url;
  const input = document.createElement("input");
  input.type = "hidden";
  input.name = "manifest";
  input.value = JSON.stringify(manifest);
  form.append(input);
  document.body.append(form);
  form.submit();
}

const CALLBACK_MESSAGES: Record<string, { tone: "success" | "error"; text: string }> = {
  manifest: {
    tone: "success",
    text: "GitHub App created. Install it on the repositories that should get tiny-ci runners.",
  },
  installed: {
    tone: "success",
    text: "Installation updated. Repositories appear on the Repositories page.",
  },
  error: { tone: "error", text: "GitHub could not finish the setup. Start again." },
};

/**
 * Settings → GitHub: register tiny-ci's own GitHub App with one confirm on
 * GitHub (manifest flow), install it on repositories, and disconnect it.
 * Ported from release-hub's GitHub settings — same flow, same server shape.
 */
export function GithubSettings() {
  const [params, setParams] = useSearchParams();
  const { data, isLoading } = useGithub();
  const callback = CALLBACK_MESSAGES[params.get("github") ?? ""];

  return (
    <div className="space-y-4">
      {callback ? (
        <Alert variant={callback.tone === "error" ? "destructive" : "default"}>
          {callback.tone === "error" ? <TriangleAlert /> : <GitBranch className="text-success" />}
          <AlertDescription className="flex w-full items-center justify-between gap-2">
            <span>{callback.text}</span>
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                params.delete("github");
                setParams(params, { replace: true });
              }}
            >
              Dismiss
            </Button>
          </AlertDescription>
        </Alert>
      ) : null}
      {isLoading || !data ? (
        <Card className="p-0">
          <SkeletonList rows={2} />
        </Card>
      ) : data.status.connected ? (
        <Connected status={data.status} />
      ) : (
        <Register status={data.status} />
      )}
    </div>
  );
}

function BaseUrlAlert({ problem }: { problem?: string }) {
  if (problem === undefined) return null;
  return (
    <Alert variant="destructive">
      <TriangleAlert />
      <AlertTitle>The public URL is not usable</AlertTitle>
      <AlertDescription>
        {problem || "GitHub needs to reach this server's public HTTPS URL for webhooks."}
      </AlertDescription>
    </Alert>
  );
}

function Register({ status }: { status: GithubStatusInfo }) {
  const create = useAction(() => tinyCi.githubManifest(), {
    errorTitle: "Could not start the GitHub setup",
    fallback: "Unable to start the GitHub setup",
    onSuccess: ({ url, manifest }) => submitManifest(url, manifest),
  });

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <Cable className="size-4" /> Connect GitHub
        </CardTitle>
        <CardDescription>
          Creates a private GitHub App owned by you, for this tiny-ci only. GitHub asks you to
          confirm once; then you install the app on your account or organisation and pick the
          repositories whose jobs should run here.
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        <BaseUrlAlert problem={status.baseUrlProblem} />
        <Button onClick={() => void create.run()} disabled={create.isPending}>
          {create.isPending ? <Loader2 className="animate-spin" /> : <ExternalLink />}
          Create GitHub App
        </Button>
        <Text variant="meta" className="block">
          The app gets only Metadata (read), Actions (read) and Administration (read and write, for
          its one-job runners). Webhooks arrive at{" "}
          <span className={monoClass}>{window.location.origin}/webhook</span> — tiny-ci verifies
          every signature.
        </Text>
      </CardContent>
    </Card>
  );
}

function Connected({ status }: { status: GithubStatusInfo }) {
  const install = useAction(() => tinyCi.githubInstall(), {
    errorTitle: "Could not open GitHub",
    fallback: "Unable to start the installation",
    onSuccess: ({ url }) => window.location.assign(url),
  });
  const disconnect = useAction(() => tinyCi.githubDisconnect(), {
    confirm: {
      title: "Disconnect the GitHub App?",
      description:
        "tiny-ci forgets the app's key: no new jobs arrive and installed repositories stop being watched. The app stays registered and installed on GitHub — delete it there too if you no longer need it.",
      confirmLabel: "Disconnect",
      destructive: true,
    },
    success: "GitHub App disconnected",
    errorTitle: "Could not disconnect",
    fallback: "Unable to disconnect",
    invalidate: [keys.github, keys.repos],
  });

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <Cable className="size-4" /> GitHub App
        </CardTitle>
        <CardDescription>
          Connected as <span className={monoClass}>{status.slug}</span>
          {status.appId ? <> · app id {status.appId}</> : null}. Install it on the repositories
          whose jobs should run here.
        </CardDescription>
        <CardAction>
          <StatusBadge status="success" label="Connected" />
        </CardAction>
      </CardHeader>
      <CardContent className="space-y-4">
        <BaseUrlAlert problem={status.baseUrlProblem} />
        <DataFields>
          <DataField label="App slug">
            <span className={monoClass}>{status.slug}</span>
          </DataField>
          <DataField label="App id">{status.appId ?? "—"}</DataField>
        </DataFields>
        <div className="flex flex-wrap gap-2">
          <Button onClick={() => void install.run()} disabled={install.isPending}>
            {install.isPending ? <Loader2 className="animate-spin" /> : <ExternalLink />}
            Install or choose repositories
          </Button>
          <Button
            variant="ghost"
            onClick={() => void disconnect.run()}
            disabled={disconnect.isPending}
            className="text-muted-foreground hover:text-destructive"
          >
            <Unplug /> Disconnect
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}
