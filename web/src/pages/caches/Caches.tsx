import { Database, Eraser } from "lucide-react";
import { Button } from "@groot/ui/button";
import { Text } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useCaches } from "@/lib/tinyCi";
import { ProgressBar } from "@/components/progress";
import { formatBytes, formatDateTime, fromNow } from "@/lib/format";
import { TableCard } from "@/components/TableCard";
import type { CacheRow } from "@/lib/types";

export function Caches() {
  const { data, isLoading, error, refetch } = useCaches();

  const clear = useAction((row: CacheRow) => tinyCi.deleteCache(row.repoId, row.backendId), {
    confirm: (row) => ({
      title: "Clear this cache?",
      description: `${row.repo} on ${row.backend}: ${formatBytes(row.sizeBytes)} of dependencies. The next trusted build starts cold and rebuilds it. This cannot be undone.`,
      confirmLabel: "Clear cache",
      destructive: true,
    }),
    success: (_, row) => `Cleared ${row.repo} on ${row.backend}`,
    errorTitle: "Could not clear the cache",
    fallback: "Unable to clear the cache",
    invalidate: [keys.caches],
  });

  return (
    <PageLayout
      title="Caches"
      description="Per-repo dependency caches mounted into every job VM. Trusted builds write them; everything else reads."
      maxWidth="6xl"
    >
      <TableCard
        rows={data?.caches}
        rowKey={(c) => `${c.repoId}-${c.backendId}`}
        isLoading={isLoading}
        error={error}
        onRetry={() => void refetch()}
        empty={{
          icon: Database,
          title: "No caches yet",
          description: "Caches appear here once a trusted job finishes on a repository and saves its downloads.",
        }}
        columns={[
          {
            header: "Repository",
            className: "max-w-80",
            cell: (c) => (
              <>
                <span className="block truncate font-medium">{c.repo}</span>
                <Text variant="meta" className="block">
                  on {c.backend}
                </Text>
              </>
            ),
          },
          { header: "Size", className: "text-right tabular-nums", cell: (c) => formatBytes(c.sizeBytes) },
          { header: "Hit rate", className: "w-52", cell: (c) => <HitRate hits={c.hits} misses={c.misses} /> },
          { header: "Last write", cell: (c) => <When at={c.lastWriteAt} /> },
          { header: "Last use", cell: (c) => <When at={c.lastUseAt} /> },
          {
            header: <span className="sr-only">Actions</span>,
            className: "w-24 text-right",
            cell: (c) => (
              <Button
                variant="ghost"
                size="sm"
                className="text-muted-foreground hover:text-destructive"
                disabled={clear.isPending}
                onClick={() => void clear.run(c)}
              >
                <Eraser />
                Clear
              </Button>
            ),
          },
        ]}
      />
      <Text variant="meta" className="block">
        Caches unused for 14 days are deleted; least recently used repositories are evicted first
        when a cap is hit.
      </Text>
    </PageLayout>
  );
}

function When({ at }: { at: string | null }) {
  return (
    <Text variant="meta" className="whitespace-nowrap" title={at ? formatDateTime(at) : undefined}>
      {at ? fromNow(at) : "never"}
    </Text>
  );
}

function HitRate({ hits, misses }: { hits: number; misses: number }) {
  const total = hits + misses;
  if (!total)
    return (
      <Text variant="meta" className="block">
        no traffic yet
      </Text>
    );
  const pct = (hits / total) * 100;
  return (
    <div className="space-y-1">
      <ProgressBar value={pct} tone="primary" />
      <Text variant="meta" className="block tabular-nums">
        {Math.round(pct)}% · {hits} hits / {total}
      </Text>
    </div>
  );
}
