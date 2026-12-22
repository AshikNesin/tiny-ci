import { Badge } from "@groot/ui/badge";
import { cn } from "@groot/ui/lib/utils";
import type { JobState } from "@/lib/types";

/** The scheduler's states as the steps of a job's story. */
const STATE_LABELS: Record<JobState, string> = {
  queued: "Queued",
  waiting: "Waiting for a host",
  routed: "Host chosen",
  provisioning: "Starting a machine",
  runner_online: "Machine ready, waiting for GitHub",
  running: "Running",
  completed: "Finished",
  cleaned: "Machine deleted",
  refused: "Refused",
  failed: "Failed",
};

export const jobStateLabel = (state: string): string => {
  const words = STATE_LABELS[state as JobState] ?? state.replaceAll("_", " ");
  return words.charAt(0).toUpperCase() + words.slice(1);
};

/** Dot colour for a state (or a note-only timeline event like `provision_failed`). */
const STATE_DOTS: Record<string, string> = {
  queued: "bg-warning",
  waiting: "bg-warning",
  routed: "bg-info",
  provisioning: "bg-info",
  runner_online: "bg-info",
  running: "bg-success",
  completed: "bg-success",
  cleaned: "bg-muted-foreground",
  refused: "bg-muted-foreground",
  failed: "bg-destructive",
};
export const jobStateDot = (state: string): string =>
  STATE_DOTS[state] ?? "bg-muted-foreground";

/** Repo visibility: public reads amber (untrusted placement), private muted. */
export function VisibilityBadge({
  visibility,
  className,
}: {
  visibility: "public" | "private";
  className?: string;
}) {
  if (visibility === "public")
    return (
      <Badge className={cn("bg-warning/10 text-warning", className)} title="Public repository">
        public
      </Badge>
    );
  return (
    <Badge
      variant="secondary"
      className={cn("text-muted-foreground", className)}
      title="Private repository"
    >
      private
    </Badge>
  );
}
