import { expect, test } from '@playwright/test';
import { execFileSync, spawn, type ChildProcess } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { mkdirSync } from 'node:fs';
import { createServer, type AddressInfo } from 'node:net';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const binary = fileURLToPath(new URL('../../bin/mediahub', import.meta.url));
const password = 'mediahub-e2e-household';
const watchedMovie = 'Offline Cinema';
const watchlistMovie = 'Weekend Feature';
const profileId = 'e2e-viewer';

async function getPort() {
  const listener = createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const { port } = listener.address() as AddressInfo;
  listener.close();
  await once(listener, 'close');
  return port;
}

async function stop(child: ChildProcess | undefined) {
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  const exited = once(child, 'exit');
  child.kill('SIGTERM');
  await exited;
}

test('reads and writes locally, then reloads cached views after mediahub stops', async ({ page }, testInfo) => {
  const dataDir = testInfo.outputPath('mediahub');
  mkdirSync(dataDir, { recursive: true });
  const database = join(dataDir, 'media.sqlite');
  const port = await getPort();
  const origin = `http://127.0.0.1:${port}`;
  const hash = execFileSync(binary, ['hash-password'], {
    input: `${password}\n`,
    encoding: 'utf8',
  }).trim();
  const env = {
    PATH: process.env.PATH,
    APP_HOST: '127.0.0.1',
    APP_PORT: String(port),
    AUTH_SECRET: randomBytes(32).toString('hex'),
    HOUSEHOLD_PASSWORD_HASH: hash,
    DATA_DIR: dataDir,
    DATABASE_PATH: database,
    BROWSER_RUNTIME: 'disabled',
    SYNC_ENABLED: 'false',
  };
  let server: ChildProcess | undefined;

  async function start() {
    server = spawn(binary, ['serve'], { cwd: dataDir, env, stdio: 'ignore' });
    await expect.poll(async () => {
      try {
        return (await fetch(`${origin}/api/health`)).status;
      } catch {
        return 0;
      }
    }, { message: 'The built mediahub binary should serve /api/health' }).toBe(200);
  }

  try {
    await start();
    // Seed catalog metadata as if it had already been fetched and seed a viewer.
    // All tracking and subscription changes below use the running application.
    execFileSync('sqlite3', [database, `
      PRAGMA busy_timeout=5000;
      INSERT INTO profiles (id, name, kind, created_at, updated_at)
        VALUES ('${profileId}', 'E2E Viewer', 'individual', datetime('now'), datetime('now'));
      INSERT INTO media_titles (id, type, title, runtime_minutes, fetched_at) VALUES
        ('watched-film', 'movie', '${watchedMovie}', 100, datetime('now')),
        ('watchlist-film', 'movie', '${watchlistMovie}', 110, datetime('now'));
      INSERT INTO media_title_aliases (title_id, alias, normalized_alias)
        VALUES ('watchlist-film', '${watchlistMovie}', '${watchlistMovie.toLowerCase()}');
    `]);

    await page.goto(origin);
    await page.getByLabel('Household password').fill(password);
    await page.getByRole('button', { name: 'Sign in', exact: true }).click();
    await page.getByRole('button', { name: /E2E Viewer/ }).click();
    await expect(page.getByRole('navigation', { name: 'Primary' })).toBeVisible();

    const sessionResponse = await page.request.get(`${origin}/api/auth/session`);
    expect(sessionResponse.ok()).toBeTruthy();
    const { csrf_token } = await sessionResponse.json();
    const headers = { Origin: origin, 'X-CSRF-Token': csrf_token };
    const subscription = await page.request.post(`${origin}/api/subscriptions`, {
      headers,
      data: {
        name: 'Local streaming plan',
        billing_interval: 'monthly',
        started_on: '2025-01-01',
        price_periods: [{ currency: 'USD', amount_minor: 1599, effective_from: '2025-01-01' }],
        entitlements: [{ provider_id: 'netflix' }],
      },
    });
    expect(subscription.ok(), await subscription.text()).toBeTruthy();

    await page.getByRole('link', { name: 'Discover' }).click();
    await page.locator('#catalog-search-input').fill(watchlistMovie);
    await page.getByRole('button', { name: 'Search', exact: true }).click();
    await page.getByRole('link').filter({ has: page.getByRole('heading', { name: watchlistMovie }) }).click({ timeout: 5000 });
    await page.getByRole('button', { name: 'Add to watchlist' }).click();
    await expect(page.getByRole('button', { name: 'In watchlist' })).toHaveAttribute('aria-pressed', 'true');
    await page.getByRole('combobox', { name: 'Status' }).selectOption('watching');
    await expect(page.getByTestId('status-badge')).toHaveText('Watching');

    await page.goto(`${origin}/titles/watched-film`);
    await page.getByRole('button', { name: 'Mark watched', exact: true }).click();
    await expect(page.getByRole('button', { name: 'Mark watched again' })).toBeVisible();

    await page.getByRole('link', { name: 'Library' }).click();
    await expect(page.getByRole('link', { name: watchlistMovie })).toBeVisible();
    await page.getByRole('tab', { name: /^Completed/ }).click();
    await expect(page.getByRole('link', { name: watchedMovie })).toBeVisible();
    await page.getByRole('tab', { name: /^Watching/ }).click();
    await page.getByRole('checkbox', { name: 'Watchlist only' }).check();
    await expect(page.getByRole('link', { name: watchlistMovie })).toBeVisible();

    await page.getByRole('link', { name: 'Subscriptions', exact: true }).click();
    await expect(page.getByText('Local streaming plan', { exact: true })).toBeVisible();
    await expect(page.getByTestId('add-subscription-button')).toBeEnabled();
    await page.getByRole('link', { name: 'Home' }).click();
    await expect(page.getByRole('heading', { name: 'Recommended tonight' })).toBeVisible();
    await page.getByRole('link', { name: 'Subscriptions', exact: true }).click();

    expect(await page.locator('link[rel="manifest"]').getAttribute('href')).toBe('/manifest.webmanifest');
    const manifest = await (await page.request.get(`${origin}/manifest.webmanifest`)).json();
    expect(manifest).toMatchObject({ display: 'standalone', scope: '/', start_url: '/' });
    await expect.poll(() => page.evaluate(() => Boolean(navigator.serviceWorker.controller))).toBe(true);
    await expect.poll(() => page.evaluate(async () => {
      const urls = (await Promise.all((await caches.keys()).map(async (name) =>
        (await (await caches.open(name)).keys()).map((request) => new URL(request.url).pathname),
      ))).flat();
      return ['/index.html', '/icons/apple-touch-icon-180x180.png', '/icons/pwa-192x192.png', '/icons/pwa-512x512.png']
        .every((url) => urls.includes(url))
        && urls.some((url) => url.startsWith('/assets/') && url.endsWith('.js'))
        && urls.every((url) => !url.startsWith('/api'));
    })).toBe(true);

    const apiPage = await page.context().newPage();
    try {
      const apiNavigation = await apiPage.goto(`${origin}/api?health=1`);
      expect(apiNavigation?.status()).toBe(404);
      expect(await apiNavigation?.json()).toMatchObject({ detail: 'API endpoint not found' });
    } finally {
      await apiPage.close();
    }

    // Shut down the actual upstream and reload without toggling browser offline mode.
    await stop(server);
    const navigation = await page.reload();
    expect(navigation?.ok()).toBeTruthy();
    if (testInfo.project.name === 'chromium') expect(navigation?.fromServiceWorker()).toBe(true);
    await expect(page.getByText('Offline / Read-only mode.')).toBeVisible();
    await expect(page.getByText('Local streaming plan', { exact: true })).toBeVisible();
    await expect(page.getByTestId('add-subscription-button')).toBeDisabled();
    await expect(page.getByRole('button', { name: 'Edit / price change' })).toBeDisabled();

    await page.getByRole('link', { name: 'Home' }).click();
    await expect(page.getByRole('heading', { name: 'Recommended tonight' })).toBeVisible();

    await page.getByRole('link', { name: 'Library' }).click();
    await expect(page.getByRole('link', { name: watchlistMovie })).toBeVisible();
    await page.getByRole('checkbox', { name: 'Watchlist only' }).check();
    await expect(page.getByRole('link', { name: watchlistMovie })).toBeVisible();
    await page.getByRole('link', { name: watchlistMovie }).click();
    await expect(page.getByRole('button', { name: 'In watchlist' })).toBeDisabled();
    await expect(page.getByRole('button', { name: 'Mark watched', exact: true })).toBeDisabled();

    await page.getByRole('link', { name: 'Settings' }).click();
    await expect(page.getByRole('button', { name: 'Upload & Import' })).toBeDisabled();
    await expect(page.getByRole('button', { name: 'Restore household data' })).toBeDisabled();

    await start();
    await expect(page.getByText('Offline / Read-only mode.')).toBeHidden({ timeout: 12_000 });
    await page.getByRole('link', { name: 'Library' }).click();
    await page.getByRole('link', { name: watchlistMovie }).click();
    await expect(page.getByRole('button', { name: 'In watchlist' })).toBeEnabled();

    const removed = await page.request.delete(`${origin}/api/profiles/${profileId}/library/watchlist-film`, { headers });
    expect(removed.status()).toBe(204);
    await page.goto(`${origin}/library`);
    await expect(page.getByTestId('library-empty')).toBeVisible();

    const otherTab = await page.context().newPage();
    try {
      await otherTab.goto(`${origin}/subscriptions`);
      await expect(otherTab.getByText('Local streaming plan', { exact: true })).toBeVisible();
      await page.evaluate(async () => {
        await caches.open('additional-cache');
      });
      execFileSync('sqlite3', [database, 'DELETE FROM sessions;']);
      await page.reload();
      await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible();
      await expect(otherTab.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible();
      await expect.poll(() => page.evaluate(() => caches.keys())).toEqual([]);
    } finally {
      await otherTab.close();
    }
  } finally {
    await stop(server);
  }
});
