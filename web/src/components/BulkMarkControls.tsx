import type { BulkTitlesJobController } from '../hooks/useBulkTitlesJob';

export function BulkUndoBanner({
  message,
  eventCount,
  undoing,
  undone,
  error,
  onUndo,
  onDismiss,
}: {
  message: string;
  eventCount: number;
  undoing: boolean;
  undone: boolean;
  error?: string | null;
  onUndo: () => void;
  onDismiss: () => void;
}) {
  return (
    <div
      role="status"
      data-testid="bulk-undo-banner"
      className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-sm text-emerald-100"
    >
      <div className="min-w-0 flex-1 space-y-1">
        <p>{undone ? 'Undid watch events.' : message}</p>
        {error && <p className="text-xs text-rose-200">{error}</p>}
      </div>
      <div className="flex items-center gap-2">
        {!undone && eventCount > 0 && (
          <button
            type="button"
            disabled={undoing}
            onClick={onUndo}
            className="rounded-lg border border-emerald-400/50 bg-emerald-500/20 px-3 py-1 text-xs font-semibold text-emerald-100 transition hover:bg-emerald-500/30 disabled:opacity-50"
          >
            {undoing ? 'Undoing...' : 'Undo'}
          </button>
        )}
        <button
          type="button"
          onClick={onDismiss}
          aria-label="Dismiss notification"
          className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs text-slate-300 transition hover:border-slate-500 hover:text-white"
        >
          Dismiss
        </button>
      </div>
    </div>
  );
}

export function BulkSelectionToolbar({
  selectMode,
  selectedCount,
  visibleCount,
  disabled,
  onToggleSelectMode,
  onSelectVisible,
  onClear,
}: {
  selectMode: boolean;
  selectedCount: number;
  visibleCount: number;
  disabled?: boolean;
  onToggleSelectMode: () => void;
  onSelectVisible: () => void;
  onClear: () => void;
}) {
  return (
    <div className="flex flex-wrap items-center gap-2">
      <button
        type="button"
        disabled={disabled && !selectMode}
        onClick={onToggleSelectMode}
        aria-pressed={selectMode}
        className={
          selectMode
            ? 'rounded-lg bg-sky-500/20 px-3 py-1.5 text-xs font-semibold text-sky-200 ring-1 ring-inset ring-sky-400/50 transition hover:bg-sky-500/30'
            : 'rounded-lg border border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-200 transition hover:border-sky-400/50 hover:text-sky-200 disabled:opacity-50'
        }
      >
        {selectMode ? 'Done' : 'Select'}
      </button>

      {selectMode && (
        <>
          <span
            data-testid="bulk-selected-count"
            className="rounded-full border border-sky-500/30 bg-sky-500/10 px-2.5 py-0.5 text-xs font-medium text-sky-200"
          >
            {selectedCount} selected
          </span>
          <button
            type="button"
            disabled={visibleCount === 0}
            onClick={onSelectVisible}
            className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs text-slate-200 transition hover:border-sky-400/50 hover:text-sky-200 disabled:opacity-40"
          >
            Select visible
          </button>
          <button
            type="button"
            disabled={selectedCount === 0}
            onClick={onClear}
            className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs text-slate-300 transition hover:border-slate-500 hover:text-white disabled:opacity-40"
          >
            Clear
          </button>
        </>
      )}
    </div>
  );
}

function formatPhaseLabel(phase?: string): string {
  switch (phase) {
    case 'resolving':
      return 'Resolving metadata';
    case 'hydrating':
      return 'Hydrating episodes';
    case 'marking':
      return 'Marking watched';
    default:
      return 'Processing';
  }
}

