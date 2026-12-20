import { lazy, useCallback, useEffect, useLayoutEffect, useState } from 'react';
import { useMutationState, useQuery, useQueryClient } from '@tanstack/react-query';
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
  clearCSRFToken,
  fetchHealth,
  fetchSession,
  listProfiles,
  logout,
  onSessionRevoked,
  type SessionResponse,
} from './api/client';
import {
  enableOfflineCache,
  offlineRevocation,
  OFFLINE_REVOCATION_KEY,
  suspendOfflineCache,
  validOfflineSession,
  wipeOfflineCache,
} from './offline/cache';
import { isOffline, OFFLINE_MESSAGE, setHostUnavailable, useOffline } from './offline/connection';
import { DiscoverPage } from './components/DiscoverPage';
import { ViewSwitcher } from './components/ViewSwitcher';
import { HistoryPage } from './components/HistoryPage';
import { HomePage } from './components/HomePage';
import { ImportsPage } from './components/ImportsPage';
import { LibraryPage } from './components/LibraryPage';
import { PwaUpdateBanner } from './components/PwaUpdateBanner';
import { ProfileSwitcher } from './components/ProfileSwitcher';
import { SignInScreen } from './components/SignInScreen';
import { SubscriptionsPage } from './components/SubscriptionsPage';
import { TitleDetailPage } from './components/TitleDetailPage';
import { ActiveProfileContext } from './hooks/useLibrary';

const IntegrationsPanel = lazy(() => import('./components/IntegrationsPanel').then((m) => ({ default: m.IntegrationsPanel })));
const UnmappedHistory = lazy(() => import('./components/UnmappedHistory').then((m) => ({ default: m.UnmappedHistory })));
const ProviderWatchlist = lazy(() => import('./components/ProviderWatchlist').then((m) => ({ default: m.ProviderWatchlist })));
const SyncReview = lazy(() => import("./components/SyncReview").then((m) => ({ default: m.SyncReview })));

const navItems = [
  { to: '/', label: 'Home' },
  { to: '/discover', label: 'Discover' },
  { to: '/library', label: 'Library' },
  { to: '/history', label: 'History' },
  { to: '/subscriptions', label: 'Subscriptions' },
  { to: '/settings', label: 'Settings' },
] as const;

const MAX_TIMEOUT_MS = 2_147_483_647;

function RootLayout() {
  return (
    <>
      <AppShell />
      <PwaUpdateBanner />
    </>
  );
}

