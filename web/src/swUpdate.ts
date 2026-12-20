export const PROBE_MESSAGE = 'PWA_PROMPT_CAPABLE_PROBE';
export const PROBE_TIMEOUT_MS = 500;

export interface IncumbentWorker {
  postMessage(message: unknown, transfer: Transferable[]): void;
}

/**
 * Asks the currently active worker whether it supports the Reload banner. A
 * worker built before the banner never answers, which also covers a rollback to
 * such a build.
 */
export function incumbentIsPromptCapable(
  incumbent: IncumbentWorker,
  timeoutMs = PROBE_TIMEOUT_MS,
): Promise<boolean> {
  return new Promise<boolean>((resolve) => {
    const channel = new MessageChannel();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const finish = (value: boolean) => {
      clearTimeout(timer);
      channel.port1.onmessage = null;
      channel.port1.close();
      resolve(value);
    };
    timer = setTimeout(() => finish(false), timeoutMs);
    channel.port1.onmessage = (event: MessageEvent) => {
      if ((event.data as { promptCapable?: boolean } | null)?.promptCapable === true) finish(true);
    };
    try {
      incumbent.postMessage({ type: PROBE_MESSAGE }, [channel.port2]);
    } catch {
      finish(false);
    }
  });
}

/**
 * Activate immediately only when upgrading over a worker that cannot prompt
 * (it would never send SKIP_WAITING). First installs have no incumbent.
 */
export async function shouldSkipWaitingOnInstall(incumbent: IncumbentWorker | null): Promise<boolean> {
  if (!incumbent) return false;
  return !(await incumbentIsPromptCapable(incumbent));
}

export function isPromptProbeMessage(data: unknown): boolean {
  return (data as { type?: string } | null)?.type === PROBE_MESSAGE;
}

/** Fetches any precache entries that are missing, e.g. after sign-out wiped Cache Storage. */
export async function restoreMissingPrecache(cache: Cache, keys: string[]): Promise<void> {
  const entries = await Promise.all(
    keys.map(async (key) => ((await cache.match(key)) ? null : new Request(key, { cache: 'reload' }))),
  );
  const missing = entries.filter((entry): entry is Request => entry !== null);
  if (missing.length > 0) await cache.addAll(missing);
}

export function isSkipWaitingMessage(data: unknown): boolean {
  return data === 'SKIP_WAITING' || (data as { type?: string } | null)?.type === 'SKIP_WAITING';
}

export interface ReplyPort {
  postMessage(message: unknown): void;
}

/**
 * Repairs the shell and activates the waiting worker. When the shell cannot be
 * repaired (e.g. offline after sign-out wiped Cache Storage) the worker stays
 * waiting, so the page is never reloaded into an empty precache.
 */
export async function activateAfterRepair(
  repair: () => Promise<void>,
  skipWaiting: () => Promise<void>,
  port?: ReplyPort,
): Promise<boolean> {
  try {
    await repair();
  } catch {
    port?.postMessage({ ok: false, error: 'offline' });
    return false;
  }
  port?.postMessage({ ok: true });
  await skipWaiting();
  return true;
}
