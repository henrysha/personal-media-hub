import { useEffect, useRef, useState, type FormEvent } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ApiError, createConnection, getSyncAllStatus, getSyncRun, listConnectionProfiles, listConnections,
  listProfiles, listProviders, triggerConnectionSync, triggerSyncAll, updateConnection,
  updateConnectionProfile,
  type Connection, type PatchConnectionBody, type Profile,
  type ProviderProfile, type ProviderProfileMapping, type SyncAllStatus, type SyncRun,
} from '../api/client';
import { useInvalidateTracking } from '../hooks/useLibrary';
import { useOffline } from '../offline/connection';
import { ErrorAlert, errorMessage } from './libraryUi';

const control = 'rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white disabled:opacity-50';
const button = 'rounded-lg bg-slate-800 px-3 py-2 text-sm font-medium text-sky-200 hover:bg-slate-700 disabled:opacity-50';
const sharedValue = '__shared__';
const healthLabels: Record<Connection['health_state'], string> = {
  unknown: 'Awaiting sync', healthy: 'Healthy', degraded: 'Degraded',
  auth_required: 'Sign-in required', circuit_open: 'Circuit open', error: 'Error',
};

function ProfileMapping({ profile, profiles, disabled, onSave }: {
  profile: ProviderProfile;
  profiles: Profile[];
  disabled: boolean;
  onSave: (mapping: ProviderProfileMapping) => void;
}) {
  const current = profile.is_shared ? sharedValue : (profile.profile_id ?? '');
  const [selected, setSelected] = useState(current);
  const locked = profiles.some((local) => local.id === profile.profile_id && local.is_locked);
  return (
    <form className="flex flex-wrap items-end gap-2" onSubmit={(e) => {
      e.preventDefault();
      onSave(selected === sharedValue ? { is_shared: true } : { profile_id: selected });
    }}>
      <label className="flex flex-1 flex-col gap-1 text-sm text-slate-300">
        {profile.display_name}
        <select className={control} value={selected} onChange={(e) => setSelected(e.target.value)} disabled={disabled || locked}>
          <option value="">Unmapped</option>
          <option value={sharedValue}>Shared provider profile</option>
          {profiles.map((local) => (
            <option key={local.id} value={local.id} disabled={local.is_locked}>{local.name}{local.is_locked ? ' (locked)' : ''}</option>
          ))}
        </select>
      </label>
      <button className={button} disabled={disabled || locked || selected === current}>Save mapping</button>
      {locked && <p className="w-full text-xs text-slate-400">Unlock the mapped profile in the profile switcher to change it.</p>}
    </form>
  );
}

function ConnectionConfig({ connection, busy, onSave }: {
  connection: Connection;
  busy: boolean;
  onSave: (body: PatchConnectionBody) => void;
}) {
  const [enabled, setEnabled] = useState(connection.enabled);
  const [browserProfileRef, setBrowserProfileRef] = useState(connection.browser_profile_ref);
  const [targetProfileName, setTargetProfileName] = useState(connection.target_profile_name ?? '');
  const [caps, setCaps] = useState(connection.enabled_capabilities ?? []);
  const capabilities = connection.adapter === 'remote_push'
    ? ['history', 'watchlist', 'progress', 'billing']
    : (connection.available_capabilities ?? []);
  return (
    <form className="space-y-3" onSubmit={(e) => {
      e.preventDefault();
      onSave({ enabled, browser_profile_ref: browserProfileRef, target_profile_name: targetProfileName, enabled_capabilities: caps });
    }}>
      <fieldset disabled={busy} className="space-y-3">
        <label className="flex items-center gap-2 text-sm text-slate-200">
          <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Enable connection
        </label>
        <label className="flex flex-col gap-1 text-sm text-slate-300">
          Browser profile ID
          <input className={control} value={browserProfileRef} maxLength={256} onChange={(e) => setBrowserProfileRef(e.target.value)} />
        </label>
        <label className="flex flex-col gap-1 text-sm text-slate-300">
          Target profile name
          <input
            className={control}
            value={targetProfileName}
            maxLength={256}
            placeholder="Optional (e.g. Netflix profile name)"
            onChange={(e) => setTargetProfileName(e.target.value)}
          />
        </label>
        <fieldset className="flex flex-wrap gap-3 text-sm text-slate-300">
          <legend className="mb-1">Capabilities</legend>
          {capabilities.map((cap) => (
            <label key={cap} className="flex items-center gap-1.5">
              <input type="checkbox" checked={caps.includes(cap)} onChange={(e) => {
                setCaps(e.target.checked ? [...caps, cap] : caps.filter((value) => value !== cap));
              }} /> {cap}
            </label>
          ))}
        </fieldset>
        <button className={button}>Save connection</button>
      </fieldset>
    </form>
  );
}

