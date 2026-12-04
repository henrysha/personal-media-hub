import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  listProfiles, listUnmappedHistory, resolveUnmappedEvent,
  type Profile, type ResolveUnmappedBody, type UnmappedEvent,
} from '../api/client';
import { useInvalidateTracking } from '../hooks/useLibrary';
import { useOffline } from '../offline/connection';
import { ErrorAlert, errorMessage, formatEpisodeCode } from './libraryUi';

const pageSize = 25;
const button = 'rounded-lg bg-slate-800 px-3 py-2 text-sm font-medium text-sky-200 hover:bg-slate-700 disabled:opacity-50';

function UnmappedRow({ item, profiles, disabled, onResolve }: {
  item: UnmappedEvent;
  profiles: Profile[];
  disabled: boolean;
  onResolve: (body: ResolveUnmappedBody) => void;
}) {
  const [target, setTarget] = useState('');
  const episode = item.season_number != null && item.episode_number != null
    ? formatEpisodeCode(item.season_number, item.episode_number) : '';
  return (
    <li className="flex flex-wrap items-end justify-between gap-3 rounded-xl border border-slate-800 bg-slate-900/60 p-4">
      <div>
        <p className="font-medium text-white">{item.title}{episode && ` · ${episode}`}</p>
        <p className="text-sm text-slate-400">{[item.watched_date, item.provider, item.provider_profile].filter(Boolean).join(' · ')}</p>
      </div>
      <form className="flex flex-wrap items-end gap-2" onSubmit={(e) => {
        e.preventDefault();
        onResolve({ profile_id: target });
      }}>
        <label className="flex flex-col gap-1 text-sm text-slate-300">
          Assign {item.title} to
          <select className="rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white disabled:opacity-50"
            value={target} onChange={(e) => setTarget(e.target.value)} disabled={disabled}>
            <option value="">Choose a local profile</option>
            {profiles.map((profile) => (
              <option key={profile.id} value={profile.id} disabled={profile.is_locked}>
                {profile.name}{profile.is_locked ? ' (locked)' : ''}
              </option>
            ))}
          </select>
        </label>
        <button className={button} disabled={disabled || !target}>Assign</button>
        <button className={button} type="button" disabled={disabled} onClick={() => onResolve({ dismiss: true })}>Dismiss</button>
      </form>
    </li>
  );
}

export function UnmappedHistory() {
  const offline = useOffline();
  const queryClient = useQueryClient();
  const invalidateTracking = useInvalidateTracking();
  const [offset, setOffset] = useState(0);
  const inbox = useQuery({
    queryKey: ['unmapped-history', offset],
    queryFn: ({ signal }) => listUnmappedHistory(offset, signal),
    enabled: !offline,
    retry: false,
  });
  const profiles = useQuery({
    queryKey: ['profiles'], queryFn: ({ signal }) => listProfiles(signal), enabled: !offline, retry: false,
  });
  const resolve = useMutation({
    mutationFn: ({ id, body }: { id: string; body: ResolveUnmappedBody }) => resolveUnmappedEvent(id, body),
    onSuccess: async () => {
      if (inbox.data?.items?.length === 1 && !inbox.data.has_more) setOffset(Math.max(0, offset - pageSize));
      await Promise.all([queryClient.invalidateQueries({ queryKey: ['unmapped-history'] }), invalidateTracking()]);
    },
  });
  const items = inbox.data?.items ?? [];
  return (
    <section className="space-y-4">
      <h2 className="text-xl font-semibold text-white">Unmapped history</h2>
      {offline && <p className="text-sm text-slate-400">Reconnect to load or resolve unmapped viewings.</p>}
      {!offline && inbox.isPending && <p className="text-sm text-slate-400">Loading unmapped viewings…</p>}
      {[inbox.error, profiles.error, resolve.error].map((error, index) =>
        error && <ErrorAlert key={index} message={errorMessage(error, 'Could not update unmapped history.')} />)}
      {inbox.data && !items.length && <p className="text-sm text-slate-400">No viewings awaiting assignment.</p>}
      <ul className="space-y-2">
        {items.map((item) => (
          <UnmappedRow key={item.id} item={item} profiles={profiles.data ?? []} disabled={offline || resolve.isPending}
            onResolve={(body) => resolve.mutate({ id: item.id, body })} />
        ))}
      </ul>
      {(offset > 0 || inbox.data?.has_more) && (
        <div className="flex gap-2">
          <button className={button} disabled={!offset} onClick={() => setOffset(offset - pageSize)}>Previous</button>
          <button className={button} disabled={!inbox.data?.has_more} onClick={() => setOffset(offset + pageSize)}>Next</button>
        </div>
      )}
    </section>
  );
}
