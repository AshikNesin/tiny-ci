import { Database, Eraser, RotateCcw } from "lucide-react";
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
import { Text, monoClass } from "@groot/ui/typography";
import { PageLayout } from "@groot/shell/components/layout/PageLayout";
import { useAction } from "@groot/shell/lib/feedback";
import { keys, tinyCi, useCaches } from "@/lib/tinyCi";
import { ProgressBar } from "@/components/progress";
import { formatBytes, fromNow } from "@/lib/format";
import type { CacheRow } from "@/lib/types";

export function Caches() {
  const { data, isLoading, isError, refetch } = useCaches();
  const caches = data?.caches ?? [];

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
      <Card className="overflow-hidden p-0">
        {isLoading ? (
          <SkeletonTable columns={6} rows={4} />
        ) : isError ? (
          <ErrorState
            title="Failed to load caches"
            description="The control plane did not answer. Check it is running, then retry."
            action={
              <Button variant="outline" size="sm" onClick={() => void refetch()}>
                <RotateCcw />
                Retry
              </Button>
            }
          />
        ) : !caches.length ? (
          <EmptyState
            icon={Database}
            title="No caches yet"
            description="Caches appear here once a trusted job finishes on a repository and saves its downloads."
          />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Repository</TableHead>
                <TableHead>Backend</TableHead>
                <TableHead className="text-right">Size</TableHead>
                <TableHead className="w-44">Hit rate</TableHead>
                <TableHead>Last write</TableHead>
                <TableHead>Last use</TableHead>
                <TableHead className="w-20" aria-label="Actions" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {caches.map((row) => (
                <TableRow key={`${row.repoId}-${row.backendId}`}>
                  <TableCell>
                    <span className="font-mono text-sm">{row.repo}</span>
                  </TableCell>
                  <TableCell>{row.backend}</TableCell>
                  <TableCell className="text-right tabular-nums">
                    {formatBytes(row.sizeBytes)}
                  </TableCell>
                  <TableCell>
                    <HitRate hits={row.hits} misses={row.misses} />
                  </TableCell>
                  <TableCell>
                    <Text variant="meta" title={row.lastWriteAt ?? undefined}>
                      {row.lastWriteAt ? fromNow(row.lastWriteAt) : "never"}
                    </Text>
                  </TableCell>
                  <TableCell>
                    <Text variant="meta" title={row.lastUseAt ?? undefined}>
                      {row.lastUseAt ? fromNow(row.lastUseAt) : "never"}
                    </Text>
                  </TableCell>
                  <TableCell>
                    <div className="flex justify-end">
                      <Button
                        variant="ghost"
                        size="sm"
                        className="text-muted-foreground hover:text-destructive"
                        disabled={clear.isPending}
                        onClick={() => void clear.run(row)}
                      >
                        <Eraser />
                        Clear
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Card>

      <Text variant="meta" className="block">
        Caches unused for 14 days are deleted; least recently used repositories are evicted first
        when a cap is hit. <span className={monoClass}>{caches.length}</span> total.
      </Text>
    </PageLayout>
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
      <ProgressBar value={pct} tone="success" />
      <Text variant="meta" className="block tabular-nums">
        {Math.round(pct)}% · {hits} hits / {total}
      </Text>
    </div>
  );
}
