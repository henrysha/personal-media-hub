import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { clearCSRFToken } from './api/client';
import {
  currencyFractionDigits,
  formatMoneyMinor,
  majorToMinor,
  minorToMajor,
} from './components/SubscriptionsPage';
import { createAppRouter } from './router';

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function renderApp(initialPath: string) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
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

const baseSession = {
  authenticated: true,
  active_profile_id: 'prof-1',
  unlocked_profile_ids: ['prof-1'],
  csrf_token: 'csrf-subs-token',
  expires_at: '2027-01-01T00:00:00Z',
};

const baseProfiles = [
  {
    id: 'prof-1',
    name: 'Alice',
    kind: 'individual',
    pin_protected: false,
    member_profile_ids: [],
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  },
];

const sampleProviders = {
  region: 'US',
  reporting_currency: 'USD',
  providers: [
    {
      id: 'netflix',
      display_name: 'Netflix',
      home_url: 'https://www.netflix.com',
      is_active: true,
      mappings: [
        { region: 'US', tmdb_provider_id: 8, tier_kind: 'standard', include_by_default: true },
        { region: 'US', tmdb_provider_id: 1796, tier_kind: 'ads', include_by_default: true },
      ],
    },
    {
      id: 'disney-plus',
      display_name: 'Disney+',
      home_url: 'https://www.disneyplus.com',
      is_active: true,
      mappings: [
        { region: 'US', tmdb_provider_id: 337, tier_kind: 'standard', include_by_default: true },
      ],
    },
  ],
};

const sampleSubscriptions = {
  reporting_currency: 'USD',
  today: '2026-01-31',
  subscriptions: [
    {
      id: 'sub-nf',
      name: 'Netflix Standard',
      billing_interval: 'monthly',
      interval_months: 1,
      started_on: '2026-01-01',
      next_renewal_on: '2026-02-05',
      status: 'active',
      must_keep: false,
      notes: '',
      reporting_currency: 'USD',
      monthly_equivalent_minor: 2000,
      active_price_period: {
        id: 'spp-2',
        currency: 'USD',
        amount_minor: 2000,
        reporting_fx_rate: 1,
        effective_from: '2026-01-16',
      },
      price_periods: [
        {
          id: 'spp-1',
          currency: 'USD',
          amount_minor: 1000,
          reporting_fx_rate: 1,
          effective_from: '2026-01-01',
          effective_to: '2026-01-15',
        },
        {
          id: 'spp-2',
          currency: 'USD',
          amount_minor: 2000,
          reporting_fx_rate: 1,
          effective_from: '2026-01-16',
        },
      ],
      entitlements: [
        {
          provider_id: 'netflix',
          provider_name: 'Netflix',
          plan_tier: 'Standard',
          cost_weight: 1,
        },
      ],
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-16T00:00:00Z',
    },
  ],
};

