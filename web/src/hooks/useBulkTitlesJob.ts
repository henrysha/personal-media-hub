import { useCallback, useEffect, useRef, useState } from 'react';
import {
  ApiError,
  batchVoidHistory,
  getBatchTitlesJob,
  getBatchTitlesStatus,
  startBatchTitles,
  type BatchTitleTarget,
  type BatchTitlesJob,
} from '../api/client';
import { useInvalidateTracking } from './useLibrary';
import { errorMessage } from '../components/libraryUi';

const DEFAULT_POLL_INTERVAL_MS = 600;
const DEFAULT_MAX_POLL_BACKOFF_MS = 5000;
const DEFAULT_MAX_TRANSIENT_POLL_FAILURES = 6;

let pollIntervalMs = DEFAULT_POLL_INTERVAL_MS;
let maxPollBackoffMs = DEFAULT_MAX_POLL_BACKOFF_MS;
let maxTransientPollFailures = DEFAULT_MAX_TRANSIENT_POLL_FAILURES;

// Track job IDs explicitly dismissed by the user in this SPA session so remounts
// surface un-dismissed completed jobs (for summary + Undo) while respecting Dismiss.
const dismissedBulkJobIds = new Set<string>();

export function clearDismissedBulkJobsForTest(): void {
  dismissedBulkJobIds.clear();
}

export function setBulkPollConfigForTest(opts?: {
  pollIntervalMs?: number;
  maxPollBackoffMs?: number;
  maxTransientPollFailures?: number;
}): void {
  pollIntervalMs = opts?.pollIntervalMs ?? DEFAULT_POLL_INTERVAL_MS;
  maxPollBackoffMs = opts?.maxPollBackoffMs ?? DEFAULT_MAX_POLL_BACKOFF_MS;
  maxTransientPollFailures =
    opts?.maxTransientPollFailures ?? DEFAULT_MAX_TRANSIENT_POLL_FAILURES;
}

export interface BulkTitlesJobController {
  job: BatchTitlesJob | null;
  isRunning: boolean;
  isStarting: boolean;
  isUndoing: boolean;
  pollStopped: boolean;
  undoneCount: number | null;
  error: string | null;
  start: (targets: BatchTitleTarget[], watchedDate?: string) => Promise<boolean>;
  refreshStatus: () => void;
  undo: () => Promise<void>;
  dismiss: () => void;
}

function isNonRecoverablePollError(err: unknown): boolean {
  return (
    err instanceof ApiError &&
    (err.status === 401 || err.status === 403 || err.status === 404)
  );
}

