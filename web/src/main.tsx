import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider } from '@tanstack/react-router';
import { restoreOfflineCache } from './offline/cache';
import { isOffline, subscribeConnection } from './offline/connection';
import { router } from './router';
import './index.css';

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 30_000,
      refetchOnWindowFocus: false,
    },
    mutations: {
      // Mutations fail at the API boundary while offline and are never queued.
      networkMode: 'always',
    },
  },
});

const rootEl = document.getElementById('root');
if (!rootEl) {
  throw new Error('Root element #root not found');
}

onlineManager.setEventListener((setOnline) => {
  const update = () => setOnline(!isOffline());
  update();
  return subscribeConnection(update);
});

void restoreOfflineCache(queryClient).then(() => {
  createRoot(rootEl).render(
    <StrictMode>
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </StrictMode>,
  );
});
