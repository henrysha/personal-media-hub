import 'fake-indexeddb/auto';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { clear, createStore, get, keys, set } from 'idb-keyval';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { clearCSRFToken, getCSRFToken, listSubscriptions, login, type Profile } from '../api/client';
import { createAppRouter } from '../router';
import { OFFLINE_REVOCATION_KEY, restoreOfflineCache } from './cache';
import { setHostUnavailable } from './connection';

const disk = createStore('mediahub-query-cache', 'queries');
const snapshotKey = 'read-cache';
const profile: Profile = {
  id: 'viewer',
  name: 'Offline viewer',
  kind: 'individual',
  has_pin: false,
  is_locked: false,
  preferences: { secret: 'do-not-cache-preferences' },
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
};
const lockedProfile: Profile = {
  ...profile,
  id: 'private',
  name: 'PIN-protected viewer',
  has_pin: true,
  is_locked: true,
};
const session = {
  authenticated: true,
  active_profile_id: profile.id,
  unlocked_profile_ids: [],
  csrf_token: 'live-csrf-token',
  expires_at: new Date(Date.now() + 60_000).toISOString(),
};
const viewKey = ['subscriptions'];
const subscriptions = {
  reporting_currency: 'USD',
  subscriptions: [{
    id: 'plan',
    name: 'Cached subscription',
    status: 'active',
    billing_interval: 'monthly',
    monthly_equivalent_minor: 1599,
    reporting_currency: 'USD',
  }],
};

const cacheNames = ['workbox-precache', 'other-cache'];
const cachesMock = {
  keys: vi.fn(async () => cacheNames),
  delete: vi.fn(async () => true),
};
const json = (data: unknown, status = 200) => new Response(JSON.stringify(data), {
  status,
  headers: { 'Content-Type': 'application/json' },
});

const disposers: (() => void)[] = [];

async function makeClient() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { networkMode: 'always' } },
  });
  const unsubscribe = await restoreOfflineCache(client);
  disposers.push(() => {
    unsubscribe();
    client.clear();
  });
  return client;
}

async function seedCache(cachedSession = session) {
  const client = await makeClient();
  client.setQueryData(['profiles'], [profile, lockedProfile]);
  client.setQueryData(['session'], cachedSession);
  client.setQueryData(viewKey, subscriptions);
  await waitFor(async () => expect(JSON.stringify(await get(snapshotKey, disk))).toContain('Cached subscription'));
  return client;
}

function mount(client: QueryClient) {
  const history = createMemoryHistory({ initialEntries: ['/subscriptions'] });
  return render(
    <QueryClientProvider client={client}>
      <RouterProvider router={createAppRouter(history)} />
    </QueryClientProvider>,
  );
}

beforeEach(async () => {
  if (typeof window.localStorage?.removeItem === 'function') {
    window.localStorage.removeItem(OFFLINE_REVOCATION_KEY);
  }
  clearCSRFToken();
  setHostUnavailable(false);
  await clear(disk);
  vi.stubGlobal('caches', cachesMock);
});

afterEach(() => {
  cleanup();
  disposers.splice(0).forEach((dispose) => dispose());
  setHostUnavailable(false);
  clearCSRFToken();
  vi.clearAllMocks();
  vi.unstubAllGlobals();
});

