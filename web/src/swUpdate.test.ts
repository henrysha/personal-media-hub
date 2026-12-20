import 'fake-indexeddb/auto';
import { describe, expect, it, vi } from 'vitest';
import {
  activateAfterRepair,
  isPromptCapable,
  markPromptCapable,
  shouldSkipWaitingOnInstall,
  isSkipWaitingMessage,
  restoreMissingPrecache,
} from './swUpdate';

const O = 'https://app.test';

function fakeCache(initial: string[] = []) {
  const store = new Map(initial.map((key) => [key, 'x']));
  return {
    store,
    match: async (key: string) => store.get(key),
    addAll: vi.fn(async (requests: Request[]) => {
      requests.forEach((request) => store.set(request.url, 'fresh'));
    }),
  };
}

describe('restoreMissingPrecache', () => {
  it('re-fetches only missing entries after Cache Storage was wiped', async () => {
    const cache = fakeCache([O + '/assets/kept.js']);
    await restoreMissingPrecache(cache as unknown as Cache, [O + '/index.html', O + '/assets/kept.js', O + '/assets/chunk.js']);
    const requested = cache.addAll.mock.calls[0][0].map((r) => r.url);
    expect(requested).toEqual([O + '/index.html', O + '/assets/chunk.js']);
    expect(cache.addAll.mock.calls[0][0][0].cache).toBe('reload');
    expect([...cache.store.keys()].sort()).toEqual([O + '/assets/chunk.js', O + '/assets/kept.js', O + '/index.html']);
  });

  it('does nothing when the shell is intact', async () => {
    const cache = fakeCache([O + '/index.html']);
    await restoreMissingPrecache(cache as unknown as Cache, [O + '/index.html']);
    expect(cache.addAll).not.toHaveBeenCalled();
  });
});

describe('prompt-capable marker', () => {
  it('lets an old-build incumbent (no marker) skip waiting, but not a first install', async () => {
    expect(await shouldSkipWaitingOnInstall(true)).toBe(true);
    expect(await shouldSkipWaitingOnInstall(false)).toBe(false);
  });

  it('keeps waiting once the incumbent recorded the marker', async () => {
    await markPromptCapable();
    expect(await isPromptCapable()).toBe(true);
    expect(await shouldSkipWaitingOnInstall(true)).toBe(false);
  });
});

describe('activateAfterRepair', () => {
  it('repairs, replies ok, then skips waiting', async () => {
    const order: string[] = [];
    const port = { postMessage: vi.fn((m: unknown) => void order.push(JSON.stringify(m))) };
    const ok = await activateAfterRepair(
      async () => void order.push('repair'),
      async () => void order.push('skip'),
      port,
    );
    expect(ok).toBe(true);
    expect(order).toEqual(['repair', '{"ok":true}', 'skip']);
  });

  it('does not skip waiting and replies offline when repair fails', async () => {
    const skip = vi.fn(async () => {});
    const port = { postMessage: vi.fn() };
    const ok = await activateAfterRepair(() => Promise.reject(new Error('offline')), skip, port);
    expect(ok).toBe(false);
    expect(skip).not.toHaveBeenCalled();
    expect(port.postMessage).toHaveBeenCalledWith({ ok: false, error: 'offline' });
  });
});

describe('isSkipWaitingMessage', () => {
  it('accepts string and object forms only', () => {
    expect(isSkipWaitingMessage('SKIP_WAITING')).toBe(true);
    expect(isSkipWaitingMessage({ type: 'SKIP_WAITING' })).toBe(true);
    expect(isSkipWaitingMessage('PRECACHE_SHELL')).toBe(false);
    expect(isSkipWaitingMessage(null)).toBe(false);
  });
});
