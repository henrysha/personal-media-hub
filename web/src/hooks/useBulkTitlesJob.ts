import { useCallback, useEffect, useRef, useState } from 'react';
import {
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

export function localTodayISO(): string {
  const now = new Date();
  const y = now.getFullYear();
  const m = String(now.getMonth() + 1).padStart(2, '0');
  const d = String(now.getDate()).padStart(2, '0');
  return `${y}-${m}-${d}`;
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
    (pid: string, jobId: string, gen: number) => {
      cancelPolling();
      const controller = new AbortController();
      pollAbortRef.current = controller;

      void (async () => {
        try {
          const next = await getBatchTitlesJob(pid, jobId, controller.signal);
          if (generationRef.current !== gen || controller.signal.aborted) {
            return;
          }
          setJob(next);
          if (next.status === 'running') {
            pollTimerRef.current = setTimeout(() => {
              pollJob(pid, jobId, gen);
            }, POLL_INTERVAL_MS);
          } else if (next.status === 'completed' && completedNotifiedRef.current !== next.job_id) {
            completedNotifiedRef.current = next.job_id;
            void invalidate();
          }
        } catch (err) {
          if (generationRef.current !== gen || controller.signal.aborted) {
            return;
          }
          setError(errorMessage(err, 'Failed to check bulk mark-as-watched progress.'));
        }
      })();
    },
    [cancelPolling, invalidate],
  );

  // On profile mount/switch, resume an actively running job if one exists.
  useEffect(() => {
    generationRef.current += 1;
    const gen = generationRef.current;
    cancelPolling();
    setJob(null);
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
            pollJob(profileId, status.job_id, gen);
          }, POLL_INTERVAL_MS);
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
        const started = await startBatchTitles(profileId, {
          targets,
          watched_date: watchedDate || undefined,
        });
        if (generationRef.current !== gen) {
          return false;
        }
        setJob(started);
        if (started.status === 'running' && started.job_id) {
          pollTimerRef.current = setTimeout(() => {
            pollJob(profileId, started.job_id, gen);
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
    if (!profileId || !job || !job.created_event_ids || job.created_event_ids.length === 0) {
      return;
    }
    setIsUndoing(true);
    setError(null);
    try {
      const res = await batchVoidHistory(profileId, job.created_event_ids);
      setUndoneCount(res.voided_count);
      await invalidate();
    } catch (err) {
      setError(errorMessage(err, 'Failed to undo bulk mark-as-watched events.'));
    } finally {
      setIsUndoing(false);
    }
  }, [profileId, job, invalidate]);

  const dismiss = useCallback(() => {
    setJob(null);
    setError(null);
    setUndoneCount(null);
  }, []);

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
