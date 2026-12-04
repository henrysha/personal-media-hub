import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import { ApiError, listProviderWatchlist, promoteProviderWatchlistItem } from '../api/client';
import { useActiveProfileId, useInvalidateTracking } from '../hooks/useLibrary';
import { useOffline } from '../offline/connection';
import { ErrorAlert, errorMessage } from './libraryUi';

export function ProviderWatchlist() {
  const profileId = useActiveProfileId();
  const offline = useOffline();
  const queryClient = useQueryClient();
  const invalidateTracking = useInvalidateTracking();
  const [providerId, setProviderId] = useState('');
  const watchlist = useQuery({
    queryKey: ['provider-watchlist', profileId],
    queryFn: ({ signal }) => listProviderWatchlist(profileId!, signal),
    enabled: Boolean(profileId) && !offline,
    retry: false,
  });
  const promote = useMutation({
    mutationFn: (id: string) => promoteProviderWatchlistItem(profileId!, id),
    onSuccess: async () => {
      await Promise.all([queryClient.invalidateQueries({ queryKey: ['provider-watchlist', profileId] }), invalidateTracking()]);
    },
  });
  const denied = watchlist.error instanceof ApiError && watchlist.error.status === 403;
  const items = denied ? [] : (watchlist.data ?? []);
  const providers = new Map(items.map((item) => [item.provider_id, item.provider]));
  const displayed = items.filter((item) => !providerId || item.provider_id === providerId);

  return (
    <section className="space-y-4">
      <h2 className="text-xl font-semibold text-white">Provider watchlists</h2>
      {offline && <p className="text-sm text-slate-400">Reconnect to load provider lists or promote titles.</p>}
      {!offline && watchlist.isPending && <p className="text-sm text-slate-400">Loading provider lists…</p>}
      {watchlist.isError && <ErrorAlert message={errorMessage(watchlist.error, 'Could not load provider watchlists.')} />}
      {promote.isError && <ErrorAlert message={errorMessage(promote.error, 'Could not promote the title.')} />}
      {promote.isSuccess && <p role="status" className="text-sm text-emerald-300">Added to your watchlist.</p>}
      {providers.size > 0 && (
        <label className="flex items-center gap-2 text-sm text-slate-300">
          Filter by provider
          <select className="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
            value={providerId} onChange={(e) => setProviderId(e.target.value)}>
            <option value="">All providers</option>
            {[...providers].map(([id, name]) => <option key={id} value={id}>{name}</option>)}
          </select>
        </label>
      )}
      {watchlist.data && !denied && !displayed.length && <p className="text-sm text-slate-400">No active provider watchlist items.</p>}
      <ul className="grid gap-3 md:grid-cols-2">
        {displayed.map((item) => (
          <li key={item.id} className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-800 bg-slate-900/60 p-4">
            <div className="space-y-1">
              <Link to="/titles/$titleId" params={{ titleId: item.title_id }} className="font-semibold text-white hover:text-sky-300">{item.title}</Link>
              <div className="flex flex-wrap items-center gap-2 text-xs text-slate-400">
                <span className="rounded-full border border-sky-500/40 px-2 py-0.5 text-sky-200">{item.provider}</span>
                <span>{item.provider_profile}</span>
              </div>
            </div>
            {item.in_watchlist ? <span className="text-sm text-emerald-300">In your watchlist</span> : (
              <button className="rounded-lg bg-slate-800 px-3 py-2 text-sm font-medium text-sky-200 hover:bg-slate-700 disabled:opacity-50"
                disabled={offline || promote.isPending} onClick={() => promote.mutate(item.id)}>
                Promote to Watchlist
              </button>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}
