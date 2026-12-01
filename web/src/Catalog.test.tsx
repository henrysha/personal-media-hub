import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { act, fireEvent, render, screen } from '@testing-library/react';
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

const activeSession = {
  authenticated: true,
  active_profile_id: 'prof-1',
  unlocked_profile_ids: [],
  csrf_token: 'csrf-catalog-test',
  expires_at: '2027-01-01T00:00:00Z',
};

const sampleProfiles = [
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

describe('Discover search and Title Details UI', () => {
  afterEach(() => {
    vi.useRealTimers();
    clearCSRFToken();
    vi.restoreAllMocks();
  });

  it('supports bilingual/short search, offline banner, and local /api/posters/ thumbnails without image.tmdb.org', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse(activeSession);
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      if (url.startsWith('/api/search?')) {
        return jsonResponse({
          query: '오징어 게임',
          region: 'US',
          language: 'en-US',
          source: 'cache',
          offline: true,
          stale: true,
          warning: 'TMDB is currently unavailable; showing locally cached data.',
          results: [
            {
              id: 'title-squid',
              type: 'tv',
              tmdb_id: 93405,
              title: 'Squid Game',
              original_title: '오징어 게임',
              original_language: 'ko',
              release_year: 2021,
              overview: 'Cash-strapped players compete in deadly games.',
              poster_url: '/api/posters/tmdb_tv_93405_abcdef0123456789.jpg',
              matched_alias: '오징어 게임',
              source: 'cache',
              vote_average: 7.9,
            },
          ],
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

    const input = await screen.findByLabelText('Search movies and TV series');
    fireEvent.change(input, { target: { value: '오징어 게임' } });
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));

    expect(await screen.findByText('Squid Game')).toBeInTheDocument();
    expect(screen.getByTestId('search-offline-banner')).toHaveTextContent(
      /TMDB is currently unavailable/i,
    );

    const img = screen.getByRole('img', { name: 'Squid Game poster' });
    expect(img).toHaveAttribute(
      'src',
      '/api/posters/tmdb_tv_93405_abcdef0123456789.jpg',
    );
    expect(img.getAttribute('src')).not.toContain('image.tmdb.org');
  });

  it('renders Title Details with cached poster, aliases, seasons/episodes, https-only availability, and attribution', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse(activeSession);
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      if (url === '/api/titles/title-squid') {
        return jsonResponse({
          id: 'title-squid',
          type: 'tv',
          tmdb_id: 93405,
          title: 'Squid Game',
          original_title: '오징어 게임',
          original_language: 'ko',
          release_year: 2021,
          runtime_minutes: 55,
          series_status: 'ended',
          season_count: 1,
          overview: 'Hundreds of cash-strapped players accept a strange invitation.',
          genres: ['Drama', 'Thriller'],
          vote_average: 7.9,
          poster_url: '/api/posters/tmdb_tv_93405_abcdef0123456789.jpg',
          fetched_at: '2026-12-01T12:00:00Z',
          episodes_fetched_at: '2026-12-01T12:05:00Z',
          hydration_status: 'complete',
          region: 'US',
          metadata_refreshed_at: '2026-12-01T12:00:00Z',
          availability_refreshed_at: '2026-12-01T12:00:00Z',
          aliases: [
            { alias: 'Squid Game', language_tag: 'en', source: 'tmdb' },
            { alias: '오징어 게임', language_tag: 'ko', source: 'tmdb' },
          ],
          seasons: [
            {
              season_number: 1,
              episode_count: 2,
              episodes: [
                {
                  id: 'ep-1',
                  season_number: 1,
                  episode_number: 1,
                  name: 'Red Light, Green Light',
                  air_date: '2021-09-17',
                  runtime_minutes: 60,
                },
                {
                  id: 'ep-2',
                  season_number: 1,
                  episode_number: 2,
                  name: 'Hell',
                  air_date: '2021-09-17',
                  runtime_minutes: 63,
                },
              ],
            },
          ],
          availability: [
            {
              provider_id: 'tmdb-8',
              provider_name: 'Netflix',
              tmdb_provider_id: 8,
              region: 'US',
              offer_type: 'flatrate',
              source_link: 'https://www.themoviedb.org/tv/93405/watch?locale=US',
              observed_at: '2026-12-01T12:00:00Z',
              expires_at: '2026-12-02T12:00:00Z',
              is_stale: false,
            },
            {
              provider_id: 'tmdb-99',
              provider_name: 'Unsafe Link Provider',
              tmdb_provider_id: 99,
              region: 'US',
              offer_type: 'rent',
              source_link: 'javascript:alert(1)',
              observed_at: '2026-11-01T12:00:00Z',
              expires_at: '2026-11-02T12:00:00Z',
              is_stale: true,
            },
          ],
          offline: false,
          stale: false,
          attribution: {
            tmdb_notice: 'This product uses the TMDB API but is not endorsed or certified by TMDB.',
            justwatch_notice: 'Streaming availability data is provided by TMDB via JustWatch.',
          },
        });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/titles/title-squid');

    expect(
      await screen.findByRole('heading', { name: 'Squid Game' }),
    ).toBeInTheDocument();
    expect(screen.getByText(/Hundreds of cash-strapped players/i)).toBeInTheDocument();
    expect(screen.getByText('Red Light, Green Light')).toBeInTheDocument();
    expect(screen.getByTestId('availability-refreshed-at')).toHaveTextContent(
      '2026-12-01T12:00:00Z',
    );

    const netflixLink = screen.getByRole('link', { name: /Netflix \(Included\)/i });
    expect(netflixLink).toHaveAttribute(
      'href',
      'https://www.themoviedb.org/tv/93405/watch?locale=US',
    );

    // Non-https link must never render as a clickable anchor.
    expect(
      screen.queryByRole('link', { name: /Unsafe Link Provider/i }),
    ).not.toBeInTheDocument();
    expect(screen.getByText(/Unsafe Link Provider \(Rent\)/i)).toBeInTheDocument();

    expect(
      screen.getByText(/This product uses the TMDB API/i),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/Streaming availability data is provided by TMDB via JustWatch/i),
    ).toBeInTheDocument();
  });

  it('refreshes pending local posters by displayed title ID after >3s without replaying upstream search', async () => {
    let upstreamSearchCalls = 0;
    let statusPolls = 0;

    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse(activeSession);
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      if (url.startsWith('/api/search?')) {
        upstreamSearchCalls += 1;
        return jsonResponse({
          query: 'remote only query',
          region: 'US',
          language: 'en-US',
          source: 'tmdb',
          offline: false,
          stale: false,
          results: [
            {
              id: 'title-remote-only',
              type: 'tv',
              tmdb_id: 93405,
              title: 'Squid Game',
              original_title: '오징어 게임',
              original_language: 'ko',
              release_year: 2021,
              poster_pending: true,
              source: 'tmdb',
            },
          ],
          attribution: {
            tmdb_notice: 'TMDB notice',
            justwatch_notice: 'JustWatch notice',
          },
        });
      }
      if (url.startsWith('/api/posters/status?')) {
        statusPolls += 1;
        expect(url).toContain('ids=title-remote-only');
        // Resolve after 6 seconds (6th 1-second poll, past the old 3s window).
        if (statusPolls < 6) {
          return jsonResponse({
            posters: [
              {
                title_id: 'title-remote-only',
                poster_pending: true,
              },
            ],
          });
        }
        return jsonResponse({
          posters: [
            {
              title_id: 'title-remote-only',
              poster_url: '/api/posters/tmdb_tv_93405_abcdef0123456789.jpg',
              poster_pending: false,
            },
          ],
        });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/discover');

    const input = await screen.findByLabelText('Search movies and TV series');
    vi.useFakeTimers();

    fireEvent.change(input, { target: { value: 'remote only query' } });
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });

    expect(screen.getByText('Squid Game')).toBeInTheDocument();
    expect(screen.getByText('Caching poster...')).toBeInTheDocument();

    // Advance 6 seconds across 6 polls so the delayed poster resolves cleanly.
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1000);
      });
    }
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });

    const img = screen.getByRole('img', { name: 'Squid Game poster' });
    expect(img).toHaveAttribute(
      'src',
      '/api/posters/tmdb_tv_93405_abcdef0123456789.jpg',
    );
    expect(upstreamSearchCalls).toBe(1);
    expect(statusPolls).toBe(6);

    // Confirm polling stopped once resolved.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000);
    });
    expect(statusPolls).toBe(6);
  });

  it('clears Caching poster label to No poster when bounded poll window expires', async () => {
    let statusPolls = 0;

    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse(activeSession);
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      if (url.startsWith('/api/search?')) {
        return jsonResponse({
          query: 'slow poster',
          region: 'US',
          language: 'en-US',
          source: 'tmdb',
          offline: false,
          stale: false,
          results: [
            {
              id: 'title-stuck',
              type: 'movie',
              tmdb_id: 14160,
              title: 'Up',
              original_title: 'Up',
              original_language: 'en',
              release_year: 2009,
              poster_pending: true,
              source: 'tmdb',
            },
          ],
          attribution: {
            tmdb_notice: 'TMDB notice',
            justwatch_notice: 'JustWatch notice',
          },
        });
      }
      if (url.startsWith('/api/posters/status?')) {
        statusPolls += 1;
        return jsonResponse({
          posters: [{ title_id: 'title-stuck', poster_pending: true }],
        });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/discover');

    const input = await screen.findByLabelText('Search movies and TV series');
    vi.useFakeTimers();

    fireEvent.change(input, { target: { value: 'slow poster' } });
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });

    expect(screen.getByText('Caching poster...')).toBeInTheDocument();

    // Advance through the full 18-second bounded poll window.
    for (let i = 0; i < 18; i++) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1000);
      });
    }
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10);
    });

    expect(statusPolls).toBe(18);
    expect(screen.queryByText('Caching poster...')).not.toBeInTheDocument();
    expect(screen.getByText('No poster')).toBeInTheDocument();

    // No further polling after expiry.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000);
    });
    expect(statusPolls).toBe(18);
  });

  it('shows failed episode refresh indicator while keeping cached episodes visible', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse(activeSession);
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      if (url === '/api/titles/title-squid') {
        return jsonResponse({
          id: 'title-squid',
          type: 'tv',
          tmdb_id: 93405,
          title: 'Squid Game',
          original_title: '오징어 게임',
          original_language: 'ko',
          release_year: 2021,
          series_status: 'returning',
          season_count: 2,
          overview: 'Survival game.',
          genres: ['Drama'],
          fetched_at: '2026-12-01T12:00:00Z',
          episodes_fetched_at: '2026-11-01T12:00:00Z',
          episodes_stale: true,
          hydration_status: 'failed',
          region: 'US',
          aliases: [],
          seasons: [
            {
              season_number: 1,
              episode_count: 1,
              episodes: [
                {
                  id: 'ep-1',
                  season_number: 1,
                  episode_number: 1,
                  name: 'Red Light, Green Light',
                  air_date: '2021-09-17',
                  runtime_minutes: 60,
                },
              ],
            },
          ],
          availability: [],
          offline: false,
          stale: false,
          attribution: {
            tmdb_notice: 'TMDB notice',
            justwatch_notice: 'JustWatch notice',
          },
        });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/titles/title-squid');

    expect(
      await screen.findByRole('heading', { name: 'Squid Game' }),
    ).toBeInTheDocument();
    expect(screen.getAllByTestId('hydration-status')[0]).toHaveTextContent(
      /Episode refresh failed \(showing cached episodes\)/i,
    );
    expect(screen.getByText('Red Light, Green Light')).toBeInTheDocument();
  });
});
