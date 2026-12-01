import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { fireEvent, render, screen } from '@testing-library/react';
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
});
