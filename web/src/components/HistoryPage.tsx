import { useOffline } from '../offline/connection';
import { useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import {
  correctHistoryEvent,
  listHistory,
  voidHistoryEvent,
  type WatchEvent,
} from '../api/client';
import { useActiveProfileId, useInvalidateTracking } from '../hooks/useLibrary';
import { ErrorAlert, errorMessage, formatEpisodeCode } from './libraryUi';

const PAGE_SIZE = 25;

function correctionFields(event: WatchEvent) {
  if (!event.watched_at) {
    return { date: event.watched_date, time: '' };
  }
  // Exact instants are normalized to UTC by the API. Keep the UTC date and
  // time together when editing, even when the profile's calendar date differs.
  return { date: event.watched_at.slice(0, 10), time: event.watched_at.slice(11, 19) };
}

function PrecisionBadge({ event }: { event: WatchEvent }) {
  const exact = event.precision === 'exact';
  return (
    <span
      data-testid="precision-badge"
      title={exact ? `Exact time ${event.watched_at}` : 'Only the calendar date is known'}
      className={
        exact
          ? 'rounded-full border border-emerald-500/40 bg-emerald-500/10 px-2 py-0.5 text-xs text-emerald-200'
          : 'rounded-full border border-slate-600 bg-slate-800/70 px-2 py-0.5 text-xs text-slate-300'
      }
    >
      {exact ? 'Exact time' : 'Date only'}
    </span>
  );
}

function HistoryRow({
  event,
  onCorrect,
  onVoid,
  busy,
}: {
  event: WatchEvent;
  onCorrect: (id: string, body: { watched_date?: string; watched_at?: string }) => Promise<void>;
  onVoid: (id: string) => Promise<void>;
  busy: boolean;
}) {
  const [editing, setEditing] = useState(false);
  const [confirmingVoid, setConfirmingVoid] = useState(false);
  const [date, setDate] = useState('');
  const [time, setTime] = useState('');
  const active = event.state === 'active';

  const label =
    event.type === 'tv' && event.season_number != null && event.episode_number != null
      ? `${formatEpisodeCode(event.season_number, event.episode_number)}${event.episode_name ? ` · ${event.episode_name}` : ''}`
      : 'Movie';

  async function save() {
    const original = correctionFields(event);
    const unchanged = date === original.date && time === original.time;
    const seconds = time.length === 5 ? `${time}:00` : time;
    const body = time
      ? { watched_at: unchanged ? event.watched_at : `${date}T${seconds}Z` }
      : { watched_date: date };
    await onCorrect(event.id, body);
    setEditing(false);
  }

  async function confirmVoid() {
    await onVoid(event.id);
    setConfirmingVoid(false);
  }

  return (
    <li
      data-testid="history-row"
      className={`rounded-xl border px-4 py-3 ${active ? 'border-slate-800 bg-slate-900/60' : 'border-slate-800/60 bg-slate-950/60 opacity-70'}`}
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-0 space-y-1">
          <Link
            to="/titles/$titleId"
            params={{ titleId: event.title_id }}
            className="text-sm font-semibold text-white hover:text-sky-300"
          >
            {event.title}
          </Link>
          <p className="text-xs text-slate-400">{label}</p>
          <div className="flex flex-wrap items-center gap-2 text-xs text-slate-300">
            <span>{event.watched_date}</span>
            {event.watched_at && (
              <time dateTime={event.watched_at}>
                {event.watched_at.replace('T', ' ').replace(/Z$/, ' UTC')}
              </time>
            )}
            <PrecisionBadge event={event} />
            {event.source === 'correction' && (
              <span className="rounded-full border border-sky-500/40 px-2 py-0.5 text-sky-200">
                Corrected
              </span>
            )}
            {event.state === 'superseded' && (
              <span className="rounded-full border border-amber-500/40 px-2 py-0.5 text-amber-200">
                Superseded
              </span>
            )}
            {event.state === 'voided' && (
              <span className="rounded-full border border-rose-500/40 px-2 py-0.5 text-rose-200">
                Voided
              </span>
            )}
          </div>
        </div>

        {active && !editing && !confirmingVoid && (
          <div className="flex gap-2">
            <button
              type="button"
              disabled={busy}
              onClick={() => {
                const fields = correctionFields(event);
                setDate(fields.date);
                setTime(fields.time);
                setEditing(true);
              }}
              className="rounded-lg border border-slate-700 px-3 py-1.5 text-xs text-slate-200 hover:border-sky-400/50"
            >
              Edit
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => setConfirmingVoid(true)}
              className="rounded-lg border border-slate-700 px-3 py-1.5 text-xs text-slate-200 hover:border-rose-500/50 hover:text-rose-200"
            >
              Void
            </button>
          </div>
        )}
      </div>

      {editing && (
        <form
          className="mt-3 flex flex-wrap items-end gap-3"
          onSubmit={(e) => {
            e.preventDefault();
            void save();
          }}
        >
          <label className="text-xs text-slate-300">
            Watched date
            <input
              type="date"
              required
              value={date}
              onChange={(e) => setDate(e.target.value)}
              className="mt-1 block rounded-md border border-slate-700 bg-slate-950 px-2 py-1 text-sm text-white"
            />
          </label>
          <label className="text-xs text-slate-300">
            Time in UTC (optional)
            <input
              type="time"
              step="1"
              value={time}
              onChange={(e) => {
                const nextTime = e.target.value;
                const original = correctionFields(event);
                if (event.watched_at && !nextTime && date === original.date) {
                  setDate(event.watched_date);
                }
                setTime(nextTime);
              }}
              className="mt-1 block rounded-md border border-slate-700 bg-slate-950 px-2 py-1 text-sm text-white"
            />
          </label>
          <button
            type="submit"
            disabled={busy}
            className="rounded-lg bg-sky-500/20 px-3 py-1.5 text-xs font-medium text-sky-200 ring-1 ring-inset ring-sky-400/40 disabled:opacity-60"
          >
            Save correction
          </button>
          <button
            type="button"
            onClick={() => setEditing(false)}
            className="rounded-lg border border-slate-700 px-3 py-1.5 text-xs text-slate-300"
          >
            Cancel
          </button>
          <p className="basis-full text-xs text-slate-500">
            The original viewing is kept; a correction row replaces it. Leave the
            time empty for a date-only entry.
          </p>
        </form>
      )}

      {confirmingVoid && (
        <div
          role="alertdialog"
          aria-label="Confirm void"
          className="mt-3 flex flex-wrap items-center gap-3 rounded-lg border border-rose-500/30 bg-rose-500/5 px-3 py-2 text-xs text-rose-100"
        >
          <span>Void this viewing? It stays in history as a tombstone.</span>
          <button
            type="button"
            disabled={busy}
            onClick={() => void confirmVoid()}
            className="rounded-lg bg-rose-500/20 px-3 py-1.5 font-medium ring-1 ring-inset ring-rose-400/40 disabled:opacity-60"
          >
            Confirm void
          </button>
          <button
            type="button"
            onClick={() => setConfirmingVoid(false)}
            className="rounded-lg border border-slate-700 px-3 py-1.5 text-slate-300"
          >
            Keep
          </button>
        </div>
      )}
    </li>
  );
}

