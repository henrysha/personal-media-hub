import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { clearCSRFToken, type SeasonGroup } from './api/client';
import { computeDefaultExpandedSeason } from './components/TitleDetailPage';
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
  return {
    router,
    queryClient,
    ...render(
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    ),
  };
}

const CSRF = 'csrf-default-season-test';

const profiles = [
  {
    id: 'prof-1',
    name: 'Sam',
    kind: 'individual',
    has_pin: false,
    is_locked: false,
    member_profile_ids: [],
    preferences: {},
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  },
  {
    id: 'prof-2',
    name: 'Alex',
    kind: 'individual',
    has_pin: false,
    is_locked: false,
    member_profile_ids: [],
    preferences: {},
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  },
];

function makeSeason(
  seasonNumber: number,
  episodes: Array<{ id: string; episode_number: number; name: string; air_date?: string }>,
): SeasonGroup {
  return {
    season_number: seasonNumber,
    episode_count: episodes.length,
    episodes: episodes.map((ep) => ({
      ...ep,
      season_number: seasonNumber,
    })),
  };
}

function makeShowDetail(id: string, title: string, seasons: SeasonGroup[], opts?: { hydrated?: boolean }) {
  const hydrated = opts?.hydrated ?? true;
  return {
    id,
    type: 'tv',
    title,
    region: 'US',
    language: 'en-US',
    series_status: 'returning',
    season_count: seasons.filter((s) => s.season_number > 0).length,
    hydration_status: hydrated ? 'complete' : 'hydrating',
    episodes_fetched_at: hydrated ? '2026-06-15T00:00:00Z' : undefined,
    fetched_at: '2026-06-15T00:00:00Z',
    aliases: [],
    genres: ['Drama'],
    seasons,
    availability: [],
    attribution: { tmdb_notice: 'TMDB', justwatch_notice: 'JustWatch' },
  };
}

function makeLibraryEntry(
  titleId: string,
  watchedEpisodeIds: string[],
  opts?: { lastWatchedSeasonNumber?: number; asOfDate?: string; totalEpisodes?: number; releasedEpisodes?: number },
) {
  return {
    title_id: titleId,
    type: 'tv',
    title: 'Sample Show',
    episodes_hydrated: true,
    in_watchlist: false,
    favorite: false,
    notes: '',
    status: watchedEpisodeIds.length > 0 ? 'watching' : 'want_to_watch',
    derived_status: watchedEpisodeIds.length > 0 ? 'watching' : 'want_to_watch',
    progress: {
      total_episodes: opts?.totalEpisodes ?? 6,
      released_episodes: opts?.releasedEpisodes ?? 6,
      watched_episodes: watchedEpisodeIds.length,
      movie_watched: false,
    },
    last_watched_season_number: opts?.lastWatchedSeasonNumber,
    as_of_date: opts?.asOfDate ?? '2026-06-15',
    watched_episode_ids: watchedEpisodeIds,
    created_at: '2026-06-01T00:00:00Z',
    updated_at: '2026-06-15T00:00:00Z',
  };
}

interface Call {
  method: string;
  url: string;
  body: unknown;
}

function installFetch(
  handler: (call: Call) => Response | Promise<Response> | undefined,
  opts?: { initialProfileId?: string },
) {
  let activeProfileId = opts?.initialProfileId ?? 'prof-1';

  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const call: Call = {
      method: init?.method ?? 'GET',
      url,
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    };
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
    const statusMatch = url.match(/^\/api\/profiles\/([^/]+)\/history\/batch-titles\/status$/);
    if (call.method === 'GET' && statusMatch) {
      return jsonResponse({
        job_id: '',
        profile_id: statusMatch[1],
        status: 'idle',
        total: 0,
        completed: 0,
        marked_titles: 0,
        already_watched_titles: 0,
        failed_titles: 0,
        marked_events: 0,
        created_event_ids: [],
        results: [],
      });
    }
    const custom = handler(call);
    if (custom) {
      return custom;
    }
    return jsonResponse({ detail: 'not found' }, 404);
  });
  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
}

function seasonButton(seasonNumber: number) {
  return screen.getByRole('button', { name: new RegExp(`^Season ${seasonNumber}\\b`) });
}

