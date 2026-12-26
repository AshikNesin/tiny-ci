import { useQuery } from "@tanstack/react-query";
import { apiClient } from "@groot/shell/lib/api";
import type {
  Backend,
  BackendInput,
  CacheRow,
  CloudSession,
  GithubStatus,
  Job,
  JobDetail,
  JobStats,
  Profile,
  ProfileInput,
  RepoInput,
  Provider,
  ProviderInput,
  RepoRow,
  Route,
  RouteInput,
  RouterBackend,
  SessionKey,
  SessionKeyInput,
} from "./types";

/**
 * Every call the UI makes, typed, over the vendored shell's apiClient (which
 * unwraps the /api/v1 envelope and signs the UI out on SESSION_INVALID).
 *
 * Response wrapper types not in types.ts (the wire contract) are declared
 * here: they are what the endpoint's JSON object wraps the payload in.
 */

// ---- response shapes ----

export interface JobsResponse {
  jobs: Job[];
  stats: JobStats;
}

export interface JobDetailResponse {
  job: JobDetail;
}

export interface RouterResponse {
  routes: Route[];
  backends: RouterBackend[];
  providers: Provider[];
}

/**
 * POST /backends' response. The Go handler answers `{backendId, joinCode}` —
 * `joinCode` is set only for an agent backend ("" for exe.dev). Typed as
 * sent; nothing in the UI needs the full Backend row back.
 */
export interface BackendResponse {
  backendId: number;
  joinCode: string;
}

/**
 * PATCH /backends/{id} body: the wire contract's BackendInput plus the
 * enable/disable switch the Backend row carries (`enabled`).
 */
export type BackendPatch = Partial<BackendInput> & { enabled?: boolean };

export interface SessionsResponse {
  sessions: CloudSession[];
  keys: SessionKey[];
}

export interface GithubStatusResponse {
  status: GithubStatus;
}

export type GithubStatusInfo = GithubStatus;

/** How many jobs the live list holds, and the Overview (the most the server sends). */
export const JOBS_LIMIT = 200;
export const HISTORY_LIMIT = 500;

// ---- query keys, one place: actions invalidate these ----

export const keys = {
  jobs: ["jobs"] as const,
  jobHistory: ["job-history"] as const,
  job: (id: number) => ["jobs", id] as const,
  router: ["router"] as const,
  backends: ["backends"] as const,
  providers: ["providers"] as const,
  sessions: ["sessions"] as const,
  profiles: ["profiles"] as const,
  caches: ["caches"] as const,
  repos: ["repos"] as const,
  github: ["github"] as const,
};

