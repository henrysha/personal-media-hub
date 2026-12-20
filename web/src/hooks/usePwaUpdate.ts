import { useCallback, useEffect, useRef, useState } from 'react';

export const UPDATE_CHECK_INTERVAL_MS = 60_000;

export interface PwaUpdate {
  updateReady: boolean;
  reload: () => void;
  dismiss: () => void;
}

/**
 * Registers the service worker, checks for updates whenever the app returns to
 * the foreground (iOS Safari rarely re-checks on its own), and exposes a
 * waiting worker so the user can choose when to reload.
 */
export function usePwaUpdate(): PwaUpdate {
  const [waiting, setWaiting] = useState<ServiceWorker | null>(null);
  const [dismissed, setDismissed] = useState(false);
  const reloadRequested = useRef(false);
  const reloaded = useRef(false);

  useEffect(() => {
    const container = typeof navigator === 'undefined' ? undefined : navigator.serviceWorker;
    if (!container) return;

    let cancelled = false;
    let lastCheck = Date.now();
    let registration: ServiceWorkerRegistration | undefined;
    const cleanups: Array<() => void> = [];

    const watchInstalling = (worker: ServiceWorker | null) => {
      if (!worker) return;
      const onState = () => {
        if (worker.state === 'installed' && container.controller) {
          if (!cancelled) {
            setDismissed(false);
            setWaiting(registration?.waiting ?? worker);
          }
        } else if (worker.state === 'redundant') {
          if (!cancelled) setWaiting((current) => (current === worker ? null : current));
        }
      };
      worker.addEventListener('statechange', onState);
      cleanups.push(() => worker.removeEventListener('statechange', onState));
    };

    const checkForUpdate = () => {
      if (!registration || navigator.onLine === false) return;
      const now = Date.now();
      if (now - lastCheck < UPDATE_CHECK_INTERVAL_MS) return;
      lastCheck = now;
      void registration.update().catch(() => {});
    };
    const onVisibility = () => {
      if (document.visibilityState === 'visible') checkForUpdate();
    };

    const onControllerChange = () => {
      // Only reload for a change the user asked for, and never more than once.
      if (!reloadRequested.current || reloaded.current) return;
      reloaded.current = true;
      window.location.reload();
    };
    container.addEventListener('controllerchange', onControllerChange);
    cleanups.push(() => container.removeEventListener('controllerchange', onControllerChange));

    void container
      .register('/sw.js', { scope: '/', updateViaCache: 'none' })
      .then((reg) => {
        if (cancelled) return;
        registration = reg;
        if (reg.waiting && container.controller) setWaiting(reg.waiting);
        watchInstalling(reg.installing);
        const onUpdateFound = () => watchInstalling(reg.installing);
        reg.addEventListener('updatefound', onUpdateFound);
        cleanups.push(() => reg.removeEventListener('updatefound', onUpdateFound));

        document.addEventListener('visibilitychange', onVisibility);
        window.addEventListener('online', checkForUpdate);
        window.addEventListener('pageshow', checkForUpdate);
        cleanups.push(() => {
          document.removeEventListener('visibilitychange', onVisibility);
          window.removeEventListener('online', checkForUpdate);
          window.removeEventListener('pageshow', checkForUpdate);
        });
      })
      .catch(() => {});

    return () => {
      cancelled = true;
      cleanups.forEach((fn) => fn());
    };
  }, []);

  const reload = useCallback(() => {
    if (!waiting || reloadRequested.current) return;
    if (waiting.state === 'redundant') {
      setWaiting(null);
      return;
    }
    reloadRequested.current = true;
    waiting.postMessage({ type: 'SKIP_WAITING' });
  }, [waiting]);

  const dismiss = useCallback(() => setDismissed(true), []);

  return { updateReady: waiting !== null && !dismissed, reload, dismiss };
}
