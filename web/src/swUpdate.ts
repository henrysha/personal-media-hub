import { createStore, get, set } from 'idb-keyval';

// A tiny store separate from the private offline cache, so sign-out cleanup
// never erases it.
const META_DB = 'mediahub-sw-meta';
const META_STORE = 'meta';
const PROMPT_CAPABLE_KEY = 'promptCapable';

function metaStore() {
  return createStore(META_DB, META_STORE);
}

/** Records that the active worker supports the Reload banner and SKIP_WAITING. */
export async function markPromptCapable(): Promise<void> {
  await set(PROMPT_CAPABLE_KEY, true, metaStore());
}

export async function isPromptCapable(): Promise<boolean> {
  try {
    return (await get(PROMPT_CAPABLE_KEY, metaStore())) === true;
  } catch {
    return false;
  }
}

/**
 * A worker upgrading over an incumbent that never recorded the marker comes from
 * a build without the update banner, which would never send SKIP_WAITING, so it
 * must activate itself. First installs have no incumbent and activate anyway.
 */
export async function shouldSkipWaitingOnInstall(hasIncumbent: boolean): Promise<boolean> {
  if (!hasIncumbent) return false;
  return !(await isPromptCapable());
}

/** Fetches any precache entries that are missing, e.g. after sign-out wiped Cache Storage. */
export async function restoreMissingPrecache(cache: Cache, keys: string[]): Promise<void> {
  const entries = await Promise.all(
    keys.map(async (key) => ((await cache.match(key)) ? null : new Request(key, { cache: 'reload' }))),
  );
  const missing = entries.filter((entry): entry is Request => entry !== null);
  if (missing.length > 0) await cache.addAll(missing);
}

export function isSkipWaitingMessage(data: unknown): boolean {
  return data === 'SKIP_WAITING' || (data as { type?: string } | null)?.type === 'SKIP_WAITING';
}

export interface ReplyPort {
  postMessage(message: unknown): void;
}

/**
 * Repairs the shell and activates the waiting worker. When the shell cannot be
 * repaired (e.g. offline after sign-out wiped Cache Storage) the worker stays
 * waiting, so the page is never reloaded into an empty precache.
 */
export async function activateAfterRepair(
  repair: () => Promise<void>,
  skipWaiting: () => Promise<void>,
  port?: ReplyPort,
): Promise<boolean> {
  try {
    await repair();
  } catch {
    port?.postMessage({ ok: false, error: 'offline' });
    return false;
  }
  port?.postMessage({ ok: true });
  await skipWaiting();
  return true;
}