describe('computeDefaultExpandedSeason', () => {
  const threeSeasons: SeasonGroup[] = [
    makeSeason(0, [{ id: 's0e1', episode_number: 1, name: 'Special', air_date: '2025-12-01' }]),
    makeSeason(1, [
      { id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2026-01-01' },
      { id: 's1e2', episode_number: 2, name: 'S1E2', air_date: '2026-01-08' },
    ]),
    makeSeason(2, [
      { id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2026-02-01' },
      { id: 's2e2', episode_number: 2, name: 'S2E2', air_date: '2026-02-08' },
      { id: 's2e3', episode_number: 3, name: 'S2E3', air_date: '2026-02-15' },
      { id: 's2e4', episode_number: 4, name: 'S2E4', air_date: '2026-02-22' },
    ]),
    makeSeason(3, [
      { id: 's3e1', episode_number: 1, name: 'S3E1', air_date: '2026-05-01' },
      { id: 's3e2', episode_number: 2, name: 'S3E2', air_date: '2026-05-08' },
      { id: 's3e3', episode_number: 3, name: 'S3E3', air_date: '2026-05-15' },
    ]),
  ];

  it('expands Season 1 for unwatched shows even when Season 0 specials exist or were watched', () => {
    expect(computeDefaultExpandedSeason(threeSeasons, new Set(), { asOfDate: '2026-06-15' })).toBe(1);
    expect(computeDefaultExpandedSeason(threeSeasons, new Set(['s0e1']), { asOfDate: '2026-06-15' })).toBe(1);
  });

  it('uses server lastWatchedSeasonNumber when watching out of order across seasons', () => {
    // S3E1 watched earlier, S2E1 watched most recently -> Season 2 expanded.
    expect(
      computeDefaultExpandedSeason(threeSeasons, new Set(['s3e1', 's2e1']), {
        lastWatchedSeasonNumber: 2,
        asOfDate: '2026-06-15',
      }),
    ).toBe(2);
  });

  it('falls back to earliest regular season with unwatched released episodes after finishing a later season', () => {
    expect(
      computeDefaultExpandedSeason(threeSeasons, new Set(['s3e1', 's3e2', 's3e3']), {
        lastWatchedSeasonNumber: 3,
        asOfDate: '2026-06-15',
      }),
    ).toBe(1);
  });

  it('respects server asOfDate rather than browser clock for released boundary', () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [{ id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2026-06-10' }]),
      makeSeason(2, [{ id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2026-06-16' }]),
      makeSeason(3, [{ id: 's3e1', episode_number: 1, name: 'S3E1', air_date: '2026-07-01' }]),
    ];
    // On 2026-06-15, S2E1 is unreleased so all released episodes are watched -> latest regular season (3).
    expect(
      computeDefaultExpandedSeason(seasons, new Set(['s1e1']), {
        lastWatchedSeasonNumber: 1,
        asOfDate: '2026-06-15',
      }),
    ).toBe(3);
    // On 2026-06-16, S2E1 is released and unwatched -> Season 2.
    expect(
      computeDefaultExpandedSeason(seasons, new Set(['s1e1']), {
        lastWatchedSeasonNumber: 1,
        asOfDate: '2026-06-16',
      }),
    ).toBe(2);
  });
});

describe('TitleDetailPage default expanded season', () => {
  afterEach(() => {
    clearCSRFToken();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('expands Season 1 for an unwatched show (and keeps Season 0 collapsed)', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(0, [{ id: 's0e1', episode_number: 1, name: 'Pilot Special', air_date: '2025-12-01' }]),
      makeSeason(1, [
        { id: 's1e1', episode_number: 1, name: 'Opening', air_date: '2026-01-01' },
        { id: 's1e2', episode_number: 2, name: 'Second', air_date: '2026-01-08' },
      ]),
      makeSeason(2, [{ id: 's2e1', episode_number: 1, name: 'Return', air_date: '2026-03-01' }]),
    ];
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-unwatched') {
        return jsonResponse(makeShowDetail('show-unwatched', 'Unwatched Series', seasons));
      }
      return undefined;
    });

    renderApp('/titles/show-unwatched');
    await screen.findByText('Unwatched Series');

    await waitFor(() => {
      expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(0)).toHaveAttribute('aria-expanded', 'false');
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'false');
  });

  it('expands Season 2 when mid-season watching (S1 complete, S2E1-E3 watched, S2E4 unwatched)', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [
        { id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2026-01-01' },
        { id: 's1e2', episode_number: 2, name: 'S1E2', air_date: '2026-01-08' },
      ]),
      makeSeason(2, [
        { id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2026-02-01' },
        { id: 's2e2', episode_number: 2, name: 'S2E2', air_date: '2026-02-08' },
        { id: 's2e3', episode_number: 3, name: 'S2E3', air_date: '2026-02-15' },
        { id: 's2e4', episode_number: 4, name: 'S2E4', air_date: '2026-02-22' },
      ]),
      makeSeason(3, [{ id: 's3e1', episode_number: 1, name: 'S3E1', air_date: '2026-05-01' }]),
    ];
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-mid') {
        return jsonResponse(makeShowDetail('show-mid', 'Mid Season Show', seasons));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-mid') {
        return jsonResponse(
          makeLibraryEntry('show-mid', ['s1e1', 's1e2', 's2e1', 's2e2', 's2e3'], {
            lastWatchedSeasonNumber: 2,
            asOfDate: '2026-06-15',
          }),
        );
      }
      return undefined;
    });

    renderApp('/titles/show-mid');
    await screen.findByText('Mid Season Show');

    await waitFor(() => {
      expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
    expect(seasonButton(3)).toHaveAttribute('aria-expanded', 'false');
    expect(screen.getByText('S2E4')).toBeInTheDocument();
  });

  it('expands Season 2 when S1 is complete and S2 is released unwatched', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [
        { id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2026-01-01' },
        { id: 's1e2', episode_number: 2, name: 'S1E2', air_date: '2026-01-08' },
      ]),
      makeSeason(2, [
        { id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2026-05-01' },
        { id: 's2e2', episode_number: 2, name: 'S2E2', air_date: '2026-05-08' },
      ]),
    ];
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-next') {
        return jsonResponse(makeShowDetail('show-next', 'Next Up Show', seasons));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-next') {
        return jsonResponse(
          makeLibraryEntry('show-next', ['s1e1', 's1e2'], {
            lastWatchedSeasonNumber: 1,
            asOfDate: '2026-06-15',
          }),
        );
      }
      return undefined;
    });

    renderApp('/titles/show-next');
    await screen.findByText('Next Up Show');

    await waitFor(() => {
      expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
  });

  it('expands latest regular season when S1 is complete and S2 is unreleased', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [
        { id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2026-01-01' },
        { id: 's1e2', episode_number: 2, name: 'S1E2', air_date: '2026-01-08' },
      ]),
      makeSeason(2, [{ id: 's2e1', episode_number: 1, name: 'Upcoming S2E1', air_date: '2026-09-01' }]),
    ];
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-unreleased') {
        return jsonResponse(makeShowDetail('show-unreleased', 'Awaiting S2 Show', seasons));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-unreleased') {
        return jsonResponse(
          makeLibraryEntry('show-unreleased', ['s1e1', 's1e2'], {
            lastWatchedSeasonNumber: 1,
            asOfDate: '2026-06-15',
          }),
        );
      }
      return undefined;
    });

    renderApp('/titles/show-unreleased');
    await screen.findByText('Awaiting S2 Show');

    await waitFor(() => {
      expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
  });

  it('expands Season 3 for out-of-order mid-series watching (only S3E2 watched, S3E3 unwatched)', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [{ id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2025-01-01' }]),
      makeSeason(2, [{ id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2025-06-01' }]),
      makeSeason(3, [
        { id: 's3e1', episode_number: 1, name: 'S3E1', air_date: '2026-01-01' },
        { id: 's3e2', episode_number: 2, name: 'S3E2', air_date: '2026-01-08' },
        { id: 's3e3', episode_number: 3, name: 'S3E3', air_date: '2026-01-15' },
      ]),
    ];
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-ooo') {
        return jsonResponse(makeShowDetail('show-ooo', 'Out Of Order Show', seasons));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-ooo') {
        return jsonResponse(
          makeLibraryEntry('show-ooo', ['s3e2'], {
            lastWatchedSeasonNumber: 3,
            asOfDate: '2026-06-15',
          }),
        );
      }
      return undefined;
    });

    renderApp('/titles/show-ooo');
    await screen.findByText('Out Of Order Show');

    await waitFor(() => {
      expect(seasonButton(3)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'false');
  });

  it('expands latest regular season when caught up / completed', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [
        { id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2025-01-01' },
        { id: 's1e2', episode_number: 2, name: 'S1E2', air_date: '2025-01-08' },
      ]),
      makeSeason(2, [
        { id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2026-01-01' },
        { id: 's2e2', episode_number: 2, name: 'S2E2', air_date: '2026-01-08' },
      ]),
    ];
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-done') {
        return jsonResponse(makeShowDetail('show-done', 'Completed Show', seasons));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-done') {
        return jsonResponse(
          makeLibraryEntry('show-done', ['s1e1', 's1e2', 's2e1', 's2e2'], {
            lastWatchedSeasonNumber: 2,
            asOfDate: '2026-06-15',
          }),
        );
      }
      return undefined;
    });

    renderApp('/titles/show-done');
    await screen.findByText('Completed Show');

    await waitFor(() => {
      expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
  });

  it('expands Season 0 when only Season 0 specials exist', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(0, [
        { id: 's0e1', episode_number: 1, name: 'OVA 1', air_date: '2026-01-01' },
        { id: 's0e2', episode_number: 2, name: 'OVA 2', air_date: '2026-02-01' },
      ]),
    ];
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-specials') {
        return jsonResponse(makeShowDetail('show-specials', 'Specials Only', seasons));
      }
      return undefined;
    });

    renderApp('/titles/show-specials');
    await screen.findByText('Specials Only');

    await waitFor(() => {
      expect(seasonButton(0)).toHaveAttribute('aria-expanded', 'true');
    });
  });

  it('waits for delayed libraryQuery arrival before locking in the default expanded season', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [{ id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2026-01-01' }]),
      makeSeason(2, [
        { id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2026-02-01' },
        { id: 's2e2', episode_number: 2, name: 'S2E2', air_date: '2026-02-08' },
      ]),
    ];
    let resolveLibrary!: (resp: Response) => void;
    const libraryPromise = new Promise<Response>((resolve) => {
      resolveLibrary = resolve;
    });

    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-delayed') {
        return jsonResponse(makeShowDetail('show-delayed', 'Delayed Library Show', seasons));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-delayed') {
        return libraryPromise;
      }
      return undefined;
    });

    renderApp('/titles/show-delayed');
    await screen.findByText('Delayed Library Show');

    // Before libraryQuery settles, Season 1 must not be locked in prematurely.
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'false');

    // Now resolve libraryQuery with S1 complete and S2E1 watched.
    resolveLibrary(
      jsonResponse(
        makeLibraryEntry('show-delayed', ['s1e1', 's2e1'], {
          lastWatchedSeasonNumber: 2,
          asOfDate: '2026-06-15',
        }),
      ),
    );

    await waitFor(() => {
      expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
  });

  it('preserves manual expand/collapse across episode mark mutations and refetches, and resets on title or profile switch', async () => {
    const seasonsA: SeasonGroup[] = [
      makeSeason(1, [
        { id: 'a-s1e1', episode_number: 1, name: 'Alpha S1E1', air_date: '2026-01-01' },
        { id: 'a-s1e2', episode_number: 2, name: 'Alpha S1E2', air_date: '2026-01-08' },
      ]),
      makeSeason(2, [
        { id: 'a-s2e1', episode_number: 1, name: 'Alpha S2E1', air_date: '2026-02-01' },
        { id: 'a-s2e2', episode_number: 2, name: 'Alpha S2E2', air_date: '2026-02-08' },
      ]),
    ];
    const seasonsB: SeasonGroup[] = [
      makeSeason(1, [{ id: 'b-s1e1', episode_number: 1, name: 'Beta S1E1', air_date: '2026-01-01' }]),
      makeSeason(2, [{ id: 'b-s2e1', episode_number: 1, name: 'Beta S2E1', air_date: '2026-02-01' }]),
    ];

    let prof1WatchedA = ['a-s1e1', 'a-s1e2', 'a-s2e1'];
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-a') {
        return jsonResponse(makeShowDetail('show-a', 'Show Alpha', seasonsA));
      }
      if (c.method === 'GET' && c.url === '/api/titles/show-b') {
        return jsonResponse(makeShowDetail('show-b', 'Show Beta', seasonsB));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-a') {
        return jsonResponse(
          makeLibraryEntry('show-a', prof1WatchedA, {
            lastWatchedSeasonNumber: 2,
            asOfDate: '2026-06-15',
          }),
        );
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-2/library/show-a') {
        return jsonResponse({ detail: 'not found' }, 404);
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-b') {
        return jsonResponse(
          makeLibraryEntry('show-b', ['b-s1e1'], {
            lastWatchedSeasonNumber: 1,
            asOfDate: '2026-06-15',
          }),
        );
      }
      if (c.method === 'POST' && c.url === '/api/profiles/prof-1/history') {
        const body = c.body as { episode_id?: string };
        if (body.episode_id && !prof1WatchedA.includes(body.episode_id)) {
          prof1WatchedA = [...prof1WatchedA, body.episode_id];
        }
        return jsonResponse({ event: { id: 'ev-new' }, item: makeLibraryEntry('show-a', prof1WatchedA) }, 201);
      }
      return undefined;
    });

    const { router } = renderApp('/titles/show-a');
    await screen.findByText('Show Alpha');

    // Initial default: Season 2 expanded for prof-1.
    await waitFor(() => {
      expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');

    // User manually opens Season 1 while keeping Season 2 open.
    fireEvent.click(seasonButton(1));
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'true');
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');

    // Mark S2E2 watched -> triggers mutation + React Query refetch.
    fireEvent.click(screen.getByRole('button', { name: 'Mark S2E2 watched' }));
    await waitFor(() => {
      expect(screen.getAllByTestId('episode-watched').length).toBeGreaterThanOrEqual(4);
    });

    // Both manual open states must remain preserved after refetch.
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'true');
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');

    // User collapses Season 2 manually.
    fireEvent.click(seasonButton(2));
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'false');
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'true');

    // Switch profile to Alex (prof-2) -> resets cleanly and expands Season 1 (prof-2 is unwatched).
    fireEvent.click(screen.getByTestId('active-profile-button'));
    fireEvent.click(await screen.findByText('Alex'));
    await waitFor(() => {
      expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'true');
      expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'false');
    });

    // Switch profile back to Sam (prof-1) -> resets cleanly and expands Season 2 (prof-1 is caught up).
    fireEvent.click(screen.getByTestId('active-profile-button'));
    fireEvent.click(await screen.findByText('Sam'));
    await waitFor(() => {
      expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
      expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
    });

    // Navigate to Show Beta -> resets cleanly and expands Season 2 (next up after S1).
    await act(async () => {
      await router.navigate({ to: '/titles/$titleId', params: { titleId: 'show-b' } });
    });
    await screen.findByText('Show Beta');
    await waitFor(() => {
      expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
      expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
    });
  });

  it('does not override a manual season toggle made while libraryQuery is still loading', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [{ id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2026-01-01' }]),
      makeSeason(2, [
        { id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2026-02-01' },
        { id: 's2e2', episode_number: 2, name: 'S2E2', air_date: '2026-02-08' },
      ]),
    ];
    let resolveLibrary!: (resp: Response) => void;
    const libraryPromise = new Promise<Response>((resolve) => {
      resolveLibrary = resolve;
    });

    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-early-toggle') {
        return jsonResponse(makeShowDetail('show-early-toggle', 'Early Toggle Show', seasons));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-early-toggle') {
        return libraryPromise;
      }
      return undefined;
    });

    renderApp('/titles/show-early-toggle');
    await screen.findByText('Early Toggle Show');

    // User manually opens Season 1 before libraryQuery resolves.
    fireEvent.click(seasonButton(1));
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'true');
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'false');

    // libraryQuery resolves with S2 in progress; user's manual toggle must remain intact.
    resolveLibrary(
      jsonResponse(
        makeLibraryEntry('show-early-toggle', ['s1e1', 's2e1'], {
          lastWatchedSeasonNumber: 2,
          asOfDate: '2026-06-15',
        }),
      ),
    );

    await waitFor(() => {
      expect(screen.getByTestId('episode-watched')).toBeInTheDocument();
    });
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'true');
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'false');
  });

  it('keeps fallback expansion provisional after an initial libraryQuery failure and expands Season 3 on successful refetch', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [{ id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2025-01-01' }]),
      makeSeason(2, [{ id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2025-06-01' }]),
      makeSeason(3, [
        { id: 's3e1', episode_number: 1, name: 'S3E1', air_date: '2026-01-01' },
        { id: 's3e2', episode_number: 2, name: 'S3E2', air_date: '2026-01-08' },
      ]),
    ];
    let libraryAttempts = 0;
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-recover') {
        return jsonResponse(makeShowDetail('show-recover', 'Recoverable Show', seasons));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-recover') {
        libraryAttempts += 1;
        if (libraryAttempts === 1) {
          return jsonResponse({ detail: 'temporary failure' }, 500);
        }
        return jsonResponse(
          makeLibraryEntry('show-recover', ['s1e1', 's2e1', 's3e1'], {
            lastWatchedSeasonNumber: 3,
            asOfDate: '2026-06-15',
          }),
        );
      }
      return undefined;
    });

    const { queryClient } = renderApp('/titles/show-recover');
    await screen.findByText('Recoverable Show');

    // Initial libraryQuery failed -> provisional fallback expands Season 1.
    await waitFor(() => {
      expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(3)).toHaveAttribute('aria-expanded', 'false');

    // Subsequent successful refetch returns Season 3 watch history -> Season 3 expands automatically.
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: ['library-entry', 'prof-1', 'show-recover'] });
    });

    await waitFor(() => {
      expect(seasonButton(3)).toHaveAttribute('aria-expanded', 'true');
    });
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'false');
  });

  it('preserves a manual season toggle made after an initial libraryQuery failure when libraryQuery later recovers', async () => {
    const seasons: SeasonGroup[] = [
      makeSeason(1, [{ id: 's1e1', episode_number: 1, name: 'S1E1', air_date: '2025-01-01' }]),
      makeSeason(2, [{ id: 's2e1', episode_number: 1, name: 'S2E1', air_date: '2025-06-01' }]),
      makeSeason(3, [
        { id: 's3e1', episode_number: 1, name: 'S3E1', air_date: '2026-01-01' },
        { id: 's3e2', episode_number: 2, name: 'S3E2', air_date: '2026-01-08' },
      ]),
    ];
    let libraryAttempts = 0;
    installFetch((c) => {
      if (c.method === 'GET' && c.url === '/api/titles/show-recover-manual') {
        return jsonResponse(makeShowDetail('show-recover-manual', 'Recoverable Manual Show', seasons));
      }
      if (c.method === 'GET' && c.url === '/api/profiles/prof-1/library/show-recover-manual') {
        libraryAttempts += 1;
        if (libraryAttempts === 1) {
          return jsonResponse({ detail: 'temporary failure' }, 500);
        }
        return jsonResponse(
          makeLibraryEntry('show-recover-manual', ['s1e1', 's2e1', 's3e1'], {
            lastWatchedSeasonNumber: 3,
            asOfDate: '2026-06-15',
          }),
        );
      }
      return undefined;
    });

    const { queryClient } = renderApp('/titles/show-recover-manual');
    await screen.findByText('Recoverable Manual Show');

    // Initial libraryQuery failed -> provisional fallback expands Season 1.
    await waitFor(() => {
      expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'true');
    });

    // User manually opens Season 2 and collapses Season 1 before recovery.
    fireEvent.click(seasonButton(2));
    fireEvent.click(seasonButton(1));
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
    expect(seasonButton(3)).toHaveAttribute('aria-expanded', 'false');

    // libraryQuery recovers with Season 3 watch history -> manual toggle must be preserved.
    await act(async () => {
      await queryClient.refetchQueries({
        queryKey: ['library-entry', 'prof-1', 'show-recover-manual'],
      });
    });

    await waitFor(() => {
      expect(screen.getByTestId('episode-watched')).toBeInTheDocument();
    });
    expect(seasonButton(2)).toHaveAttribute('aria-expanded', 'true');
    expect(seasonButton(1)).toHaveAttribute('aria-expanded', 'false');
    expect(seasonButton(3)).toHaveAttribute('aria-expanded', 'false');
  });
});
