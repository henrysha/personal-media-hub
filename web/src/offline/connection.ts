import { useSyncExternalStore } from 'react';

export const OFFLINE_MESSAGE = 'Changes are disabled while Media Hub is offline.';

let hostUnavailable: boolean | undefined;
const listeners = new Set<() => void>();

export function isOffline() {
  // A successful session probe can reach the LAN host even on devices that
  // report no internet connectivity.
  return hostUnavailable ?? navigator.onLine === false;
}

function notify() {
  listeners.forEach((listener) => listener());
}

export function setHostUnavailable(unavailable: boolean) {
  if (hostUnavailable === unavailable) return;
  hostUnavailable = unavailable;
  notify();
}

export function subscribeConnection(listener: () => void) {
  listeners.add(listener);
  window.addEventListener('online', listener);
  window.addEventListener('offline', listener);
  return () => {
    listeners.delete(listener);
    window.removeEventListener('online', listener);
    window.removeEventListener('offline', listener);
  };
}

export function useOffline() {
  return useSyncExternalStore(subscribeConnection, isOffline);
}