function RunResults({ runs }: { runs: SyncRun[] }) {
  return (
    <ul className="space-y-1 text-sm text-slate-300" aria-label="Latest sync results">
      {runs.map((run) => (
        <li key={run.id}>
          <span className="font-medium capitalize">{run.capability}</span> · {run.status.replaceAll('_', ' ')}
          {run.sanitized_error && <p>{run.sanitized_error}</p>}
          {run.warnings?.includes('unresolved_catalog_matches') && <p>Some titles are awaiting catalog matches.</p>}
          {run.warnings?.includes('incomplete_watchlist_snapshot') && <p>The provider returned only part of its watchlist.</p>}
        </li>
      ))}
    </ul>
  );
}

function ConnectionCard({ connection, name, profiles, syncAllRunning }: {
  connection: Connection;
  name: string;
  profiles: Profile[];
  syncAllRunning: boolean;
}) {
  const offline = useOffline();
  const queryClient = useQueryClient();
  const invalidateTracking = useInvalidateTracking();
  const [expanded, setExpanded] = useState(false);
  const pendingId = connection.pending_removal_run_id;
  const providerProfiles = useQuery({
    queryKey: ['connection-profiles', connection.id],
    queryFn: ({ signal }) => listConnectionProfiles(connection.id, signal),
    enabled: expanded && !offline,
    retry: false,
  });
  const proposal = useQuery({
    queryKey: ['sync-run', pendingId],
    queryFn: ({ signal }) => getSyncRun(pendingId!, signal),
    enabled: Boolean(pendingId) && !offline,
    retry: false,
    gcTime: 0,
  });
  const refresh = async () => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['connections'] }),
      queryClient.invalidateQueries({ queryKey: ['connection-profiles', connection.id] }),
      queryClient.invalidateQueries({ queryKey: ['provider-watchlist'] }),
      queryClient.invalidateQueries({ queryKey: ['unmapped-history'] }),
      queryClient.invalidateQueries({ queryKey: ['sync-review'] }),
      invalidateTracking(),
    ]);
  };
  const update = useMutation({ mutationFn: (body: PatchConnectionBody) => updateConnection(connection.id, body), onSuccess: refresh });
  const sync = useMutation({ mutationFn: () => triggerConnectionSync(connection.id), onSettled: refresh });
  const map = useMutation({
    mutationFn: ({ id, body }: { id: string; body: ProviderProfileMapping }) => updateConnectionProfile(connection.id, id, body),
    onSuccess: refresh,
  });
  const busy = offline || update.isPending || sync.isPending || map.isPending;
  const breakerOpen = connection.health_state === 'circuit_open' || Boolean(pendingId);
  const proposedCount = (proposal.data?.proposed_removals?.length ?? 0) + (proposal.data?.locked_removal_count ?? 0);
  return (
    <article className="space-y-4 rounded-xl border border-slate-800 bg-slate-900/60 p-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h3 className="font-semibold text-white">{name}</h3>
          <p className={breakerOpen ? 'text-sm text-amber-300' : 'text-sm text-slate-300'}>
            {healthLabels[connection.health_state]}{!connection.enabled && ' · Disabled'}
          </p>
          {connection.target_profile_name && (
            <p className="mt-1 text-xs text-slate-400">Target profile: {connection.target_profile_name}</p>
          )}
          {connection.last_success_at && <p className="mt-1 text-xs text-slate-400">Last successful sync {new Date(connection.last_success_at).toLocaleString()}</p>}
        </div>
        <button
          className={button}
          disabled={busy || syncAllRunning || breakerOpen || !connection.enabled || !connection.enabled_capabilities?.length || connection.adapter === 'remote_push'}
          onClick={() => sync.mutate()}
        >
          {sync.isPending ? 'Syncing…' : 'Sync now'}
        </button>
      </div>
      {connection.health_detail && <p className="text-sm text-slate-300">{connection.health_detail}</p>}
      {breakerOpen && (
        <div className="space-y-2 rounded-lg border border-amber-500/40 bg-amber-500/10 p-3">
          {pendingId && (
            <p className="text-sm text-amber-100">
              {proposal.data ? `${proposedCount} provider watchlist removals awaiting review.` : 'Provider watchlist removals are awaiting review.'}
            </p>
          )}
          {proposal.isError && <ErrorAlert message={errorMessage(proposal.error, 'Could not load the removal proposal.')} />}
          {proposal.data?.proposed_removals?.length ? (
            <ul aria-label="Proposed removals" className="max-h-56 space-y-1 overflow-auto text-sm text-amber-100">
              {proposal.data.proposed_removals.map((item) => (
                <li key={item.id}><span className="font-medium">{item.title}</span> · {item.type === 'tv' ? 'Series' : 'Movie'} · {item.provider_profile}</li>
              ))}
            </ul>
          ) : null}
          {Boolean(proposal.data?.locked_removal_count) && (
            <p className="text-sm text-amber-100">{proposal.data?.locked_removal_count} removals hidden. Unlock the affected profiles to review and confirm.</p>
          )}
          <div className="flex flex-wrap gap-2">
            {pendingId && (
              <button className={button} disabled={busy || !proposal.data?.removal_pending || Boolean(proposal.data.locked_removal_count)}
                onClick={() => update.mutate({ circuit_action: 'confirm', run_id: pendingId })}>
                Confirm removals
              </button>
            )}
            <button className={button} disabled={busy} onClick={() => update.mutate({ circuit_action: 'reset', run_id: pendingId })}>
              {pendingId ? 'Discard removals and reset' : 'Reset breaker'}
            </button>
          </div>
        </div>
      )}
      {[update.error, sync.error, map.error].map((error, index) => error && <ErrorAlert key={index} message={errorMessage(error, 'Integration change failed.')} />)}
      {sync.data?.length ? <RunResults runs={sync.data} /> : null}
      <details onToggle={(e) => setExpanded(e.currentTarget.open)}>
        <summary className="cursor-pointer text-sm font-medium text-sky-300">Connection settings and profile mapping</summary>
        <div className="mt-3 space-y-4">
          <ConnectionConfig key={JSON.stringify(connection)} connection={connection} busy={busy} onSave={(body) => update.mutate(body)} />
          <h4 className="text-sm font-semibold text-white">Provider profiles</h4>
          {providerProfiles.isError && <ErrorAlert message={errorMessage(providerProfiles.error, 'Could not load provider profiles.')} />}
          {providerProfiles.data?.length === 0 && <p className="text-sm text-slate-400">Provider profiles appear after collection.</p>}
          {offline && !providerProfiles.data && <p className="text-sm text-slate-400">Reconnect to load provider profiles.</p>}
          {providerProfiles.data?.map((profile) => (
            <ProfileMapping key={`${profile.id}:${profile.profile_id ?? ''}:${profile.is_shared}`} profile={profile} profiles={profiles}
              disabled={busy} onSave={(body) => map.mutate({ id: profile.id, body })} />
          ))}
        </div>
      </details>
    </article>
  );
}