function AppShell() {
  const queryClient = useQueryClient();
  const offline = useOffline();
  const [showProfileSwitcher, setShowProfileSwitcher] = useState(false);
  const [signOutError, setSignOutError] = useState<string | null>(null);
  const [signingOut, setSigningOut] = useState(false);
  const completedRestores = useMutationState({
    filters: { mutationKey: ['restore-archive'], status: 'success' },
    select: (mutation) => mutation.state.submittedAt,
  });

  const endSession = useCallback((source: 'local' | 'other-tab') => {
    const hadSession = Boolean(queryClient.getQueryData(['session']));
    suspendOfflineCache(queryClient);
    void queryClient.cancelQueries();
    clearCSRFToken();
    queryClient.setQueryData(['session'], null);
    setShowProfileSwitcher(false);
    if (source === 'local') return wipeOfflineCache(queryClient, hadSession);
  }, [queryClient]);

  useLayoutEffect(() => onSessionRevoked(() => void endSession('local')), [endSession]);

  const healthQuery = useQuery({
    queryKey: ['health'],
    queryFn: ({ signal }) => fetchHealth(signal),
    retry: false,
  });

  const sessionQuery = useQuery({
    queryKey: ['session'],
    queryFn: async ({ signal }) => {
      const revocation = offlineRevocation();
      const next = await fetchSession(signal);
      if (signal.aborted) return next;
      if (revocation !== offlineRevocation()) {
        clearCSRFToken();
        return null;
      }
      if (!next) return null;
      const previous = queryClient.getQueryData<SessionResponse>(['session']);
      const reconnecting = isOffline();
      enableOfflineCache(queryClient);
      const lostAccess = previous?.unlocked_profile_ids?.some(
        (id) => !next.unlocked_profile_ids?.includes(id),
      );
      if (lostAccess) {
        void queryClient.invalidateQueries({
          predicate: (query) => ['home', 'recommendations', 'subscription-insights', 'profiles']
            .includes(String(query.queryKey[0])),
        });
      }
      setHostUnavailable(false);
      if (reconnecting) {
        void queryClient.invalidateQueries({
          predicate: (query) => query.queryKey[0] !== 'session',
        });
      }
      return next;
    },
    networkMode: 'always',
    refetchOnMount: 'always',
    refetchInterval: (query) => query.state.data === null && !offline
      ? false
      : offline ? 5_000 : 15_000,
    retry: false,
  });

  const cachedSession = sessionQuery.data;
  const canUseSession = offline ? validOfflineSession(cachedSession) : Boolean(cachedSession?.csrf_token);
  const session = canUseSession ? cachedSession : null;
  const sessionReady = offline || sessionQuery.isFetchedAfterMount;

  useEffect(() => {
    if (!offline || !cachedSession) return;
    let timer: number | undefined;

    function checkExpiry() {
      window.clearTimeout(timer);
      if (queryClient.getQueryData(['session']) !== cachedSession) return;
      if (!validOfflineSession(cachedSession)) {
        void endSession('local');
        return;
      }
      const remaining = Date.parse(cachedSession.expires_at) - Date.now();
      timer = window.setTimeout(checkExpiry, Math.min(remaining, MAX_TIMEOUT_MS));
    }

    checkExpiry();
    document.addEventListener('visibilitychange', checkExpiry);
    window.addEventListener('focus', checkExpiry);
    window.addEventListener('pageshow', checkExpiry);
    window.addEventListener('offline', checkExpiry);
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener('visibilitychange', checkExpiry);
      window.removeEventListener('focus', checkExpiry);
      window.removeEventListener('pageshow', checkExpiry);
      window.removeEventListener('offline', checkExpiry);
    };
  }, [cachedSession, endSession, offline, queryClient]);

  useEffect(() => {
    if (cachedSession !== null) return;
    // Clear after the authenticated routes have unmounted, so an active
    // observer cannot recreate its query while sign-out is being processed.
    queryClient.removeQueries({ predicate: (query) => query.queryKey[0] !== 'session' });
    queryClient.getMutationCache().clear();
  }, [cachedSession, queryClient]);

  const refetchSession = sessionQuery.refetch;
  useEffect(() => {
    const disconnected = () => setHostUnavailable(true);
    function recheck() {
      if (document.visibilityState === 'visible' && navigator.onLine !== false) {
        void refetchSession();
      }
    }
    function signOutOtherTab(event: StorageEvent) {
      if (event.key !== OFFLINE_REVOCATION_KEY) return;
      void endSession('other-tab');
    }
    window.addEventListener('offline', disconnected);
    window.addEventListener('online', recheck);
    window.addEventListener('storage', signOutOtherTab);
    document.addEventListener('visibilitychange', recheck);
    return () => {
      window.removeEventListener('offline', disconnected);
      window.removeEventListener('online', recheck);
      window.removeEventListener('storage', signOutOtherTab);
      document.removeEventListener('visibilitychange', recheck);
    };
  }, [endSession, refetchSession]);

  const authenticatedOnline = Boolean(session?.csrf_token && !offline);
  useEffect(() => {
    if (!authenticatedOnline || !navigator.serviceWorker) return;
    let cancelled = false;
    void navigator.serviceWorker.ready.then((registration) => {
      if (!cancelled) registration.active?.postMessage('PRECACHE_SHELL');
    });
    return () => {
      cancelled = true;
    };
  }, [authenticatedOnline]);

  const profilesQuery = useQuery({
    queryKey: ['profiles'],
    queryFn: ({ signal }) => listProfiles(signal),
    enabled: Boolean(session?.authenticated && sessionReady),
    retry: false,
  });

  async function handleSignOut() {
    setSigningOut(true);
    setSignOutError(null);
    try {
      await logout();
      await endSession('local');
    } catch (err) {
      // The API client handles 401 as a revoked session. Other failures leave
      // the session intact so the user can retry.
      if (!(err instanceof ApiError && err.status === 401)) {
        const detail =
          err instanceof ApiError
            ? err.detail
            : 'Unable to reach the server to revoke your session.';
        setSignOutError(
          `Sign out failed: ${detail} Your session may still be active; please try again.`,
        );
      }
    } finally {
      setSigningOut(false);
    }
  }

  function handleSignedIn(nextSession: SessionResponse) {
    void queryClient.cancelQueries({ queryKey: ['session'], exact: true });
    enableOfflineCache(queryClient);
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
    // Refresh lock metadata after granting access to a PIN-protected profile.
    void queryClient.invalidateQueries({ queryKey: ['profiles'] });
    setShowProfileSwitcher(false);
  }

  if (!sessionReady || (sessionQuery.isPending && !offline)) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-slate-950 text-slate-300">
        Checking session...
      </div>
    );
  }

  if (!session) {
    return (
      <>
        {offline && <OfflineBanner />}
        <SignInScreen onSignedIn={handleSignedIn} />
      </>
    );
  }

  const profiles = profilesQuery.data ?? [];
  const activeProfile =
    profiles.find((p) => p.id === session.active_profile_id) ?? null;

  if (showProfileSwitcher || !session.active_profile_id) {
    return (
      <>
        {offline && <OfflineBanner />}
        {!session.active_profile_id && completedRestores.length > 0 && (
          <p role="status" className="bg-slate-950 px-4 py-3 text-center text-sm text-emerald-200">
            Household data restored. Choose a profile to continue.
          </p>
        )}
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
      </>
    );
  }

  const statusLabel = offline
    ? 'Offline / API unavailable'
    : healthQuery.isError
      ? 'API unavailable'
      : healthQuery.data ? `API: ${healthQuery.data.status}` : 'Checking API...';

  const statusTone = offline || healthQuery.isError
    ? 'border-amber-500/40 bg-amber-500/10 text-amber-300'
    : healthQuery.isSuccess
      ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300'
      : 'border-slate-700 bg-slate-800/70 text-slate-300';

  return (
    <div className="min-h-screen bg-slate-950 text-slate-100">
      {offline && <OfflineBanner />}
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
              disabled={offline}
              title={offline ? OFFLINE_MESSAGE : undefined}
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
              disabled={signingOut || offline}
              title={offline ? OFFLINE_MESSAGE : undefined}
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
        <ActiveProfileContext.Provider value={session.active_profile_id}>
          <Outlet />
        </ActiveProfileContext.Provider>
      </main>
    </div>
  );
}

