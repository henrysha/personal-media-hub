// Workbox matches pathname + search query string against navigateFallbackDenylist,
// so bare /api, /api?..., and /api/... must all be excluded from SPA index.html fallback.
export const API_NAVIGATE_FALLBACK_DENYLIST = /^\/api(?:\/|\?|$)/;
