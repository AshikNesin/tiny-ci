import { ChevronDown, ChevronUp, Pencil, RotateCcw, Route, Trash2 } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Card } from "@groot/ui/card";
import { EmptyState, ErrorState } from "@groot/ui/empty-state";
import { SkeletonList } from "@groot/ui/loading-skeleton";
import { Badge } from "@groot/ui/badge";
import { Text, monoClass } from "@groot/ui/typography";
import { cn } from "@groot/ui/lib/utils";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useRouter } from "@/lib/tinyCi";
import { formatDuration } from "@/lib/format";
import type { Route as RouteRule } from "@/lib/types";
import { RouteDialog } from "./RouteDialog";

export function Router() {
  const { data, isLoading, isError, refetch } = useRouter();
  const routes = data?.routes ?? [];
  const backends = data?.backends ?? [];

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
      description="Ordered rules mapping repositories and profiles to backends. The first match wins; within a rule, backends are tried in order until one has a free slot."
      actions={<RouteDialog backends={backends} />}
      maxWidth="5xl"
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
            action={<RouteDialog backends={backends} />}
          />
        ) : (
          <ol className="divide-y divide-border">
            {routes.map((route, i) => (
              <li
                key={route.id}
                className="flex flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3 hover:bg-muted/40 sm:px-5"
              >
                <span className="flex size-6 shrink-0 items-center justify-center rounded-lg bg-muted text-xs font-semibold text-muted-foreground tabular-nums">
                  {route.position}
                </span>

                <div className="flex min-w-56 flex-1 flex-wrap items-center gap-1.5">
                  <span className={cn(monoClass, "text-sm")}>
                    {route.matchRepo || "any repo"}
                  </span>
                  {route.matchVisibility ? (
                    <Badge variant="secondary" className="text-muted-foreground">
                      {route.matchVisibility}
                    </Badge>
                  ) : null}
                  {route.matchProfile ? (
                    <Badge variant="outline" className="font-mono">
                      tiny-ci-{route.matchProfile}
                    </Badge>
                  ) : null}
                </div>

                <div className="flex flex-wrap items-center gap-1.5">
                  {route.backends.map((rb, idx) => {
                    const backend = backends.find((b) => b.id === rb.backendId);
                    return (
                      <Badge
                        key={`${route.id}-${rb.backendId}`}
                        variant="secondary"
                        className="gap-1.5"
                        title={
                          rb.slots
                            ? `Slot override: ${rb.slots} (backend default ${backend?.slots ?? "?"})`
                            : `Backend default slots: ${backend?.slots ?? "?"}`
                        }
                      >
                        {idx > 0 ? <span className="text-muted-foreground">→</span> : null}
                        {backend?.name ?? `#${rb.backendId}`}
                        {rb.slots ? <span className="text-muted-foreground">·{rb.slots}</span> : null}
                      </Badge>
                    );
                  })}
                </div>

                <div className="w-24 shrink-0">
                  <Text variant="meta" className="block">
                    {route.overflowWaitSeconds
                      ? `overflow ${formatDuration(route.overflowWaitSeconds * 1000)}`
                      : "overflow immediate"}
                  </Text>
                </div>

                <div className="flex shrink-0 items-center gap-0.5">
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
        A job waits with a reason when no backend in its rule has a free slot, then overflows after
        the wait. Offline or repeatedly failing backends are skipped.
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
