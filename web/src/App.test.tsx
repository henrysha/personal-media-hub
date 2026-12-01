import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { API_NAVIGATE_FALLBACK_DENYLIST } from './pwaConfig';
import { createAppRouter } from './router';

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

describe('Personal Media Hub PWA shell', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('renders the app shell and displays API health status from /api/health', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ status: 'ok' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      ),
    );

    renderApp('/');

    expect(
      await screen.findByRole('heading', { name: 'Personal Media Hub' }),
    ).toBeInTheDocument();
    expect(await screen.findByRole('heading', { name: 'Home' })).toBeInTheDocument();

    await waitFor(() => {
      expect(screen.getByTestId('api-health-badge')).toHaveTextContent('API: ok');
    });
  });

  it('renders client-side routes directly via TanStack Router', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ status: 'ok' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      ),
    );

    renderApp('/subscriptions');

    expect(
      await screen.findByRole('heading', { name: 'Subscriptions' }),
    ).toBeInTheDocument();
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
