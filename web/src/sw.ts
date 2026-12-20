/// <reference lib="webworker" />
import { clientsClaim } from 'workbox-core';
import { cleanupOutdatedCaches, PrecacheController, PrecacheRoute } from 'workbox-precaching';
import { NavigationRoute, registerRoute } from 'workbox-routing';
import { API_NAVIGATE_FALLBACK_DENYLIST } from './pwaConfig';
import {
  activateAfterRepair,
  markPromptCapable,
  shouldSkipWaitingOnInstall,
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

// Builds that predate the update banner never send SKIP_WAITING. When the
// incumbent worker did not record the prompt-capable marker, activate right away
// so those installed apps upgrade; otherwise wait for the user's Reload.
self.addEventListener('install', (event) => {
  event.waitUntil(
    shouldSkipWaitingOnInstall(Boolean(self.registration.active)).then((skip) => {
      if (skip) return self.skipWaiting();
    }),
  );
});

self.addEventListener('activate', (event) => {
  event.waitUntil(markPromptCapable().catch(() => {}));
});

self.addEventListener('message', (event) => {
  if (event.data === 'PRECACHE_SHELL') {
    event.waitUntil(precacheShell().catch(() => {}));
  }
  if (isSkipWaitingMessage(event.data)) {
    event.waitUntil(
      activateAfterRepair(precacheShell, () => self.skipWaiting(), event.ports[0]).then(() => {}),
    );
  }
});
