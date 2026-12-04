import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { clearCSRFToken, type Connection, type ProviderWatchlistItem } from './api/client';
import { setHostUnavailable } from './offline/connection';
import { createAppRouter } from './router';

const session = {
  authenticated: true, active_profile_id: 'alex', unlocked_profile_ids: ['alex'],
  csrf_token: 'test-integrations-csrf', expires_at: '2027-01-01T00:00:00Z',
};
const profiles = [
  { id: 'alex', name: 'Alex', kind: 'individual', has_pin: false, is_locked: false, member_profile_ids: [] },
  { id: 'sam', name: 'Sam', kind: 'individual', has_pin: true, is_locked: true, member_profile_ids: [] },
];

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

function mockAPI(handler: (path: string, method: string, body: unknown) => Response | undefined) {
  return vi.spyOn(globalThis, 'fetch').mockImplementation(async (url, init) => {
    const path = String(url);
    const method = init?.method ?? 'GET';
    if (path === '/api/health') return json({ status: 'ok' });
    if (path === '/api/auth/session') return json(session);
    if (path === '/api/profiles') return json({ profiles });
    if (path === '/api/backups') return json({ snapshots: [] });
    if (path.startsWith('/api/imports?')) return json({ jobs: [] });
    if (path.startsWith('/api/profiles/alex/history?')) return json({ items: [], total: 0 });
    if (path.startsWith('/api/profiles/alex/library?')) return json({ items: [], total: 0, counts: {} });
    if (method !== 'GET') expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe(session.csrf_token);
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
    return handler(path, method, body) ?? json({ detail: `Unexpected request ${method} ${path}` }, 404);
  });
}

function renderApp(path: string) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createAppRouter(createMemoryHistory({ initialEntries: [path] }));
  render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>);
}

afterEach(() => {
  cleanup();
  clearCSRFToken();
  setHostUnavailable(false);
  vi.restoreAllMocks();
});

