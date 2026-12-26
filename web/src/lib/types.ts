// Wire types for /api/v1: the payloads srv/wire.go sends. Each interface
// here has a Go twin there, and srv/wire_test.go fails when their field
// names drift apart — change both together. The envelope is the groot shell's
// ({success, data} / {success: false, error}), so the vendored shell's
// API client works unchanged.

// ---- jobs ----

export type JobState =
  | "queued"
  | "waiting"
  | "routed"
  | "provisioning"
  | "runner_online"
  | "running"
  | "completed"
  | "cleaned"
  | "refused"
  | "failed";

export type Conclusion =
  | ""
  | "success"
  | "failure"
  | "cancelled"
  | "timed_out"
  | "skipped"
  | "startup_failure"
  | "neutral"
  | "action_required"
  | "stale";

export type CacheMode = "read-write" | "read-only" | "none";

export interface Job {
  id: number;
  githubJobId: number;
  repo: string;
  runId: number;
  jobName: string;
  profile: string;
  state: JobState;
  /** Wait reason, refusal reason or failure note. */
  note: string;
  backend: string | null;
  runnerName: string;
  conclusion: Conclusion;
  cacheMode: CacheMode;
  cacheHit: boolean | null;
  queuedAt: string | null;
  startedAt: string | null;
  finishedAt: string | null;
  htmlUrl: string;
  headBranch: string;
  /** The workflow's event: push, pull_request, … */
  event: string;
  /** The fork a pull request came from; '' otherwise. */
  forkFullName: string;
  /** The runs-on label the relay returned, or the one-time label this job asked for. */
  runnerLabel: string;
}

export interface JobStats {
  queued: number;
  active: number;
  succeeded: number;
  failed: number;
}

export interface JobEvent {
  at: string;
  state: string;
  note: string;
}

export interface Instance {
  id: number;
  externalId: string;
  state: "provisioning" | "running" | "destroyed";
  exitCode: number | null;
  createdAt: string;
  destroyedAt: string | null;
}

export interface JobDetail extends Job {
  labels: string[];
  backendId: number | null;
  attempts: number;
  instance: Instance | null;
  events: JobEvent[];
}

// ---- router ----

export interface RouteBackend {
  backendId: number;
  /** 0 = the backend's own slot limit. */
  slots: number;
}

export interface Route {
  id: number;
  position: number;
  matchRepo: string;
  matchVisibility: "" | "public" | "private";
  matchProfile: string;
  backends: RouteBackend[];
  overflowWaitSeconds: number;
  strategy: "ordered" | "round_robin";
  providers: number[];
}

/** The rule editor's backend picker (GET /router carries it). */
export interface RouterBackend {
  id: number;
  name: string;
  kind: "exedev" | "sshgift" | "agent";
  arch: "arm64" | "amd64" | "either";
  slots: number;
}

// ---- backends ----

export interface AgentInfo {
  id: number;
  name: string;
  online: boolean;
  lastSeenAt: string | null;
  slots: number;
  inUse: number;
  version: string;
  vmTool: "ok" | "missing" | "broken" | "unknown";
}

export interface Backend {
  id: number;
  kind: "exedev" | "sshgift" | "agent";
  name: string;
  enabled: boolean;
  slots: number;
  arch: "arm64" | "amd64" | "either";
  health: { state: "ok" | "degraded" | "offline"; note: string };
  inUse: number;
  spendCapCents: number;
  spendCents: number;
  agents: AgentInfo[];
  /** exe.dev: whether an API token is stored (never the token itself). */
  hasToken: boolean;
}

// ---- cloud sessions ----

/** A coding agent's machine attached for one pull request branch. */
export interface CloudSession {
  id: number;
  repo: string;
  branch: string;
  host: string;
  keyName: string;
  online: boolean;
  busy: boolean;
  attachedAt: string;
  lastSeenAt: string;
}

