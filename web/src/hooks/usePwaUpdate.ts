import { useCallback, useEffect, useRef, useState } from 'react';

export const UPDATE_CHECK_INTERVAL_MS = 60_000;
export const SKIP_WAITING_REPLY_TIMEOUT_MS = 15_000;
export const UPDATE_RETRY_MESSAGE = 'Connect to the network to finish updating, then tap Reload.';

export interface PwaUpdate {
  updateReady: boolean;
  reload: () => void;
  error: string | null;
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
  const [error, setError] = useState<string | null>(null);
  const replyTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const reloadRequested = useRef(false);
  const reloaded = useRef(false);
  const [updatedElsewhere, setUpdatedElsewhere] = useState(false);
  const updatedElsewhereRef = useRef(false);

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

    // The first claim of a previously uncontrolled page is not an update.
    let hadController = Boolean(container.controller);
    const onControllerChange = () => {
      if (reloadRequested.current) {
        // Only reload for a change the user asked for, and never more than once.
        if (reloaded.current) return;
        reloaded.current = true;
        window.location.reload();
        return;
      }
      if (!hadController) {
        hadController = true;
        return;
      }
      // Another tab activated the new worker. Never reload on our own (the
      // user may be mid-edit); offer a reload instead.
      updatedElsewhereRef.current = true;
      setWaiting(null);
      setUpdatedElsewhere(true);
      setDismissed(false);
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
      clearTimeout(replyTimer.current);
      cleanups.forEach((fn) => fn());
    };
  }, []);

  const reload = useCallback(() => {
    if (updatedElsewhereRef.current) {
      if (reloaded.current) return;
      reloaded.current = true;
      window.location.reload();
      return;
    }
    if (!waiting || reloadRequested.current) return;
    if (waiting.state === 'redundant') {
      setWaiting(null);
      return;
    }
    reloadRequested.current = true;
    setError(null);
    const channel = new MessageChannel();
    const fail = () => {
      clearTimeout(replyTimer.current);
      channel.port1.onmessage = null;
      channel.port1.close();
      // Keep the waiting worker and banner so the user can retry.
      reloadRequested.current = false;
      setError(UPDATE_RETRY_MESSAGE);
    };
    channel.port1.onmessage = (event: MessageEvent) => {
      const reply = event.data as { ok?: boolean } | null;
      if (reply?.ok === false) fail();
      else if (reply?.ok === true) {
        clearTimeout(replyTimer.current);
        channel.port1.close();
      }
    };
    replyTimer.current = setTimeout(fail, SKIP_WAITING_REPLY_TIMEOUT_MS);
    waiting.postMessage({ type: 'SKIP_WAITING' }, [channel.port2]);
  }, [waiting]);

  const dismiss = useCallback(() => setDismissed(true), []);

  return { error, updateReady: (waiting !== null || updatedElsewhere) && !dismissed, reload, dismiss };
}
