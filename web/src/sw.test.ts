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

type Handler = (event: { data?: unknown; waitUntil: (p: Promise<unknown>) => void }) => void;

async function loadWorker(clients: unknown[], cache: Map<string, string>) {
  const handlers = new Map<string, Handler>();
  const skipWaiting = vi.fn(() => Promise.resolve());
  vi.stubGlobal('self', {
    __WB_MANIFEST: [],
    skipWaiting,
    clients: { matchAll: async () => clients },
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
  async function fire(type: string, data?: unknown) {
    const pending: Promise<unknown>[] = [];
    handlers.get(type)?.({ data, waitUntil: (p) => void pending.push(p) });
    await Promise.all(pending);
  }
  return { skipWaiting, fire };
}

const oldBuildClient = { postMessage: () => {} };
const newBuildClient = {
  postMessage: (_m: unknown, transfer: Transferable[]) => (transfer[0] as MessagePort).postMessage({ supported: true }),
};

beforeEach(() => vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] }));
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('service worker update flow', () => {
  it('does not skip waiting on install by itself at module load', async () => {
    const { skipWaiting } = await loadWorker([newBuildClient], new Map());
    expect(skipWaiting).not.toHaveBeenCalled();
  });

  it('skips waiting on install when only old-build clients are open', async () => {
    const { skipWaiting, fire } = await loadWorker([oldBuildClient], new Map());
    const done = fire('install');
    await vi.advanceTimersByTimeAsync(300);
    await done;
    expect(skipWaiting).toHaveBeenCalledTimes(1);
  });

  it('skips waiting on install when no window is controlled', async () => {
    const { skipWaiting, fire } = await loadWorker([], new Map());
    await fire('install');
    expect(skipWaiting).toHaveBeenCalledTimes(1);
  });

  it('stays waiting on install when a new-build client answers the probe', async () => {
    const { skipWaiting, fire } = await loadWorker([oldBuildClient, newBuildClient], new Map());
    const done = fire('install');
    await vi.advanceTimersByTimeAsync(300);
    await done;
    expect(skipWaiting).not.toHaveBeenCalled();
  });

  it('activates only on an explicit SKIP_WAITING and repairs a wiped shell first', async () => {
    const cache = new Map<string, string>(); // sign-out wiped Cache Storage while waiting
    const { skipWaiting, fire } = await loadWorker([newBuildClient], cache);
    await fire('message', 'PRECACHE_SHELL');
    cache.clear();
    expect(skipWaiting).not.toHaveBeenCalled();

    await fire('message', { type: 'SKIP_WAITING' });
    expect(skipWaiting).toHaveBeenCalledTimes(1);
    expect([...cache.keys()].sort()).toEqual(['https://app.test/assets/app.js', 'https://app.test/index.html']);
  });

  it('still activates on SKIP_WAITING when offline repair fails', async () => {
    const { skipWaiting, fire } = await loadWorker([newBuildClient], new Map());
    vi.stubGlobal('caches', { open: async () => { throw new Error('offline'); } });
    await fire('message', 'SKIP_WAITING');
    expect(skipWaiting).toHaveBeenCalledTimes(1);
  });
});