/** A key a cloud session attaches with (never the key itself). */
export interface SessionKey {
  id: number;
  name: string;
  repos: string[];
  createdAt: string;
  lastUsedAt: string | null;
}

// ---- profiles ----

export interface Profile {
  name: string;
  description: string;
  arch: "arm64" | "amd64" | "either";
  cpu: number;
  memoryMb: number;
  diskGb: number;
  maxJobMinutes: number;
  image: string;
  runnerVersion: string;
  builtAt: string | null;
}

// ---- caches ----

export interface CacheRow {
  repoId: number;
  repo: string;
  backendId: number;
  backend: string;
  location: string;
  sizeBytes: number;
  hits: number;
  misses: number;
  lastWriteAt: string | null;
  lastUseAt: string | null;
}

// ---- repositories ----

export type ForkPolicy = "sandbox" | "refuse" | "allow";

export interface RepoRow {
  id: number;
  fullName: string;
  visibility: "public" | "private";
  forkPolicy: ForkPolicy;
  allowHost: boolean;
  /** Explicit opt-in for third-party ephemeral ssh.gift runners (public, secret-free repos only). */
  allowSshgift: boolean;
  /** Pull request jobs may run in the cloud session that opened them. */
  allowSessions: boolean;
  cacheWriteBranches: string[];
  allowedProfiles: string[];
  concurrencyLimit: number;
  defaultBranch: string;
  /** First fork PR job seen; unless forkPolicy is "allow", the repo is kept off the Mac. */
  forkSeenAt: string | null;
  /** Host switch on, but no routing rule would send this repo to the Mac ('' when fine). */
  hostRouteWarning: string;
  updatedAt: string;
}

// ---- github app ----

export interface Provider {
  id: number;
  slug: string;
  name: string;
  enabled: boolean;
  labels: Record<string, string>;
  monthlyMinuteCap: number;
  monthlyStartCap: number;
  dailyStartCap: number;
  concurrencyLimit: number;
  priority: number;
  weight: number;
  usageMinutes: number;
  usageStarts: number;
  usageDayStarts: number;
  preset: boolean;
  inUse: number;
}

export interface ProviderInput {
  name: string;
  slug?: string;
  enabled?: boolean;
  labels: Record<string, string>;
  monthlyMinuteCap?: number;
  monthlyStartCap?: number;
  dailyStartCap?: number;
  concurrencyLimit?: number;
  priority?: number;
  weight?: number;
}

export interface GithubStatus {
  connected: boolean;
  appId: number | null;
  slug: string;
  /** GitHub URL to install (or reconnect) the app; '' while unconnected. */
  installUrl: string;
  /** false when the server's public base URL cannot work for a GitHub App. */
  baseUrlOk: boolean;
  /** Why, when baseUrlOk is false. */
  baseUrlProblem?: string;
}

// ---- request bodies (mutations) ----

export interface RouteInput {
  matchRepo: string;
  matchVisibility: "" | "public" | "private";
  matchProfile: string;
  backends: RouteBackend[];
  overflowWaitSeconds: number;
  strategy?: "ordered" | "round_robin";
  providers?: number[];
}

export interface BackendInput {
  name: string;
  kind: "exedev" | "sshgift" | "agent";
  slots?: number;
  arch?: "arm64" | "amd64" | "either";
  spendCapCents?: number;
  /** exe.dev API token, only when creating/reconnecting an exedev backend. */
  token?: string;
}

export interface SessionKeyInput {
  name: string;
  repoIds: number[];
}

export interface ProfileInput {
  description?: string;
  arch?: "arm64" | "amd64" | "either";
  cpu?: number;
  memoryMb?: number;
  diskGb?: number;
  maxJobMinutes?: number;
  image?: string;
}

export interface RepoInput {
  forkPolicy?: ForkPolicy;
  allowHost?: boolean;
  allowSshgift?: boolean;
  allowSessions?: boolean;
  cacheWriteBranches?: string[];
  allowedProfiles?: string[];
  concurrencyLimit?: number;
}
