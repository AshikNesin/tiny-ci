import { Suspense, lazy, useEffect, useMemo, type ReactNode } from "react";
import { BrowserRouter, Navigate, Route, Routes, useNavigate } from "react-router-dom";
import {
  Boxes,
  Database,
  FolderGit2,
  LayoutDashboard,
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
import { fromNow } from "@/lib/format";
import { useJobs } from "@/lib/tinyCi";
import { Login } from "@/pages/auth/Login";
import { Setup } from "@/pages/auth/Setup";
import { TopNav } from "@/components/TopNav";
import { isLive } from "@/lib/jobs";
import { Jobs } from "@/pages/jobs/Jobs";
import { Overview } from "@/pages/overview/Overview";

// Route-level code splitting: Overview and Jobs ship in the main chunk, the
// rest load on first visit.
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

/** Each lazy page waits inside the layout, so the top bar never blinks. */
const lazyPage = (node: ReactNode) => <Suspense fallback={pageFallback}>{node}</Suspense>;

/** Every page with a place in the navigation: a route, a top-bar link and a ⌘K entry. */
const PAGES: Array<NavDestination & { element: ReactNode; path?: string }> = [
  { label: "Overview", icon: LayoutDashboard, to: "/overview", primary: true, element: <Overview /> },
  { label: "Jobs", icon: ListChecks, to: "/jobs", primary: true, element: <Jobs /> },
  { label: "Hosts", icon: Server, to: "/hosts", primary: true, element: lazyPage(<BackendsPage />) },
  { label: "Router", icon: RouteIcon, to: "/router", primary: true, element: lazyPage(<RouterPage />) },
  { label: "Repositories", icon: FolderGit2, to: "/repos", primary: true, element: lazyPage(<RepositoriesPage />) },
  { label: "Profiles", icon: Boxes, to: "/profiles", primary: true, element: lazyPage(<ProfilesPage />) },
  { label: "Caches", icon: Database, to: "/caches", primary: true, element: lazyPage(<CachesPage />) },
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
  brand: { label: "tiny-ci", icon: Workflow, to: "/overview" },
  nav: PAGES,
};

/** The shell layout under the top bar, plus a ⌘K group that jumps straight to any recent job. */
function AppLayout() {
  const navigate = useNavigate();
  const signedIn = useAuthStore((s) => selectAuthStatus(s).status === "signedIn");
  const { data } = useJobs();
  const groups = useMemo<CommandGroupEntry[]>(() => {
    if (!signedIn) return [];
    const jobs = data?.jobs ?? [];
    if (!jobs.length) return [];
    const ordered = [
      ...jobs.filter(isLive),
      ...jobs.filter((job) => !isLive(job)),
    ].slice(0, 8);
    return [
      {
        heading: "Jobs",
        items: ordered.map((job) => ({
          id: `job:${job.id}`,
          label: `${job.repo} · ${job.jobName}`,
          icon: Play,
          description: (isLive(job) && job.note) || `${job.headBranch || job.profile} · ${fromNow(job.queuedAt)}`,
          keywords: [job.repo, job.jobName, job.profile, job.backend ?? "", job.state],
          action: "Open job",
          onSelect: () => navigate(`/jobs?job=${job.id}`),
        })),
      },
    ];
  }, [data, navigate, signedIn]);
  return <Layout header={<TopNav items={PAGES.filter((p) => p.primary)} />} commandGroups={groups} />;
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
                <Route index element={<Navigate to="/overview" replace />} />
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
