import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { clearCSRFToken } from './api/client';
import { clearDismissedBulkJobsForTest } from './hooks/useBulkTitlesJob';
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

const CSRF = 'csrf-bulk-test';

const profiles = [
  {
    id: 'prof-1',
    name: 'Henry',
    kind: 'individual',
    has_pin: false,
    is_locked: false,
    member_profile_ids: [],
    preferences: {},
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
  },
  {
    id: 'prof-2',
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

function idleStatus(profileId: string) {
  return {
    job_id: '',
    profile_id: profileId,
    status: 'idle',
    total: 0,
    completed: 0,
    marked_titles: 0,
    already_watched_titles: 0,
    failed_titles: 0,
    marked_events: 0,
    created_event_ids: [],
    results: [],
  };
}

interface Call {
  method: string;
  url: string;
  headers: Record<string, string>;
  body: unknown;
}

function installFetch(
  handler: (call: Call) => Response | Promise<Response> | undefined,
  opts?: { initialProfileId?: string },
) {
  const calls: Call[] = [];
  let activeProfileId = opts?.initialProfileId ?? 'prof-1';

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
      return jsonResponse({
        authenticated: true,
        active_profile_id: activeProfileId,
        unlocked_profile_ids: [],
        csrf_token: CSRF,
        expires_at: '2027-01-01T00:00:00Z',
      });
    }
    if (url === '/api/profiles') {
      return jsonResponse({ profiles });
    }
    const selectMatch = url.match(/^\/api\/profiles\/([^/]+)\/select$/);
    if (call.method === 'POST' && selectMatch) {
      activeProfileId = selectMatch[1];
      return jsonResponse({
        active_profile_id: activeProfileId,
        unlocked_profile_ids: [],
      });
    }
    const custom = handler(call);
    if (custom) {
      return custom;
    }
    const statusMatch = url.match(/^\/api\/profiles\/([^/]+)\/history\/batch-titles\/status$/);
    if (call.method === 'GET' && statusMatch) {
      return jsonResponse(idleStatus(statusMatch[1]));
    }
    return jsonResponse({ detail: 'not found' }, 404);
  });
  vi.stubGlobal('fetch', fetchMock);
  return calls;
}

