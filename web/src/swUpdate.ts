export const PROBE_MESSAGE = 'PWA_UPDATE_PROMPT_PROBE';
export const PROBE_TIMEOUT_MS = 250;

interface ProbeClient {
  postMessage(message: unknown, transfer: Transferable[]): void;
}

export interface ProbeClients {
  matchAll(options: { type: 'window'; includeUncontrolled: boolean }): Promise<readonly ProbeClient[]>;
}

/**
 * Asks every controlled window whether it can show an update prompt. Resolves
 * true as soon as one answers `{ supported: true }`; resolves false when none
 * answer within the timeout (old builds ignore the probe).
 */
export async function anyClientSupportsPrompt(
  clients: ProbeClients,
  timeoutMs = PROBE_TIMEOUT_MS,
): Promise<boolean> {
  let windows: readonly ProbeClient[];
  try {
    windows = await clients.matchAll({ type: 'window', includeUncontrolled: false });
  } catch {
    return false;
  }
  if (windows.length === 0) return false;

  return new Promise<boolean>((resolve) => {
    const channels: MessageChannel[] = [];
    let settled = false;
    const finish = (value: boolean) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      channels.forEach((channel) => {
        channel.port1.onmessage = null;
        channel.port1.close();
      });
      resolve(value);
    };
    const timer = setTimeout(() => finish(false), timeoutMs);
    for (const client of windows) {
      const channel = new MessageChannel();
      channels.push(channel);
      channel.port1.onmessage = (event: MessageEvent) => {
        if ((event.data as { supported?: boolean } | null)?.supported === true) finish(true);
      };
      try {
        client.postMessage({ type: PROBE_MESSAGE }, [channel.port2]);
      } catch {
        // An unreachable client counts as unsupported.
      }
    }
  });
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

/** Repairs the shell (best effort, offline-safe) and then activates the waiting worker. */
export async function activateAfterRepair(repair: () => Promise<void>, skipWaiting: () => Promise<void>) {
  try {
    await repair();
  } catch {
    // Offline or fetch failure must never block the user-requested update.
  }
  await skipWaiting();
}
