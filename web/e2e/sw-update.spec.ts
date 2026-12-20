import { expect, test, type Page } from '@playwright/test';
import { readFileSync, existsSync, statSync } from 'node:fs';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { extname, join, normalize } from 'node:path';
import { fileURLToPath } from 'node:url';

const dist = fileURLToPath(new URL('../dist', import.meta.url));
const types: Record<string, string> = {
  '.html': 'text/html',
  '.js': 'text/javascript',
  '.css': 'text/css',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.webmanifest': 'application/manifest+json',
};

// A worker from before the update banner: activates unconditionally and ignores
// every message except a test-only identity query.
const preBannerWorker = `
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (event) => event.waitUntil(self.clients.claim()));
self.addEventListener('message', (event) => {
  if (event.data === 'WHO') event.ports[0]?.postMessage('pre-banner');
});
`;

let server: Server;
let origin: string;
let swBody = preBannerWorker;

test.beforeAll(async () => {
  server = createServer((req, res) => {
    const path = new URL(req.url ?? '/', 'http://x').pathname;
    if (path === '/sw.js') {
      res.writeHead(200, { 'Content-Type': 'text/javascript', 'Cache-Control': 'no-store' });
      res.end(swBody);
      return;
    }
    if (path === '/probe.html') {
      res.writeHead(200, { 'Content-Type': 'text/html' });
      res.end('<!doctype html><title>probe</title>');
      return;
    }
    let file = join(dist, normalize(path).replace(/^(\.\.[/\\])+/, ''));
    if (!existsSync(file) || statSync(file).isDirectory()) file = join(dist, 'index.html');
    res.writeHead(200, { 'Content-Type': types[extname(file)] ?? 'application/octet-stream', 'Cache-Control': 'no-cache' });
    res.end(readFileSync(file));
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
});

test.afterAll(() => new Promise<void>((resolve) => server.close(() => resolve())));

// The real built worker, made byte-distinct per "deploy" with a trailing comment.
function promptCapable(version: string) {
  return `${readFileSync(join(dist, 'sw.js'), 'utf8')}\n// deploy ${version}\n`;
}

async function state(page: Page) {
  return page.evaluate(async () => {
    const reg = (await navigator.serviceWorker.getRegistration())!;
    async function isPreBanner(worker: ServiceWorker | null) {
      if (!worker) return false;
      const channel = new MessageChannel();
      const answer = new Promise<boolean>((resolve) => {
        channel.port1.onmessage = (event) => resolve(event.data === 'pre-banner');
        setTimeout(() => resolve(false), 400);
      });
      worker.postMessage('WHO', [channel.port2]);
      return answer;
    }
    return {
      waiting: reg.waiting !== null,
      installing: reg.installing !== null,
      activePreBanner: await isPreBanner(reg.active),
      hasActive: reg.active !== null,
    };
  });
}

// Triggers an update check and waits for the new worker to finish installing.
async function deploy(page: Page, body: string) {
  swBody = body;
  await page.evaluate(async () => {
    const reg = (await navigator.serviceWorker.getRegistration())!;
    await reg.update();
    const worker = reg.installing ?? reg.waiting;
    if (worker && worker.state !== 'installed' && worker.state !== 'activated') {
      await new Promise<void>((resolve) => {
        worker.addEventListener('statechange', () => {
          if (worker.state === 'installed' || worker.state === 'activated') resolve();
        });
      });
    }
  });
  // Allow the install-time probe (and any resulting skipWaiting) to settle.
  await page.waitForTimeout(1500);
}

test('upgrade, rollback to a pre-banner worker, then upgrade again', async ({ page }) => {
  swBody = preBannerWorker;
  await page.goto(`${origin}/probe.html`);
  await page.evaluate(() =>
    navigator.serviceWorker.register('/sw.js', { scope: '/', updateViaCache: 'none' }).then(
      () => navigator.serviceWorker.ready,
    ),
  );
  await expect.poll(async () => (await state(page)).activePreBanner).toBe(true);

  // First deploy: the incumbent is pre-banner, so the new worker activates itself.
  await deploy(page, promptCapable('1'));
  let s = await state(page);
  expect(s).toMatchObject({ waiting: false, activePreBanner: false, hasActive: true });

  // Prompt-capable -> prompt-capable: stays waiting until the user reloads.
  await deploy(page, promptCapable('2'));
  s = await state(page);
  expect(s.waiting).toBe(true);

  // User taps Reload: SKIP_WAITING activates the waiting worker.
  await page.evaluate(async () => {
    const reg = (await navigator.serviceWorker.getRegistration())!;
    const channel = new MessageChannel();
    const reply = new Promise((resolve) => (channel.port1.onmessage = (e) => resolve(e.data)));
    reg.waiting!.postMessage({ type: 'SKIP_WAITING' }, [channel.port2]);
    const result = (await reply) as { ok: boolean };
    if (!result.ok) throw new Error('skip waiting refused');
  });
  await expect.poll(async () => (await state(page)).waiting).toBe(false);

  // Server rolls back to a pre-banner build, which activates unconditionally.
  await deploy(page, preBannerWorker);
  await expect.poll(async () => (await state(page)).activePreBanner).toBe(true);

  // Prompt-capable build is deployed again: it must not get stuck waiting.
  await deploy(page, promptCapable('3'));
  s = await state(page);
  expect(s).toMatchObject({ waiting: false, activePreBanner: false, hasActive: true });
});