export function BulkJobStatusBanner({
  controller,
}: {
  controller: BulkTitlesJobController;
}) {
  const { job, isUndoing, pollStopped, undoneCount, error, refreshStatus, undo, dismiss } =
    controller;

  if (!job && !error) {
    return null;
  }

  if (!job && error) {
    return (
      <div
        role="alert"
        className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-sm text-rose-200"
      >
        <span>{error}</span>
        <button
          type="button"
          onClick={dismiss}
          className="rounded-lg border border-rose-400/40 px-2.5 py-1 text-xs text-rose-100"
        >
          Dismiss
        </button>
      </div>
    );
  }

  if (!job) {
    return null;
  }

  if (job.status === 'running') {
    return (
      <div
        role="status"
        data-testid="bulk-job-progress"
        className="space-y-1.5 rounded-xl border border-sky-500/40 bg-sky-500/10 px-4 py-3 text-sm text-sky-100"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="font-semibold">
            Marking titles watched ({job.completed}/{job.total})
          </span>
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs text-sky-200/90">
              {formatPhaseLabel(job.current_phase)}
              {job.current_title ? ` · ${job.current_title}` : ''}
            </span>
            {pollStopped && (
              <button
                type="button"
                onClick={refreshStatus}
                className="rounded-lg border border-sky-400/60 bg-sky-500/20 px-2.5 py-1 text-xs font-semibold text-sky-100 transition hover:bg-sky-500/30"
              >
                Check status
              </button>
            )}
          </div>
        </div>
        {error && <p className="text-xs text-rose-200">{error}</p>}
      </div>
    );
  }

  const createdCount = job.created_event_ids?.length ?? 0;
  const alreadyUndone = undoneCount !== null || Boolean(job.undone);
  const failedResults = (job.results ?? []).filter((r) => r.status === 'failed');

  return (
    <div
      role="status"
      data-testid="bulk-job-summary"
      className="space-y-2 rounded-xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-sm text-emerald-100"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-0 flex-1">
          {undoneCount !== null ? (
            <p className="font-medium">
              Undid {undoneCount} watch event{undoneCount === 1 ? '' : 's'}.
            </p>
          ) : job.undone ? (
            <p className="font-medium">Bulk mark-as-watched events were undone.</p>
          ) : (
            <p className="font-medium">
              Bulk mark complete: {job.marked_titles} marked ({job.marked_events} event
              {job.marked_events === 1 ? '' : 's'}), {job.already_watched_titles} already watched
              {job.failed_titles > 0 ? `, ${job.failed_titles} failed` : ''}.
            </p>
          )}
          {job.error && <p className="mt-1 text-xs text-amber-200">{job.error}</p>}
          {error && <p className="mt-1 text-xs text-rose-200">{error}</p>}
        </div>

        <div className="flex items-center gap-2">
          {!alreadyUndone && createdCount > 0 && (
            <button
              type="button"
              disabled={isUndoing}
              onClick={() => void undo()}
              className="rounded-lg border border-emerald-400/50 bg-emerald-500/20 px-3 py-1 text-xs font-semibold text-emerald-100 transition hover:bg-emerald-500/30 disabled:opacity-50"
            >
              {isUndoing ? 'Undoing...' : 'Undo'}
            </button>
          )}
          <button
            type="button"
            onClick={dismiss}
            aria-label="Dismiss bulk summary"
            className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs text-slate-300 transition hover:border-slate-500 hover:text-white"
          >
            Dismiss
          </button>
        </div>
      </div>

      {failedResults.length > 0 && (
        <ul className="space-y-1 border-t border-emerald-500/20 pt-2 text-xs text-amber-200">
          {failedResults.map((res) => (
            <li key={res.target_key}>
              {res.title || res.target_key}: {res.error || 'Failed'}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export function BulkActionBar({
  selectedCount,
  watchedDate,
  onWatchedDateChange,
  disabled,
  running,
  onMarkWatched,
  onClear,
}: {
  selectedCount: number;
  watchedDate: string;
  onWatchedDateChange: (next: string) => void;
  disabled: boolean;
  running: boolean;
  onMarkWatched: () => void;
  onClear: () => void;
}) {
  return (
    <div
      data-testid="bulk-action-bar"
      className="sticky bottom-0 z-30 -mx-4 border-t border-slate-700/80 bg-slate-900/95 px-4 pt-3 pb-[max(0.75rem,env(safe-area-inset-bottom))] shadow-lg backdrop-blur"
    >
      <div className="mx-auto flex max-w-6xl flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-3">
          <span className="text-sm font-medium text-white">
            {selectedCount} title{selectedCount === 1 ? '' : 's'} selected
          </span>
          <label className="flex items-center gap-2 text-xs text-slate-300">
            <span>Watched date (blank = today)</span>
            <input
              type="date"
              aria-label="Bulk watched date"
              value={watchedDate}
              disabled={running}
              onChange={(e) => onWatchedDateChange(e.target.value)}
              className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-white"
            />
          </label>
        </div>

        <div className="flex items-center gap-2">
          <button
            type="button"
            disabled={selectedCount === 0 || running}
            onClick={onClear}
            className="rounded-lg border border-slate-700 px-3 py-2 text-xs font-medium text-slate-300 transition hover:border-slate-500 hover:text-white disabled:opacity-40"
          >
            Clear
          </button>
          <button
            type="button"
            disabled={disabled || selectedCount === 0 || running}
            onClick={onMarkWatched}
            className="rounded-lg bg-emerald-500 px-4 py-2 text-xs font-semibold text-slate-950 transition hover:bg-emerald-400 disabled:opacity-50"
          >
            {running ? 'Marking...' : `Mark watched (${selectedCount})`}
          </button>
        </div>
      </div>
    </div>
  );
}

export function SelectionCheckBadge({ selected }: { selected: boolean }) {
  return (
    <span
      aria-hidden="true"
      className={
        selected
          ? 'inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-full bg-sky-500 text-xs font-bold text-slate-950'
          : 'inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-full border-2 border-slate-600 bg-slate-950/80 text-xs text-transparent'
      }
    >
      ✓
    </span>
  );
}
