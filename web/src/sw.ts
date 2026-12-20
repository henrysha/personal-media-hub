/// <reference lib="webworker" />
import { clientsClaim } from 'workbox-core';
import { cleanupOutdatedCaches, PrecacheController, PrecacheRoute } from 'workbox-precaching';
import { NavigationRoute, registerRoute } from 'workbox-routing';
import { API_NAVIGATE_FALLBACK_DENYLIST } from './pwaConfig';

declare const self: ServiceWorkerGlobalScope;

clientsClaim();
cleanupOutdatedCaches();

const precache = new PrecacheController();
precache.precache(self.__WB_MANIFEST);
registerRoute(new PrecacheRoute(precache));
registerRoute(new NavigationRoute(precache.createHandlerBoundToURL('/index.html'), {
  denylist: [API_NAVIGATE_FALLBACK_DENYLIST],
}));

// A confirmed sign-out deletes the precache. A subsequent sign-in can restore
// the static shell through the active worker without waiting for a new build.
async function precacheShell() {
  const cache = await caches.open(precache.strategy.cacheName);
  const keys = [...precache.getURLsToCacheKeys().values()];
  const entries = await Promise.all(keys.map(async (key) => {
    return (await cache.match(key)) ? null : new Request(key, { cache: 'reload' });
  }));
  await cache.addAll(entries.filter((entry) => entry !== null));
}

self.addEventListener('message', (event) => {
  if (event.data === 'PRECACHE_SHELL') {
    event.waitUntil(precacheShell().catch(() => {}));
  }
  const data: unknown = event.data;
  if (data === 'SKIP_WAITING' || (data as { type?: string } | null)?.type === 'SKIP_WAITING') {
    event.waitUntil(self.skipWaiting());
  }
});
