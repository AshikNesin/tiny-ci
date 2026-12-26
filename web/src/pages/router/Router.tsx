import { Fragment } from "react";
import {
  ArrowRight,
  Box,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  Monitor,
  Pencil,
  RotateCcw,
  Route,
  Trash2,
} from "lucide-react";
import { Button } from "@groot/ui/button";
import { Card } from "@groot/ui/card";
import { EmptyState, ErrorState } from "@groot/ui/empty-state";
import { SkeletonList } from "@groot/ui/loading-skeleton";
import { Text, monoClass } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useRouter } from "@/lib/tinyCi";
import { formatDuration } from "@/lib/format";
import { runsOn } from "@/lib/jobs";
import type { Route as RouteRule } from "@/lib/types";
import { RouteDialog } from "./RouteDialog";

export function Router() {
  const { data, isLoading, isError, refetch } = useRouter();
  const routes = data?.routes ?? [];
  const backends = data?.backends ?? [];
  const providers = data?.providers ?? [];

  const del = useAction((id: number) => tinyCi.deleteRoute(id), {
    confirm: (id) => {
      const rule = routes.find((r) => r.id === id);
      return {
        title: "Delete this rule?",
        description: `Jobs matching ${
          rule ? describeMatch(rule) : "this rule"
        } fall through to the next rule, or wait if none matches. This cannot be undone.`,
        confirmLabel: "Delete rule",
        destructive: true,
      };
    },
    success: "Rule deleted",
    errorTitle: "Could not delete the rule",
    fallback: "Unable to delete the routing rule",
    invalidate: [keys.router],
  });

  const move = useAction(
    (v: { id: number; direction: "up" | "down" }) => tinyCi.moveRoute(v.id, v.direction),
    {
      errorTitle: "Could not move the rule",
      fallback: "Unable to reorder the rules",
      invalidate: [keys.router],
    },
  );

  return (
    <PageLayout
      title="Router"
      description="Which host runs which job. Rules are read from the top; within a rule, hosts are tried in order."
      actions={<RouteDialog backends={backends} providers={providers} />}
      maxWidth="6xl"
    >
      <Card className="overflow-hidden p-0">
        {isLoading ? (
          <SkeletonList rows={3} secondaryLine />
        ) : isError ? (
          <ErrorState
            title="Failed to load the router"
            description="The control plane did not answer. Check it is running, then retry."
            action={
              <Button variant="outline" size="sm" onClick={() => void refetch()}>
                <RotateCcw />
                Retry
              </Button>
            }
          />
        ) : !routes.length ? (
          <EmptyState
            icon={Route}
            title="No rules yet"
            description="Every queued job waits until a rule says where it may run. Start with the default: private repositories on your Mac, public ones on exe.dev."
            action={<RouteDialog backends={backends} providers={providers} />}
          />
        ) : (
          <ol className="divide-y divide-border">
            {routes.map((route, i) => (
              <li
                key={route.id}
                className="group flex flex-wrap items-center gap-x-4 gap-y-3 px-4 py-3.5 transition-colors hover:bg-muted/40 sm:px-5"
              >
                <span className="flex size-6 shrink-0 items-center justify-center rounded-full bg-muted text-xs font-semibold text-muted-foreground tabular-nums">
                  {i + 1}
                </span>

                <div className="min-w-0 basis-48 max-sm:flex-1">
                  <span className={cn("block truncate text-sm font-medium", route.matchRepo && monoClass)}>
                    {route.matchRepo || "Any repository"}
                  </span>
                  <Text variant="meta" className="block truncate">
                    {[route.matchVisibility, route.matchProfile && `runs-on: ${runsOn(route.matchProfile)}`, route.strategy === "round_robin" ? "round-robin" : "ordered"]
                      .filter(Boolean)
                      .join(" · ") || "every job"}
                  </Text>
                </div>

                <div className="order-last flex min-w-0 basis-full flex-wrap items-center gap-1.5 sm:order-none sm:flex-1 sm:basis-0">
                  <ArrowRight className="mx-1 size-4 shrink-0 text-muted-foreground" aria-label="runs on" />
                  {route.backends.map((rb, idx) => {
                    const backend = backends.find((b) => b.id === rb.backendId);
                    return (
                      <Fragment key={rb.backendId}>
                        {idx > 0 ? (
                          <span
                            className="flex items-center gap-1 px-0.5 text-xs whitespace-nowrap text-muted-foreground"
                            title="How long a job waits for the host before it, when that one is full"
                          >
                            <ChevronRight className="size-3.5" />
                            {route.overflowWaitSeconds
                              ? `after ${formatDuration(route.overflowWaitSeconds * 1000)}`
                              : "if full"}
                            <ChevronRight className="size-3.5" />
                          </span>
                        ) : null}
                        <span
                          className="inline-flex h-7 items-center gap-1.5 rounded-lg border bg-background px-2.5 text-sm whitespace-nowrap"
                          title={rb.slots ? `This rule's own limit is ${rb.slots}; the host has ${backend?.slots ?? "?"} slots` : undefined}
                        >
                          {backend?.kind === "agent" ? (
                            <Monitor className="size-3.5 text-muted-foreground" />
                          ) : (
                            <Box className="size-3.5 text-muted-foreground" />
                          )}
                          {backend?.name ?? `#${rb.backendId}`}
                          <span className="text-xs text-muted-foreground tabular-nums">
                            {(backend && Math.min(rb.slots || backend.slots, backend.slots)) ?? "?"} slots
                          </span>
                        </span>
                      </Fragment>
                    );
                  })}
                </div>

                <div className="flex shrink-0 items-center gap-0.5 transition-opacity focus-within:opacity-100 group-hover:opacity-100 sm:opacity-60">
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label="Move rule up"
                    title="Move up"
                    disabled={i === 0 || move.isPending}
                    onClick={() => void move.run({ id: route.id, direction: "up" })}
                  >
                    <ChevronUp />
                  </Button>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label="Move rule down"
                    title="Move down"
                    disabled={i === routes.length - 1 || move.isPending}
                    onClick={() => void move.run({ id: route.id, direction: "down" })}
                  >
                    <ChevronDown />
                  </Button>
                  <RouteDialog
                    route={route}
                    backends={backends}
                    providers={providers}
                    trigger={
                      <Button variant="ghost" size="icon-sm" aria-label="Edit rule" title="Edit">
                        <Pencil />
                      </Button>
                    }
                  />
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    aria-label="Delete rule"
                    title="Delete"
                    disabled={del.isPending}
                    className="text-muted-foreground hover:text-destructive"
                    onClick={() => void del.run(route.id)}
                  >
                    <Trash2 />
                  </Button>
                </div>
              </li>
            ))}
          </ol>
        )}
      </Card>

      <Text variant="meta" className="block">
        The first rule that matches a job wins. Offline or repeatedly failing hosts are skipped. A
        pull request with its own cloud session attached runs there, before any rule.
      </Text>
    </PageLayout>
  );
}

function describeMatch(route: RouteRule): string {
  const parts = [route.matchRepo || "any repository"];
  if (route.matchVisibility) parts.push(route.matchVisibility);
  if (route.matchProfile) parts.push(`profile ${route.matchProfile}`);
  return parts.join(", ");
}
