import { useQuery } from '@tanstack/react-query';
import {
  Link,
  Outlet,
  createRootRoute,
  createRoute,
  createRouter,
  type RouterHistory,
} from '@tanstack/react-router';
import { fetchHealth } from './api/client';

const navItems = [
  { to: '/', label: 'Home' },
  { to: '/discover', label: 'Discover' },
  { to: '/library', label: 'Library' },
  { to: '/subscriptions', label: 'Subscriptions' },
  { to: '/settings', label: 'Settings' },
] as const;

function RootLayout() {
  const healthQuery = useQuery({
    queryKey: ['health'],
    queryFn: ({ signal }) => fetchHealth(signal),
    retry: false,
  });

  const statusLabel = healthQuery.isPending
    ? 'Checking API...'
    : healthQuery.isError
      ? 'Offline / API unavailable'
      : `API: ${healthQuery.data.status}`;

  const statusTone = healthQuery.isError
    ? 'border-amber-500/40 bg-amber-500/10 text-amber-300'
    : healthQuery.isSuccess
      ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300'
      : 'border-slate-700 bg-slate-800/70 text-slate-300';

  return (
    <div className="min-h-screen bg-slate-950 text-slate-100">
      <header className="border-b border-slate-800 bg-slate-900/80 backdrop-blur">
        <div className="mx-auto flex max-w-6xl flex-wrap items-center justify-between gap-4 px-4 py-4">
          <div className="flex items-center gap-3">
            <img src="/favicon.svg" alt="" className="h-8 w-8" />
            <div>
              <h1 className="text-lg font-semibold tracking-tight text-white">
                Personal Media Hub
              </h1>
              <p className="text-xs text-slate-400">
                Local-first household library &amp; subscription hub
              </p>
            </div>
          </div>

          <span
            data-testid="api-health-badge"
            className={`inline-flex items-center rounded-full border px-3 py-1 text-xs font-medium ${statusTone}`}
          >
            {statusLabel}
          </span>
        </div>

        <nav aria-label="Primary" className="mx-auto max-w-6xl px-4 pb-3">
          <ul className="flex flex-wrap gap-2">
            {navItems.map((item) => (
              <li key={item.to}>
                <Link
                  to={item.to}
                  activeOptions={{ exact: item.to === '/' }}
                  activeProps={{
                    className:
                      'rounded-lg bg-sky-500/20 px-3 py-1.5 text-sm font-medium text-sky-300 ring-1 ring-inset ring-sky-400/40',
                  }}
                  inactiveProps={{
                    className:
                      'rounded-lg px-3 py-1.5 text-sm font-medium text-slate-300 transition hover:bg-slate-800 hover:text-white',
                  }}
                >
                  {item.label}
                </Link>
              </li>
            ))}
          </ul>
        </nav>
      </header>

      <main className="mx-auto max-w-6xl px-4 py-8">
        <Outlet />
      </main>
    </div>
  );
}

function SectionCard({
  title,
  description,
}: {
  title: string;
  description: string;
}) {
  return (
    <section className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm">
      <h2 className="text-xl font-semibold text-white">{title}</h2>
      <p className="mt-2 max-w-2xl text-sm leading-6 text-slate-300">
        {description}
      </p>
    </section>
  );
}

const rootRoute = createRootRoute({
  component: RootLayout,
});

const homeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/',
  component: () => (
    <SectionCard
      title="Home"
      description="Continue watching, tonight's recommendations, newly aired episodes, and upcoming subscription renewals will appear here."
    />
  ),
});

const discoverRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/discover',
  component: () => (
    <SectionCard
      title="Discover"
      description="Bilingual English and Korean search plus entitled-subscription discovery via TMDB will appear here."
    />
  ),
});

const libraryRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/library',
  component: () => (
    <SectionCard
      title="Library"
      description="Your canonical local watchlist, active series progress, completed titles, and viewing history will appear here."
    />
  ),
});

const subscriptionsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/subscriptions',
  component: () => (
    <SectionCard
      title="Subscriptions"
      description="Single and bundled streaming plans, dated price periods, cost-per-hour insights, and rotation planning will appear here."
    />
  ),
});

const settingsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/settings',
  component: () => (
    <SectionCard
      title="Settings"
      description="Household profiles, CSV/JSON imports, consistent SQLite backups, and optional collector integrations will appear here."
    />
  ),
});

const routeTree = rootRoute.addChildren([
  homeRoute,
  discoverRoute,
  libraryRoute,
  subscriptionsRoute,
  settingsRoute,
]);

export function createAppRouter(history?: RouterHistory) {
  return createRouter({
    routeTree,
    history,
  });
}

export const router = createAppRouter();

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router;
  }
}
