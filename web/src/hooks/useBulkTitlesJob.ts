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

const POLL_INTERVAL_MS = 600;
const MAX_POLL_BACKOFF_MS = 5000;
const MAX_TRANSIENT_POLL_FAILURES = 10;

// Track job IDs explicitly dismissed by the user in this SPA session so remounts
// surface un-dismissed completed jobs (for summary + Undo) while respecting Dismiss.
const dismissedBulkJobIds = new Set<string>();

export function clearDismissedBulkJobsForTest(): void {
  dismissedBulkJobIds.clear();
}

export interface BulkTitlesJobController {
  job: BatchTitlesJob | null;
  isRunning: boolean;
  isStarting: boolean;
  isUndoing: boolean;
  undoneCount: number | null;
  error: string | null;
  start: (targets: BatchTitleTarget[], watchedDate?: string) => Promise<boolean>;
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
  const [undoneCount, setUndoneCount] = useState<number | null>(null);
  const [error, setError] = useState<string | null>(null);

  // Monotonic generation ref ensures an older/in-flight status or poll response
  // can never overwrite a newly started job or a profile switch.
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
          setJob(next);
          if (next.status === 'running') {
            pollTimerRef.current = setTimeout(() => {
              pollJob(pid, jobId, gen, 0);
            }, POLL_INTERVAL_MS);
          } else if (next.status === 'completed' && completedNotifiedRef.current !== next.job_id) {
            completedNotifiedRef.current = next.job_id;
            void invalidate();
          }
        } catch (err) {
          if (generationRef.current !== gen || controller.signal.aborted) {
            return;
          }
          const nextFailures = consecutiveFailures + 1;
          if (isNonRecoverablePollError(err) || nextFailures >= MAX_TRANSIENT_POLL_FAILURES) {
            setError(errorMessage(err, 'Failed to check bulk mark-as-watched progress.'));
            return;
          }
          setError(
            `${errorMessage(err, 'Temporary connection error while polling.')} Retrying...`,
          );
          const delay = Math.min(
            POLL_INTERVAL_MS * Math.pow(2, nextFailures - 1),
            MAX_POLL_BACKOFF_MS,
          );
          pollTimerRef.current = setTimeout(() => {
            pollJob(pid, jobId, gen, nextFailures);
          }, delay);
        }
      })();
    },
    [cancelPolling, invalidate],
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
          }, POLL_INTERVAL_MS);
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
          }, POLL_INTERVAL_MS);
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

  const undo = useCallback(async () => {
    if (!profileId || !job) {
      return;
    }
    const createdCount = job.created_event_ids?.length ?? 0;
    if (!job.job_id && createdCount === 0) {
      return;
    }
    setIsUndoing(true);
    setError(null);
    try {
      const res = await batchVoidHistory(
        profileId,
        job.job_id ? { job_id: job.job_id } : { event_ids: job.created_event_ids },
      );
      setUndoneCount(res.voided_count);
      setJob((prev) => (prev ? { ...prev, undone: true } : prev));
      await invalidate();
    } catch (err) {
      setError(errorMessage(err, 'Failed to undo bulk mark-as-watched events.'));
    } finally {
      setIsUndoing(false);
    }
  }, [profileId, job, invalidate]);

  const dismiss = useCallback(() => {
    if (job?.job_id) {
      dismissedBulkJobIds.add(job.job_id);
    }
    setJob(null);
    setError(null);
    setUndoneCount(null);
  }, [job?.job_id]);

  return {
    job,
    isRunning: job?.status === 'running',
    isStarting,
    isUndoing,
    undoneCount,
    error,
    start,
    undo,
    dismiss,
  };
}
