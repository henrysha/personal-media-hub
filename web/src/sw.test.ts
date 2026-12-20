import 'fake-indexeddb/auto';
import { IDBFactory } from 'fake-indexeddb';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

vi.mock('workbox-core', () => ({ clientsClaim: vi.fn() }));
vi.mock('workbox-routing', () => ({ NavigationRoute: vi.fn(), registerRoute: vi.fn() }));
vi.mock('workbox-precaching', () => ({
  cleanupOutdatedCaches: vi.fn(),
  PrecacheRoute: vi.fn(),
  PrecacheController: vi.fn(function (this: Record<string, unknown>) {
    this.precache = vi.fn();
    this.createHandlerBoundToURL = vi.fn();
    this.strategy = { cacheName: 'precache' };
    this.getURLsToCacheKeys = () => new Map([['a', 'https://app.test/index.html'], ['b', 'https://app.test/assets/app.js']]);
  }),
}));

type Handler = (event: { data?: unknown; ports?: unknown[]; waitUntil: (p: Promise<unknown>) => void }) => void;

async function loadWorker(opts: { incumbent: boolean }, cache: Map<string, string>) {
  const handlers = new Map<string, Handler>();
  const skipWaiting = vi.fn(() => Promise.resolve());
  vi.stubGlobal('self', {
    __WB_MANIFEST: [],
    skipWaiting,
    registration: { active: opts.incumbent ? {} : null },
    addEventListener: (type: string, fn: Handler) => handlers.set(type, fn),
  });
  vi.stubGlobal('caches', {
    open: async () => ({
      match: async (key: string) => cache.get(key),
      addAll: async (requests: Request[]) => {
        requests.forEach((r) => cache.set(r.url, 'fresh'));
      },
    }),
  });
  vi.resetModules();
  await import('./sw');
  async function fire(type: string, data?: unknown, ports: unknown[] = []) {
    const pending: Promise<unknown>[] = [];
    handlers.get(type)?.({ data, ports, waitUntil: (p) => void pending.push(p) });
    await Promise.all(pending);
  }
  return { skipWaiting, fire };
}

import { isPromptCapable, markPromptCapable } from './swUpdate';

describe('service worker update flow', () => {
  afterEach(() => vi.unstubAllGlobals());
  beforeEach(async () => {
    vi.stubGlobal('indexedDB', new IDBFactory());
  });

  it('does not skip waiting at module load', async () => {
    const { skipWaiting } = await loadWorker({ incumbent: true }, new Map());
    expect(skipWaiting).not.toHaveBeenCalled();
  });

  it('skips waiting on install when the incumbent has no prompt-capable marker', async () => {
    const { skipWaiting, fire } = await loadWorker({ incumbent: true }, new Map());
    await fire('install');
    expect(skipWaiting).toHaveBeenCalledTimes(1);
  });

  it('stays waiting on install when the incumbent recorded the marker, with no windows responding', async () => {
    await markPromptCapable();
    const { skipWaiting, fire } = await loadWorker({ incumbent: true }, new Map());
    await fire('install');
    expect(skipWaiting).not.toHaveBeenCalled();
  });

  it('does not force activation on a first install', async () => {
    const { skipWaiting, fire } = await loadWorker({ incumbent: false }, new Map());
    await fire('install');
    expect(skipWaiting).not.toHaveBeenCalled();
  });

  it('writes the prompt-capable marker on activate', async () => {
    const { fire } = await loadWorker({ incumbent: false }, new Map());
    await fire('activate');
    expect(await isPromptCapable()).toBe(true);
    const next = await loadWorker({ incumbent: true }, new Map());
    await next.fire('install');
    expect(next.skipWaiting).not.toHaveBeenCalled();
  });

  it('activates only on an explicit SKIP_WAITING and repairs a wiped shell first', async () => {
    await markPromptCapable();
    const cache = new Map<string, string>(); // sign-out wiped Cache Storage while waiting
    const { skipWaiting, fire } = await loadWorker({ incumbent: true }, cache);
    await fire('install');
    expect(skipWaiting).not.toHaveBeenCalled();

    const port = { postMessage: vi.fn() };
    await fire('message', { type: 'SKIP_WAITING' }, [port]);
    expect(skipWaiting).toHaveBeenCalledTimes(1);
    expect(port.postMessage).toHaveBeenCalledWith({ ok: true });
    expect([...cache.keys()].sort()).toEqual(['https://app.test/assets/app.js', 'https://app.test/index.html']);
  });

  it('does NOT activate when shell repair fails offline', async () => {
    const { skipWaiting, fire } = await loadWorker({ incumbent: true }, new Map());
    vi.stubGlobal('caches', { open: async () => { throw new Error('offline'); } });
    const port = { postMessage: vi.fn() };
    await fire('message', 'SKIP_WAITING', [port]);
    expect(skipWaiting).not.toHaveBeenCalled();
    expect(port.postMessage).toHaveBeenCalledWith({ ok: false, error: 'offline' });
  });
});
