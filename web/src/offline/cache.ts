import { type DehydratedState, type Query, type QueryClient, dehydrate, hydrate } from '@tanstack/react-query';
import { clear, createStore, get } from 'idb-keyval';
import type { Profile, SessionResponse } from '../api/client';
import { isOffline } from './connection';

type SessionShell = Omit<SessionResponse, 'csrf_token'>;

interface OfflineSnapshot {
  version: 1;
  revocation: string;
  session: SessionShell;
  profiles: Profile[];
  data: DehydratedState;
}

const STORE_KEY = 'read-cache';
export const OFFLINE_REVOCATION_KEY = 'mediahub-offline-revocation';
const store = createStore('mediahub-query-cache', 'queries');
const profileQueries = new Set(['library', 'library-entry', 'home', 'recommendations']);
const sharedQueries = new Set(['providers', 'subscriptions', 'title-detail']);
const aggregateQueries = new Set(['home', 'recommendations', 'subscription-insights']);
const offlineQueries = [...profileQueries, ...sharedQueries, 'subscription-insights'];
let writes: Promise<unknown> = Promise.resolve();
const stopped = new WeakSet<QueryClient>();
const verifiedRevocations = new WeakMap<QueryClient, string>();

export function offlineRevocation() {
  try {
    return window.localStorage.getItem(OFFLINE_REVOCATION_KEY) ?? '';
  } catch {
    return '';
  }
}

export function validOfflineSession(session: SessionShell | null | undefined): session is SessionShell {
  return Boolean(session?.authenticated && Date.parse(session.expires_at) > Date.now());
}

function sessionShell(session: SessionShell): SessionShell {
  return {
    authenticated: true,
    active_profile_id: session.active_profile_id,
    unlocked_profile_ids: session.unlocked_profile_ids,
    expires_at: session.expires_at,
  };
}

function profileShell({ id, name, kind, has_pin, is_locked, created_at, updated_at }: Profile): Profile {
  return { id, name, kind, has_pin, is_locked, created_at, updated_at };
}

function canReadProfile(session: SessionShell, profile: Profile) {
  return (!profile.has_pin && !profile.is_locked) || session.unlocked_profile_ids?.includes(profile.id);
}

function accessKey(session: SessionShell, profiles: Profile[]) {
  return JSON.stringify([
    [...(session.unlocked_profile_ids ?? [])].sort(),
    profiles.map((profile) => [profile.id, profile.has_pin, profile.updated_at]).sort(),
  ]);
}

function canPersist(query: Query, session: SessionShell) {
  const [name, profileId] = query.queryKey;
  if (typeof name !== 'string' || query.state.data === undefined || query.state.status !== 'success') return false;
  if (sharedQueries.has(name)) return true;
  if (name === 'subscription-insights' && profileId === 'household') return true;
  return (profileQueries.has(name) || name === 'subscription-insights') && (
    profileId === session.active_profile_id
  );
}

function enqueue(operation: () => Promise<unknown>) {
  // Keep a deletion ordered after any pending write. Storage can be disabled
  // or evicted by the browser, so failures must never prevent online use.
  writes = writes.then(operation).catch(() => {});
  return writes;
}

export async function restoreOfflineCache(client: QueryClient) {
  for (const key of offlineQueries) client.setQueryDefaults([key], { gcTime: Infinity });

  const snapshot = await Promise.resolve()
    .then(() => get<OfflineSnapshot>(STORE_KEY, store))
    .catch(() => undefined);
  let lastAccessKey: string | undefined;
  const staleAggregates = new WeakMap<Query, number>();

  const revocation = offlineRevocation();
  verifiedRevocations.set(client, revocation);
  if (snapshot?.version === 1 && snapshot.revocation === revocation && validOfflineSession(snapshot.session)) {
    const { session, profiles, data } = snapshot;
    if (profiles.some((profile) => profile.id === session.active_profile_id && canReadProfile(session, profile))) {
      lastAccessKey = accessKey(session, profiles);
      hydrate(client, data);
      client.setQueryData(['profiles'], profiles);
      client.setQueryData(['session'], session);
      // A restored view is available immediately offline and should fetch
      // fresh data as soon as its observer can reach the server.
      void client.invalidateQueries({ refetchType: 'none' });
    }
  } else if (snapshot) {
    await enqueue(() => clear(store));
  }

  return client.getQueryCache().subscribe((event) => {
    if (event.type !== 'updated' || event.action.type !== 'success') return;
    if (stopped.has(client) || isOffline()) return;
    const name = String(event.query.queryKey[0]);
    if (name !== 'session' && name !== 'profiles' && !offlineQueries.includes(name)) return;
    const revocation = offlineRevocation();
    if (verifiedRevocations.get(client) !== revocation) return;

    const session = client.getQueryData<SessionShell>(['session']);
    const profiles = client.getQueryData<Profile[]>(['profiles']);
    if (!validOfflineSession(session) || !profiles) return;

    const readableProfiles = profiles.filter((profile) => canReadProfile(session, profile));
    const nextAccessKey = accessKey(session, readableProfiles);
    if (lastAccessKey !== undefined && lastAccessKey !== nextAccessKey) {
      // A household aggregate may include data from a previously unlocked
      // member. Persist it again only after a fresh successful read.
      for (const query of client.getQueryCache().getAll()) {
        if (aggregateQueries.has(String(query.queryKey[0]))) {
          staleAggregates.set(query, query.state.dataUpdateCount);
        }
      }
    }
    lastAccessKey = nextAccessKey;

    if (!readableProfiles.some((profile) => profile.id === session.active_profile_id)) {
      void enqueue(() => clear(store));
      return;
    }
    const data = dehydrate(client, {
      shouldDehydrateMutation: () => false,
      shouldDehydrateQuery: (query) => canPersist(query, session)
        && staleAggregates.get(query) !== query.state.dataUpdateCount,
    });
    const next: OfflineSnapshot = {
      version: 1,
      revocation,
      session: sessionShell(session),
      profiles: readableProfiles.map(profileShell),
      data,
    };
    void enqueue(() => store('readwrite', (objectStore) => {
      // Check again after acquiring the transaction. Another tab may have
      // signed out while this write was queued.
      if (stopped.has(client) || revocation !== offlineRevocation()) return Promise.resolve();
      return new Promise<void>((resolve, reject) => {
        const transaction = objectStore.transaction;
        transaction.oncomplete = () => resolve();
        transaction.onabort = () => reject(transaction.error);
        objectStore.put(next, STORE_KEY);
      });
    }));
  });
}

export function enableOfflineCache(client: QueryClient) {
  verifiedRevocations.set(client, offlineRevocation());
  stopped.delete(client);
}

export function suspendOfflineCache(client: QueryClient) {
  stopped.add(client);
}

export async function wipeOfflineCache(client: QueryClient, notifyOtherTabs: boolean) {
  suspendOfflineCache(client);
  if (notifyOtherTabs) {
    try {
      window.localStorage.setItem(OFFLINE_REVOCATION_KEY, crypto.randomUUID());
    } catch {
      // Storage restrictions must not prevent the initiating tab's cleanup.
    }
  }
  await Promise.allSettled([
    enqueue(() => clear(store)),
    (async () => {
      if (typeof caches === 'undefined') return;
      await Promise.all((await caches.keys()).map((key) => caches.delete(key)));
    })(),
  ]);
}
