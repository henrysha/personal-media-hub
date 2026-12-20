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

const incumbents = {
  none: null,
  capable: {
    postMessage: (_m: unknown, t: Transferable[]) => (t[0] as MessagePort).postMessage({ promptCapable: true }),
  },
  preBanner: { postMessage: () => {} },
};

async function loadWorker(opts: { incumbent: 'none' | 'capable' | 'preBanner' }, cache: Map<string, string>) {
  const handlers = new Map<string, Handler>();
  const skipWaiting = vi.fn(() => Promise.resolve());
  vi.stubGlobal('self', {
    __WB_MANIFEST: [],
    skipWaiting,
    registration: { active: incumbents[opts.incumbent] },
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

describe('service worker update flow', () => {
  beforeEach(() => vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] }));
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  async function install(opts: { incumbent: 'none' | 'capable' | 'preBanner' }) {
    const worker = await loadWorker(opts, new Map());
    const done = worker.fire('install');
    await vi.advanceTimersByTimeAsync(600);
    await done;
    return worker;
  }

  it('does not skip waiting at module load', async () => {
    const { skipWaiting } = await loadWorker({ incumbent: 'capable' }, new Map());
    expect(skipWaiting).not.toHaveBeenCalled();
  });

  it('skips waiting on install over a pre-banner incumbent (first deploy or rollback)', async () => {
    expect((await install({ incumbent: 'preBanner' })).skipWaiting).toHaveBeenCalledTimes(1);
  });

  it('stays waiting on install over a prompt-capable incumbent', async () => {
    expect((await install({ incumbent: 'capable' })).skipWaiting).not.toHaveBeenCalled();
  });

  it('does not force activation on a first install', async () => {
    expect((await install({ incumbent: 'none' })).skipWaiting).not.toHaveBeenCalled();
  });

  it('answers the capability probe so a newer worker can tell it can prompt', async () => {
    const { fire } = await loadWorker({ incumbent: 'none' }, new Map());
    const port = { postMessage: vi.fn() };
    await fire('message', { type: 'PWA_PROMPT_CAPABLE_PROBE' }, [port]);
    expect(port.postMessage).toHaveBeenCalledWith({ promptCapable: true });
  });

  it('activates only on an explicit SKIP_WAITING and repairs a wiped shell first', async () => {
    const cache = new Map<string, string>(); // sign-out wiped Cache Storage while waiting
    const { skipWaiting, fire } = await loadWorker({ incumbent: 'capable' }, cache);
    expect(skipWaiting).not.toHaveBeenCalled();

    const port = { postMessage: vi.fn() };
    await fire('message', { type: 'SKIP_WAITING' }, [port]);
    expect(skipWaiting).toHaveBeenCalledTimes(1);
    expect(port.postMessage).toHaveBeenCalledWith({ ok: true });
    expect([...cache.keys()].sort()).toEqual(['https://app.test/assets/app.js', 'https://app.test/index.html']);
  });

  it('does NOT activate when shell repair fails offline', async () => {
    const { skipWaiting, fire } = await loadWorker({ incumbent: 'capable' }, new Map());
    vi.stubGlobal('caches', { open: async () => { throw new Error('offline'); } });
    const port = { postMessage: vi.fn() };
    await fire('message', 'SKIP_WAITING', [port]);
    expect(skipWaiting).not.toHaveBeenCalled();
    expect(port.postMessage).toHaveBeenCalledWith({ ok: false, error: 'offline' });
  });
});
