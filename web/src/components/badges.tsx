import { Badge } from "@groot/ui/badge";
import { cn } from "@groot/ui/lib/utils";
import type { Conclusion, JobState } from "@/lib/types";

/**
 * tiny-ci's job states, rendered as a pill the same shape as the kit's
 * StatusBadge (dot + label on a tinted Badge, tokens only). Built on `Badge`
 * instead of `StatusBadge` for one reason: the running state's dot pulses,
 * which needs ownership of the dot element itself.
 */
interface StateStyle {
  dot: string;
  text: string;
  bg: string;
  /** The running dot pulses; everything else rests. */
  pulse?: boolean;
}

function stateStyle(state: JobState, conclusion: Conclusion): StateStyle {
  switch (state) {
    case "queued":
    case "waiting":
      return { dot: "bg-warning", text: "text-warning", bg: "bg-warning/10" };
    case "routed":
    case "provisioning":
    case "runner_online":
      return { dot: "bg-info", text: "text-info", bg: "bg-info/10" };
    case "running":
      return { dot: "bg-success", text: "text-info", bg: "bg-info/10", pulse: true };
    case "completed":
      switch (conclusion) {
        case "success":
          return { dot: "bg-success", text: "text-success", bg: "bg-success/10" };
        case "failure":
        case "timed_out":
        case "startup_failure":
          return { dot: "bg-destructive", text: "text-destructive", bg: "bg-destructive/10" };
        case "cancelled":
          return { dot: "bg-muted-foreground", text: "text-muted-foreground", bg: "bg-muted/40" };
        default:
          return { dot: "bg-muted-foreground", text: "text-muted-foreground", bg: "bg-muted/40" };
      }
    case "failed":
      return { dot: "bg-destructive", text: "text-destructive", bg: "bg-destructive/10" };
    default:
      // refused, cleaned: the job is done and will not run.
      return { dot: "bg-muted-foreground", text: "text-muted-foreground", bg: "bg-muted/40" };
  }
}

const STATE_LABELS: Record<JobState, string> = {
  queued: "queued",
  waiting: "waiting",
  routed: "routed",
  provisioning: "provisioning",
  runner_online: "runner online",
  running: "running",
  completed: "completed",
  cleaned: "cleaned",
  refused: "refused",
  failed: "failed",
};

/** Human label for a state, shared by the table and the detail timeline. */
export const jobStateLabel = (state: string): string =>
  STATE_LABELS[state as JobState] ?? state.replaceAll("_", " ");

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

export function JobStateBadge({
  state,
  conclusion,
  className,
}: {
  state: JobState;
  conclusion: Conclusion;
  className?: string;
}) {
  const { dot, text, bg, pulse } = stateStyle(state, conclusion);
  return (
    <Badge variant="secondary" className={cn(bg, text, "font-mono", className)}>
      <span className={cn("size-1.5 rounded-full", dot, pulse && "animate-pulse")} />
      {jobStateLabel(state)}
    </Badge>
  );
}

/** The `runs-on` label a workflow asks for, as a mono chip. */
export function ProfileBadge({ profile, className }: { profile: string; className?: string }) {
  const label = profile ? `tiny-ci-${profile}` : "tiny-ci";
  return (
    <Badge variant="outline" className={cn("font-mono", className)} title={`runs-on: ${label}`}>
      {label}
    </Badge>
  );
}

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

/** CPU architecture a backend/profile provides or prefers. */
export function ArchBadge({ arch, className }: { arch: string; className?: string }) {
  return (
    <Badge
      variant="outline"
      className={cn("font-mono text-muted-foreground", className)}
      title={`Architecture: ${arch}`}
    >
      {arch}
    </Badge>
  );
}

/** Backend kind, spelled the way the dashboard talks about them. */
export function BackendKindBadge({ kind, className }: { kind: string; className?: string }) {
  const label = kind === "exedev" ? "exe.dev sandbox" : "Mac mini";
  return (
    <Badge variant="secondary" className={className}>
      {label}
    </Badge>
  );
}