describe('offline read cache', () => {
  it('persists allowlisted reads and sanitized shell, and leaves locked profiles and mutations off disk', async () => {
    const client = await seedCache();
    client.setQueryData(['session'], { ...session, active_profile_id: lockedProfile.id });
    client.setQueryData(['library', lockedProfile.id, 'watching'], ['protected-watch-history']);
    await waitFor(async () => expect(await keys(disk)).toEqual([]));

    client.setQueryData(['session'], session);
    client.setQueryData(['library', profile.id, 'watching'], ['readable-watchlist']);
    client.setQueryData(['recommendations', profile.id, false], ['readable-recommendation']);
    client.setQueryData(['imports'], ['private-import-data']);
    client.getMutationCache().build(client, { mutationKey: ['unlock-profile'] }, {
      status: 'pending',
      isPaused: true,
      context: undefined,
      data: undefined,
      error: null,
      variables: { pin: 'temporary-pin' },
      failureCount: 0,
      failureReason: null,
      submittedAt: Date.now(),
    });

    await waitFor(async () => {
      const snapshot = JSON.stringify(await get(snapshotKey, disk));
      expect(snapshot).toContain('readable-watchlist');
      expect(snapshot).toContain('readable-recommendation');
      for (const value of ['csrf_token', session.csrf_token, 'temporary-pin', 'PIN-protected viewer',
        'protected-watch-history', 'private-import-data', 'do-not-cache-preferences']) {
        expect(snapshot).not.toContain(value);
      }
    });

    const restored = await makeClient();
    expect(restored.getQueryData(viewKey)).toEqual(subscriptions);
    expect(restored.getQueryData(['session'])).not.toHaveProperty('csrf_token');
    expect(restored.getQueryData(['library', lockedProfile.id, 'watching'])).toBeUndefined();
  });

  it('removes previously unlocked data and aggregate reads when the unlock is lost', async () => {
    const client = await seedCache();
    client.setQueryData(['session'], { ...session, unlocked_profile_ids: [lockedProfile.id] });
    client.setQueryData(['session'], {
      ...session, active_profile_id: lockedProfile.id, unlocked_profile_ids: [lockedProfile.id],
    });
    client.setQueryData(['library', lockedProfile.id, 'watching'], ['private-library']);
    await waitFor(async () => expect(JSON.stringify(await get(snapshotKey, disk))).toContain('private-library'));

    client.setQueryData(['subscription-insights', 'household', 30, 0.8], ['includes-unlocked-data']);
    await waitFor(async () => expect(JSON.stringify(await get(snapshotKey, disk))).toContain('includes-unlocked-data'));
    client.setQueryData(['session'], session);
    await waitFor(async () => {
      const snapshot = JSON.stringify(await get(snapshotKey, disk));
      expect(snapshot).toContain('Cached subscription');
      expect(snapshot).not.toContain('private-library');
      expect(snapshot).not.toContain('includes-unlocked-data');
    });
  });

  it('renders restored reads while the host is unreachable and revalidates them on reconnect', async () => {
    await seedCache();
    const client = await makeClient();
    let available = false;
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      if (!available) throw new TypeError('Failed to fetch');
      switch (String(input).split('?')[0]) {
        case '/api/auth/session': return json(session);
        case '/api/health': return json({ status: 'ok' });
        case '/api/profiles': return json({ profiles: [profile] });
        case '/api/subscriptions': return json({ ...subscriptions, subscriptions: [
          { ...subscriptions.subscriptions[0], name: 'Refreshed subscription' },
        ] });
        case '/api/subscriptions/insights': return json({}, 503);
        default: return json({});
      }
    });
    vi.stubGlobal('fetch', fetchMock);
    mount(client);

    expect(await screen.findByText('Offline / Read-only mode.')).toBeVisible();
    expect(await screen.findByText('Cached subscription')).toBeVisible();
    expect(screen.getByTestId('add-subscription-button')).toBeDisabled();
    expect(cachesMock.delete).not.toHaveBeenCalled();
    expect(await keys(disk)).toContain(snapshotKey);
    expect(getCSRFToken()).toBeNull();

    available = true;
    await act(async () => window.dispatchEvent(new Event('online')));
    expect(await screen.findByText('Refreshed subscription')).toBeVisible();
    expect(screen.queryByText('Offline / Read-only mode.')).toBeNull();
    expect(screen.getByTestId('add-subscription-button')).toBeEnabled();
  });

  it.each(['timer', 'pageshow'])('clears an open offline session at expiry on %s', async (trigger) => {
    const expiresAt = Date.now() + 30_000;
    const expiringSession = { ...session, expires_at: new Date(expiresAt).toISOString() };
    const client = await seedCache(expiringSession);
    let connected = true;
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      if (!connected) throw new TypeError('Failed to fetch');
      switch (String(input).split('?')[0]) {
        case '/api/auth/session': return json(expiringSession);
        case '/api/profiles': return json({ profiles: [profile] });
        case '/api/subscriptions': return json(subscriptions);
        case '/api/subscriptions/insights': return json({}, 503);
        default: return json({});
      }
    }));
    mount(client);
    expect(await screen.findByText('Cached subscription')).toBeVisible();

    vi.useFakeTimers({ toFake: ['Date', 'setTimeout', 'clearTimeout'] });
    try {
      connected = false;
      await act(async () => window.dispatchEvent(new Event('offline')));
      expect(screen.getByText('Offline / Read-only mode.')).toBeVisible();
      expect(screen.getByText('Cached subscription')).toBeVisible();

      if (trigger === 'timer') {
        await act(async () => vi.advanceTimersByTimeAsync(expiresAt - Date.now()));
      } else {
        // A suspended page can resume after the deadline before timers run.
        vi.setSystemTime(expiresAt);
        await act(async () => window.dispatchEvent(new Event('pageshow')));
      }
    } finally {
      vi.useRealTimers();
    }
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeVisible();
    expect(screen.queryByText('Cached subscription')).toBeNull();
    expect(client.getQueryData(['session'])).toBeNull();
    expect(client.getQueryData(viewKey)).toBeUndefined();
    expect(getCSRFToken()).toBeNull();
    await waitFor(async () => expect(await keys(disk)).toEqual([]));
    expect(cachesMock.delete.mock.calls).toEqual(cacheNames.map((name) => [name]));
  });

  it('purges on a protected read 401 even if the next session probe cannot reach the host', async () => {
    const client = await seedCache();
    let revoked = false;
    let failedSessionProbes = 0;
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      switch (String(input).split('?')[0]) {
        case '/api/auth/session':
          if (!revoked) return json(session);
          failedSessionProbes++;
          throw new TypeError('Failed to fetch');
        case '/api/auth/login': return json({}, 401);
        case '/api/profiles': return json({ profiles: [profile] });
        case '/api/subscriptions': return revoked ? json({}, 401) : json(subscriptions);
        case '/api/subscriptions/insights': return json({}, 503);
        default: return json({});
      }
    }));
    mount(client);
    expect(await screen.findByText('Cached subscription')).toBeVisible();

    await expect(login('wrong-password')).rejects.toMatchObject({ status: 401 });
    expect(cachesMock.delete).not.toHaveBeenCalled();
    expect(screen.getByText('Cached subscription')).toBeVisible();

    revoked = true;
    await act(async () => {
      await expect(listSubscriptions()).rejects.toMatchObject({ status: 401 });
    });
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeVisible();
    expect(failedSessionProbes).toBe(0);
    expect(client.getQueryData(['session'])).toBeNull();
    expect(client.getQueryData(viewKey)).toBeUndefined();
    await waitFor(async () => expect(await keys(disk)).toEqual([]));
    expect(cachesMock.delete.mock.calls).toEqual(cacheNames.map((name) => [name]));

    await act(async () => window.dispatchEvent(new Event('online')));
    expect(failedSessionProbes).toBe(1);
    expect(await screen.findByText('Offline / Read-only mode.')).toBeVisible();
    expect(screen.queryByText('Cached subscription')).toBeNull();
    expect(getCSRFToken()).toBeNull();
  });

  it.each([204, 401, 'session revoked'])('wipes IndexedDB, CacheStorage and memory on %s', async (result) => {
    const client = await seedCache();
    await set('obsolete-entry', 'should also be deleted', disk);
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      switch (String(input).split('?')[0]) {
        case '/api/auth/session':
          return result === 'session revoked' ? json({}, 401) : json(session);
        case '/api/auth/logout':
          return result === 204 ? new Response(null, { status: 204 }) : json({}, 401);
        case '/api/profiles': return json({ profiles: [profile] });
        case '/api/subscriptions': return json(subscriptions);
        case '/api/subscriptions/insights': return json({}, 503);
        default: return json({});
      }
    }));
    mount(client);
    if (result !== 'session revoked') {
      fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }));
    }
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeVisible();
    await waitFor(async () => expect(await keys(disk)).toEqual([]));
    expect(cachesMock.delete.mock.calls).toEqual(cacheNames.map((name) => [name]));
    await waitFor(() => expect(client.getQueryData(viewKey)).toBeUndefined());
    expect(client.getMutationCache().getAll()).toEqual([]);
    expect(getCSRFToken()).toBeNull();
  });
});
