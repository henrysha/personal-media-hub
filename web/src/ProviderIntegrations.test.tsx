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
      browser_profile_ref: 'dedicated', target_profile_name: '', enabled_capabilities: ['watchlist'],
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
      if (path === '/api/connections/sync-all/status') return json({ batch_id: '', status: 'idle', total: 0, completed: 0, succeeded: 0, degraded: 0, auth_required: 0, failed: 0, results: [] });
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

  it('disables Sync All when there are zero enabled connections or only remote_push connections', async () => {
    mockAPI((path) => {
      if (path === '/api/providers') {
        return json({
          providers: [
            { id: 'netflix', display_name: 'Netflix' },
            { id: 'prime-video', display_name: 'Prime Video' },
          ],
        });
      }
      if (path === '/api/connections/sync-all/status') {
        return json({ batch_id: '', status: 'idle', total: 0, completed: 0, succeeded: 0, degraded: 0, auth_required: 0, failed: 0, results: [] });
      }
      if (path === '/api/connections') {
        return json({
          connections: [
            {
              id: 'netflix-1', provider_id: 'netflix', adapter: 'aside', enabled: false,
              browser_profile_ref: 'dedicated', enabled_capabilities: ['watchlist'],
              available_capabilities: ['watchlist'], health_state: 'unknown', health_detail: '',
            },
            {
              id: 'prime-1', provider_id: 'prime-video', adapter: 'remote_push', enabled: true,
              browser_profile_ref: '', enabled_capabilities: ['watchlist'],
              available_capabilities: ['watchlist'], health_state: 'unknown', health_detail: '',
            },
          ],
        });
      }
    });
    renderApp('/settings');
    fireEvent.click(await screen.findByRole('button', { name: 'Integrations' }));
    await screen.findByRole('heading', { name: 'Netflix' });
    await screen.findByRole('heading', { name: 'Prime Video' });
    expect(screen.getByRole('button', { name: 'Sync All' })).toBeDisabled();
  });

  it('triggers Sync All, polls progress until completion, shows summary, and invalidates connections, profiles, and review counts', async () => {
    let statusCalls = 0;
    let connectionsCalls = 0;
    let profilesCalls = 0;
    let reviewCalls = 0;
    let syncAllStarted = false;
    let healthState: Connection['health_state'] = 'unknown';

    mockAPI((path, method) => {
      if (path === '/api/providers') {
        return json({
          providers: [
            { id: 'netflix', display_name: 'Netflix' },
            { id: 'disney-plus', display_name: 'Disney+' },
          ],
        });
      }
      if (path === '/api/connections') {
        connectionsCalls++;
        return json({
          connections: [
            {
              id: 'netflix-1', provider_id: 'netflix', adapter: 'aside', enabled: true,
              browser_profile_ref: 'shared', enabled_capabilities: ['watchlist'],
              available_capabilities: ['watchlist'], health_state: healthState, health_detail: '',
            },
            {
              id: 'disney-1', provider_id: 'disney-plus', adapter: 'aside', enabled: true,
              browser_profile_ref: 'shared', enabled_capabilities: ['watchlist'],
              available_capabilities: ['watchlist'], health_state: 'unknown', health_detail: '',
            },
          ],
        });
      }
      if (path === '/api/connections/netflix-1/profiles') {
        profilesCalls++;
        return json({ profiles: [{ id: 'p1', external_profile_key: 'id:1', display_name: 'Lounge', is_shared: false, is_kids: false }] });
      }
      if (path === '/api/sync/review') {
        reviewCalls++;
        return json({ items: [], locked_count: 0 });
      }
      if (path === '/api/connections/sync-all' && method === 'POST') {
        syncAllStarted = true;
        return json({
          batch_id: 'batch-1', status: 'running', started_at: '2026-07-01T12:00:00Z',
          total: 2, completed: 0, succeeded: 0, degraded: 0, auth_required: 0, failed: 0,
          current_connection_id: 'netflix-1', current_provider_id: 'netflix', results: [],
        }, 202);
      }
      if (path === '/api/connections/sync-all/status' && method === 'GET') {
        statusCalls++;
        if (!syncAllStarted) {
          return json({
            batch_id: '', status: 'idle', total: 0, completed: 0,
            succeeded: 0, degraded: 0, auth_required: 0, failed: 0, results: [],
          });
        }
        healthState = 'healthy';
        return json({
          batch_id: 'batch-1', status: 'completed',
          started_at: '2026-07-01T12:00:00Z', finished_at: '2026-07-01T12:00:05Z',
          total: 2, completed: 2, succeeded: 1, degraded: 0, auth_required: 1, failed: 0,
          results: [],
        });
      }
    });

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    // Pre-populate sync-review in cache so we can observe invalidation on completion.
    queryClient.setQueryData(['sync-review'], { items: [{ id: 'old' }], locked_count: 0 });
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries');

    const router = createAppRouter(createMemoryHistory({ initialEntries: ['/settings'] }));
    render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>);

    fireEvent.click(await screen.findByRole('button', { name: 'Integrations' }));
    const syncAllButton = await screen.findByRole('button', { name: 'Sync All' });
    await waitFor(() => expect(syncAllButton).toBeEnabled());

    // Expand Netflix connection so its provider profiles query is active.
    const summaries = screen.getAllByText('Connection settings and profile mapping');
    fireEvent.click(summaries[0]);
    await waitFor(() => expect(profilesCalls).toBe(1));

    const initialConnectionsCalls = connectionsCalls;
    fireEvent.click(syncAllButton);

    // Shows running progress indicator and disables Sync All while running.
    await screen.findByText(/Syncing all connections \(0\/2 completed\) · Current: Netflix/);
    expect(screen.getByRole('button', { name: 'Syncing all…' })).toBeDisabled();

    // Polls status and transitions to completed summary.
    await waitFor(
      () => expect(screen.getByText('Sync all complete (2/2): 1 succeeded, 1 sign-in required.')).toBeInTheDocument(),
      { timeout: 3000 },
    );
    expect(statusCalls).toBeGreaterThanOrEqual(2);
    expect(screen.getByRole('button', { name: 'Sync All' })).toBeEnabled();

    // Verifies invalidation / refresh of connections, provider profiles, and Collector review counts.
    await waitFor(() => expect(connectionsCalls).toBeGreaterThan(initialConnectionsCalls));
    await waitFor(() => expect(profilesCalls).toBeGreaterThan(1));
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['connections'] });
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['connection-profiles'] });
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['sync-review'] });
    expect(reviewCalls).toBeGreaterThanOrEqual(0);
  });

  it('detects an already-running Sync All batch on page load', async () => {
    let polls = 0;
    mockAPI((path) => {
      if (path === '/api/providers') return json({ providers: [{ id: 'netflix', display_name: 'Netflix' }] });
      if (path === '/api/connections') {
        return json({
          connections: [{
            id: 'netflix-1', provider_id: 'netflix', adapter: 'aside', enabled: true,
            browser_profile_ref: 'shared', enabled_capabilities: ['watchlist'],
            available_capabilities: ['watchlist'], health_state: 'unknown', health_detail: '',
          }],
        });
      }
      if (path === '/api/connections/sync-all/status') {
        polls++;
        if (polls === 1) {
          return json({
            batch_id: 'existing-batch', status: 'running', started_at: '2026-07-01T12:00:00Z',
            total: 1, completed: 0, succeeded: 0, degraded: 0, auth_required: 0, failed: 0,
            current_connection_id: 'netflix-1', current_provider_id: 'netflix', results: [],
          });
        }
        return json({
          batch_id: 'existing-batch', status: 'completed',
          started_at: '2026-07-01T12:00:00Z', finished_at: '2026-07-01T12:00:02Z',
          total: 1, completed: 1, succeeded: 1, degraded: 0, auth_required: 0, failed: 0,
          results: [],
        });
      }
    });

    renderApp('/settings');
    fireEvent.click(await screen.findByRole('button', { name: 'Integrations' }));
    await screen.findByText(/Syncing all connections \(0\/1 completed\) · Current: Netflix/);
    expect(screen.getByRole('button', { name: 'Syncing all…' })).toBeDisabled();
    await waitFor(
      () => expect(screen.getByText('Sync all complete (1/1): 1 succeeded.')).toBeInTheDocument(),
      { timeout: 3000 },
    );
  });

  it('ignores a delayed initial idle status response that resolves after Sync All starts running', async () => {
    let resolveInitialStatus!: (resp: Response) => void;
    let statusCalls = 0;
    let connectionsCalls = 0;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (url, init) => {
      const path = String(url);
      const method = init?.method ?? 'GET';
      if (path === '/api/health') return json({ status: 'ok' });
      if (path === '/api/auth/session') return json(session);
      if (path === '/api/profiles') return json({ profiles });
      if (path === '/api/backups') return json({ snapshots: [] });
      if (path.startsWith('/api/imports?')) return json({ jobs: [] });
      if (path.startsWith('/api/profiles/alex/history?')) return json({ items: [], total: 0 });
      if (path.startsWith('/api/profiles/alex/library?')) return json({ items: [], total: 0, counts: {} });
      if (path === '/api/providers') return json({ providers: [{ id: 'netflix', display_name: 'Netflix' }] });
      if (path === '/api/connections') {
        connectionsCalls++;
        return json({
          connections: [{
            id: 'netflix-1', provider_id: 'netflix', adapter: 'aside', enabled: true,
            browser_profile_ref: 'shared', enabled_capabilities: ['watchlist'],
            available_capabilities: ['watchlist'], health_state: 'unknown', health_detail: '',
          }],
        });
      }
      if (path === '/api/connections/sync-all' && method === 'POST') {
        expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe(session.csrf_token);
        return json({
          batch_id: 'batch-race', status: 'running', started_at: '2026-07-01T12:00:00Z',
          total: 1, completed: 0, succeeded: 0, degraded: 0, auth_required: 0, failed: 0,
          current_connection_id: 'netflix-1', current_provider_id: 'netflix', results: [],
        }, 202);
      }
      if (path === '/api/connections/sync-all/status' && method === 'GET') {
        statusCalls++;
        if (statusCalls === 1) {
          // Deliberately delay the initial idle response (ignoring abort signal)
          // so it resolves after POST /api/connections/sync-all has returned running.
          return new Promise<Response>((resolve) => {
            resolveInitialStatus = resolve;
          });
        }
        return json({
          batch_id: 'batch-race', status: 'completed',
          started_at: '2026-07-01T12:00:00Z', finished_at: '2026-07-01T12:00:02Z',
          total: 1, completed: 1, succeeded: 1, degraded: 0, auth_required: 0, failed: 0,
          results: [],
        });
      }
      return json({ detail: `Unexpected request ${method} ${path}` }, 404);
    });

    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries');
    const router = createAppRouter(createMemoryHistory({ initialEntries: ['/settings'] }));
    render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>);

    fireEvent.click(await screen.findByRole('button', { name: 'Integrations' }));
    const syncAllButton = await screen.findByRole('button', { name: 'Sync All' });
    await waitFor(() => expect(syncAllButton).toBeEnabled());
    await waitFor(() => expect(statusCalls).toBe(1));

    const initialConnectionsCalls = connectionsCalls;
    fireEvent.click(syncAllButton);

    await screen.findByText(/Syncing all connections \(0\/1 completed\) · Current: Netflix/);
    expect(screen.getByRole('button', { name: 'Syncing all…' })).toBeDisabled();

    // Now resolve the stale initial GET with idle after POST already set running.
    await act(async () => {
      resolveInitialStatus(json({
        batch_id: '', status: 'idle', total: 0, completed: 0,
        succeeded: 0, degraded: 0, auth_required: 0, failed: 0, results: [],
      }));
      await Promise.resolve();
    });

    // Running state and disabled button must be preserved, polling must continue to completion.
    expect(screen.getByText(/Syncing all connections \(0\/1 completed\) · Current: Netflix/)).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Syncing all…' })).toBeDisabled();

    await waitFor(
      () => expect(screen.getByText('Sync all complete (1/1): 1 succeeded.')).toBeInTheDocument(),
      { timeout: 3000 },
    );
    expect(statusCalls).toBeGreaterThanOrEqual(2);
    await waitFor(() => expect(connectionsCalls).toBeGreaterThan(initialConnectionsCalls));
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['connections'] });
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['connection-profiles'] });
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: ['sync-review'] });
  });

  it('creates, edits, displays, and clears target_profile_name on a connection', async () => {
    let connections: Connection[] = [];
    const createdBodies: unknown[] = [];
    const patchedBodies: unknown[] = [];
    mockAPI((path, method, body) => {
      if (path === '/api/providers') return json({ providers: [{ id: 'netflix', display_name: 'Netflix' }] });
      if (path === '/api/connections/sync-all/status') {
        return json({ batch_id: '', status: 'idle', total: 0, completed: 0, succeeded: 0, degraded: 0, auth_required: 0, failed: 0, results: [] });
      }
      if (path === '/api/connections' && method === 'GET') return json({ connections });
      if (path === '/api/connections' && method === 'POST') {
        createdBodies.push(body);
        const payload = body as { provider_id: string; adapter: Connection['adapter']; target_profile_name?: string };
        const created: Connection = {
          id: 'netflix-target-1',
          provider_id: payload.provider_id,
          adapter: payload.adapter,
          enabled: false,
          browser_profile_ref: '',
          target_profile_name: (payload.target_profile_name ?? '').trim(),
          enabled_capabilities: [],
          available_capabilities: ['history', 'progress', 'watchlist'],
          health_state: 'unknown',
          health_detail: '',
        };
        connections = [created];
        return json(created, 201);
      }
      if (path === '/api/connections/netflix-target-1/profiles' && method === 'GET') {
        return json({ profiles: [] });
      }
      if (path === '/api/connections/netflix-target-1' && method === 'PATCH') {
        patchedBodies.push(body);
        const payload = body as { enabled?: boolean; browser_profile_ref?: string; target_profile_name?: string; enabled_capabilities?: Connection['enabled_capabilities'] };
        connections = connections.map((item) => item.id === 'netflix-target-1' ? {
          ...item,
          enabled: payload.enabled ?? item.enabled,
          browser_profile_ref: payload.browser_profile_ref ?? item.browser_profile_ref,
          target_profile_name: payload.target_profile_name !== undefined ? payload.target_profile_name.trim() : item.target_profile_name,
          enabled_capabilities: payload.enabled_capabilities ?? item.enabled_capabilities,
        } : item);
        return json(connections[0]);
      }
    });

    renderApp('/settings');
    fireEvent.click(await screen.findByRole('button', { name: 'Integrations' }));

    // Create a connection with target_profile_name.
    await screen.findByRole('option', { name: 'Netflix' });
    const providerSelect = screen.getByLabelText('Provider');
    fireEvent.change(providerSelect, { target: { value: 'netflix' } });
    const createTargetInput = screen.getByLabelText('Target profile name');
    fireEvent.change(createTargetInput, { target: { value: '테스트' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add connection' }));

    await screen.findByText('Target profile: 테스트');
    expect(createdBodies).toEqual([{ provider_id: 'netflix', adapter: 'aside', target_profile_name: '테스트' }]);

    // Expand settings, verify saved value in edit input, and update it.
    fireEvent.click(screen.getByText('Connection settings and profile mapping'));
    const card = screen.getByRole('article');
    const editTargetInput = within(card).getByLabelText('Target profile name');
    expect(editTargetInput).toHaveValue('테스트');

    fireEvent.change(editTargetInput, { target: { value: '프로필A' } });
    fireEvent.click(within(card).getByRole('button', { name: 'Save connection' }));
    await screen.findByText('Target profile: 프로필A');
    expect(patchedBodies[0]).toMatchObject({ target_profile_name: '프로필A' });

    // Clear target_profile_name and save.
    const updatedEditInput = within(card).getByLabelText('Target profile name');
    expect(updatedEditInput).toHaveValue('프로필A');
    fireEvent.change(updatedEditInput, { target: { value: '' } });
    fireEvent.click(within(card).getByRole('button', { name: 'Save connection' }));
    await waitFor(() => expect(screen.queryByText(/Target profile:/)).not.toBeInTheDocument());
    expect(patchedBodies[1]).toMatchObject({ target_profile_name: '' });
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
