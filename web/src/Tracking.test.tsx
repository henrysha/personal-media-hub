import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { clearCSRFToken } from './api/client';
import { createAppRouter } from './router';

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function renderApp(initialPath: string) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const history = createMemoryHistory({ initialEntries: [initialPath] });
  const router = createAppRouter(history);
  return render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

const CSRF = 'csrf-tracking-test';

const session = {
  authenticated: true,
  active_profile_id: 'prof-1',
  unlocked_profile_ids: [],
  csrf_token: CSRF,
  expires_at: '2027-01-01T00:00:00Z',
};

const profiles = [
  {
    id: 'prof-1',
    name: 'Alex',
    kind: 'individual',
    has_pin: false,
    is_locked: false,
    member_profile_ids: [],
    preferences: {},
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
  },
];

function libraryItem(overrides: Record<string, unknown> = {}) {
  return {
    title_id: 'show-1',
    type: 'tv',
    title: 'Ongoing Show',
    episodes_hydrated: true,
    in_watchlist: true,
    favorite: false,
    notes: '',
    status: 'watching',
    derived_status: 'watching',
    progress: { total_episodes: 4, released_episodes: 3, watched_episodes: 1, movie_watched: false },
    next_episode: {
      episode_id: 'ep-2',
      season_number: 1,
      episode_number: 2,
      name: 'The Second',
      air_date: '2026-05-08',
    },
    created_at: '2026-06-01T00:00:00Z',
    updated_at: '2026-06-02T00:00:00Z',
    ...overrides,
  };
}

interface Call {
  method: string;
  url: string;
  headers: Record<string, string>;
  body: unknown;
}

function installFetch(handler: (call: Call) => Response | undefined) {
  const calls: Call[] = [];
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const call: Call = {
      method: init?.method ?? 'GET',
      url,
      headers: (init?.headers ?? {}) as Record<string, string>,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    };
    calls.push(call);
    if (url === '/api/health') {
      return jsonResponse({ status: 'ok' });
    }
    if (url === '/api/auth/session') {
      return jsonResponse(session);
    }
    if (url === '/api/profiles') {
      return jsonResponse({ profiles });
    }
    return handler(call) ?? jsonResponse({ detail: 'not found' }, 404);
  });
  vi.stubGlobal('fetch', fetchMock);
  return calls;
}

