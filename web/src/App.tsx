import { Suspense, lazy, useEffect, useMemo, type ReactNode } from "react";
import { BrowserRouter, Navigate, Route, Routes, useNavigate } from "react-router-dom";
import {
  Boxes,
  Database,
  FolderGit2,
  Play,
  Route as RouteIcon,
  Server,
  Settings as SettingsIcon,
  Workflow,
  ListChecks,
} from "lucide-react";
import { GrootUIProvider } from "@groot/ui/provider";
import { LoadingSpinner } from "@groot/ui/loading-spinner";
import { Layout } from "@groot/shell/components/Layout";
import { ProtectedRoute } from "@groot/shell/components/ProtectedRoute";
import type { CommandGroupEntry } from "@groot/shell/components/CommandPalette";
import {
  type NavDestination,
  type ShellConfig,
  ShellProvider,
} from "@groot/shell/lib/shell-config";
import { selectAuthStatus, useAuthStore } from "@groot/shell/store/auth";
import { useJobs } from "@/lib/tinyCi";
import { Login } from "@/pages/auth/Login";
import { Setup } from "@/pages/auth/Setup";
import { Jobs } from "@/pages/jobs/Jobs";

// Route-level code splitting: the Jobs page (the default) ships in the main
// chunk, the rest load on first visit.
const RouterPage = lazy(() => import("@/pages/router/Router").then((m) => ({ default: m.Router })));
const BackendsPage = lazy(() =>
  import("@/pages/backends/Backends").then((m) => ({ default: m.Backends })),
);
const ProfilesPage = lazy(() =>
  import("@/pages/profiles/Profiles").then((m) => ({ default: m.Profiles })),
);
const CachesPage = lazy(() => import("@/pages/caches/Caches").then((m) => ({ default: m.Caches })));
const RepositoriesPage = lazy(() =>
  import("@/pages/repos/Repositories").then((m) => ({ default: m.Repositories })),
);
const TinyCiSettingsPage = lazy(() =>
  import("@/pages/settings/TinyCiSettings").then((m) => ({ default: m.TinyCiSettingsPage })),
);

const pageFallback = (
  <div className="flex min-h-[50dvh] items-center justify-center">
    <LoadingSpinner size="md" />
  </div>
);

/** Every page with a place in the navigation: a route, a sidebar row and a ⌘K entry. */
const PAGES: Array<NavDestination & { element: ReactNode; path?: string }> = [
  { label: "Jobs", icon: ListChecks, to: "/jobs", primary: true, element: <Jobs /> },
  {
    label: "Router",
    icon: RouteIcon,
    to: "/router",
    primary: true,
    element: <RouterPage />,
  },
  {
    label: "Hosts",
    icon: Server,
    to: "/hosts",
    primary: true,
    element: <BackendsPage />,
  },
  {
    label: "Profiles",
    icon: Boxes,
    to: "/profiles",
    primary: true,
    element: <ProfilesPage />,
  },
  {
    label: "Caches",
    icon: Database,
    to: "/caches",
    primary: true,
    element: <CachesPage />,
  },
  {
    label: "Repositories",
    icon: FolderGit2,
    to: "/repos",
    primary: true,
    element: <RepositoriesPage />,
  },
  {
    label: "Settings",
    icon: SettingsIcon,
    to: "/settings",
    path: "/settings/*",
    fullPage: true,
    shortcut: "mod+,",
    element: <TinyCiSettingsPage />,
  },
];

const SHELL_CONFIG: ShellConfig = {
  brand: { label: "tiny-ci", icon: Workflow, to: "/jobs" },
  nav: PAGES,
};

/** Jobs are live first, the recently finished ones after. */
const LIVE_STATES = new Set(["queued", "waiting", "routed", "provisioning", "runner_online", "running"]);

/** The shell layout plus a ⌘K group that jumps straight to any recent job. */
function AppLayout() {
  const navigate = useNavigate();
  const signedIn = useAuthStore((s) => selectAuthStatus(s).status === "signedIn");
  const { data } = useJobs();
  const groups = useMemo<CommandGroupEntry[]>(() => {
    if (!signedIn) return [];
    const jobs = data?.jobs ?? [];
    if (!jobs.length) return [];
    const ordered = [
      ...jobs.filter((job) => LIVE_STATES.has(job.state)),
      ...jobs.filter((job) => !LIVE_STATES.has(job.state)),
    ].slice(0, 8);
    return [
      {
        heading: "Jobs",
        items: ordered.map((job) => ({
          id: `job:${job.id}`,
          label: `${job.repo} · ${job.jobName}`,
          icon: Play,
          description: job.note || `${job.state.replace(/_/g, " ")} · ${job.profile || "tiny-ci"}`,
          keywords: [job.repo, job.jobName, job.profile, job.backend ?? "", job.state],
          action: "Open job",
          onSelect: () => navigate(`/jobs?job=${job.id}`),
        })),
      },
    ];
  }, [data, navigate, signedIn]);
  return <Layout commandGroups={groups} />;
}

export default function App() {
  const checkAuth = useAuthStore((state) => state.checkAuth);
  useEffect(() => {
    void checkAuth();
  }, [checkAuth]);

  return (
    <BrowserRouter>
      <GrootUIProvider>
        <ShellProvider config={SHELL_CONFIG}>
          <Suspense fallback={pageFallback}>
            <Routes>
              <Route path="/login" element={<Login />} />
              <Route path="/setup" element={<Setup />} />
              <Route
                path="/"
                element={
                  <ProtectedRoute>
                    <AppLayout />
                  </ProtectedRoute>
                }
              >
                <Route index element={<Navigate to="/jobs" replace />} />
                {/* The page was called Backends; old links still land. */}
                <Route path="/backends" element={<Navigate to="/hosts" replace />} />
                {PAGES.map((page) => (
                  <Route key={page.to} path={page.path ?? page.to} element={page.element} />
                ))}
              </Route>
              <Route path="*" element={<Navigate to="/" replace />} />
            </Routes>
          </Suspense>
        </ShellProvider>
      </GrootUIProvider>
    </BrowserRouter>
  );
}
