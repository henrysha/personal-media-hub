import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { PwaUpdateBanner } from './components/PwaUpdateBanner';
import { UPDATE_CHECK_INTERVAL_MS } from './hooks/usePwaUpdate';

class FakeTarget {
  private listeners = new Map<string, Set<(event?: unknown) => void>>();
  addEventListener(type: string, fn: (event?: unknown) => void) {
    if (!this.listeners.has(type)) this.listeners.set(type, new Set());
    this.listeners.get(type)!.add(fn);
  }
  removeEventListener(type: string, fn: (event?: unknown) => void) {
    this.listeners.get(type)?.delete(fn);
  }
  emit(type: string, event?: unknown) {
    [...(this.listeners.get(type) ?? [])].forEach((fn) => fn(event));
  }
  count(type: string) {
    return this.listeners.get(type)?.size ?? 0;
  }
}

class FakeWorker extends FakeTarget {
  state = 'installed';
  postMessage = vi.fn();
}

class FakeRegistration extends FakeTarget {
  waiting: FakeWorker | null = null;
  installing: FakeWorker | null = null;
  update = vi.fn(() => Promise.resolve());
}

class FakeContainer extends FakeTarget {
  controller: object | null = {};
  registration = new FakeRegistration();
  register = vi.fn(() => Promise.resolve(this.registration));
}

let container: FakeContainer;
let reloadSpy: ReturnType<typeof vi.fn>;
let online: boolean;
let visibility: DocumentVisibilityState;