const sampleInsights = {
  scope: 'household',
  reporting_currency: 'USD',
  today: '2026-01-31',
  window_start: '2026-01-01',
  window_end: '2026-01-31',
  window_days: 31,
  active_subscription_count: 1,
  monthly_equivalent_minor: 2000,
  window_cost_minor: 1516,
  total_watch_events: 4,
  total_distinct_titles_watched: 2,
  total_observed_seconds: 14400,
  duration_coverage_pct: 100,
  metric_mode: 'cost_per_hour',
  cost_per_hour_minor: 379,
  desired_title_count: 5,
  covered_desired_title_count: 4,
  watchlist_coverage_pct: 80,
  stale_availability_count: 1,
  subscriptions: [],
  providers: [
    {
      provider_id: 'netflix',
      provider_name: 'Netflix',
      entitled: true,
      monthly_equivalent_minor: 2000,
      window_cost_minor: 1516,
      watch_event_count: 4,
      distinct_titles_watched: 2,
      observed_seconds: 14400,
      duration_coverage_pct: 100,
      metric_mode: 'cost_per_hour',
      cost_per_hour_minor: 379,
      watchlist_covered_count: 4,
      watchlist_coverage_pct: 80,
    },
  ],
  upcoming_renewals: [
    {
      subscription_id: 'sub-nf',
      name: 'Netflix Standard',
      next_renewal_on: '2026-02-05',
      days_until: 5,
      billing_interval: 'monthly',
      currency: 'USD',
      amount_minor: 2000,
      reporting_currency: 'USD',
      reporting_amount_minor: 2000,
      monthly_equivalent_minor: 2000,
      must_keep: false,
    },
  ],
  rotation: {
    target_coverage_pct: 80,
    evaluated_rotatable_count: 1,
    exact_search_complete: true,
    current_monthly_minor: 2000,
    current_covered_count: 4,
    current_coverage_pct: 80,
    recommended: {
      label: 'Target coverage (>= 80%)',
      keep_subscription_ids: ['sub-nf'],
      pause_subscription_ids: [],
      monthly_equivalent_minor: 2000,
      monthly_savings_minor: 0,
      covered_desired_title_count: 4,
      watchlist_coverage_pct: 80,
      meets_target: true,
    },
    options: [
      {
        label: 'Target coverage (>= 80%)',
        keep_subscription_ids: ['sub-nf'],
        pause_subscription_ids: [],
        monthly_equivalent_minor: 2000,
        monthly_savings_minor: 0,
        covered_desired_title_count: 4,
        watchlist_coverage_pct: 80,
        meets_target: true,
      },
      {
        label: 'Minimum spend (locked plans only)',
        keep_subscription_ids: [],
        pause_subscription_ids: ['sub-nf'],
        monthly_equivalent_minor: 0,
        monthly_savings_minor: 2000,
        covered_desired_title_count: 0,
        watchlist_coverage_pct: 0,
        meets_target: false,
      },
    ],
    disclaimers: [
      'Availability data is cached regionally from TMDB/JustWatch and may be stale.',
      'Prepaid annual plans represent sunk costs until commitment_until.',
    ],
  },
};

afterEach(() => {
  cleanup();
  clearCSRFToken();
  vi.restoreAllMocks();
});

