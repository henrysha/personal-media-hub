import { describe, expect, it, vi } from 'vitest';
import {
  activateAfterRepair,
  anyClientSupportsPrompt,
  isSkipWaitingMessage,
  restoreMissingPrecache,
} from './swUpdate';

const O = 'https://app.test';

function client(reply: boolean) {
  return {
    postMessage: (_message: unknown, transfer: Transferable[]) => {
      const port = transfer[0] as MessagePort;
      if (reply) port.postMessage({ supported: true });
      // Old builds ignore the probe entirely.
    },
  };
}

describe('anyClientSupportsPrompt', () => {
  it('is false with no controlled window clients', async () => {
    expect(await anyClientSupportsPrompt({ matchAll: async () => [] }, 20)).toBe(false);
  });

  it('is false when old-build clients ignore the probe', async () => {
    const matchAll = vi.fn(async () => [client(false), client(false)]);
    expect(await anyClientSupportsPrompt({ matchAll }, 20)).toBe(false);
    expect(matchAll).toHaveBeenCalledWith({ type: 'window', includeUncontrolled: false });
  });

  it('is true when at least one new-build client answers', async () => {
    expect(await anyClientSupportsPrompt({ matchAll: async () => [client(false), client(true)] }, 500)).toBe(true);
  });
});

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

describe('activateAfterRepair', () => {
  it('repairs before skipping waiting', async () => {
    const order: string[] = [];
    await activateAfterRepair(
      async () => void order.push('repair'),
      async () => void order.push('skip'),
    );
    expect(order).toEqual(['repair', 'skip']);
  });

  it('still activates when offline repair fails', async () => {
    const skip = vi.fn(async () => {});
    await activateAfterRepair(() => Promise.reject(new Error('offline')), skip);
    expect(skip).toHaveBeenCalledTimes(1);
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