describe('Bulk mark-as-watched UI (Library, Discover, Search, Title Detail, Undo)', () => {
  afterEach(() => {
    clearCSRFToken();
    clearDismissedBulkJobsForTest();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('Library multi-select runs async batch-titles job, shows progress & summary, and supports one-click Undo via job_id', async () => {
    let libraryFetches = 0;
    let pollCount = 0;

    const calls = installFetch((c) => {
      if (c.method === 'GET' && c.url.startsWith('/api/profiles/prof-1/library')) {
        libraryFetches += 1;
        return jsonResponse({
          items: [
            {
              title_id: 'm-1',
              type: 'movie',
              title: 'Dune',
              episodes_hydrated: false,
              in_watchlist: true,
              favorite: false,
              notes: '',
              status: 'watching',
              derived_status: 'watching',
              progress: { total_episodes: 0, released_episodes: 0, watched_episodes: 0, movie_watched: false },
              created_at: '2026-06-01T00:00:00Z',
              updated_at: '2026-06-01T00:00:00Z',
            },
            {
              title_id: 'tv-1',
              type: 'tv',
              title: 'Severance',
              episodes_hydrated: true,
              in_watchlist: true,
              favorite: false,
              notes: '',
              status: 'watching',
              derived_status: 'watching',
              progress: { total_episodes: 2, released_episodes: 2, watched_episodes: 0, movie_watched: false },
              created_at: '2026-06-01T00:00:00Z',
              updated_at: '2026-06-01T00:00:00Z',
            },
          ],
          total: 2,
          limit: 12,
          offset: 0,
          counts: { watching: 2 },
        });
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history/batch-titles') {
        return jsonResponse(
          {
            job_id: 'job-1',
            profile_id: 'prof-1',
            status: 'running',
            watched_date: '2026-06-10',
            total: 2,
            completed: 0,
            marked_titles: 0,
            already_watched_titles: 0,
            failed_titles: 0,
            marked_events: 0,
            current_title: 'Dune',
            current_phase: 'marking',
            created_event_ids: [],
            results: [],
          },
          202,
        );
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/history/batch-titles/job-1') {
        pollCount += 1;
        return jsonResponse({
          job_id: 'job-1',
          profile_id: 'prof-1',
          status: 'completed',
          watched_date: '2026-06-10',
          total: 2,
          completed: 2,
          marked_titles: 1,
          already_watched_titles: 0,
          failed_titles: 1,
          marked_events: 1,
          created_event_ids: ['ev-dune-1'],
          results: [
            { target_key: 'title:m-1', title_id: 'm-1', title: 'Dune', status: 'marked', marked_events: 1 },
            { target_key: 'title:tv-1', title_id: 'tv-1', title: 'Severance', status: 'failed', marked_events: 0, error: 'hydration failed' },
          ],
        });
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history/batch-void') {
        return jsonResponse({ voided_count: 1, already_voided_count: 0 });
      }
      return undefined;
    });

    renderApp('/library');
    await screen.findByText('Dune');

    fireEvent.click(screen.getByRole('button', { name: 'Select' }));
    fireEvent.click(screen.getByRole('button', { name: 'Select visible' }));
    expect(screen.getByTestId('bulk-selected-count')).toHaveTextContent('2 selected');

    fireEvent.change(screen.getByLabelText('Bulk watched date'), {
      target: { value: '2026-06-10' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Mark watched (2)' }));

    await screen.findByTestId('bulk-job-progress');
    expect(screen.getByTestId('bulk-job-progress')).toHaveTextContent('0/2');

    await screen.findByTestId('bulk-job-summary', {}, { timeout: 3000 });
    expect(pollCount).toBeGreaterThanOrEqual(1);
    expect(screen.getByTestId('bulk-job-summary')).toHaveTextContent('1 marked (1 event)');
    expect(screen.getByTestId('bulk-job-summary')).toHaveTextContent('1 failed');
    expect(screen.getByTestId('bulk-job-summary')).toHaveTextContent('hydration failed');

    const startCall = calls.find((c) => c.url === '/api/profiles/prof-1/history/batch-titles');
    expect(startCall?.body).toEqual({
      targets: [{ title_id: 'm-1' }, { title_id: 'tv-1' }],
      watched_date: '2026-06-10',
    });
    expect(startCall?.headers['X-CSRF-Token']).toBe(CSRF);

    const fetchesBeforeUndo = libraryFetches;
    fireEvent.click(screen.getByRole('button', { name: 'Undo' }));

    await waitFor(() => {
      expect(screen.getByTestId('bulk-job-summary')).toHaveTextContent('Undid 1 watch event.');
    });
    const voidCall = calls.find((c) => c.url === '/api/profiles/prof-1/history/batch-void');
    expect(voidCall?.body).toEqual({ job_id: 'job-1' });
    expect(voidCall?.headers['X-CSRF-Token']).toBe(CSRF);
    await waitFor(() => {
      expect(libraryFetches).toBeGreaterThan(fetchesBeforeUndo);
    });
  });

  it('Discover and Search multi-select omits watched_date when untouched and submits mixed local + TMDB-ref targets', async () => {
    const calls = installFetch((c) => {
      if (c.method === 'GET' && c.url.startsWith('/api/discover')) {
        return jsonResponse({
          region: 'US',
          source: 'tmdb',
          offline: false,
          results: [
            {
              id: 'tmdb:tv:93405',
              tmdb_id: 93405,
              type: 'tv',
              title: 'Squid Game',
              entitled_offers: [],
              transactional_offers: [],
              availability_stale: false,
              availability_unverified: false,
            },
          ],
          unverified_or_stale_results: [],
          active_entitled_providers: [],
          attribution: { tmdb_notice: 'TMDB', justwatch_notice: 'JW' },
        });
      }
      if (c.method === 'GET' && c.url.startsWith('/api/search')) {
        return jsonResponse({
          query: 'kingdom',
          region: 'US',
          language: 'en-US',
          source: 'tmdb',
          offline: false,
          stale: false,
          results: [
            {
              id: 'local-kingdom-1',
              tmdb_id: 70593,
              type: 'tv',
              title: 'Kingdom',
              original_title: '킹덤',
              original_language: 'ko',
              source: 'local',
            },
          ],
          attribution: { tmdb_notice: 'TMDB', justwatch_notice: 'JW' },
        });
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history/batch-titles') {
        return jsonResponse(
          {
            job_id: 'job-disc-1',
            profile_id: 'prof-1',
            status: 'completed',
            total: 2,
            completed: 2,
            marked_titles: 2,
            already_watched_titles: 0,
            failed_titles: 0,
            marked_events: 10,
            created_event_ids: ['e1', 'e2'],
            results: [],
          },
          202,
        );
      }
      return undefined;
    });

    renderApp('/discover');
    await screen.findByText('Squid Game');

    fireEvent.click(screen.getByRole('button', { name: 'Select' }));
    fireEvent.click(screen.getByRole('button', { name: 'Select Squid Game' }));
    expect(screen.getByTestId('bulk-selected-count')).toHaveTextContent('1 selected');

    fireEvent.change(screen.getByPlaceholderText(/Search by English/i), {
      target: { value: 'kingdom' },
    });
    fireEvent.submit(screen.getByPlaceholderText(/Search by English/i).closest('form')!);
    await screen.findByText('Kingdom');

    fireEvent.click(screen.getByRole('button', { name: 'Select Kingdom' }));
    expect(screen.getByTestId('bulk-selected-count')).toHaveTextContent('2 selected');

    // Leave watched date picker untouched (blank) -> watched_date must be omitted from payload.
    expect(screen.getByLabelText('Bulk watched date')).toHaveValue('');
    fireEvent.click(screen.getByRole('button', { name: 'Mark watched (2)' }));

    await screen.findByTestId('bulk-job-summary');
    const startCall = calls.find((c) => c.url === '/api/profiles/prof-1/history/batch-titles');
    expect(startCall?.body).toEqual({
      targets: [
        { media_type: 'tv', tmdb_id: 93405 },
        { title_id: 'local-kingdom-1' },
      ],
    });
  });

  it('Title Detail supports up_to_episode, season Select all/Clear, watched date picker, and Undo via undo_batch_id', async () => {
    let watchedEpisodeIds: string[] = [];

    const calls = installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-1') {
        return jsonResponse({
          id: 'show-1',
          type: 'tv',
          title: 'Andor',
          region: 'US',
          hydration_status: 'complete',
          episodes_fetched_at: '2026-06-01T00:00:00Z',
          fetched_at: '2026-06-01T00:00:00Z',
          seasons: [
            {
              season_number: 1,
              episode_count: 2,
              episodes: [
                { id: 'ep-1', season_number: 1, episode_number: 1, name: 'Kassa', air_date: '2022-09-21' },
                { id: 'ep-2', season_number: 1, episode_number: 2, name: 'That Would Be Me', air_date: '2022-09-21' },
              ],
            },
            {
              season_number: 0,
              episode_count: 1,
              episodes: [
                { id: 'ep-sp', season_number: 0, episode_number: 1, name: 'Special', air_date: '2022-09-01' },
              ],
            },
          ],
          attribution: { tmdb_notice: 'TMDB', justwatch_notice: 'JW' },
        });
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-1') {
        return jsonResponse({
          title_id: 'show-1',
          type: 'tv',
          title: 'Andor',
          episodes_hydrated: true,
          in_watchlist: false,
          favorite: false,
          notes: '',
          status: watchedEpisodeIds.length > 0 ? 'watching' : 'want_to_watch',
          derived_status: watchedEpisodeIds.length > 0 ? 'watching' : 'want_to_watch',
          progress: {
            total_episodes: 2,
            released_episodes: 2,
            watched_episodes: watchedEpisodeIds.length,
            movie_watched: false,
          },
          watched_episode_ids: watchedEpisodeIds,
          created_at: '2026-06-01T00:00:00Z',
          updated_at: '2026-06-01T00:00:00Z',
        });
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history/batch') {
        watchedEpisodeIds = ['ep-1', 'ep-2'];
        return jsonResponse({
          marked_count: 2,
          already_watched_count: 0,
          skipped_unreleased_count: 0,
          created_event_ids: ['ev-1', 'ev-2'],
          undo_batch_id: 'ub-1',
          library: {
            title_id: 'show-1',
            type: 'tv',
            title: 'Andor',
            episodes_hydrated: true,
            in_watchlist: false,
            favorite: false,
            notes: '',
            status: 'completed',
            derived_status: 'completed',
            progress: { total_episodes: 2, released_episodes: 2, watched_episodes: 2, movie_watched: false },
            watched_episode_ids: ['ep-1', 'ep-2'],
            created_at: '2026-06-01T00:00:00Z',
            updated_at: '2026-06-01T00:00:00Z',
          },
        });
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history/batch-void') {
        watchedEpisodeIds = [];
        return jsonResponse({ voided_count: 2, already_voided_count: 0 });
      }
      return undefined;
    });

    renderApp('/titles/show-1');
    await screen.findByText('Kassa');

    // Watched date starts blank (server timezone default).
    expect(screen.getByLabelText('Watched date')).toHaveValue('');

    fireEvent.click(screen.getByRole('button', { name: 'Select all unwatched in season 1' }));
    expect(screen.getByRole('button', { name: 'Mark selected watched (2)' })).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Clear season 1 selection' }));
    expect(screen.queryByRole('button', { name: /Mark selected watched/ })).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /Season 0/ }));
    expect(screen.queryByRole('button', { name: 'Mark watched up to S0E1' })).not.toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('Watched date'), {
      target: { value: '2026-06-05' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Mark watched up to S1E2' }));

    await screen.findByTestId('bulk-undo-banner');
    expect(screen.getByTestId('bulk-undo-banner')).toHaveTextContent('Marked 2 episodes watched.');

    const batchCall = calls.find((c) => c.url === '/api/profiles/prof-1/history/batch');
    expect(batchCall?.body).toEqual({
      title_id: 'show-1',
      scope: 'up_to_episode',
      episode_id: 'ep-2',
      watched_date: '2026-06-05',
    });

    fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
    await waitFor(() => {
      expect(screen.getByTestId('bulk-undo-banner')).toHaveTextContent('Undid watch events.');
    });
    const voidCall = calls.find((c) => c.url === '/api/profiles/prof-1/history/batch-void');
    expect(voidCall?.body).toEqual({ undo_batch_id: 'ub-1' });
  });

  it('Switching active profile clears Library and Discover multi-select state and resets pending start state', async () => {
    const deferred: { resolve: ((res: Response) => void) | null } = { resolve: null };
    const calls = installFetch((c) => {
      if (c.method === 'GET' && c.url.includes('/library')) {
        return jsonResponse({
          items: [
            {
              title_id: 'm-1',
              type: 'movie',
              title: 'Dune',
              episodes_hydrated: false,
              in_watchlist: true,
              favorite: false,
              notes: '',
              status: 'watching',
              derived_status: 'watching',
              progress: { total_episodes: 0, released_episodes: 0, watched_episodes: 0, movie_watched: false },
              created_at: '2026-06-01T00:00:00Z',
              updated_at: '2026-06-01T00:00:00Z',
            },
          ],
          total: 1,
          limit: 12,
          offset: 0,
          counts: { watching: 1 },
        });
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history/batch-titles') {
        return new Promise<Response>((resolve) => {
          deferred.resolve = resolve;
        });
      }
      return undefined;
    });

    renderApp('/library');
    await screen.findByText('Dune');

    // Select a title under prof-1 and start a POST that stays pending.
    fireEvent.click(screen.getByRole('button', { name: 'Select' }));
    fireEvent.click(screen.getByRole('button', { name: 'Select Dune' }));
    expect(screen.getByTestId('bulk-selected-count')).toHaveTextContent('1 selected');
    fireEvent.click(screen.getByRole('button', { name: 'Mark watched (1)' }));
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Marking...' })).toBeDisabled();
    });

    // Switch active profile to prof-2 (Alex) while POST is still pending!
    fireEvent.click(screen.getByTestId('active-profile-button'));
    fireEvent.click(await screen.findByText('Alex'));

    await screen.findByText('Dune');
    // Select mode & selection must be cleared under prof-2.
    expect(screen.queryByTestId('bulk-action-bar')).not.toBeInTheDocument();

    // Entering select mode under prof-2 must NOT be stuck in "Marking..." from prof-1's pending POST.
    fireEvent.click(screen.getByRole('button', { name: 'Select' }));
    fireEvent.click(screen.getByRole('button', { name: 'Select Dune' }));
    expect(screen.getByRole('button', { name: 'Mark watched (1)' })).toBeEnabled();

    // Clean up deferred promise.
    deferred.resolve?.(
      jsonResponse({
        job_id: 'stale-job',
        profile_id: 'prof-1',
        status: 'completed',
        total: 1,
        completed: 1,
        marked_titles: 1,
        already_watched_titles: 0,
        failed_titles: 0,
        marked_events: 1,
        created_event_ids: ['e1'],
        results: [],
      }, 202),
    );
    expect(calls.some((c) => c.url === '/api/profiles/prof-2/history/batch-titles')).toBe(false);
  });

  it('Recovers from transient status poll failures and surfaces completed summary + Undo on remount', async () => {
    let pollAttempt = 0;
    installFetch((c) => {
      if (c.method === 'GET' && c.url.startsWith('/api/profiles/prof-1/library')) {
        return jsonResponse({
          items: [
            {
              title_id: 'm-1',
              type: 'movie',
              title: 'Dune',
              episodes_hydrated: false,
              in_watchlist: true,
              favorite: false,
              notes: '',
              status: 'watching',
              derived_status: 'watching',
              progress: { total_episodes: 0, released_episodes: 0, watched_episodes: 0, movie_watched: false },
              created_at: '2026-06-01T00:00:00Z',
              updated_at: '2026-06-01T00:00:00Z',
            },
          ],
          total: 1,
          limit: 12,
          offset: 0,
          counts: { watching: 1 },
        });
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/history/batch-titles/status') {
        return jsonResponse({
          job_id: 'job-recover',
          profile_id: 'prof-1',
          status: 'running',
          total: 1,
          completed: 0,
          marked_titles: 0,
          already_watched_titles: 0,
          failed_titles: 0,
          marked_events: 0,
          current_title: 'Dune',
          current_phase: 'marking',
          created_event_ids: [],
          results: [],
        });
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/history/batch-titles/job-recover') {
        pollAttempt += 1;
        if (pollAttempt === 1) {
          return jsonResponse({ detail: 'temporary 503' }, 503);
        }
        return jsonResponse({
          job_id: 'job-recover',
          profile_id: 'prof-1',
          status: 'completed',
          total: 1,
          completed: 1,
          marked_titles: 1,
          already_watched_titles: 0,
          failed_titles: 0,
          marked_events: 1,
          created_event_ids: ['ev-r1'],
          results: [
            { target_key: 'title:m-1', title_id: 'm-1', title: 'Dune', status: 'marked', marked_events: 1 },
          ],
        });
      }
      return undefined;
    });

    const first = renderApp('/library');
    await screen.findByTestId('bulk-job-progress');

    // First poll fails with 503, retry recovers cleanly to completed summary + Undo.
    await screen.findByTestId('bulk-job-summary', {}, { timeout: 4000 });
    expect(pollAttempt).toBe(2);
    expect(screen.getByRole('button', { name: 'Undo' })).toBeInTheDocument();
    first.unmount();

    // Remounting when status endpoint returns a completed (un-dismissed) job surfaces summary + Undo.
    installFetch((c) => {
      if (c.method === 'GET' && c.url.startsWith('/api/profiles/prof-1/library')) {
        return jsonResponse({ items: [], total: 0, limit: 12, offset: 0, counts: {} });
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/history/batch-titles/status') {
        return jsonResponse({
          job_id: 'job-remount',
          profile_id: 'prof-1',
          status: 'completed',
          total: 1,
          completed: 1,
          marked_titles: 1,
          already_watched_titles: 0,
          failed_titles: 0,
          marked_events: 3,
          created_event_ids: ['e1', 'e2', 'e3'],
          results: [],
        });
      }
      return undefined;
    });

    renderApp('/library');
    await screen.findByTestId('bulk-job-summary');
    expect(screen.getByTestId('bulk-job-summary')).toHaveTextContent('1 marked (3 events)');
    expect(screen.getByRole('button', { name: 'Undo' })).toBeInTheDocument();
  });
});