describe('Home, Library, History and Title tracking UI', () => {
  afterEach(() => {
    clearCSRFToken();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('Home shows continue-watching with next episode, newly aired episodes, and marks watched with CSRF', async () => {
    const calls = installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/home') {
        return jsonResponse({
          today: '2026-06-15',
          continue_watching: [libraryItem()],
          newly_aired: [
            {
              title_id: 'show-2',
              title: 'Fresh Show',
              episode_id: 'ep-9',
              season_number: 2,
              episode_number: 1,
              episode_name: 'Premiere',
              air_date: '2026-06-12',
            },
          ],
        });
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history') {
        return jsonResponse({ event: {}, library: libraryItem() }, 201);
      }
    });

    renderApp('/');

    const card = await screen.findByTestId('continue-card');
    expect(within(card).getByText('Ongoing Show')).toBeInTheDocument();
    expect(within(card).getByText(/Next: S01E02 · The Second/)).toBeInTheDocument();
    expect(within(card).getByText('1 / 3 released episodes watched')).toBeInTheDocument();

    const aired = await screen.findByTestId('newly-aired-row');
    expect(within(aired).getByText('Fresh Show')).toBeInTheDocument();
    expect(within(aired).getByText(/S02E01 · Premiere · aired 2026-06-12/)).toBeInTheDocument();

    fireEvent.click(within(card).getByRole('button', { name: 'Mark S01E02 watched' }));
    await waitFor(() => {
      expect(calls.some((c) => c.method === 'POST' && c.url === '/api/profiles/prof-1/history')).toBe(true);
    });
    const post = calls.find((c) => c.method === 'POST')!;
    expect(post.body).toEqual({ title_id: 'show-1', episode_id: 'ep-2' });
    expect(post.headers['X-CSRF-Token']).toBe(CSRF);
  });

  it('Home renders empty states', async () => {
    installFetch((c) => {
      if (c.url === '/api/profiles/prof-1/home') {
        return jsonResponse({ today: '2026-06-15', continue_watching: [], newly_aired: [] });
      }
    });
    renderApp('/');
    expect(await screen.findByTestId('continue-empty')).toBeInTheDocument();
    expect(screen.getByTestId('aired-empty')).toBeInTheDocument();
  });

  it('Library renders canonical tabs, switches tab queries, paginates, and shows empty states', async () => {
    const calls = installFetch((c) => {
      if (c.method !== 'GET' || !c.url.startsWith('/api/profiles/prof-1/library?')) {
        return undefined;
      }
      const qs = new URL(c.url, 'http://x').searchParams;
      const counts = { all: 13, watching: 13, completed: 0 };
      if (qs.get('tab') === 'watching') {
        const offset = Number(qs.get('offset') ?? 0);
        const items =
          offset === 0
            ? Array.from({ length: 12 }, (_, i) =>
                libraryItem({ title_id: `t${i}`, title: `Show ${i}` }),
              )
            : [libraryItem({ title_id: 't12', title: 'Show 12' })];
        return jsonResponse({ items, total: 13, limit: 12, offset, counts });
      }
      return jsonResponse({ items: [], total: 0, limit: 12, offset: 0, counts });
    });

    renderApp('/library');

    for (const label of [
      'Want to Watch',
      'Watching',
      'Caught Up',
      'Completed',
      'Paused',
      'Dropped',
      'Favorites',
      'Dismissed',
    ]) {
      expect(await screen.findByRole('tab', { name: new RegExp(label) })).toBeInTheDocument();
    }

    expect(await screen.findAllByTestId('library-card')).toHaveLength(12);
    expect(screen.getByTestId('library-page-info')).toHaveTextContent('1–12 of 13');

    fireEvent.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('Show 12')).toBeInTheDocument();
    expect(screen.getAllByTestId('library-card')).toHaveLength(1);

    fireEvent.click(screen.getByRole('tab', { name: /Completed/ }));
    expect(await screen.findByTestId('library-empty')).toHaveTextContent('Nothing in Completed yet.');
    expect(calls.some((c) => c.url.includes('tab=completed'))).toBe(true);

    fireEvent.click(screen.getByLabelText('Watchlist only'));
    await waitFor(() => {
      expect(calls.some((c) => c.url.includes('watchlist=true'))).toBe(true);
    });
  });

  it('History shows precision badges and supports append-only correction and void with confirmation', async () => {
    let events = [
      {
        id: 'ev-1',
        profile_id: 'prof-1',
        title_id: 'show-1',
        title: 'Ongoing Show',
        type: 'tv',
        episode_id: 'ep-1',
        season_number: 1,
        episode_number: 1,
        episode_name: 'Pilot',
        source: 'manual',
        watched_date: '2026-06-01',
        precision: 'date',
        completion_state: 'completed',
        state: 'active',
        created_at: '2026-06-01T00:00:00Z',
      },
      {
        id: 'ev-2',
        profile_id: 'prof-1',
        title_id: 'movie-1',
        title: 'A Film',
        type: 'movie',
        source: 'manual',
        watched_date: '2026-05-30',
        watched_at: '2026-05-31T01:30:59.123456789Z',
        precision: 'exact',
        completion_state: 'completed',
        state: 'active',
        created_at: '2026-05-31T01:30:00Z',
      },
    ];
    const calls = installFetch((c) => {
      if (c.method === 'GET' && c.url.startsWith('/api/profiles/prof-1/history')) {
        return jsonResponse({ items: events, total: events.length, limit: 25, offset: 0 });
      }
      if (c.method === 'PATCH' && c.url === '/api/history/ev-1') {
        return jsonResponse({ event: { ...events[0], id: 'ev-3' }, superseded_id: 'ev-1', library: libraryItem() });
      }
      if (c.method === 'PATCH' && c.url === '/api/history/ev-2') {
        return jsonResponse({ event: { ...events[1], id: 'ev-4' }, superseded_id: 'ev-2', library: libraryItem() });
      }
      if (c.method === 'DELETE' && c.url === '/api/history/ev-2') {
        events = events.filter((e) => e.id !== 'ev-2');
        return new Response(null, { status: 204 });
      }
    });

    renderApp('/history');

    const rows = await screen.findAllByTestId('history-row');
    expect(rows).toHaveLength(2);
    expect(within(rows[0]).getByTestId('precision-badge')).toHaveTextContent('Date only');
    expect(within(rows[1]).getByTestId('precision-badge')).toHaveTextContent('Exact time');
    expect(within(rows[0]).getByText(/S01E01 · Pilot/)).toBeInTheDocument();

    // Correction
    fireEvent.click(within(rows[0]).getByRole('button', { name: 'Edit' }));
    fireEvent.change(within(rows[0]).getByLabelText('Watched date'), { target: { value: '2026-05-29' } });
    fireEvent.click(within(rows[0]).getByRole('button', { name: 'Save correction' }));
    expect(await screen.findByRole('status')).toHaveTextContent('Correction saved');
    const patch = calls.find((c) => c.method === 'PATCH')!;
    expect(patch.body).toEqual({ watched_date: '2026-05-29' });
    expect(patch.headers['X-CSRF-Token']).toBe(CSRF);

    const filmRow = screen.getAllByTestId('history-row')[1];
    fireEvent.click(within(filmRow).getByRole('button', { name: 'Edit' }));
    expect(within(filmRow).getByLabelText('Watched date')).toHaveValue('2026-05-31');
    expect(within(filmRow).getByLabelText('Time in UTC (optional)')).toHaveValue('01:30:59');
    fireEvent.click(within(filmRow).getByRole('button', { name: 'Save correction' }));
    await waitFor(() => {
      expect(calls.find((c) => c.method === 'PATCH' && c.url === '/api/history/ev-2')?.body)
        .toEqual({ watched_at: '2026-05-31T01:30:59.123456789Z' });
    });
    // Void requires confirmation.
    fireEvent.click(await within(filmRow).findByRole('button', { name: 'Void' }));
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false);
    fireEvent.click(within(filmRow).getByRole('button', { name: 'Confirm void' }));
    await waitFor(() => {
      expect(screen.getByRole('status')).toHaveTextContent('Viewing voided.');
    });
    const del = calls.find((c) => c.method === 'DELETE')!;
    expect(del.url).toBe('/api/history/ev-2');
    expect(del.headers['X-CSRF-Token']).toBe(CSRF);
    await waitFor(() => {
      expect(screen.getAllByTestId('history-row')).toHaveLength(1);
    });
  });

  it('History shows an empty state', async () => {
    installFetch((c) => {
      if (c.url.startsWith('/api/profiles/prof-1/history')) {
        return jsonResponse({ items: [], total: 0, limit: 25, offset: 0 });
      }
    });
    renderApp('/history');
    expect(await screen.findByTestId('history-empty')).toBeInTheDocument();
  });

  it('Title Details tracks watchlist, rating, override, favorite, dismissal, and episode/season/all-released batches', async () => {
    let entry: ReturnType<typeof libraryItem> | null = null;
    const calls = installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-1') {
        return jsonResponse({
          id: 'show-1',
          type: 'tv',
          title: 'Ongoing Show',
          original_title: 'Ongoing Show',
          original_language: 'en',
          overview: 'A show.',
          genres: [],
          fetched_at: '2026-06-01T00:00:00Z',
          episodes_fetched_at: '2026-06-01T00:00:00Z',
          episodes_stale: false,
          hydration_status: 'complete',
          region: 'US',
          aliases: [],
          availability: [],
          offline: false,
          stale: false,
          season_count: 1,
          seasons: [
            {
              season_number: 1,
              episode_count: 3,
              episodes: [
                { id: 'ep-1', season_number: 1, episode_number: 1, name: 'Pilot', air_date: '2026-05-01' },
                { id: 'ep-2', season_number: 1, episode_number: 2, name: 'Second', air_date: '2026-05-08' },
                { id: 'ep-3', season_number: 1, episode_number: 3, name: 'Third', air_date: '2026-05-15' },
              ],
            },
          ],
          attribution: { tmdb_notice: 'TMDB notice', justwatch_notice: 'JW notice' },
        });
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-1') {
        return entry ? jsonResponse(entry) : jsonResponse({ detail: 'title is not in this profile\'s library' }, 404);
      }
      if (c.method === 'PUT' && c.url === '/api/profiles/prof-1/library/show-1') {
        const b = c.body as Record<string, unknown>;
        entry = libraryItem({
          in_watchlist: Boolean(b.in_watchlist),
          favorite: Boolean(b.favorite),
          rating: b.rating,
          status_override: b.status_override,
          status: (b.status_override as string) ?? (b.in_watchlist ? 'want_to_watch' : 'none'),
          derived_status: b.in_watchlist ? 'want_to_watch' : 'none',
          dismissed_at: b.dismissed ? '2026-06-15T00:00:00Z' : undefined,
          watched_episode_ids: [],
        });
        return jsonResponse(entry);
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history') {
        entry = libraryItem({ watched_episode_ids: ['ep-1'] });
        return jsonResponse({ event: {}, library: entry }, 201);
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history/batch') {
        const scope = (c.body as { scope: string }).scope;
        entry = libraryItem({ watched_episode_ids: scope === 'selected' ? ['ep-1', 'ep-2'] : ['ep-1', 'ep-2', 'ep-3'] });
        return jsonResponse({ marked_count: 1, already_watched_count: 0, skipped_unreleased_count: 0, library: entry });
      }
    });

    renderApp('/titles/show-1');

    const watchlistBtn = await screen.findByRole('button', { name: 'Add to watchlist' });
    expect(watchlistBtn).toHaveAttribute('aria-pressed', 'false');

    const lastPut = () => [...calls].reverse().find((c) => c.method === 'PUT')!;

    fireEvent.click(watchlistBtn);
    expect(await screen.findByRole('button', { name: 'In watchlist' })).toHaveAttribute('aria-pressed', 'true');
    expect(lastPut().body).toMatchObject({ in_watchlist: true });
    expect(lastPut().headers['X-CSRF-Token']).toBe(CSRF);

    fireEvent.change(screen.getByLabelText('Rating'), { target: { value: '9' } });
    await waitFor(() => expect(lastPut().body).toMatchObject({ in_watchlist: true, rating: 9 }));

    fireEvent.change(screen.getByLabelText('Status'), { target: { value: 'paused' } });
    await waitFor(() => expect(lastPut().body).toMatchObject({ status_override: 'paused', rating: 9 }));

    fireEvent.click(screen.getByRole('button', { name: '☆ Favorite' }));
    await waitFor(() => expect(lastPut().body).toMatchObject({ favorite: true, status_override: 'paused' }));

    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    await waitFor(() => expect(lastPut().body).toMatchObject({ dismissed: true }));

    // Single episode
    fireEvent.click(screen.getByRole('button', { name: 'Mark S1E1 watched' }));
    await waitFor(() => {
      const post = calls.find((c) => c.method === 'POST' && c.url.endsWith('/history'))!;
      expect(post.body).toEqual({ title_id: 'show-1', episode_id: 'ep-1' });
      expect(post.headers['X-CSRF-Token']).toBe(CSRF);
    });
    expect(await screen.findAllByTestId('episode-watched')).toHaveLength(1);

    fireEvent.click(screen.getByRole('checkbox', { name: 'Select S1E2' }));
    fireEvent.click(screen.getByRole('button', { name: 'Mark selected watched (1)' }));
    await waitFor(() => {
      const batch = calls.find((c) => c.url.endsWith('/history/batch'))!;
      expect(batch.body).toEqual({ scope: 'selected', episode_ids: ['ep-2'], title_id: 'show-1' });
      expect(batch.headers['X-CSRF-Token']).toBe(CSRF);
      expect(screen.getAllByTestId('episode-watched')).toHaveLength(2);
    });

    // Season batch
    fireEvent.click(screen.getByRole('button', { name: 'Mark season 1 watched' }));
    await waitFor(() => {
      const batch = calls.filter((c) => c.url.endsWith('/history/batch'));
      expect(batch.at(-1)!.body).toEqual({ scope: 'season', season_number: 1, title_id: 'show-1' });
    });
    await waitFor(() => expect(screen.getAllByTestId('episode-watched')).toHaveLength(3));

    // All released batch
    fireEvent.click(screen.getByRole('button', { name: 'Mark all released watched' }));
    await waitFor(() => {
      const batch = calls.filter((c) => c.url.endsWith('/history/batch'));
      expect(batch.at(-1)!.body).toEqual({ scope: 'all_released', title_id: 'show-1' });
    });
  });
});
