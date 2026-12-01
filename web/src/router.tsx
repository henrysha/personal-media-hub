import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Link,
  Outlet,
  createRootRoute,
  createRoute,
  createRouter,
  type RouterHistory,
} from '@tanstack/react-router';
import {
  ApiError,
  clearClientCaches,
  fetchHealth,
  fetchSession,
  listProfiles,
  logout,
  type SessionResponse,
} from './api/client';
import { DiscoverPage } from './components/DiscoverPage';
import { ProfileSwitcher } from './components/ProfileSwitcher';
import { SignInScreen } from './components/SignInScreen';
import { TitleDetailPage } from './components/TitleDetailPage';

const navItems = [
  { to: '/', label: 'Home' },
  { to: '/discover', label: 'Discover' },
  { to: '/library', label: 'Library' },
  { to: '/subscriptions', label: 'Subscriptions' },
  { to: '/settings', label: 'Settings' },
] as const;

function RootLayout() {
  const queryClient = useQueryClient();
  const [showProfileSwitcher, setShowProfileSwitcher] = useState(false);
  const [signOutError, setSignOutError] = useState<string | null>(null);
  const [signingOut, setSigningOut] = useState(false);

  const healthQuery = useQuery({
    queryKey: ['health'],
    queryFn: ({ signal }) => fetchHealth(signal),
    retry: false,
  });

  const sessionQuery = useQuery({
    queryKey: ['session'],
    queryFn: ({ signal }) => fetchSession(signal),
    retry: false,
  });

  const session = sessionQuery.data ?? null;

  const profilesQuery = useQuery({
    queryKey: ['profiles'],
    queryFn: ({ signal }) => listProfiles(signal),
    enabled: Boolean(session?.authenticated),
    retry: false,
  });

  async function handleSignOut() {
    setSigningOut(true);
    setSignOutError(null);
    try {
      await logout();
    } catch (err) {
      // Only treat confirmed revocation (2xx) or an already-invalid session (401)
      // as signed out. On retryable failures (network, 5xx, 403), keep the user
      // signed in and surface the error so they can retry.
      if (!(err instanceof ApiError && err.status === 401)) {
        const detail =
          err instanceof ApiError
            ? err.detail
            : 'Unable to reach the server to revoke your session.';
        setSignOutError(
          `Sign out failed: ${detail} Your session may still be active; please try again.`,
        );
        setSigningOut(false);
        return;
      }
    }

    await clearClientCaches();
    setShowProfileSwitcher(false);
    setSigningOut(false);
    queryClient.clear();
    queryClient.setQueryData<SessionResponse | null>(['session'], null);
  }

  function handleSignedIn(nextSession: SessionResponse) {
    queryClient.setQueryData<SessionResponse | null>(['session'], nextSession);
    void queryClient.invalidateQueries({ queryKey: ['profiles'] });
  }

  function handleProfileSelected(
    activeProfileId: string,
    unlockedProfileIds: string[],
  ) {
    queryClient.setQueryData<SessionResponse | null>(['session'], (prev) =>
      prev
        ? {
            ...prev,
            active_profile_id: activeProfileId,
            unlocked_profile_ids: unlockedProfileIds,
          }
        : prev,
    );
    setShowProfileSwitcher(false);
  }

  if (sessionQuery.isPending) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-slate-950 text-slate-300">
        Checking session...
      </div>
    );
  }

  if (!session) {
    return <SignInScreen onSignedIn={handleSignedIn} />;
  }

  const profiles = profilesQuery.data ?? [];
  const activeProfile =
    profiles.find((p) => p.id === session.active_profile_id) ?? null;

  if (showProfileSwitcher || !session.active_profile_id) {
    return (
      <ProfileSwitcher
        profiles={profiles}
        activeProfileId={session.active_profile_id}
        unlockedProfileIds={session.unlocked_profile_ids ?? []}
        signOutError={signOutError}
        onSelected={handleProfileSelected}
        onProfilesChanged={() => {
          void queryClient.invalidateQueries({ queryKey: ['profiles'] });
          void queryClient.invalidateQueries({ queryKey: ['session'] });
        }}
        onSignOut={() => void handleSignOut()}
        onCancel={
          session.active_profile_id
            ? () => setShowProfileSwitcher(false)
            : undefined
        }
      />
    );
  }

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

          <div className="flex flex-wrap items-center gap-2">
            <span
              data-testid="api-health-badge"
              className={`inline-flex items-center rounded-full border px-3 py-1 text-xs font-medium ${statusTone}`}
            >
              {statusLabel}
            </span>

            <button
              type="button"
              data-testid="active-profile-button"
              onClick={() => setShowProfileSwitcher(true)}
              className="inline-flex items-center gap-1.5 rounded-full border border-sky-400/40 bg-sky-500/10 px-3 py-1 text-xs font-medium text-sky-200 transition hover:bg-sky-500/20"
            >
              <span>{activeProfile ? activeProfile.name : 'Switch profile'}</span>
              {activeProfile && (
                <span className="text-sky-400/80">({activeProfile.kind})</span>
              )}
            </button>

            <button
              type="button"
              disabled={signingOut}
              onClick={() => void handleSignOut()}
              className="rounded-lg border border-slate-700 px-3 py-1 text-xs font-medium text-slate-300 transition hover:border-rose-500/50 hover:text-rose-200 disabled:opacity-60"
            >
              {signingOut ? 'Signing out...' : 'Sign out'}
            </button>
          </div>
        </div>

        {signOutError && (
          <div className="mx-auto max-w-6xl px-4 pb-3">
            <div
              role="alert"
              className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3.5 py-2 text-xs text-rose-200"
            >
              {signOutError}
            </div>
          </div>
        )}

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
  component: DiscoverPage,
});

const titleDetailRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/titles/$titleId',
  component: function TitleDetailRouteComponent() {
    const { titleId } = titleDetailRoute.useParams();
    return <TitleDetailPage titleId={titleId} />;
  },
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
  titleDetailRoute,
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
