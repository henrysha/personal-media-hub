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
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const history = createMemoryHistory({ initialEntries: [initialPath] });
  const router = createAppRouter(history);

  return render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

const CSRF = 'csrf-discover-recs-test';

const session = {
  authenticated: true,
  active_profile_id: 'prof-hh',
  unlocked_profile_ids: ['prof-1'],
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
  {
    id: 'prof-hh',
    name: 'Living Room',
    kind: 'household',
    has_pin: false,
    is_locked: false,
    member_profile_ids: ['prof-1'],
    preferences: {},
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
  },
];

describe('Discover filters and Home Recommended tonight UI', () => {
  afterEach(() => {
    clearCSRFToken();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('Discover sends entitled-subscription filter params and renders availability + stale badges', async () => {
    const discoverURLs: string[] = [];

    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(session);
      if (url === '/api/profiles') return jsonResponse({ profiles });
      if (url.startsWith('/api/discover')) {
        discoverURLs.push(url);
        return jsonResponse({
          region: 'US',
          language: 'en-US',
          entitled_only: !url.includes('entitled_only=false'),
          active_entitled_providers: [
            { provider_id: 'netflix', provider_name: 'Netflix', tmdb_provider_ids: [8, 1796] },
          ],
          results: [
            {
              id: 'title-seoul',
              type: 'tv',
              tmdb_id: 99100,
              title: 'Seoul Signal',
              original_title: '시그널',
              original_language: 'ko',
              release_year: 2024,
              runtime_minutes: 55,
              series_status: 'ended',
              episode_count: 8,
              genres: ['Sci-Fi', 'Thriller'],
              overview: 'A time-spanning mystery thriller.',
              poster_url: '/api/posters/tmdb_tv_99100_abc.jpg',
              vote_average: 8.5,
              entitled_offers: [
                {
                  provider_id: 'netflix',
                  provider_name: 'Netflix',
                  tmdb_provider_id: 8,
                  region: 'US',
                  offer_type: 'flatrate',
                  observed_at: '2026-11-29T00:00:00Z',
                  expires_at: '2026-11-30T00:00:00Z',
                  is_stale: true,
                },
              ],
              streaming_offers: [],
              transactional_offers: [
                {
                  provider_id: 'apple-tv-plus',
                  provider_name: 'Apple TV',
                  tmdb_provider_id: 2,
                  region: 'US',
                  offer_type: 'buy',
                  observed_at: '2026-12-01T00:00:00Z',
                  expires_at: '2026-12-02T00:00:00Z',
                  is_stale: false,
                },
              ],
              availability_stale: true,
              availability_unverified: false,
              source: 'cache',
            },
          ],
          source: 'cache',
          offline: false,
          stale: true,
          attribution: {
            tmdb_notice: 'This product uses the TMDB API but is not endorsed or certified by TMDB.',
            justwatch_notice: 'Streaming availability data is provided by TMDB via JustWatch.',
          },
        });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/discover');

    const card = await screen.findByTestId('discover-card');
    expect(within(card).getByText('Seoul Signal')).toBeInTheDocument();
    expect(within(card).getByTestId('entitled-provider-badge')).toHaveTextContent('Netflix');
    expect(within(card).getByTestId('transactional-badge')).toHaveTextContent('Rent/Buy: Apple TV');
    expect(within(card).getByTestId('availability-stale-badge')).toHaveTextContent('Stale availability');

    // Adjust filters: media_type=tv, language=ko, genre=Sci-Fi, completed_only=true, max_episodes=10
    fireEvent.change(screen.getByLabelText('Media type'), { target: { value: 'tv' } });
    fireEvent.change(screen.getByLabelText('Language'), { target: { value: 'ko' } });
    fireEvent.change(screen.getByLabelText('Genre'), { target: { value: 'Sci-Fi' } });
    fireEvent.change(screen.getByLabelText('Max episodes'), { target: { value: '10' } });
    fireEvent.click(screen.getByLabelText('Completed series only'));

    await waitFor(() => {
      const last = discoverURLs[discoverURLs.length - 1] ?? '';
      expect(last).toContain('media_type=tv');
      expect(last).toContain('language=ko');
      expect(last).toContain('genre=Sci-Fi');
      expect(last).toContain('max_episodes=10');
      expect(last).toContain('completed_only=true');
    });
  });

  it('Home renders Recommended tonight with household badge, rule-based reasons, and watchlist/dismiss quick actions', async () => {
    const putCalls: Array<{ url: string; body: unknown; csrf?: string }> = [];

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method ?? 'GET';
      const headers = (init?.headers ?? {}) as Record<string, string>;

      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(session);
      if (url === '/api/profiles') return jsonResponse({ profiles });
      if (url === '/api/profiles/prof-hh/home') {
        return jsonResponse({
          today: '2026-12-01',
          continue_watching: [],
          newly_aired: [],
          upcoming_renewals: [],
        });
      }
      if (url.startsWith('/api/profiles/prof-hh/recommendations')) {
        return jsonResponse({
          profile_id: 'prof-hh',
          profile_name: 'Living Room',
          profile_kind: 'household',
          region: 'US',
          entitled_only: true,
          rewatch: false,
          included_member_count: 1,
          locked_member_count: 1,
          active_entitled_providers: [
            { provider_id: 'netflix', provider_name: 'Netflix', tmdb_provider_ids: [8] },
          ],
          items: [
            {
              title_id: 'title-rec-1',
              type: 'movie',
              title: 'Orbital Dawn',
              original_title: 'Orbital Dawn',
              original_language: 'en',
              release_year: 2025,
              runtime_minutes: 118,
              genres: ['Sci-Fi', 'Thriller'],
              poster_url: '/api/posters/tmdb_movie_101_xyz.jpg',
              in_watchlist: false,
              reasons: ['Available on Netflix', 'Matches your Sci-Fi & Thriller favorites'],
              entitled_offers: [
                {
                  provider_id: 'netflix',
                  provider_name: 'Netflix',
                  tmdb_provider_id: 8,
                  region: 'US',
                  offer_type: 'flatrate',
                  observed_at: '2026-12-01T00:00:00Z',
                  expires_at: '2026-12-02T00:00:00Z',
                  is_stale: false,
                },
              ],
              streaming_offers: [],
              transactional_offers: [],
              availability_stale: false,
            },
          ],
          attribution: {
            tmdb_notice: 'TMDB notice',
            justwatch_notice: 'JustWatch notice',
          },
        });
      }
      if (method === 'PUT' && url === '/api/profiles/prof-hh/library/title-rec-1') {
        putCalls.push({
          url,
          body: init?.body ? JSON.parse(String(init.body)) : undefined,
          csrf: headers['X-CSRF-Token'],
        });
        return jsonResponse({ title_id: 'title-rec-1', in_watchlist: true });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/');

    expect(await screen.findByText('Recommended tonight')).toBeInTheDocument();
    expect(screen.getByTestId('locked-members-notice')).toHaveTextContent(
      /1 PIN-locked household member profile is excluded until unlocked/i,
    );

    const card = await screen.findByTestId('recommendation-card');
    expect(within(card).getByText('Orbital Dawn')).toBeInTheDocument();
    expect(within(card).getByText('Available on Netflix')).toBeInTheDocument();
    expect(within(card).getByText('Matches your Sci-Fi & Thriller favorites')).toBeInTheDocument();
    expect(within(card).getByTestId('recommendation-provider')).toHaveTextContent('Netflix');

    // Quick action: Add to watchlist
    fireEvent.click(within(card).getByRole('button', { name: 'Add to watchlist' }));
    await waitFor(() => {
      expect(putCalls).toHaveLength(1);
      expect(putCalls[0].body).toEqual({ in_watchlist: true });
      expect(putCalls[0].csrf).toBe(CSRF);
    });

    // Quick action: Dismiss
    fireEvent.click(within(card).getByRole('button', { name: 'Dismiss' }));
    await waitFor(() => {
      expect(putCalls).toHaveLength(2);
      expect(putCalls[1].body).toEqual({ dismissed: true });
      expect(putCalls[1].csrf).toBe(CSRF);
    });
  });
});