async function mount() {
  render(<PwaUpdateBanner />);
  await act(async () => {});
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(new Date('2026-01-01T00:00:00Z'));
  container = new FakeContainer();
  Object.defineProperty(navigator, 'serviceWorker', { value: container, configurable: true });
  online = true;
  vi.spyOn(navigator, 'onLine', 'get').mockImplementation(() => online);
  visibility = 'visible';
  vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility);
  reloadSpy = vi.fn();
  Object.defineProperty(window, 'location', {
    value: { ...window.location, reload: reloadSpy },
    configurable: true,
  });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe('PwaUpdateBanner', () => {
  it('registers with updateViaCache none', async () => {
    await mount();
    expect(container.register).toHaveBeenCalledWith('/sw.js', { scope: '/', updateViaCache: 'none' });
    expect(screen.queryByText('Update available')).toBeNull();
  });

  it('shows for an already-waiting worker and posts SKIP_WAITING then reloads once', async () => {
    const worker = new FakeWorker();
    container.registration.waiting = worker;
    await mount();
    expect(screen.getByText('Update available')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
    fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
    expect(worker.postMessage).toHaveBeenCalledTimes(1);
    expect(worker.postMessage).toHaveBeenCalledWith({ type: 'SKIP_WAITING' }, [expect.anything()]);
    expect(reloadSpy).not.toHaveBeenCalled();

    act(() => container.emit('controllerchange'));
    act(() => container.emit('controllerchange'));
    expect(reloadSpy).toHaveBeenCalledTimes(1);
  });

  it('does not reload on controllerchange the user did not request', async () => {
    await mount();
    act(() => container.emit('controllerchange'));
    expect(reloadSpy).not.toHaveBeenCalled();
  });

  it('detects a newly installed worker via updatefound', async () => {
    await mount();
    const worker = new FakeWorker();
    worker.state = 'installing';
    container.registration.installing = worker;
    container.registration.waiting = worker;
    act(() => container.registration.emit('updatefound'));
    expect(screen.queryByText('Update available')).toBeNull();
    worker.state = 'installed';
    act(() => worker.emit('statechange'));
    expect(screen.getByText('Update available')).toBeInTheDocument();
  });

  it('does not prompt on first install without a controller', async () => {
    container.controller = null;
    await mount();
    const worker = new FakeWorker();
    container.registration.installing = worker;
    act(() => container.registration.emit('updatefound'));
    act(() => worker.emit('statechange'));
    expect(screen.queryByText('Update available')).toBeNull();
  });

  it('dismisses the banner', async () => {
    container.registration.waiting = new FakeWorker();
    await mount();
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    expect(screen.queryByText('Update available')).toBeNull();
  });

  it('hides when the waiting worker became redundant', async () => {
    const worker = new FakeWorker();
    container.registration.waiting = worker;
    await mount();
    worker.state = 'redundant';
    fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
    expect(worker.postMessage).not.toHaveBeenCalled();
    expect(screen.queryByText('Update available')).toBeNull();
  });
});

describe('offline shell repair failure', () => {
  it('keeps the worker waiting, shows a retryable error, and does not reload', async () => {
    const worker = new FakeWorker();
    let reply: 'fail' | 'ok' = 'fail';
    worker.postMessage.mockImplementation((_m: unknown, transfer: MessagePort[]) => {
      transfer[0].postMessage(reply === 'fail' ? { ok: false, error: 'offline' } : { ok: true });
    });
    container.registration.waiting = worker;
    await mount();

    fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
    await screen.findByText('Connect to the network to finish updating, then tap Reload.');
    expect(screen.getByText('Update available')).toBeInTheDocument();
    expect(reloadSpy).not.toHaveBeenCalled();

    // A stray controllerchange after the failed attempt must not reload either.
    reply = 'ok';
    fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
    await vi.waitFor(() => expect(worker.postMessage).toHaveBeenCalledTimes(2));
    expect(screen.queryByText(/Connect to the network/)).toBeNull();
    act(() => container.emit('controllerchange'));
    expect(reloadSpy).toHaveBeenCalledTimes(1);
  });
});

describe('update activated in another tab', () => {
  it('offers a reload without forcing one, and reloads directly without SKIP_WAITING', async () => {
    const worker = new FakeWorker();
    container.registration.waiting = worker;
    await mount();
    expect(screen.getByText('Update available')).toBeInTheDocument();

    act(() => container.emit('controllerchange'));
    expect(reloadSpy).not.toHaveBeenCalled();
    expect(screen.getByText('Update available')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
    fireEvent.click(screen.getByRole('button', { name: 'Reload' }));
    expect(worker.postMessage).not.toHaveBeenCalled();
    expect(reloadSpy).toHaveBeenCalledTimes(1);
  });

  it('re-shows a dismissed banner when another tab updates', async () => {
    container.registration.waiting = new FakeWorker();
    await mount();
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    expect(screen.queryByText('Update available')).toBeNull();
    act(() => container.emit('controllerchange'));
    expect(screen.getByText('Update available')).toBeInTheDocument();
  });

  it('ignores the first claim of a previously uncontrolled page', async () => {
    container.controller = null;
    await mount();
    act(() => container.emit('controllerchange'));
    expect(screen.queryByText('Update available')).toBeNull();
    expect(reloadSpy).not.toHaveBeenCalled();
  });
});

describe('foreground update checks', () => {
  const triggers: Array<[string, () => void]> = [
    ['visibilitychange', () => document.dispatchEvent(new Event('visibilitychange'))],
    ['online', () => window.dispatchEvent(new Event('online'))],
    ['pageshow', () => window.dispatchEvent(new Event('pageshow'))],
  ];

  it.each(triggers)('checks on %s, throttled to once per interval', async (_name, fire) => {
    await mount();
    fire();
    expect(container.registration.update).not.toHaveBeenCalled();

    vi.setSystemTime(Date.now() + UPDATE_CHECK_INTERVAL_MS + 1);
    fire();
    fire();
    expect(container.registration.update).toHaveBeenCalledTimes(1);

    vi.setSystemTime(Date.now() + UPDATE_CHECK_INTERVAL_MS + 1);
    fire();
    expect(container.registration.update).toHaveBeenCalledTimes(2);
  });

  it('skips when offline or hidden', async () => {
    await mount();
    vi.setSystemTime(Date.now() + UPDATE_CHECK_INTERVAL_MS + 1);
    online = false;
    window.dispatchEvent(new Event('pageshow'));
    online = true;
    visibility = 'hidden';
    document.dispatchEvent(new Event('visibilitychange'));
    expect(container.registration.update).not.toHaveBeenCalled();
  });

  it('removes listeners on unmount', async () => {
    const add = vi.spyOn(window, 'addEventListener');
    const remove = vi.spyOn(window, 'removeEventListener');
    const { unmount } = render(<PwaUpdateBanner />);
    await act(async () => {});
    unmount();
    expect(container.count('controllerchange')).toBe(0);
    expect(container.registration.count('updatefound')).toBe(0);
    for (const type of ['online', 'pageshow']) {
      expect(add.mock.calls.filter((c) => c[0] === type)).toHaveLength(1);
      expect(remove.mock.calls.filter((c) => c[0] === type)).toHaveLength(1);
    }
    vi.setSystemTime(Date.now() + UPDATE_CHECK_INTERVAL_MS + 1);
    window.dispatchEvent(new Event('online'));
    expect(container.registration.update).not.toHaveBeenCalled();
  });
});