describe('Subscriptions UI & Home renewals', () => {
  it('renders Subscriptions spend KPIs, dated price periods, provider value, rotation planner & creates a plan with CSRF token', async () => {
    let postBody: Record<string, unknown> | null = null;
    let postCSRF: string | undefined;

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(baseSession);
      if (url === '/api/profiles') return jsonResponse({ profiles: baseProfiles });
      if (url === '/api/providers') return jsonResponse(sampleProviders);
      if (url === '/api/subscriptions' && (!init?.method || init.method === 'GET')) {
        return jsonResponse(sampleSubscriptions);
      }
      if (url === '/api/subscriptions' && init?.method === 'POST') {
        const headers = init.headers as Record<string, string>;
        postCSRF = headers['X-CSRF-Token'];
        postBody = JSON.parse(String(init.body)) as Record<string, unknown>;
        return jsonResponse(sampleSubscriptions.subscriptions[0], 201);
      }
      if (url.startsWith('/api/subscriptions/insights')) {
        return jsonResponse(sampleInsights);
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/subscriptions');

    expect(await screen.findByTestId('kpi-monthly-spend')).toHaveTextContent('$20.00');
    expect(screen.getByTestId('kpi-window-cost')).toHaveTextContent('$15.16');
    expect(screen.getByTestId('kpi-value-metric')).toHaveTextContent('$3.79/hr');
    expect(screen.getByTestId('kpi-watchlist-coverage')).toHaveTextContent('80%');
    expect(screen.getByTestId('subscription-card')).toHaveTextContent('Netflix Standard');
    expect(screen.getByTestId('subscription-card')).toHaveTextContent('2026-01-01 → 2026-01-15');
    expect(screen.getByTestId('provider-insight-row')).toHaveTextContent('$3.79/hr');
    expect(screen.getByTestId('rotation-disclaimers')).toHaveTextContent(/sunk costs/i);

    // Open Add subscription modal and submit a new plan.
    fireEvent.click(screen.getByTestId('add-subscription-button'));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();

    fireEvent.change(screen.getByPlaceholderText(/Netflix Standard/i), {
      target: { value: 'Disney+ Annual' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Create plan' }));

    await waitFor(() => {
      expect(postCSRF).toBe('csrf-subs-token');
      expect(postBody?.name).toBe('Disney+ Annual');
    });
  });

  it('displays upcoming subscription renewals on the Home screen', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(baseSession);
      if (url === '/api/profiles') return jsonResponse({ profiles: baseProfiles });
      if (url === '/api/profiles/prof-1/home') {
        return jsonResponse({
          today: '2026-01-31',
          continue_watching: [],
          newly_aired: [],
          upcoming_renewals: sampleInsights.upcoming_renewals,
        });
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/');

    const row = await screen.findByTestId('upcoming-renewal-row');
    expect(row).toHaveTextContent('Netflix Standard');
    expect(row).toHaveTextContent('in 5 days');
    expect(row).toHaveTextContent('$20.00');
  });

  it('uses currency-specific minor units for 0-decimal (JPY) and 3-decimal (KWD) currencies in display and form submission', async () => {
    // Unit check on currency minor-unit helpers.
    expect(currencyFractionDigits('JPY')).toBe(0);
    expect(currencyFractionDigits('KWD')).toBe(3);
    expect(formatMoneyMinor(1500, 'JPY')).toContain('1,500');
    expect(formatMoneyMinor(1500, 'JPY')).not.toContain('15.00');
    expect(majorToMinor(1500, 'JPY')).toBe(1500);
    expect(minorToMajor(1500, 'JPY')).toBe(1500);

    expect(formatMoneyMinor(12345, 'KWD')).toContain('12.345');
    expect(majorToMinor(12.345, 'KWD')).toBe(12345);
    expect(minorToMajor(12345, 'KWD')).toBeCloseTo(12.345, 5);

    const submittedPayloads: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === '/api/health') return jsonResponse({ status: 'ok' });
      if (url === '/api/auth/session') return jsonResponse(baseSession);
      if (url === '/api/profiles') return jsonResponse({ profiles: baseProfiles });
      if (url === '/api/providers') return jsonResponse(sampleProviders);
      if (url === '/api/subscriptions' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ reporting_currency: 'USD', today: '2026-01-31', subscriptions: [] });
      }
      if (url === '/api/subscriptions' && init?.method === 'POST') {
        submittedPayloads.push(JSON.parse(String(init.body)) as Record<string, unknown>);
        return jsonResponse(sampleSubscriptions.subscriptions[0], 201);
      }
      if (url.startsWith('/api/subscriptions/insights')) {
        return jsonResponse(sampleInsights);
      }
      return jsonResponse({ detail: 'not found' }, 404);
    });
    vi.stubGlobal('fetch', fetchMock);

    renderApp('/subscriptions');

    // 1. Submit a 0-decimal JPY plan (¥1,500 -> amount_minor: 1500).
    fireEvent.click(await screen.findByTestId('add-subscription-button'));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    fireEvent.change(screen.getByPlaceholderText(/Netflix Standard/i), {
      target: { value: 'Netflix Japan' },
    });
    fireEvent.change(screen.getByLabelText(/Currency \(ISO 4217\)/i), {
      target: { value: 'JPY' },
    });
    fireEvent.change(screen.getByLabelText(/Amount \(JPY\)/i), {
      target: { value: '1500' },
    });
    fireEvent.change(screen.getByLabelText(/FX rate to USD/i), {
      target: { value: '0.67' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Create plan' }));

    await waitFor(() => {
      expect(submittedPayloads).toHaveLength(1);
    });
    const jpyPeriods = submittedPayloads[0].price_periods as Array<{
      currency: string;
      amount_minor: number;
    }>;
    expect(jpyPeriods[0].currency).toBe('JPY');
    expect(jpyPeriods[0].amount_minor).toBe(1500);

    // 2. Submit a 3-decimal KWD plan (KWD 12.345 -> amount_minor: 12345).
    fireEvent.click(screen.getByTestId('add-subscription-button'));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    fireEvent.change(screen.getByPlaceholderText(/Netflix Standard/i), {
      target: { value: 'Disney+ Kuwait' },
    });
    fireEvent.change(screen.getByLabelText(/Currency \(ISO 4217\)/i), {
      target: { value: 'KWD' },
    });
    fireEvent.change(screen.getByLabelText(/Amount \(KWD\)/i), {
      target: { value: '12.345' },
    });
    fireEvent.change(screen.getByLabelText(/FX rate to USD/i), {
      target: { value: '0.325' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Create plan' }));

    await waitFor(() => {
      expect(submittedPayloads).toHaveLength(2);
    });
    const kwdPeriods = submittedPayloads[1].price_periods as Array<{
      currency: string;
      amount_minor: number;
    }>;
    expect(kwdPeriods[0].currency).toBe('KWD');
    expect(kwdPeriods[0].amount_minor).toBe(12345);
  });
});
