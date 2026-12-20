/// <reference lib="webworker" />
import { clientsClaim } from 'workbox-core';
import { cleanupOutdatedCaches, PrecacheController, PrecacheRoute } from 'workbox-precaching';
import { NavigationRoute, registerRoute } from 'workbox-routing';
import { API_NAVIGATE_FALLBACK_DENYLIST } from './pwaConfig';
import {
  activateAfterRepair,
  anyClientSupportsPrompt,
  isSkipWaitingMessage,
  restoreMissingPrecache,
} from './swUpdate';

declare const self: ServiceWorkerGlobalScope;

clientsClaim();
cleanupOutdatedCaches();

const precache = new PrecacheController();
precache.precache(self.__WB_MANIFEST);
registerRoute(new PrecacheRoute(precache));
registerRoute(new NavigationRoute(precache.createHandlerBoundToURL('/index.html'), {
  denylist: [API_NAVIGATE_FALLBACK_DENYLIST],
}));

// A confirmed sign-out deletes the precache. A later sign-in, or activating an
// already-waiting worker, restores the static shell without a new install.
async function precacheShell() {
  const cache = await caches.open(precache.strategy.cacheName);
  await restoreMissingPrecache(cache, [...precache.getURLsToCacheKeys().values()]);
}

// Builds that predate the update banner never send SKIP_WAITING, so only wait
// for an explicit request when an open window can actually prompt the user.
self.addEventListener('install', (event) => {
  event.waitUntil(
    anyClientSupportsPrompt(self.clients).then((supported) => {
      if (!supported) return self.skipWaiting();
    }),
  );
});

self.addEventListener('message', (event) => {
  if (event.data === 'PRECACHE_SHELL') {
    event.waitUntil(precacheShell().catch(() => {}));
  }
  if (isSkipWaitingMessage(event.data)) {
    event.waitUntil(activateAfterRepair(precacheShell, () => self.skipWaiting()));
  }
});