export function useBulkTitlesJob(profileId: string | null): BulkTitlesJobController {
  const invalidate = useInvalidateTracking();
  const [job, setJob] = useState<BatchTitlesJob | null>(null);
  const [isStarting, setIsStarting] = useState(false);
  const [isUndoing, setIsUndoing] = useState(false);
  const [pollStopped, setPollStopped] = useState(false);
  const [undoneCount, setUndoneCount] = useState<number | null>(null);
  const [error, setError] = useState<string | null>(null);

  // Monotonic generation ref ensures an older/in-flight status, poll, start, or undo
  // response can never overwrite a newly started job or a profile switch.
  const generationRef = useRef(0);
  const pollTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const pollAbortRef = useRef<AbortController | null>(null);
  const completedNotifiedRef = useRef<string | null>(null);

  const cancelPolling = useCallback(() => {
    if (pollTimerRef.current !== undefined) {
      clearTimeout(pollTimerRef.current);
      pollTimerRef.current = undefined;
    }
    if (pollAbortRef.current) {
      pollAbortRef.current.abort();
      pollAbortRef.current = null;
    }
  }, []);

  const syncFromProfileStatus = useCallback(
    async (
      pid: string,
      gen: number,
      controller: AbortController,
      invalidateOnIdle: boolean,
      onRunning: (runningJobId: string) => void,
    ) => {
      const status = await getBatchTitlesStatus(pid, controller.signal);
      if (generationRef.current !== gen || controller.signal.aborted) {
        return;
      }
      setError(null);
      setPollStopped(false);
      if (status.status === 'running' && status.job_id) {
        setJob(status);
        onRunning(status.job_id);
      } else if (status.status === 'completed' && status.job_id) {
        setJob(status);
        if (completedNotifiedRef.current !== status.job_id) {
          completedNotifiedRef.current = status.job_id;
          void invalidate();
        }
      } else {
        setJob(null);
        if (invalidateOnIdle) {
          void invalidate();
        }
      }
    },
    [invalidate],
  );

  const pollJob = useCallback(
    (pid: string, jobId: string, gen: number, consecutiveFailures = 0) => {
      cancelPolling();
      const controller = new AbortController();
      pollAbortRef.current = controller;

      void (async () => {
        try {
          const next = await getBatchTitlesJob(pid, jobId, controller.signal);
          if (generationRef.current !== gen || controller.signal.aborted) {
            return;
          }
          setError(null);
          setPollStopped(false);
          setJob(next);
          if (next.status === 'running') {
            pollTimerRef.current = setTimeout(() => {
              pollJob(pid, jobId, gen, 0);
            }, pollIntervalMs);
          } else if (next.status === 'completed' && completedNotifiedRef.current !== next.job_id) {
            completedNotifiedRef.current = next.job_id;
            void invalidate();
          }
        } catch (err) {
          if (generationRef.current !== gen || controller.signal.aborted) {
            return;
          }
          // If the specific job ID disappeared (e.g. server restart or eviction),
          // fall back to the profile's latest status so the UI never stays stuck.
          if (err instanceof ApiError && err.status === 404) {
            try {
              await syncFromProfileStatus(pid, gen, controller, true, (runningId) => {
                pollTimerRef.current = setTimeout(() => {
                  pollJob(pid, runningId, gen, 0);
                }, pollIntervalMs);
              });
            } catch (fallbackErr) {
              if (generationRef.current === gen && !controller.signal.aborted) {
                setPollStopped(true);
                setError(
                  errorMessage(fallbackErr, 'Failed to check bulk mark-as-watched progress.'),
                );
              }
            }
            return;
          }
          const nextFailures = consecutiveFailures + 1;
          if (isNonRecoverablePollError(err) || nextFailures >= maxTransientPollFailures) {
            setPollStopped(true);
            setError(errorMessage(err, 'Failed to check bulk mark-as-watched progress.'));
            return;
          }
          setError(
            `${errorMessage(err, 'Temporary connection error while polling.')} Retrying...`,
          );
          const delay = Math.min(
            pollIntervalMs * Math.pow(2, nextFailures - 1),
            maxPollBackoffMs,
          );
          pollTimerRef.current = setTimeout(() => {
            pollJob(pid, jobId, gen, nextFailures);
          }, delay);
        }
      })();
    },
    [cancelPolling, invalidate, syncFromProfileStatus],
  );

  // On profile mount/switch, reset in-flight UI state and resume either a running
  // job or an un-dismissed completed job (so its summary and Undo remain reachable).
  useEffect(() => {
    generationRef.current += 1;
    const gen = generationRef.current;
    cancelPolling();
    setJob(null);
    setIsStarting(false);
    setIsUndoing(false);
    setPollStopped(false);
    setError(null);
    setUndoneCount(null);
    completedNotifiedRef.current = null;

    if (!profileId) {
      return;
    }

    const controller = new AbortController();
    pollAbortRef.current = controller;

    void (async () => {
      try {
        const status = await getBatchTitlesStatus(profileId, controller.signal);
        if (generationRef.current !== gen || controller.signal.aborted) {
          return;
        }
        if (status.status === 'running' && status.job_id) {
          setJob(status);
          pollTimerRef.current = setTimeout(() => {
            pollJob(profileId, status.job_id, gen, 0);
          }, pollIntervalMs);
        } else if (
          status.status === 'completed' &&
          status.job_id &&
          !dismissedBulkJobIds.has(status.job_id)
        ) {
          completedNotifiedRef.current = status.job_id;
          setJob(status);
        }
      } catch {
        // Ignore initial status check errors (e.g. offline); user can still browse.
      }
    })();

    return () => {
      generationRef.current += 1;
      cancelPolling();
    };
  }, [profileId, cancelPolling, pollJob]);

  const start = useCallback(
    async (targets: BatchTitleTarget[], watchedDate?: string): Promise<boolean> => {
      if (!profileId || targets.length === 0) {
        return false;
      }
      generationRef.current += 1;
      const gen = generationRef.current;
      cancelPolling();
      setIsStarting(true);
      setIsUndoing(false);
      setPollStopped(false);
      setError(null);
      setUndoneCount(null);
      completedNotifiedRef.current = null;

      try {
        const trimmedDate = watchedDate?.trim();
        const started = await startBatchTitles(profileId, {
          targets,
          ...(trimmedDate ? { watched_date: trimmedDate } : {}),
        });
        if (generationRef.current !== gen) {
          return false;
        }
        if (started.job_id) {
          dismissedBulkJobIds.delete(started.job_id);
        }
        setJob(started);
        if (started.status === 'running' && started.job_id) {
          pollTimerRef.current = setTimeout(() => {
            pollJob(profileId, started.job_id, gen, 0);
          }, pollIntervalMs);
        } else if (started.status === 'completed') {
          completedNotifiedRef.current = started.job_id;
          void invalidate();
        }
        return true;
      } catch (err) {
        if (generationRef.current === gen) {
          setError(errorMessage(err, 'Failed to start bulk mark-as-watched job.'));
        }
        return false;
      } finally {
        if (generationRef.current === gen) {
          setIsStarting(false);
        }
      }
    },
    [profileId, cancelPolling, pollJob, invalidate],
  );

  const refreshStatus = useCallback(() => {
    if (!profileId) {
      return;
    }
    generationRef.current += 1;
    const gen = generationRef.current;
    cancelPolling();
    setPollStopped(false);
    setError(null);

    if (job?.job_id) {
      pollJob(profileId, job.job_id, gen, 0);
      return;
    }

    const controller = new AbortController();
    pollAbortRef.current = controller;
    void (async () => {
      try {
        await syncFromProfileStatus(profileId, gen, controller, true, (runningId) => {
          pollTimerRef.current = setTimeout(() => {
            pollJob(profileId, runningId, gen, 0);
          }, pollIntervalMs);
        });
      } catch (err) {
        if (generationRef.current !== gen || controller.signal.aborted) {
          return;
        }
        setPollStopped(true);
        setError(errorMessage(err, 'Failed to check bulk mark-as-watched progress.'));
      }
    })();
  }, [profileId, job?.job_id, cancelPolling, pollJob, syncFromProfileStatus]);

  const undo = useCallback(async () => {
    if (!profileId || !job) {
      return;
    }
    const createdCount = job.created_event_ids?.length ?? 0;
    if (!job.job_id && createdCount === 0) {
      return;
    }
    const gen = generationRef.current;
    const targetJobId = job.job_id;
    const targetEventIds = job.created_event_ids;
    setIsUndoing(true);
    setError(null);
    try {
      const res = await batchVoidHistory(
        profileId,
        targetJobId ? { job_id: targetJobId } : { event_ids: targetEventIds },
      );
      if (generationRef.current === gen) {
        setUndoneCount(res.voided_count);
        setJob((prev) =>
          prev && prev.job_id === targetJobId ? { ...prev, undone: true } : prev,
        );
      }
      await invalidate();
    } catch (err) {
      if (generationRef.current === gen) {
        setError(errorMessage(err, 'Failed to undo bulk mark-as-watched events.'));
      }
    } finally {
      if (generationRef.current === gen) {
        setIsUndoing(false);
      }
    }
  }, [profileId, job, invalidate]);

  const dismiss = useCallback(() => {
    if (job?.job_id) {
      dismissedBulkJobIds.add(job.job_id);
    }
    setJob(null);
    setPollStopped(false);
    setError(null);
    setUndoneCount(null);
  }, [job?.job_id]);

  return {
    job,
    isRunning: job?.status === 'running',
    isStarting,
    isUndoing,
    pollStopped,
    undoneCount,
    error,
    start,
    refreshStatus,
    undo,
    dismiss,
  };
}
