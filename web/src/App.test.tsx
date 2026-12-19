import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { clearCSRFToken } from './api/client';
import { API_NAVIGATE_FALLBACK_DENYLIST } from './pwaConfig';
import { createAppRouter } from './router';

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function renderApp(initialPath = '/') {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
      },
    },
  });
  const history = createMemoryHistory({ initialEntries: [initialPath] });
  const router = createAppRouter(history);

  return render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
}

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
  {
    id: 'prof-2',
    name: 'Jordan',
    kind: 'individual',
    has_pin: true,
    is_locked: true,
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
  },
  {
    id: 'prof-3',
    name: 'Living Room',
    kind: 'household',
    has_pin: false,
    is_locked: false,
    member_profile_ids: ['prof-1', 'prof-2'],
    preferences: {},
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
  },
];

describe('Personal Media Hub PWA shell & auth flow', () => {
  afterEach(() => {
    clearCSRFToken();
    vi.restoreAllMocks();
  });

  it('shows Sign-in screen when unauthenticated and signs in via /api/auth/login', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse({ status: 401, detail: 'authentication required' }, 401);
      }
      if (url === '/api/auth/login' && init?.method === 'POST') {
        return jsonResponse({
          authenticated: true,
          active_profile_id: null,
          unlocked_profile_ids: [],
          csrf_token: 'csrf-tok-123',
          expires_at: '2027-01-01T00:00:00Z',
        });
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/');

    expect(await screen.findByText('Household sign in')).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('Household password'), {
      target: { value: 'household-secret' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));

    expect(await screen.findByText("Who's watching?")).toBeInTheDocument();
    expect(await screen.findByText('Living Room')).toBeInTheDocument();
  });

  it('prompts for PIN on PIN-locked profile, sends X-CSRF-Token, and enters app shell', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse({
          authenticated: true,
          active_profile_id: null,
          unlocked_profile_ids: [],
          csrf_token: 'csrf-tok-abc',
          expires_at: '2027-01-01T00:00:00Z',
        });
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      if (url === '/api/profiles/prof-2/select' && init?.method === 'POST') {
        const headers = init.headers as Record<string, string>;
        expect(headers['X-CSRF-Token']).toBe('csrf-tok-abc');
        const body = JSON.parse(String(init.body)) as { pin?: string };
        if (body.pin !== '2580') {
          return jsonResponse({ status: 403, detail: 'invalid profile PIN' }, 403);
        }
        return jsonResponse({
          profile: sampleProfiles[1],
          active_profile_id: 'prof-2',
          unlocked_profile_ids: ['prof-2'],
        });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/');

    expect(await screen.findByText("Who's watching?")).toBeInTheDocument();
    fireEvent.click(await screen.findByRole('button', { name: /Jordan/i }));

    expect(await screen.findByText('Unlock Jordan')).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('Profile PIN'), {
      target: { value: '0000' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Unlock' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('invalid profile PIN');

    fireEvent.change(screen.getByLabelText('Profile PIN'), {
      target: { value: '2580' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Unlock' }));

    expect(
      await screen.findByRole('heading', { name: 'Personal Media Hub' }),
    ).toBeInTheDocument();
    expect(screen.getByTestId('active-profile-button')).toHaveTextContent('Jordan');
    await waitFor(() => {
      expect(screen.getByTestId('api-health-badge')).toHaveTextContent('API: ok');
    });
  });

  it('renders client-side routes directly when authenticated with an active profile and signs out cleanly', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse({
          authenticated: true,
          active_profile_id: 'prof-1',
          unlocked_profile_ids: [],
          csrf_token: 'csrf-signout-token',
          expires_at: '2027-01-01T00:00:00Z',
        });
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      if (url === '/api/providers') {
        return jsonResponse({ region: 'US', reporting_currency: 'USD', providers: [] });
      }
      if (url === '/api/subscriptions') {
        return jsonResponse({ reporting_currency: 'USD', today: '2026-12-01', subscriptions: [] });
      }
      if (url.startsWith('/api/subscriptions/insights')) {
        return jsonResponse({
          scope: 'household',
          reporting_currency: 'USD',
          today: '2026-12-01',
          window_start: '2026-11-02',
          window_end: '2026-12-01',
          window_days: 30,
          active_subscription_count: 0,
          monthly_equivalent_minor: 0,
          window_cost_minor: 0,
          total_watch_events: 0,
          total_distinct_titles_watched: 0,
          total_observed_seconds: 0,
          duration_coverage_pct: 0,
          metric_mode: 'utilization_proxy',
          desired_title_count: 0,
          covered_desired_title_count: 0,
          watchlist_coverage_pct: 0,
          stale_availability_count: 0,
          subscriptions: [],
          providers: [],
          upcoming_renewals: [],
          rotation: {
            target_coverage_pct: 80,
            evaluated_rotatable_count: 0,
            exact_search_complete: true,
            current_monthly_minor: 0,
            current_covered_count: 0,
            current_coverage_pct: 0,
            options: [],
            disclaimers: [],
          },
        });
      }
      if (url === '/api/auth/logout' && init?.method === 'POST') {
        const headers = init.headers as Record<string, string>;
        expect(headers['X-CSRF-Token']).toBe('csrf-signout-token');
        return jsonResponse({ logged_out: true, clear_client_cache: true });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/subscriptions');

    expect(
      await screen.findByRole('heading', { name: 'Subscriptions' }),
    ).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));

    expect(await screen.findByText('Household sign in')).toBeInTheDocument();
  });

  it('keeps user signed in and surfaces error on failed logout, allowing retry', async () => {
    let logoutAttempts = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse({
          authenticated: true,
          active_profile_id: 'prof-1',
          unlocked_profile_ids: [],
          csrf_token: 'csrf-retry-token',
          expires_at: '2027-01-01T00:00:00Z',
        });
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      if (url === '/api/providers') {
        return jsonResponse({ region: 'US', reporting_currency: 'USD', providers: [] });
      }
      if (url === '/api/subscriptions') {
        return jsonResponse({ reporting_currency: 'USD', today: '2026-12-01', subscriptions: [] });
      }
      if (url.startsWith('/api/subscriptions/insights')) {
        return jsonResponse({
          scope: 'household',
          reporting_currency: 'USD',
          today: '2026-12-01',
          window_start: '2026-11-02',
          window_end: '2026-12-01',
          window_days: 30,
          active_subscription_count: 0,
          monthly_equivalent_minor: 0,
          window_cost_minor: 0,
          total_watch_events: 0,
          total_distinct_titles_watched: 0,
          total_observed_seconds: 0,
          duration_coverage_pct: 0,
          metric_mode: 'utilization_proxy',
          desired_title_count: 0,
          covered_desired_title_count: 0,
          watchlist_coverage_pct: 0,
          stale_availability_count: 0,
          subscriptions: [],
          providers: [],
          upcoming_renewals: [],
          rotation: {
            target_coverage_pct: 80,
            evaluated_rotatable_count: 0,
            exact_search_complete: true,
            current_monthly_minor: 0,
            current_covered_count: 0,
            current_coverage_pct: 0,
            options: [],
            disclaimers: [],
          },
        });
      }
      if (url === '/api/auth/logout' && init?.method === 'POST') {
        const headers = init.headers as Record<string, string>;
        expect(headers['X-CSRF-Token']).toBe('csrf-retry-token');
        logoutAttempts += 1;
        if (logoutAttempts === 1) {
          return jsonResponse({ status: 500, detail: 'database busy' }, 500);
        }
        return jsonResponse({ logged_out: true, clear_client_cache: true });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/subscriptions');

    expect(
      await screen.findByRole('heading', { name: 'Subscriptions' }),
    ).toBeInTheDocument();

    // First sign-out attempt fails with 500: stay signed in and show alert.
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      /Sign out failed: database busy/i,
    );
    expect(
      screen.getByRole('heading', { name: 'Subscriptions' }),
    ).toBeInTheDocument();

    // Retry succeeds with preserved CSRF token and transitions to Sign-in screen.
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    expect(await screen.findByText('Household sign in')).toBeInTheDocument();
  });

  it('treats 401 on logout as already revoked and transitions to Sign-in screen', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === '/api/health') {
        return jsonResponse({ status: 'ok' });
      }
      if (url === '/api/auth/session') {
        return jsonResponse({
          authenticated: true,
          active_profile_id: 'prof-1',
          unlocked_profile_ids: [],
          csrf_token: 'csrf-expired-token',
          expires_at: '2027-01-01T00:00:00Z',
        });
      }
      if (url === '/api/profiles') {
        return jsonResponse({ profiles: sampleProfiles });
      }
      if (url === '/api/providers') {
        return jsonResponse({ region: 'US', reporting_currency: 'USD', providers: [] });
      }
      if (url === '/api/subscriptions') {
        return jsonResponse({ reporting_currency: 'USD', today: '2026-12-01', subscriptions: [] });
      }
      if (url.startsWith('/api/subscriptions/insights')) {
        return jsonResponse({
          scope: 'household',
          reporting_currency: 'USD',
          today: '2026-12-01',
          window_start: '2026-11-02',
          window_end: '2026-12-01',
          window_days: 30,
          active_subscription_count: 0,
          monthly_equivalent_minor: 0,
          window_cost_minor: 0,
          total_watch_events: 0,
          total_distinct_titles_watched: 0,
          total_observed_seconds: 0,
          duration_coverage_pct: 0,
          metric_mode: 'utilization_proxy',
          desired_title_count: 0,
          covered_desired_title_count: 0,
          watchlist_coverage_pct: 0,
          stale_availability_count: 0,
          subscriptions: [],
          providers: [],
          upcoming_renewals: [],
          rotation: {
            target_coverage_pct: 80,
            evaluated_rotatable_count: 0,
            exact_search_complete: true,
            current_monthly_minor: 0,
            current_covered_count: 0,
            current_coverage_pct: 0,
            options: [],
            disclaimers: [],
          },
        });
      }
      if (url === '/api/auth/logout' && init?.method === 'POST') {
        return jsonResponse({ status: 401, detail: 'invalid or expired session' }, 401);
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/');
    expect(await screen.findByRole('heading', { name: 'Home' })).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    expect(await screen.findByText('Household sign in')).toBeInTheDocument();
  });

  it('excludes /api, /api?..., and /api/... from Workbox SPA navigation fallback', () => {
    for (const apiUrl of [
      '/api',
      '/api/',
      '/api?foo=bar',
      '/api/?foo=bar',
      '/api/health',
      '/api/search?q=squid',
    ]) {
      expect(API_NAVIGATE_FALLBACK_DENYLIST.test(apiUrl)).toBe(true);
    }

    for (const spaUrl of ['/', '/discover', '/library?tab=watching', '/api-docs']) {
      expect(API_NAVIGATE_FALLBACK_DENYLIST.test(spaUrl)).toBe(false);
    }
  });
});