function OfflineBanner() {
  return (
    <p role="status" className="border-b border-amber-500/40 bg-slate-900 px-4 py-3 text-center text-sm text-amber-200">
      <strong>Offline / Read-only mode.</strong> You can browse cached views.
      Changes are disabled until Media Hub reconnects.
    </p>
  );
}

const rootRoute = createRootRoute({
  component: RootLayout,
});

const homeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/',
  component: HomePage,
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
  component: () => <ViewSwitcher label="Library views" views={[["My library", <LibraryPage />], ["Provider watchlists", <ProviderWatchlist />]]} />,
});

const historyRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/history',
  component: () => <ViewSwitcher label="History views" views={[["Profile history", <HistoryPage />], ["Unmapped inbox", <UnmappedHistory />], ["Collector review", <SyncReview />]]} />,
});

const subscriptionsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/subscriptions',
  component: SubscriptionsPage,
});

const settingsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/settings',
  component: () => <ViewSwitcher label="Settings views" views={[["Backups and imports", <ImportsPage />], ["Integrations", <IntegrationsPanel />], ["Collector review", <SyncReview />]]} />,
});

const routeTree = rootRoute.addChildren([
  homeRoute,
  discoverRoute,
  titleDetailRoute,
  libraryRoute,
  historyRoute,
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