function formatSyncAllSummary(status: SyncAllStatus): string {
  if (status.total === 0) {
    return 'Sync all complete: no enabled connections to sync.';
  }
  const parts: string[] = [`${status.succeeded} succeeded`];
  if (status.degraded > 0) parts.push(`${status.degraded} degraded`);
  if (status.auth_required > 0) parts.push(`${status.auth_required} sign-in required`);
  if (status.failed > 0) parts.push(`${status.failed} failed`);
  return `Sync all complete (${status.completed}/${status.total}): ${parts.join(', ')}.`;
}

export function IntegrationsPanel() {
  const offline = useOffline();
  const queryClient = useQueryClient();
  const invalidateTracking = useInvalidateTracking();
  const [providerId, setProviderId] = useState('');
  const [adapter, setAdapter] = useState<Connection['adapter']>('aside');
  const [targetProfileName, setTargetProfileName] = useState('');
  const connections = useQuery({ queryKey: ['connections'], queryFn: ({ signal }) => listConnections(signal), enabled: !offline, retry: false });
  const providers = useQuery({ queryKey: ['providers'], queryFn: ({ signal }) => listProviders(undefined, signal), enabled: !offline, retry: false });
  const profiles = useQuery({ queryKey: ['profiles'], queryFn: ({ signal }) => listProfiles(signal), enabled: !offline, retry: false });
  const syncAllEpochRef = useRef(0);
  const syncAllStatus = useQuery({
    queryKey: ['connections-sync-all'],
    queryFn: async ({ signal }) => {
      const epoch = syncAllEpochRef.current;
      const next = await getSyncAllStatus(signal);
      if (epoch !== syncAllEpochRef.current) {
        return queryClient.getQueryData<SyncAllStatus>(['connections-sync-all']) ?? next;
      }
      return next;
    },
    enabled: !offline,
    retry: false,
    refetchInterval: (query) => (query.state.data?.status === 'running' ? 1000 : false),
  });
  const syncAll = useMutation({
    mutationFn: () => triggerSyncAll(),
    onMutate: async () => {
      syncAllEpochRef.current += 1;
      await queryClient.cancelQueries({ queryKey: ['connections-sync-all'] });
    },
    onSuccess: async (data) => {
      syncAllEpochRef.current += 1;
      await queryClient.cancelQueries({ queryKey: ['connections-sync-all'] });
      queryClient.setQueryData(['connections-sync-all'], data);
    },
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        void queryClient.invalidateQueries({ queryKey: ['connections-sync-all'] });
      }
    },
  });
  const wasRunningRef = useRef(false);
  const refreshedBatchRef = useRef<string | null>(null);
  useEffect(() => {
    const data = syncAllStatus.data;
    if (!data) return;
    if (data.status === 'running') {
      wasRunningRef.current = true;
      return;
    }
    if (data.status === 'completed' && wasRunningRef.current && data.batch_id && refreshedBatchRef.current !== data.batch_id) {
      wasRunningRef.current = false;
      refreshedBatchRef.current = data.batch_id;
      void Promise.all([
        queryClient.invalidateQueries({ queryKey: ['connections'] }),
        queryClient.invalidateQueries({ queryKey: ['connection-profiles'] }),
        queryClient.invalidateQueries({ queryKey: ['provider-watchlist'] }),
        queryClient.invalidateQueries({ queryKey: ['unmapped-history'] }),
        queryClient.invalidateQueries({ queryKey: ['sync-review'] }),
        invalidateTracking(),
      ]);
    }
  }, [syncAllStatus.data, queryClient, invalidateTracking]);

  const create = useMutation({
    mutationFn: () => createConnection({
      provider_id: providerId,
      adapter,
      ...(targetProfileName.trim() ? { target_profile_name: targetProfileName } : {}),
    }),
    onSuccess: async () => {
      setProviderId('');
      setTargetProfileName('');
      await queryClient.invalidateQueries({ queryKey: ['connections'] });
    },
  });
  function submit(event: FormEvent) {
    event.preventDefault();
    create.mutate();
  }

  const enabledCount = (connections.data ?? []).filter(
    (connection) => connection.enabled && connection.adapter !== 'remote_push',
  ).length;
  const batch = syncAllStatus.data;
  const isSyncAllRunning = batch?.status === 'running';
  const currentProviderName = batch?.current_provider_id
    ? (providers.data?.providers?.find((provider) => provider.id === batch.current_provider_id)?.display_name ?? batch.current_provider_id)
    : undefined;
  const syncAllStatusError = syncAllStatus.error instanceof ApiError && syncAllStatus.error.status === 404
    ? null
    : syncAllStatus.error;

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-xl font-semibold text-white">Integrations</h2>
        <button
          type="button"
          className={button}
          disabled={offline || enabledCount === 0 || isSyncAllRunning || syncAll.isPending}
          onClick={() => syncAll.mutate()}
        >
          {isSyncAllRunning || syncAll.isPending ? 'Syncing all…' : 'Sync All'}
        </button>
      </div>
      {offline && <p className="text-sm text-slate-400">Reconnect to change integrations or sync providers.</p>}
      {isSyncAllRunning && batch && (
        <div role="status" aria-live="polite" className="flex items-center gap-2 rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-2 text-sm text-sky-100">
          <span className="inline-block h-3.5 w-3.5 shrink-0 animate-spin rounded-full border-2 border-sky-300 border-t-transparent" aria-hidden="true" />
          <span>
            Syncing all connections ({batch.completed}/{batch.total} completed)
            {currentProviderName ? ` · Current: ${currentProviderName}` : ''}
          </span>
        </div>
      )}
      {batch?.status === 'completed' && (
        <div role="status" aria-live="polite" className="rounded-lg border border-slate-700 bg-slate-900/80 px-3 py-2 text-sm text-slate-200">
          {formatSyncAllSummary(batch)}
        </div>
      )}
      {[connections.error, providers.error, profiles.error, create.error, syncAll.error, syncAllStatusError].map((error, index) => error && <ErrorAlert key={index} message={errorMessage(error, 'Could not load integration settings.')} />)}
      <form onSubmit={submit} className="flex flex-wrap items-end gap-2">
        <label className="flex flex-col gap-1 text-sm text-slate-300">
          Provider
          <select className={control} disabled={offline || create.isPending} value={providerId} onChange={(e) => setProviderId(e.target.value)}>
            <option value="">Choose a provider</option>
            {providers.data?.providers?.map((provider) => <option key={provider.id} value={provider.id}>{provider.display_name}</option>)}
          </select>
        </label>
        <label className="flex flex-col gap-1 text-sm text-slate-300">
          Adapter
          <select className={control} disabled={offline || create.isPending} value={adapter} onChange={(e) => setAdapter(e.target.value as Connection['adapter'])}>
            <option value="aside">Aside</option>
            <option value="playwright">Playwright</option>
            <option value="remote_push">Remote push</option>
          </select>
        </label>
        <label className="flex flex-col gap-1 text-sm text-slate-300">
          Target profile name
          <input
            className={control}
            disabled={offline || create.isPending}
            value={targetProfileName}
            maxLength={256}
            placeholder="Optional (e.g. Netflix profile name)"
            onChange={(e) => setTargetProfileName(e.target.value)}
          />
        </label>
        <button className={button} disabled={offline || create.isPending || !providerId}>Add connection</button>
      </form>
      {connections.data?.length === 0 && <p className="text-sm text-slate-400">No provider connections yet.</p>}
      {connections.data?.map((connection) => (
        <ConnectionCard key={connection.id} connection={connection} profiles={profiles.data ?? []} syncAllRunning={isSyncAllRunning}
          name={providers.data?.providers?.find((provider) => provider.id === connection.provider_id)?.display_name ?? connection.provider_id} />
      ))}
    </section>
  );
}