describe('Provider integrations', () => {
  it('reviews a mass drop, confirms its exact run, maps an unlocked profile and disables manual sync offline', async () => {
    let connection: Connection = {
      id: 'netflix-1', provider_id: 'netflix', adapter: 'aside', enabled: true,
      browser_profile_ref: 'dedicated', enabled_capabilities: ['watchlist'],
      available_capabilities: ['watchlist'], health_state: 'circuit_open',
      health_detail: 'More than half of the provider watchlist disappeared.',
      pending_removal_run_id: 'run-1',
    };
    let providerProfile = { id: 'remote-profile', external_profile_key: 'a', display_name: 'Lounge', is_shared: false, is_kids: false, profile_id: '' };
    const confirm = vi.fn();
    const map = vi.fn();
    const sync = vi.fn();
    mockAPI((path, method, body) => {
      if (path === '/api/providers') return json({ providers: [{ id: 'netflix', display_name: 'Netflix' }] });
      if (path === '/api/connections') return json({ connections: [connection] });
      if (path === '/api/sync-runs/run-1') return json({
        removal_pending: true, counts: { watchlist_pending: 4 }, locked_removal_count: 0,
        proposed_removals: ['Example Show', 'Series A', 'Series B', 'Series C']
          .map((title, id) => ({ id: String(id), title, type: 'tv', provider_profile: 'Lounge' })),
      });
      if (path === '/api/connections/netflix-1' && method === 'PATCH') {
        confirm(body);
        connection = { ...connection, health_state: 'unknown', health_detail: '', pending_removal_run_id: undefined };
        return json(connection);
      }
      if (path === '/api/connections/netflix-1/profiles') return json({ profiles: [providerProfile] });
      if (path === '/api/connections/netflix-1/profiles/remote-profile' && method === 'PATCH') {
        map(body);
        providerProfile = { ...providerProfile, profile_id: 'alex' };
        return json(providerProfile);
      }
      if (path === '/api/connections/netflix-1/sync' && method === 'POST') {
        sync();
        return json({ runs: [{ id: 'run-2', capability: 'watchlist', status: 'complete', warnings: [] }] });
      }
    });
    renderApp('/settings');
    fireEvent.click(await screen.findByRole('button', { name: 'Integrations' }));
    await screen.findByText('4 provider watchlist removals awaiting review.');
    expect(within(screen.getByRole('list', { name: 'Proposed removals' })).getByText('Example Show')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Sync now' })).toBeDisabled();
    fireEvent.click(screen.getByRole('button', { name: 'Confirm removals' }));
    await waitFor(() => expect(screen.getByRole('button', { name: 'Sync now' })).toBeEnabled());
    expect(confirm).toHaveBeenCalledWith({ circuit_action: 'confirm', run_id: 'run-1' });
    fireEvent.click(screen.getByText('Connection settings and profile mapping'));
    const mapping = await screen.findByLabelText('Lounge');
    expect(within(mapping).getByRole('option', { name: 'Sam (locked)' })).toBeDisabled();
    fireEvent.change(mapping, { target: { value: 'alex' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save mapping' }));
    await waitFor(() => expect(map).toHaveBeenCalledWith({ profile_id: 'alex' }));
    await waitFor(() => expect(screen.getByRole('button', { name: 'Sync now' })).toBeEnabled());
    fireEvent.click(screen.getByRole('button', { name: 'Sync now' }));
    await screen.findByRole('list', { name: 'Latest sync results' });
    expect(sync).toHaveBeenCalledOnce();
    act(() => setHostUnavailable(true));
    expect(screen.getByRole('button', { name: 'Sync now' })).toBeDisabled();
  });

  it('shows the unlocked preview and disables confirmation when other removals are PIN-locked', async () => {
    mockAPI((path) => {
      if (path === '/api/providers') return json({ providers: [{ id: 'netflix', display_name: 'Netflix' }] });
      if (path === '/api/connections') return json({ connections: [{
        id: 'netflix-1', provider_id: 'netflix', adapter: 'aside', enabled: true,
        browser_profile_ref: 'dedicated', enabled_capabilities: ['watchlist'],
        available_capabilities: ['watchlist'], health_state: 'circuit_open', pending_removal_run_id: 'locked-run',
      }] });
      if (path === '/api/sync-runs/locked-run') return json({
        removal_pending: true, counts: { watchlist_pending: 3 }, locked_removal_count: 2,
        proposed_removals: [{ id: 'movie-1', title: 'Visible Movie', type: 'movie', provider_profile: 'Lounge' }],
      });
    });
    renderApp('/settings');
    fireEvent.click(await screen.findByRole('button', { name: 'Integrations' }));
    await screen.findByText('2 removals hidden. Unlock the affected profiles to review and confirm.');
    const list = screen.getByRole('list', { name: 'Proposed removals' });
    expect(within(list).getAllByRole('listitem')).toHaveLength(1);
    expect(list).toHaveTextContent('Visible Movie · Movie · Lounge');
    expect(screen.getByRole('button', { name: 'Confirm removals' })).toBeDisabled();
  });
});

describe('Collector review', () => {
  it('shows the PIN-filtered queue, resolves a catalog match, and skips a second observation', async () => {
    let items = [
      { id: 'r1', run_id: 'run-1', title: 'Collector Film', provider_id: 'netflix', provider_profile: 'Lounge', capability: 'history', requires_episode: false },
      { id: 'r2', run_id: 'run-2', title: 'Another Observation', provider_id: 'netflix', provider_profile: 'Lounge', capability: 'watchlist', requires_episode: false },
    ];
    const results = vi.fn();
    mockAPI((path, method, body) => {
      if (path === '/api/sync/review') return json({ items, locked_count: 1 });
      if (path.startsWith('/api/search?')) return json({ results: [{ id: 'movie-id', title: 'Canonical Film', type: 'movie' }] });
      const id = path.split('/')[4];
      if (path.startsWith('/api/sync/review/') && path.endsWith('/resolve') && method === 'POST') {
        results(id, body);
        items = items.filter((item) => item.id !== id);
        return new Response(null, { status: 204 });
      }
    });
    renderApp('/history');
    fireEvent.click(await screen.findByRole('button', { name: 'Collector review' }));
    await screen.findByText('1 record hidden. Unlock the affected profiles to review them.');
    const film = screen.getByText('Collector Film').closest('li')!;
    fireEvent.click(within(film).getByRole('button', { name: 'Search catalog' }));
    fireEvent.click(await within(film).findByRole('button', { name: 'Canonical Film' }));
    await waitFor(() => expect(within(film).getByRole('button', { name: 'Resolve match' })).toBeEnabled());
    fireEvent.click(within(film).getByRole('button', { name: 'Resolve match' }));
    await waitFor(() => expect(screen.queryByText('Collector Film')).not.toBeInTheDocument());
    fireEvent.click(screen.getByRole('button', { name: 'Skip' }));
    await waitFor(() => expect(screen.queryByText('Another Observation')).not.toBeInTheDocument());
    expect(results.mock.calls).toEqual([['r1', { title_id: 'movie-id' }], ['r2', { skip: true }]]);
  });
});

describe('Unmapped history inbox', () => {
  it('assigns and dismisses with CSRF and keeps locked profiles unavailable', async () => {
    let items = [
      { id: 'e1', title: 'Example Movie', watched_date: '2026-06-01', provider: 'Netflix', provider_profile: 'Lounge' },
      { id: 'e2', title: 'Example Show', watched_date: '2026-06-02', provider: 'Netflix', provider_profile: 'Lounge' },
    ];
    const resolved = vi.fn();
    mockAPI((path, method, body) => {
      if (path.startsWith('/api/history/unmapped?')) return json({ items, has_more: false });
      const event = path.match(/^\/api\/history\/unmapped\/([^/]+)\/assign$/)?.[1];
      if (event && method === 'POST') {
        resolved(event, body);
        items = items.filter((item) => item.id !== event);
        return new Response(null, { status: 204 });
      }
    });
    renderApp('/history');
    fireEvent.click(await screen.findByRole('button', { name: 'Unmapped inbox' }));
    const select = await screen.findByLabelText('Assign Example Movie to');
    expect(within(select).getByRole('option', { name: 'Sam (locked)' })).toBeDisabled();
    fireEvent.change(select, { target: { value: 'alex' } });
    fireEvent.click(within(select.closest('form')!).getByRole('button', { name: 'Assign' }));
    await waitFor(() => expect(screen.queryByText('Example Movie')).not.toBeInTheDocument());
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    await screen.findByText('No viewings awaiting assignment.');
    expect(resolved.mock.calls).toEqual([['e1', { profile_id: 'alex' }], ['e2', { dismiss: true }]]);
  });
});

describe('Provider watchlist', () => {
  it('filters by provider, promotes the selected membership, and disables promotion offline', async () => {
    const items: ProviderWatchlistItem[] = [
      { id: 'i1', title_id: 't1', title: 'Example Movie', type: 'movie', provider_id: 'netflix', provider: 'Netflix', provider_profile: 'Lounge', in_watchlist: false },
      { id: 'i2', title_id: 't2', title: 'Example Show', type: 'tv', provider_id: 'hbo-max', provider: 'HBO Max', provider_profile: 'Main', in_watchlist: false },
    ];
    const promote = vi.fn();
    mockAPI((path, method) => {
      if (path === '/api/profiles/alex/provider-watchlist') return json({ items });
      if (path === '/api/profiles/alex/provider-watchlist/i1/promote' && method === 'POST') {
        promote();
        items[0].in_watchlist = true;
        return new Response(null, { status: 204 });
      }
    });
    renderApp('/library');
    fireEvent.click(await screen.findByRole('button', { name: 'Provider watchlists' }));
    const filter = await screen.findByLabelText('Filter by provider');
    fireEvent.change(filter, { target: { value: 'netflix' } });
    expect(screen.getByRole('link', { name: 'Example Movie' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Example Show' })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Promote to Watchlist' }));
    await screen.findByText('In your watchlist');
    expect(promote).toHaveBeenCalledOnce();
    fireEvent.change(filter, { target: { value: 'hbo-max' } });
    act(() => setHostUnavailable(true));
    expect(screen.getByRole('button', { name: 'Promote to Watchlist' })).toBeDisabled();
  });
});
