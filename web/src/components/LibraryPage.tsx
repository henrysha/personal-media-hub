import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import { listLibrary, type LibraryTab } from '../api/client';
import { useActiveProfileId } from '../hooks/useLibrary';
import { useBulkTitlesJob } from '../hooks/useBulkTitlesJob';
import { useOffline } from '../offline/connection';
import {
  BulkActionBar,
  BulkJobStatusBanner,
  BulkSelectionToolbar,
  SelectionCheckBadge,
} from './BulkMarkControls';
import {
  ErrorAlert,
  Poster,
  StatusBadge,
  errorMessage,
  progressSummary,
} from './libraryUi';

export const LIBRARY_TABS: { id: LibraryTab; label: string }[] = [
  { id: 'want_to_watch', label: 'Want to Watch' },
  { id: 'watching', label: 'Watching' },
  { id: 'caught_up', label: 'Caught Up' },
  { id: 'completed', label: 'Completed' },
  { id: 'paused', label: 'Paused' },
  { id: 'dropped', label: 'Dropped' },
  { id: 'favorites', label: 'Favorites' },
  { id: 'dismissed', label: 'Dismissed' },
];

const PAGE_SIZE = 12;

export function LibraryPage() {
  const offline = useOffline();
  const profileId = useActiveProfileId();
  const [tab, setTab] = useState<LibraryTab>('watching');
  const [offset, setOffset] = useState(0);
  const [watchlistOnly, setWatchlistOnly] = useState(false);

  const [selectMode, setSelectMode] = useState(false);
  const [selectedIds, setSelectedIds] = useState<Record<string, boolean>>({});
  const [watchedDate, setWatchedDate] = useState<string>('');
  const bulkJob = useBulkTitlesJob(profileId);

  // Scope multi-select state strictly to the active profile.
  useEffect(() => {
    setSelectMode(false);
    setSelectedIds({});
    setWatchedDate('');
  }, [profileId]);

  const libraryQuery = useQuery({
    queryKey: ['library', profileId, tab, watchlistOnly, offset],
    queryFn: ({ signal }) =>
      listLibrary(
        profileId as string,
        { tab, watchlist: watchlistOnly, limit: PAGE_SIZE, offset },
        signal,
      ),
    enabled: Boolean(profileId),
    retry: false,
  });

  const data = libraryQuery.data;
  const items = data?.items ?? [];
  const total = data?.total ?? 0;
  const activeLabel = LIBRARY_TABS.find((t) => t.id === tab)?.label ?? tab;

  const selectedTitleIds = Object.keys(selectedIds).filter((id) => selectedIds[id]);

  function selectTab(next: LibraryTab) {
    setTab(next);
    setOffset(0);
  }

  function toggleSelectMode() {
    setSelectMode((prev) => {
      if (prev) {
        setSelectedIds({});
      }
      return !prev;
    });
  }

  function toggleItem(titleId: string) {
    setSelectedIds((prev) => {
      const next = { ...prev };
      if (next[titleId]) {
        delete next[titleId];
      } else if (Object.keys(next).length < 100) {
        next[titleId] = true;
      }
      return next;
    });
  }

  function selectVisible() {
    setSelectedIds((prev) => {
      const next = { ...prev };
      for (const item of items) {
        if (Object.keys(next).length >= 100) {
          break;
        }
        next[item.title_id] = true;
      }
      return next;
    });
  }

  async function handleBulkMarkWatched() {
    if (selectedTitleIds.length === 0) {
      return;
    }
    const started = await bulkJob.start(
      selectedTitleIds.map((title_id) => ({ title_id })),
      watchedDate,
    );
    if (started) {
      setSelectedIds({});
      setSelectMode(false);
    }
  }

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-xl font-semibold text-white">Library</h2>
        {profileId && (
          <BulkSelectionToolbar
            selectMode={selectMode}
            selectedCount={selectedTitleIds.length}
            visibleCount={items.length}
            disabled={offline}
            onToggleSelectMode={toggleSelectMode}
            onSelectVisible={selectVisible}
            onClear={() => setSelectedIds({})}
          />
        )}
      </div>

      <BulkJobStatusBanner controller={bulkJob} />

      <div role="tablist" aria-label="Library status" className="flex flex-wrap gap-2">
        {LIBRARY_TABS.map((t) => {
          const selected = t.id === tab;
          const count = data?.counts?.[t.id];
          return (
            <button
              key={t.id}
              type="button"
              role="tab"
              aria-selected={selected}
              onClick={() => selectTab(t.id)}
              className={
                selected
                  ? 'rounded-lg bg-sky-500/20 px-3 py-1.5 text-sm font-medium text-sky-300 ring-1 ring-inset ring-sky-400/40'
                  : 'rounded-lg px-3 py-1.5 text-sm font-medium text-slate-300 transition hover:bg-slate-800 hover:text-white'
              }
            >
              {t.label}
              {count !== undefined ? (
                <span className="ml-1.5 text-xs text-slate-400">{count}</span>
              ) : null}
            </button>
          );
        })}
      </div>

      <label className="flex items-center gap-2 text-sm text-slate-300">
        <input
          type="checkbox"
          checked={watchlistOnly}
          onChange={(e) => {
            setWatchlistOnly(e.target.checked);
            setOffset(0);
          }}
        />
        Watchlist only
      </label>

      {offline && !data && (
        <p className="text-sm text-slate-400">This library view has not been cached. Open it when Media Hub reconnects.</p>
      )}
      {!offline && libraryQuery.isError && !data && (
        <ErrorAlert message={errorMessage(libraryQuery.error, 'Failed to load library.')} />
      )}
      {!offline && libraryQuery.isPending && profileId && (
        <p className="text-sm text-slate-400">Loading library...</p>
      )}

      {data && items.length === 0 && (
        <p
          data-testid="library-empty"
          className="rounded-xl border border-dashed border-slate-700 px-4 py-8 text-center text-sm text-slate-400"
        >
          Nothing in {activeLabel} yet.
        </p>
      )}

      {items.length > 0 && (
        <ul className="grid gap-4 md:grid-cols-2">
          {items.map((item) => {
            const isSelected = Boolean(selectedIds[item.title_id]);
            const cardBody = (
              <>
                <Poster url={item.poster_url} title={item.title} />
                <div className="min-w-0 flex-1 space-y-2">
                  <div className="flex items-start justify-between gap-2">
                    {selectMode ? (
                      <span className="text-base font-semibold text-white">
                        {item.title}
                      </span>
                    ) : (
                      <Link
                        to="/titles/$titleId"
                        params={{ titleId: item.title_id }}
                        className="text-base font-semibold text-white hover:text-sky-300"
                      >
                        {item.title}
                      </Link>
                    )}
                    {selectMode && <SelectionCheckBadge selected={isSelected} />}
                  </div>
                  <div className="flex flex-wrap items-center gap-2 text-xs">
                    <StatusBadge status={item.status} />
                    {item.in_watchlist && (
                      <span className="rounded-full border border-slate-700 px-2 py-0.5 text-slate-300">
                        Watchlist
                      </span>
                    )}
                    {item.favorite && <span className="text-amber-300">★ Favorite</span>}
                    {item.rating ? (
                      <span className="text-amber-300">{item.rating}/10</span>
                    ) : null}
                  </div>
                  <p className="text-xs text-slate-400">{progressSummary(item)}</p>
                </div>
              </>
            );

            return (
              <li
                key={item.title_id}
                data-testid="library-card"
                className={
                  selectMode
                    ? ''
                    : 'flex gap-4 rounded-2xl border border-slate-800 bg-slate-900/60 p-4'
                }
              >
                {selectMode ? (
                  <button
                    type="button"
                    aria-pressed={isSelected}
                    aria-label={`Select ${item.title}`}
                    onClick={() => toggleItem(item.title_id)}
                    className={`flex w-full gap-4 rounded-2xl border p-4 text-left transition ${
                      isSelected
                        ? 'border-sky-400/80 bg-sky-500/10 ring-2 ring-sky-400/60'
                        : 'border-slate-800 bg-slate-900/60 hover:border-slate-600'
                    }`}
                  >
                    {cardBody}
                  </button>
                ) : (
                  cardBody
                )}
              </li>
            );
          })}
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
          <span data-testid="library-page-info">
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

      {selectMode && profileId && (
        <BulkActionBar
          selectedCount={selectedTitleIds.length}
          watchedDate={watchedDate}
          onWatchedDateChange={setWatchedDate}
          disabled={offline}
          running={bulkJob.isRunning || bulkJob.isStarting}
          onMarkWatched={() => void handleBulkMarkWatched()}
          onClear={() => setSelectedIds({})}
        />
      )}
    </div>
  );
}