export function HistoryPage() {
  const offline = useOffline();
  const profileId = useActiveProfileId();
  const invalidate = useInvalidateTracking();
  const [offset, setOffset] = useState(0);
  const [includeInactive, setIncludeInactive] = useState(false);
  const [feedback, setFeedback] = useState<string | null>(null);

  const historyQuery = useQuery({
    queryKey: ['history', profileId, includeInactive, offset],
    queryFn: ({ signal }) =>
      listHistory(profileId as string, { limit: PAGE_SIZE, offset, includeInactive }, signal),
    enabled: Boolean(profileId),
    retry: false,
  });

  const correctMutation = useMutation({
    mutationFn: ({ id, body }: { id: string; body: { watched_date?: string; watched_at?: string } }) =>
      correctHistoryEvent(id, body),
    onSuccess: async () => {
      setFeedback('Correction saved. The original viewing was preserved.');
      await invalidate();
    },
    onError: () => setFeedback(null),
  });

  const voidMutation = useMutation({
    mutationFn: (id: string) => voidHistoryEvent(id),
    onSuccess: async () => {
      setFeedback('Viewing voided.');
      await invalidate();
    },
    onError: () => setFeedback(null),
  });

  const items = historyQuery.data?.items ?? [];
  const total = historyQuery.data?.total ?? 0;
  const mutationError = correctMutation.error ?? voidMutation.error;

  return (
    <div className="space-y-6">
      <h2 className="text-xl font-semibold text-white">History</h2>

      <label className="flex items-center gap-2 text-sm text-slate-300">
        <input
          type="checkbox"
          checked={includeInactive}
          onChange={(e) => {
            setIncludeInactive(e.target.checked);
            setOffset(0);
          }}
        />
        Show corrected and voided rows
      </label>

      {feedback && (
        <div
          role="status"
          className="rounded-xl border border-emerald-500/40 bg-emerald-500/10 px-4 py-3 text-sm text-emerald-200"
        >
          {feedback}
        </div>
      )}
      {mutationError && (
        <ErrorAlert message={errorMessage(mutationError, 'History update failed.')} />
      )}
      {historyQuery.isError && (
        <ErrorAlert message={errorMessage(historyQuery.error, 'Failed to load history.')} />
      )}
      {historyQuery.isPending && profileId && (
        <p className="text-sm text-slate-400">Loading history...</p>
      )}

      {historyQuery.isSuccess && items.length === 0 && (
        <p
          data-testid="history-empty"
          className="rounded-xl border border-dashed border-slate-700 px-4 py-8 text-center text-sm text-slate-400"
        >
          No viewings recorded yet.
        </p>
      )}

      {items.length > 0 && (
        <ul className="space-y-2">
          {items.map((event) => (
            <HistoryRow
              key={event.id}
              event={event}
              busy={offline || correctMutation.isPending || voidMutation.isPending}
              onCorrect={async (id, body) => {
                setFeedback(null);
                await correctMutation.mutateAsync({ id, body }).catch(() => undefined);
              }}
              onVoid={async (id) => {
                setFeedback(null);
                await voidMutation.mutateAsync(id).catch(() => undefined);
              }}
            />
          ))}
        </ul>
      )}

      {total > PAGE_SIZE && (
        <div className="flex items-center justify-between text-sm text-slate-300">
          <button
            type="button"
            disabled={offset === 0}
            onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
            className="rounded-lg border border-slate-700 px-3 py-1.5 disabled:opacity-40"
          >
            Previous
          </button>
          <span>
            {offset + 1}–{Math.min(offset + PAGE_SIZE, total)} of {total}
          </span>
          <button
            type="button"
            disabled={offset + PAGE_SIZE >= total}
            onClick={() => setOffset(offset + PAGE_SIZE)}
            className="rounded-lg border border-slate-700 px-3 py-1.5 disabled:opacity-40"
          >
            Next
          </button>
        </div>
      )}
    </div>
  );
}
