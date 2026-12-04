import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  getTitleByTMDB, getTitleDetails, listSyncReview, resolveSyncReview, searchCatalog,
  type ResolveSyncReviewBody, type SearchHit, type SyncReviewItem,
} from '../api/client';
import { useInvalidateTracking } from '../hooks/useLibrary';
import { useOffline } from '../offline/connection';
import { ErrorAlert, errorMessage, formatEpisodeCode } from './libraryUi';

const button = 'rounded-lg bg-slate-800 px-3 py-2 text-sm font-medium text-sky-200 hover:bg-slate-700 disabled:opacity-50';
const field = 'rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white disabled:opacity-50';

function ReviewRow({ item, busy, onResolve }: {
  item: SyncReviewItem;
  busy: boolean;
  onResolve: (body: ResolveSyncReviewBody) => void;
}) {
  const [query, setQuery] = useState(item.title ?? '');
  const [title, setTitle] = useState<{ id: string; type: string }>();
  const [episodeId, setEpisodeId] = useState('');
  const search = useMutation({ mutationFn: () => searchCatalog({ q: query.trim(), limit: 8 }) });
  const select = useMutation({
    mutationFn: async (hit: SearchHit) => {
      if (hit.id) return { id: hit.id, type: hit.type };
      if (!hit.tmdb_id || (hit.type !== 'movie' && hit.type !== 'tv')) throw new Error('This catalog title is unavailable.');
      return getTitleByTMDB(hit.type, hit.tmdb_id);
    },
    onSuccess: (selection) => {
      setTitle(selection);
      setEpisodeId('');
    },
  });
  const details = useQuery({
    queryKey: ['title-detail', title?.id],
    queryFn: ({ signal }) => getTitleDetails(title!.id, undefined, signal),
    enabled: !busy && title?.type === 'tv' && item.capability !== 'watchlist',
    retry: false,
    refetchInterval: ({ state }) => state.data?.hydration_status === 'hydrating' ? 2000 : false,
  });
  const episodes = (details.data?.seasons ?? []).flatMap((season) => season.episodes ?? []);
  const ready = Boolean(title && (!item.requires_episode || episodes.some((episode) => episode.id === episodeId)));
  return (
    <li className="space-y-3 rounded-xl border border-slate-800 bg-slate-900/60 p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <p className="font-semibold text-white">{item.title || 'Unidentified title'}</p>
          <p className="text-sm text-slate-400">{[item.provider_id, item.provider_profile, item.capability].filter(Boolean).join(' · ')}</p>
        </div>
        <button className={button} disabled={busy} onClick={() => onResolve({ skip: true })}>Skip</button>
      </div>
      <form className="flex flex-wrap items-end gap-2" onSubmit={(event) => {
        event.preventDefault();
        if (query.trim()) search.mutate();
      }}>
        <label className="flex min-w-0 flex-1 flex-col gap-1 text-sm text-slate-300">
          Catalog search
          <input className={field} disabled={busy} value={query} onChange={(event) => setQuery(event.target.value)} />
        </label>
        <button className={button} disabled={busy || !query.trim() || search.isPending}>Search catalog</button>
      </form>
      {search.isSuccess && !search.data.results?.length && <p className="text-sm text-slate-400">No catalog matches found.</p>}
      {search.data?.results?.length ? (
        <ul className="flex flex-wrap gap-2" aria-label="Catalog matches">
          {search.data.results.map((hit) => (
            <li key={hit.id || `${hit.type}-${hit.tmdb_id}`}>
              <button className={button} aria-pressed={title?.id === hit.id} disabled={busy || select.isPending}
                onClick={() => select.mutate(hit)}>{hit.title}{hit.release_year ? ` (${hit.release_year})` : ''}</button>
            </li>
          ))}
        </ul>
      ) : null}
      {title?.type === 'tv' && item.capability !== 'watchlist' && (
        <label className="flex flex-col gap-1 text-sm text-slate-300">
          {item.requires_episode ? 'Episode' : 'Episode (optional)'}
          <select className={field} disabled={busy || !episodes.length} value={episodeId} onChange={(event) => setEpisodeId(event.target.value)}>
            <option value="">{episodes.length ? 'Choose an episode' : 'No episodes available yet'}</option>
            {episodes.map((episode) => (
              <option key={episode.id} value={episode.id}>
                {formatEpisodeCode(episode.season_number, episode.episode_number)} · {episode.name}
              </option>
            ))}
          </select>
        </label>
      )}
      {[search.error, select.error, details.error].map((error, index) =>
        error && <ErrorAlert key={index} message={errorMessage(error, 'Could not load catalog matches.')} />)}
      <button className={button} disabled={busy || !ready || select.isPending} onClick={() => {
        if (title) onResolve({ title_id: title.id, episode_id: episodeId || undefined });
      }}>Resolve match</button>
    </li>
  );
}

export function SyncReview() {
  const offline = useOffline();
  const queryClient = useQueryClient();
  const invalidateTracking = useInvalidateTracking();
  const queue = useQuery({ queryKey: ['sync-review'], queryFn: ({ signal }) => listSyncReview(signal), enabled: !offline, retry: false, gcTime: 0 });
  const resolve = useMutation({
    mutationFn: ({ id, body }: { id: string; body: ResolveSyncReviewBody }) => resolveSyncReview(id, body),
    onSuccess: async () => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['sync-review'] }),
        queryClient.invalidateQueries({ queryKey: ['unmapped-history'] }),
        queryClient.invalidateQueries({ queryKey: ['provider-watchlist'] }),
        invalidateTracking(),
      ]);
    },
  });
  const items = queue.data?.items ?? [];
  const locked = queue.data?.locked_count ?? 0;
  return (
    <section className="space-y-4">
      <h2 className="text-xl font-semibold text-white">Collector review</h2>
      {offline && <p className="text-sm text-slate-400">Reconnect to resolve collector catalog matches.</p>}
      {locked > 0 && <p className="text-sm text-slate-400">{locked === 1 ? '1 record hidden.' : `${locked} records hidden.`} Unlock the affected profiles to review them.</p>}
      {queue.isError && <ErrorAlert message={errorMessage(queue.error, 'Could not load collector review.')} />}
      {resolve.isError && <ErrorAlert message={errorMessage(resolve.error, 'Could not resolve the collector observation.')} />}
      {queue.isSuccess && !items.length && !locked && <p className="text-sm text-slate-400">No collector observations need review.</p>}
      <ul className="space-y-2" aria-label="Collector catalog matches">
        {items.map((item) => (
          <ReviewRow key={item.id} item={item} busy={offline || resolve.isPending}
            onResolve={(body) => resolve.mutate({ id: item.id, body })} />
        ))}
      </ul>
    </section>
  );
}