export const tinyCi = {
  // ---- jobs ----
  listJobs: (limit: number) => apiClient.get<JobsResponse>("/jobs", { limit }),
  getJob: (id: number) => apiClient.get<JobDetailResponse>(`/jobs/${id}`),

  // ---- router ----
  getRouter: () => apiClient.get<RouterResponse>("/router"),
  createRoute: (input: RouteInput) => apiClient.post<{ route: Route }>("/router", input),
  updateRoute: (id: number, input: RouteInput) =>
    apiClient.patch<{ route: Route }>(`/router/${id}`, input),
  deleteRoute: (id: number) => apiClient.delete(`/router/${id}`),
  moveRoute: (id: number, direction: "up" | "down") =>
    apiClient.post<{ routes: Route[] }>(`/router/${id}/move`, { direction }),

  // ---- backends ----
  listBackends: () => apiClient.get<{ backends: Backend[] }>("/backends"),
  createBackend: (input: BackendInput) =>
    apiClient.post<BackendResponse>("/backends", input),
  /** A partial patch: enable/disable, token reconnects, slots, spend cap. */
  updateBackend: (id: number, input: BackendPatch) =>
    apiClient.patch<{ ok: boolean }>(`/backends/${id}`, input),
  deleteBackend: (id: number) => apiClient.delete(`/backends/${id}`),
  newJoinCode: (id: number) => apiClient.post<{ code: string }>(`/backends/${id}/join-code`),

  // ---- providers ----
  listProviders: () => apiClient.get<{ providers: Provider[] }>("/providers"),
  createProvider: (input: ProviderInput) => apiClient.post<{ provider: Provider }>("/providers", input),
  updateProvider: (id: number, input: Partial<ProviderInput> & { enabled?: boolean }) =>
    apiClient.patch<{ ok: boolean }>(`/providers/${id}`, input),
  deleteProvider: (id: number) => apiClient.delete(`/providers/${id}`),

  // ---- cloud sessions ----
  listSessions: () => apiClient.get<SessionsResponse>("/sessions"),
  /** The answer is the only time the key itself is sent. */
  createSessionKey: (input: SessionKeyInput) =>
    apiClient.post<{ key: string }>("/session-keys", input),
  revokeSessionKey: (id: number) => apiClient.delete(`/session-keys/${id}`),

  // ---- profiles ----
  listProfiles: () => apiClient.get<{ profiles: Profile[] }>("/profiles"),
  createProfile: (name: string, input: ProfileInput) =>
    apiClient.post<{ name: string }>("/profiles", { name, ...input }),
  updateProfile: (name: string, input: ProfileInput) =>
    apiClient.patch<{ ok: boolean }>(`/profiles/${encodeURIComponent(name)}`, input),
  deleteProfile: (name: string) => apiClient.delete(`/profiles/${encodeURIComponent(name)}`),

  // ---- caches ----
  listCaches: () => apiClient.get<{ caches: CacheRow[] }>("/caches"),
  deleteCache: (repoId: number, backendId: number) =>
    apiClient.delete(`/caches/${repoId}/${backendId}`),

  // ---- repositories ----
  listRepos: () => apiClient.get<{ repos: RepoRow[] }>("/repos"),
  updateRepo: (id: number, input: RepoInput) => apiClient.patch<RepoRow>(`/repos/${id}`, input),

  // ---- github app ----
  getGithub: () => apiClient.get<GithubStatusResponse>("/github"),
  /** GitHub's "new app" URL (with state) plus the manifest to POST there. */
  githubManifest: () =>
    apiClient.post<{ url: string; manifest: object }>("/github/manifest"),
  /** The install URL (with state); opens GitHub's installation picker. */
  githubInstall: () => apiClient.post<{ url: string }>("/github/install"),
  githubDisconnect: () =>
    // The endpoint answers { disconnected: true }; emptyOk keeps a bare 200 valid too.
    apiClient.request<unknown>("POST", "/github/disconnect", { emptyOk: true }),

  // ---- admin password ----
  changePassword: (current: string, next: string) =>
    apiClient.post<Record<string, never>>("/settings/password", { current, next }),
};

// ---- hooks (poll intervals: jobs 2s, backends 5s, the rest 15s) ----

export const useJobs = () =>
  useQuery({ queryKey: keys.jobs, queryFn: () => tinyCi.listJobs(JOBS_LIMIT), refetchInterval: 2000 });

/** The longer list behind the Overview's figures: slower, so it costs little. */
export const useJobHistory = () =>
  useQuery({
    queryKey: keys.jobHistory,
    queryFn: () => tinyCi.listJobs(HISTORY_LIMIT),
    refetchInterval: 10_000,
  });

/** One job, kept fresh while `live`; the cached copy stays readable after. */
export const useJob = (id: number | null, live = true) =>
  useQuery({
    queryKey: keys.job(id ?? 0),
    queryFn: () => tinyCi.getJob(id as number),
    enabled: id !== null && live,
    refetchInterval: 2000,
  });

export const useRouter = () =>
  useQuery({ queryKey: keys.router, queryFn: tinyCi.getRouter, refetchInterval: 15000 });

export const useBackends = () =>
  useQuery({ queryKey: keys.backends, queryFn: tinyCi.listBackends, refetchInterval: 5000 });

export const useProviders = () =>
  useQuery({ queryKey: keys.providers, queryFn: tinyCi.listProviders, refetchInterval: 5000 });

export const useSessions = () =>
  useQuery({ queryKey: keys.sessions, queryFn: tinyCi.listSessions, refetchInterval: 5000 });

export const useProfiles = () =>
  useQuery({ queryKey: keys.profiles, queryFn: tinyCi.listProfiles, refetchInterval: 15000 });

export const useCaches = () =>
  useQuery({ queryKey: keys.caches, queryFn: tinyCi.listCaches, refetchInterval: 15000 });

export const useRepos = () =>
  useQuery({ queryKey: keys.repos, queryFn: tinyCi.listRepos, refetchInterval: 15000 });

export const useGithub = () => useQuery({ queryKey: keys.github, queryFn: tinyCi.getGithub });
