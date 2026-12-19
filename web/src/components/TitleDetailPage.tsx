import { useOffline } from '../offline/connection';
import { useEffect, useRef, useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import {
  ApiError,
  batchHistory,
  batchVoidHistory,
  createHistoryEvent,
  getLibraryEntry,
  getTitleDetails,
  putLibraryEntry,
  type AvailabilityOffer,
  type BatchHistoryBody,
  type BatchHistoryResponse,
  type LibraryItem,
  type PutLibraryBody,
  type SeasonGroup,
  type TitleDetail,
} from '../api/client';
import { useActiveProfileId, useInvalidateTracking } from '../hooks/useLibrary';
import { BulkUndoBanner } from './BulkMarkControls';
import { ErrorAlert, STATUS_LABELS, StatusBadge, errorMessage, progressSummary } from './libraryUi';

function isSafeHTTPSLink(url?: string): url is string {
  if (!url) {
    return false;
  }
  try {
    const parsed = new URL(url);
    return parsed.protocol === 'https:';
  } catch {
    return false;
  }
}

function formatOfferType(offerType: string): string {
  switch (offerType) {
    case 'flatrate':
      return 'Included';
    case 'ads':
      return 'With Ads';
    case 'free':
      return 'Free';
    case 'rent':
      return 'Rent';
    case 'buy':
      return 'Buy';
    default:
      return offerType;
  }
}

function formatSeriesStatus(status?: string): string | null {
  if (!status) {
    return null;
  }
  switch (status) {
    case 'returning':
      return 'Returning Series';
    case 'in_production':
      return 'In Production';
    case 'ended':
      return 'Ended';
    case 'canceled':
      return 'Canceled';
    default:
      return status;
  }
}

function HydrationBadge({
  status,
  episodesFetchedAt,
  episodesStale,
}: {
  status: string;
  episodesFetchedAt?: string;
  episodesStale?: boolean;
}) {
  if (status === 'not_applicable') {
    return null;
  }
  if (status === 'complete' && !episodesStale) {
    return (
      <span
        data-testid="hydration-status"
        className="inline-flex items-center rounded-full border border-emerald-500/40 bg-emerald-500/10 px-3 py-1 text-xs font-medium text-emerald-300"
      >
        Episodes hydrated
        {episodesFetchedAt ? ` (${episodesFetchedAt.slice(0, 10)})` : ''}
      </span>
    );
  }
  if (status === 'hydrating') {
    return (
      <span
        data-testid="hydration-status"
        className="inline-flex items-center rounded-full border border-sky-500/40 bg-sky-500/10 px-3 py-1 text-xs font-medium text-sky-300"
      >
        Hydrating seasons &amp; episodes...
      </span>
    );
  }
  if (status === 'failed') {
    return (
      <span
        data-testid="hydration-status"
        className="inline-flex items-center rounded-full border border-rose-500/40 bg-rose-500/10 px-3 py-1 text-xs font-medium text-rose-200"
      >
        Episode refresh failed
        {episodesFetchedAt ? ' (showing cached episodes)' : ''}
      </span>
    );
  }
  if (status === 'stale' || episodesStale) {
    return (
      <span
        data-testid="hydration-status"
        className="inline-flex items-center rounded-full border border-amber-500/40 bg-amber-500/10 px-3 py-1 text-xs font-medium text-amber-300"
      >
        Episodes may be outdated
        {episodesFetchedAt ? ` (cached ${episodesFetchedAt.slice(0, 10)})` : ''}
      </span>
    );
  }
  return (
    <span
      data-testid="hydration-status"
      className="inline-flex items-center rounded-full border border-amber-500/40 bg-amber-500/10 px-3 py-1 text-xs font-medium text-amber-300"
    >
      Episode hydration pending
    </span>
  );
}

function localFallbackToday(): string {
  const now = new Date();
  const y = now.getFullYear();
  const m = String(now.getMonth() + 1).padStart(2, '0');
  const d = String(now.getDate()).padStart(2, '0');
  return `${y}-${m}-${d}`;
}

function isEpisodeReleased(airDate: string | undefined, today: string): boolean {
  return Boolean(airDate && airDate <= today);
}

/**
 * Selects which season to expand by default on Title Detail:
 * 1. Specials-only fallback: if no regular seasons (season_number > 0) exist, expand the first available season.
 * 2. Not started yet: if no regular episodes are watched, expand the first regular season.
 * 3. Currently watching: if the most recently watched regular season still has unwatched released episodes, expand it.
 * 4. Finished a season / next up: otherwise expand the next regular season after it with unwatched released episodes,
 *    falling back to the earliest regular season with unwatched released episodes.
 * 5. Caught up / completed: if all released regular episodes are watched, expand the latest regular season.
 */
export function computeDefaultExpandedSeason(
  seasons: SeasonGroup[],
  watchedIds: ReadonlySet<string>,
  options?: {
    lastWatchedSeasonNumber?: number | null;
    asOfDate?: string;
  },
): number | null {
  if (seasons.length === 0) {
    return null;
  }

  const regularSeasons = seasons
    .filter((season) => season.season_number > 0)
    .sort((a, b) => a.season_number - b.season_number);

  if (regularSeasons.length === 0) {
    const sorted = [...seasons].sort((a, b) => a.season_number - b.season_number);
    return sorted[0].season_number;
  }

  const watchedRegularSeasons = regularSeasons.filter((season) =>
    (season.episodes ?? []).some((ep) => watchedIds.has(ep.id)),
  );
  if (watchedRegularSeasons.length === 0) {
    return regularSeasons[0].season_number;
  }

  const today = options?.asOfDate || localFallbackToday();
  const hasUnwatchedReleased = (season: SeasonGroup) =>
    (season.episodes ?? []).some(
      (ep) => isEpisodeReleased(ep.air_date, today) && !watchedIds.has(ep.id),
    );

  const serverLastSeason = options?.lastWatchedSeasonNumber;
  const lastWatchedSeasonNum =
    serverLastSeason != null &&
    serverLastSeason > 0 &&
    regularSeasons.some((season) => season.season_number === serverLastSeason)
      ? serverLastSeason
      : watchedRegularSeasons[watchedRegularSeasons.length - 1].season_number;

  const currentSeason = regularSeasons.find((season) => season.season_number === lastWatchedSeasonNum);
  if (currentSeason && hasUnwatchedReleased(currentSeason)) {
    return currentSeason.season_number;
  }

  const nextAfter = regularSeasons.find(
    (season) => season.season_number > lastWatchedSeasonNum && hasUnwatchedReleased(season),
  );
  if (nextAfter) {
    return nextAfter.season_number;
  }

  const earliestUnwatched = regularSeasons.find(hasUnwatchedReleased);
  if (earliestUnwatched) {
    return earliestUnwatched.season_number;
  }

  return regularSeasons[regularSeasons.length - 1].season_number;
}

function SeasonAccordion({
  seasons,
  watchedIds,
  lastWatchedSeasonNumber,
  asOfDate,
  libraryReady,
  libraryProvisionalFallback,
  canMark,
  hydrated,
  pending,
  onMarkEpisode,
  onMarkSelected,
  onMarkSeason,
  onMarkUpToEpisode,
}: {
  seasons: SeasonGroup[];
  watchedIds: Set<string>;
  lastWatchedSeasonNumber?: number | null;
  asOfDate?: string;
  libraryReady: boolean;
  libraryProvisionalFallback: boolean;
  canMark: boolean;
  hydrated: boolean;
  pending: boolean;
  onMarkEpisode: (episodeId: string) => void;
  onMarkSelected: (episodeIds: string[]) => void;
  onMarkSeason: (seasonNumber: number) => void;
  onMarkUpToEpisode: (episodeId: string) => void;
}) {
  const initialStage: 'none' | 'provisional' | 'unhydrated' | 'hydrated' =
    seasons.length === 0
      ? 'none'
      : libraryReady
        ? hydrated
          ? 'hydrated'
          : 'unhydrated'
        : libraryProvisionalFallback
          ? 'provisional'
          : 'none';
  const initialDefault =
    initialStage !== 'none'
      ? computeDefaultExpandedSeason(seasons, watchedIds, {
          lastWatchedSeasonNumber,
          asOfDate,
        })
      : null;
  const [openSeasons, setOpenSeasons] = useState<Record<number, boolean>>(() =>
    initialDefault != null ? { [initialDefault]: true } : {},
  );
  const appliedDefaultStageRef = useRef<'none' | 'provisional' | 'unhydrated' | 'hydrated'>(
    initialStage,
  );
  const hasManualToggleRef = useRef(false);
  const [selection, setSelection] = useState<Record<string, boolean>>({});
  const selected = seasons.flatMap((season) =>
    (season.episodes ?? []).filter((episode) => selection[episode.id] && !watchedIds.has(episode.id)),
  );

  useEffect(() => {
    if (hasManualToggleRef.current || seasons.length === 0) {
      return;
    }
    if (!libraryReady) {
      if (!libraryProvisionalFallback || appliedDefaultStageRef.current !== 'none') {
        return;
      }
      const provisionalSeason = computeDefaultExpandedSeason(seasons, watchedIds, {
        lastWatchedSeasonNumber,
        asOfDate,
      });
      appliedDefaultStageRef.current = 'provisional';
      setOpenSeasons(provisionalSeason != null ? { [provisionalSeason]: true } : {});
      return;
    }
    const targetStage = hydrated ? 'hydrated' : 'unhydrated';
    if (
      appliedDefaultStageRef.current === 'hydrated' ||
      appliedDefaultStageRef.current === targetStage
    ) {
      return;
    }
    const defaultSeason = computeDefaultExpandedSeason(seasons, watchedIds, {
      lastWatchedSeasonNumber,
      asOfDate,
    });
    appliedDefaultStageRef.current = targetStage;
    setOpenSeasons(defaultSeason != null ? { [defaultSeason]: true } : {});
  }, [
    seasons,
    watchedIds,
    lastWatchedSeasonNumber,
    asOfDate,
    libraryReady,
    libraryProvisionalFallback,
    hydrated,
  ]);

  function toggleSeason(seasonNum: number) {
    hasManualToggleRef.current = true;
    setOpenSeasons((prev) => ({ ...prev, [seasonNum]: !prev[seasonNum] }));
  }

  function toggleSeasonSelection(episodes: SeasonGroup['episodes'], selectAll: boolean) {
    setSelection((previous) => {
      const next = { ...previous };
      const unwatched = (episodes ?? []).filter((ep) => !watchedIds.has(ep.id));
      if (!selectAll) {
        for (const ep of unwatched) {
          delete next[ep.id];
        }
        return next;
      }
      let count = Object.values(next).filter(Boolean).length;
      for (const ep of unwatched) {
        if (!next[ep.id]) {
          if (count >= 2000) {
            break;
          }
          next[ep.id] = true;
          count += 1;
        }
      }
      return next;
    });
  }

  return (
    <div className="space-y-3">
      {canMark && selected.length > 0 && (
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            disabled={pending || selected.length > 2000}
            onClick={() => onMarkSelected(selected.map((episode) => episode.id))}
            className="rounded-lg border border-sky-400/40 px-3 py-1.5 text-sm text-sky-200 disabled:opacity-50"
          >
            Mark selected watched ({selected.length})
          </button>
          <button
            type="button"
            disabled={pending}
            onClick={() => setSelection({})}
            className="rounded-lg border border-slate-700 px-2.5 py-1.5 text-xs text-slate-300 transition hover:border-slate-500 hover:text-white disabled:opacity-50"
          >
            Clear selection
          </button>
        </div>
      )}
      {seasons.map((season) => {
        const isOpen = Boolean(openSeasons[season.season_number]);
        const episodes = season.episodes ?? [];
        const unwatchedEpisodes = episodes.filter((ep) => !watchedIds.has(ep.id));
        const watchedCount = episodes.length - unwatchedEpisodes.length;
        const allSeasonSelected =
          unwatchedEpisodes.length > 0 &&
          unwatchedEpisodes.every((ep) => Boolean(selection[ep.id]));
        const isRegularSeason = season.season_number > 0;
        return (
          <div
            key={season.season_number}
            className="overflow-hidden rounded-xl border border-slate-800 bg-slate-950/60"
          >
            <div className="flex flex-wrap items-center justify-between gap-2 pr-3 hover:bg-slate-900">
              <button
                type="button"
                aria-expanded={isOpen}
                onClick={() => toggleSeason(season.season_number)}
                className="flex flex-1 items-center justify-between px-4 py-3 text-left"
              >
                <span className="text-sm font-semibold text-white">
                  Season {season.season_number}
                </span>
                <span className="text-xs text-slate-400">
                  {canMark ? `${watchedCount}/${season.episode_count} watched · ` : ''}
                  {season.episode_count} episode{season.episode_count === 1 ? '' : 's'}{' '}
                  {isOpen ? '▲' : '▼'}
                </span>
              </button>
              {canMark && (
                <div className="flex flex-wrap items-center gap-2 py-2 pl-4 sm:py-0 sm:pl-0">
                  {unwatchedEpisodes.length > 0 && (
                    <button
                      type="button"
                      disabled={pending}
                      onClick={() => toggleSeasonSelection(episodes, !allSeasonSelected)}
                      aria-label={
                        allSeasonSelected
                          ? `Clear season ${season.season_number} selection`
                          : `Select all unwatched in season ${season.season_number}`
                      }
                      className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs text-slate-300 transition hover:border-sky-400/50 hover:text-sky-200 disabled:opacity-50"
                    >
                      {allSeasonSelected ? 'Clear' : 'Select all'}
                    </button>
                  )}
                  <button
                    type="button"
                    disabled={pending || !hydrated}
                    onClick={() => onMarkSeason(season.season_number)}
                    aria-label={`Mark season ${season.season_number} watched`}
                    className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs text-slate-200 transition hover:border-sky-400/50 hover:text-sky-200 disabled:opacity-50"
                  >
                    Mark season watched
                  </button>
                </div>
              )}
            </div>
            {isOpen && (
              <ul className="divide-y divide-slate-800/80 border-t border-slate-800">
                {episodes.map((ep) => {
                  const watched = watchedIds.has(ep.id);
                  return (
                    <li
                      key={ep.id}
                      className="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-sm"
                    >
                      <div className="min-w-0">
                        {canMark && !watched && (
                          <input
                            type="checkbox"
                            aria-label={`Select S${season.season_number}E${ep.episode_number}`}
                            checked={Boolean(selection[ep.id])}
                            disabled={pending || (!selection[ep.id] && selected.length >= 2000)}
                            onChange={(e) => {
                              const checked = e.target.checked;
                              setSelection((previous) => ({ ...previous, [ep.id]: checked }));
                            }}
                            className="mr-3"
                          />
                        )}
                        <span className="mr-2 font-mono text-xs text-slate-400">
                          E{String(ep.episode_number).padStart(2, '0')}
                        </span>
                        <span className="text-slate-100">{ep.name || 'Untitled'}</span>
                      </div>
                      <div className="flex flex-wrap items-center gap-2 text-xs text-slate-400">
                        {ep.air_date && <span>{ep.air_date}</span>}
                        {ep.runtime_minutes != null && ep.runtime_minutes > 0 && (
                          <span>{ep.runtime_minutes}m</span>
                        )}
                        {canMark && isRegularSeason && (
                          <button
                            type="button"
                            disabled={pending || !hydrated}
                            onClick={() => onMarkUpToEpisode(ep.id)}
                            aria-label={`Mark watched up to S${season.season_number}E${ep.episode_number}`}
                            className="rounded-lg border border-slate-700 px-2.5 py-1 text-slate-300 transition hover:border-emerald-400/50 hover:text-emerald-200 disabled:opacity-50"
                          >
                            Mark watched up to here
                          </button>
                        )}
                        {canMark &&
                          (watched ? (
                            <span
                              data-testid="episode-watched"
                              className="rounded-full border border-emerald-500/40 bg-emerald-500/10 px-2 py-0.5 text-emerald-200"
                            >
                              ✓ Watched
                            </span>
                          ) : (
                            <button
                              type="button"
                              disabled={pending}
                              onClick={() => onMarkEpisode(ep.id)}
                              aria-label={`Mark S${season.season_number}E${ep.episode_number} watched`}
                              className="rounded-lg border border-slate-700 px-2.5 py-1 text-slate-200 transition hover:border-sky-400/50 hover:text-sky-200 disabled:opacity-50"
                            >
                              Mark watched
                            </button>
                          ))}
                      </div>
                    </li>
                  );
                })}
              </ul>
            )}
          </div>
        );
      })}
    </div>
  );
}

function AvailabilitySection({
  offers,
  region,
  refreshedAt,
}: {
  offers: AvailabilityOffer[];
  region: string;
  refreshedAt?: string;
}) {
  const included = offers.filter(
    (o) => o.offer_type === 'flatrate' || o.offer_type === 'ads' || o.offer_type === 'free',
  );
  const transactional = offers.filter(
    (o) => o.offer_type === 'rent' || o.offer_type === 'buy',
  );

  function renderOfferBadge(offer: AvailabilityOffer) {
    const label = `${offer.provider_name} (${formatOfferType(offer.offer_type)})`;
    const badgeClass = offer.is_stale
      ? 'border-amber-500/40 bg-amber-500/10 text-amber-200'
      : 'border-sky-500/40 bg-sky-500/10 text-sky-200';

    if (isSafeHTTPSLink(offer.source_link)) {
      return (
        <a
          key={`${offer.provider_id}-${offer.offer_type}-${offer.tmdb_provider_id}`}
          href={offer.source_link}
          target="_blank"
          rel="noopener noreferrer"
          className={`inline-flex items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium transition hover:brightness-110 ${badgeClass}`}
        >
          <span>{label}</span>
          {offer.is_stale && <span className="text-[10px] opacity-80">(stale)</span>}
        </a>
      );
    }

    return (
      <span
        key={`${offer.provider_id}-${offer.offer_type}-${offer.tmdb_provider_id}`}
        className={`inline-flex items-center gap-1.5 rounded-full border px-3 py-1 text-xs font-medium ${badgeClass}`}
      >
        <span>{label}</span>
        {offer.is_stale && <span className="text-[10px] opacity-80">(stale)</span>}
      </span>
    );
  }

  return (
    <section className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-base font-semibold text-white">
          Where to Watch ({region})
        </h3>
        {refreshedAt && (
          <span
            data-testid="availability-refreshed-at"
            className="text-xs text-slate-400"
          >
            Refreshed: {refreshedAt}
          </span>
        )}
      </div>

      {offers.length === 0 ? (
        <p className="mt-3 text-sm text-slate-400">
          No regional streaming or purchase offers cached for {region}.
        </p>
      ) : (
        <div className="mt-4 space-y-4">
          {included.length > 0 && (
            <div>
              <h4 className="text-xs font-medium uppercase tracking-wide text-slate-400">
                Streaming &amp; Subscriptions
              </h4>
              <div className="mt-2 flex flex-wrap gap-2">
                {included.map(renderOfferBadge)}
              </div>
            </div>
          )}

          {transactional.length > 0 && (
            <div>
              <h4 className="text-xs font-medium uppercase tracking-wide text-slate-400">
                Rent &amp; Buy
              </h4>
              <div className="mt-2 flex flex-wrap gap-2">
                {transactional.map(renderOfferBadge)}
              </div>
            </div>
          )}
        </div>
      )}
    </section>
  );
}

const OVERRIDE_OPTIONS = [
  'want_to_watch',
  'watching',
  'caught_up',
  'completed',
  'paused',
  'dropped',
] as const;

function entryToBody(entry: LibraryItem | null): PutLibraryBody {
  if (!entry) {
    return {};
  }
  return {
    in_watchlist: entry.in_watchlist,
    favorite: entry.favorite,
    status_override: entry.status_override
      ? (entry.status_override as PutLibraryBody['status_override'])
      : undefined,
    rating: entry.rating ?? undefined,
    notes: entry.notes,
    dismissed: Boolean(entry.dismissed_at),
  };
}

function TrackingPanel({
  title,
  entry,
  pending,
  error,
  onChange,
  onMarkMovie,
}: {
  title: TitleDetail;
  entry: LibraryItem | null;
  pending: boolean;
  error: string | null;
  onChange: (patch: Partial<PutLibraryBody>) => void;
  onMarkMovie: () => void;
}) {
  const inWatchlist = entry?.in_watchlist ?? false;
  const favorite = entry?.favorite ?? false;
  const dismissed = Boolean(entry?.dismissed_at);
  const override = entry?.status_override ?? '';
  const derivedLabel = STATUS_LABELS[entry?.derived_status ?? 'none'] ?? 'Untracked';

  return (
    <section
      aria-label="Library tracking"
      className="space-y-4 rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h3 className="text-base font-semibold text-white">Your library</h3>
        <div className="flex items-center gap-2">
          <StatusBadge status={entry?.status ?? 'none'} />
          {entry && <span className="text-xs text-slate-400">{progressSummary(entry)}</span>}
        </div>
      </div>

      {error && <ErrorAlert message={error} />}

      <div className="flex flex-wrap items-center gap-3">
        <button
          type="button"
          aria-pressed={inWatchlist}
          disabled={pending}
          onClick={() => onChange({ in_watchlist: !inWatchlist })}
          className={`rounded-lg px-3 py-1.5 text-sm font-medium ring-1 ring-inset transition disabled:opacity-60 ${inWatchlist ? 'bg-sky-500/20 text-sky-200 ring-sky-400/40' : 'text-slate-200 ring-slate-700 hover:bg-slate-800'}`}
        >
          {inWatchlist ? 'In watchlist' : 'Add to watchlist'}
        </button>
        <button
          type="button"
          aria-pressed={favorite}
          disabled={pending}
          onClick={() => onChange({ favorite: !favorite })}
          className={`rounded-lg px-3 py-1.5 text-sm font-medium ring-1 ring-inset transition disabled:opacity-60 ${favorite ? 'bg-amber-500/20 text-amber-200 ring-amber-400/40' : 'text-slate-200 ring-slate-700 hover:bg-slate-800'}`}
        >
          {favorite ? '★ Favorite' : '☆ Favorite'}
        </button>
        <button
          type="button"
          aria-pressed={dismissed}
          disabled={pending}
          onClick={() => onChange({ dismissed: !dismissed })}
          className={`rounded-lg px-3 py-1.5 text-sm font-medium ring-1 ring-inset transition disabled:opacity-60 ${dismissed ? 'bg-rose-500/20 text-rose-200 ring-rose-400/40' : 'text-slate-200 ring-slate-700 hover:bg-slate-800'}`}
        >
          {dismissed ? 'Dismissed' : 'Dismiss'}
        </button>
        {title.type === 'movie' && (
          <button
            type="button"
            disabled={pending}
            onClick={onMarkMovie}
            className="rounded-lg bg-emerald-500/20 px-3 py-1.5 text-sm font-medium text-emerald-200 ring-1 ring-inset ring-emerald-400/40 transition hover:bg-emerald-500/30 disabled:opacity-60"
          >
            {entry?.progress.movie_watched ? 'Mark watched again' : 'Mark watched'}
          </button>
        )}
      </div>

      <div className="grid gap-4 sm:grid-cols-2">
        <label className="text-xs text-slate-300">
          Rating
          <select
            value={entry?.rating ?? ''}
            disabled={pending}
            onChange={(e) =>
              onChange({ rating: e.target.value ? Number(e.target.value) : undefined })
            }
            className="mt-1 block w-full rounded-md border border-slate-700 bg-slate-950 px-2 py-1.5 text-sm text-white"
          >
            <option value="">No rating</option>
            {Array.from({ length: 10 }, (_, i) => i + 1).map((n) => (
              <option key={n} value={n}>
                {n}
              </option>
            ))}
          </select>
        </label>
        <label className="text-xs text-slate-300">
          Status
          <select
            value={override}
            disabled={pending}
            onChange={(e) =>
              onChange({
                status_override: e.target.value
                  ? (e.target.value as PutLibraryBody['status_override'])
                  : undefined,
              })
            }
            className="mt-1 block w-full rounded-md border border-slate-700 bg-slate-950 px-2 py-1.5 text-sm text-white"
          >
            <option value="">Automatic ({derivedLabel})</option>
            {OVERRIDE_OPTIONS.map((o) => (
              <option key={o} value={o}>
                {STATUS_LABELS[o]}
              </option>
            ))}
          </select>
        </label>
      </div>
    </section>
  );
}

export function TitleDetailPage({ titleId }: { titleId: string }) {
  const offline = useOffline();
  const detailQuery = useQuery({
    queryKey: ['title-detail', titleId],
    queryFn: ({ signal }) => getTitleDetails(titleId, undefined, signal),
    retry: false,
    refetchInterval: (query) => {
      const data = query.state.data;
      if (!data) {
        return false;
      }
      // Poll only while actively hydrating (or pending while online); stop immediately
      // once complete, stale, failed, or offline.
      if (
        data.hydration_status === 'hydrating' ||
        (data.hydration_status === 'pending' && !data.offline)
      ) {
        return 2000;
      }
      return false;
    },
  });

  const profileId = useActiveProfileId();
  const invalidate = useInvalidateTracking();
  const [actionError, setActionError] = useState<string | null>(null);
  const [watchedDate, setWatchedDate] = useState<string>('');
  const [undoState, setUndoState] = useState<{
    eventIds: string[];
    undoBatchId?: string;
    message: string;
    undone: boolean;
  } | null>(null);
  const [undoError, setUndoError] = useState<string | null>(null);
  const requestGenRef = useRef(0);

  // Scope batch date, error, undo state, and in-flight responses strictly to the active profile and title.
  useEffect(() => {
    requestGenRef.current += 1;
    setActionError(null);
    setWatchedDate('');
    setUndoState(null);
    setUndoError(null);
  }, [profileId, titleId]);

  const libraryQuery = useQuery({
    queryKey: ['library-entry', profileId, titleId],
    queryFn: ({ signal }) => getLibraryEntry(profileId as string, titleId, signal),
    enabled: Boolean(profileId),
    retry: false,
  });
  const entry = libraryQuery.data ?? null;

  const trackMutation = useMutation({
    mutationFn: (req: { gen: number; action: () => Promise<unknown> }) => req.action(),
    onSuccess: (_data, req) => {
      if (requestGenRef.current === req.gen) {
        setActionError(null);
      }
      return invalidate();
    },
    onError: (err, req) => {
      if (requestGenRef.current === req.gen) {
        setActionError(errorMessage(err, 'Update failed.'));
      }
    },
  });

  const undoMutation = useMutation({
    mutationFn: (target: { gen: number; profileId: string; undoBatchId?: string; eventIds: string[] }) =>
      batchVoidHistory(
        target.profileId,
        target.undoBatchId
          ? { undo_batch_id: target.undoBatchId }
          : { event_ids: target.eventIds },
      ),
    onSuccess: (_data, target) => {
      if (requestGenRef.current === target.gen) {
        setUndoError(null);
        setUndoState((prev) => (prev ? { ...prev, undone: true } : null));
      }
      return invalidate();
    },
    onError: (err, target) => {
      if (requestGenRef.current === target.gen) {
        setUndoError(errorMessage(err, 'Undo failed.'));
      }
    },
  });

  const trackingPending =
    offline ||
    !libraryQuery.isSuccess ||
    libraryQuery.isFetching ||
    trackMutation.isPending ||
    undoMutation.isPending;
  const libraryError = libraryQuery.isError && !libraryQuery.data
    ? errorMessage(libraryQuery.error, 'Failed to load library tracking.')
    : null;

  function changeEntry(patch: Partial<PutLibraryBody>) {
    if (!profileId || trackingPending) {
      return;
    }
    const gen = requestGenRef.current;
    const body: PutLibraryBody = { ...entryToBody(entry), ...patch };
    trackMutation.mutate({ gen, action: () => putLibraryEntry(profileId, titleId, body) });
  }

  function markEpisode(episodeId: string) {
    if (!profileId) {
      return;
    }
    const gen = requestGenRef.current;
    trackMutation.mutate({
      gen,
      action: () => createHistoryEvent(profileId, { title_id: titleId, episode_id: episodeId }),
    });
  }

  function markMovie() {
    if (!profileId) {
      return;
    }
    const gen = requestGenRef.current;
    trackMutation.mutate({
      gen,
      action: () => createHistoryEvent(profileId, { title_id: titleId }),
    });
  }

  function markBatch(body: Omit<BatchHistoryBody, 'title_id'>) {
    if (!profileId) {
      return;
    }
    const gen = requestGenRef.current;
    setUndoError(null);
    const trimmedDate = watchedDate.trim();
    const payload: BatchHistoryBody = {
      ...body,
      title_id: titleId,
      ...(trimmedDate ? { watched_date: trimmedDate } : {}),
    };
    trackMutation.mutate({
      gen,
      action: async () => {
        const res: BatchHistoryResponse = await batchHistory(profileId, payload);
        const createdIds = res.created_event_ids ?? [];
        if (requestGenRef.current === gen && createdIds.length > 0) {
          setUndoState({
            eventIds: createdIds,
            undoBatchId: res.undo_batch_id || undefined,
            message: `Marked ${createdIds.length} episode${createdIds.length === 1 ? '' : 's'} watched.`,
            undone: false,
          });
        }
        return res;
      },
    });
  }

  if (detailQuery.isPending && !offline) {
    return (
      <div className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 text-sm text-slate-300">
        Loading title details...
      </div>
    );
  }

  if (!detailQuery.data) {
    return (
      <div className="space-y-4">
        <Link
          to="/discover"
          className="inline-flex text-sm font-medium text-sky-400 hover:text-sky-300"
        >
          ← Back to Discover
        </Link>
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-sm text-rose-200"
        >
          {detailQuery.error instanceof ApiError
            ? detailQuery.error.detail
            : offline ? 'This title has not been cached for offline viewing.' : 'Failed to load title details.'}
        </div>
      </div>
    );
  }

  const title = detailQuery.data;
  const aliases = title.aliases ?? [];
  const genres = title.genres ?? [];
  const seasons = title.seasons ?? [];
  const availability = title.availability ?? [];
  const statusLabel = formatSeriesStatus(title.series_status);
  const watchedIds = new Set(entry?.watched_episode_ids ?? []);
  const episodesHydrated = Boolean(title.episodes_fetched_at);
  const libraryReady = !profileId || libraryQuery.isSuccess;
  const libraryProvisionalFallback =
    Boolean(profileId) &&
    !libraryQuery.isSuccess &&
    (libraryQuery.isError || libraryQuery.fetchStatus === 'paused');

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Link
          to="/discover"
          className="inline-flex text-sm font-medium text-sky-400 hover:text-sky-300"
        >
          ← Back to Discover
        </Link>
        <HydrationBadge
          status={title.hydration_status}
          episodesFetchedAt={title.episodes_fetched_at}
          episodesStale={title.episodes_stale}
        />
      </div>

      {(title.offline || title.stale || title.warning) && (
        <div
          role="status"
          data-testid="detail-stale-banner"
          className="rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm text-amber-200"
        >
          <span className="font-semibold">
            {title.offline ? 'Offline / cached data: ' : 'Stale data notice: '}
          </span>
          {title.warning ?? 'Some cached metadata or availability may be stale.'}
        </div>
      )}

      <section className="flex flex-col gap-6 rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm sm:flex-row">
        {title.poster_url ? (
          <img
            src={title.poster_url}
            alt={`${title.title} poster`}
            className="h-72 w-48 shrink-0 rounded-xl border border-slate-800 bg-slate-950 object-cover"
          />
        ) : (
          <div className="flex h-72 w-48 shrink-0 items-center justify-center rounded-xl border border-slate-800 bg-slate-950 text-xs text-slate-500">
            No cached poster
          </div>
        )}

        <div className="min-w-0 flex-1 space-y-3">
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <span className="rounded-md border border-slate-700 bg-slate-800 px-2 py-0.5 font-medium uppercase text-sky-300">
              {title.type === 'tv' ? 'TV Series' : 'Movie'}
            </span>
            {title.release_year && (
              <span className="text-slate-300">{title.release_year}</span>
            )}
            {title.runtime_minutes != null && title.runtime_minutes > 0 && (
              <span className="text-slate-400">{title.runtime_minutes} min</span>
            )}
            {statusLabel && (
              <span className="rounded-full border border-slate-700 px-2.5 py-0.5 text-slate-300">
                {statusLabel}
              </span>
            )}
            {title.vote_average != null && title.vote_average > 0 && (
              <span className="text-amber-300">
                ★ {title.vote_average.toFixed(1)}
              </span>
            )}
          </div>

          <div>
            <h2 className="text-2xl font-bold text-white">{title.title}</h2>
            {title.original_title && title.original_title !== title.title && (
              <p className="mt-0.5 text-sm text-slate-400">{title.original_title}</p>
            )}
          </div>

          {title.tagline && (
            <p className="text-sm italic text-slate-400">&ldquo;{title.tagline}&rdquo;</p>
          )}

          {genres.length > 0 && (
            <div className="flex flex-wrap gap-1.5">
              {genres.map((g) => (
                <span
                  key={g}
                  className="rounded-full border border-slate-700 bg-slate-800/80 px-2.5 py-0.5 text-xs text-slate-200"
                >
                  {g}
                </span>
              ))}
            </div>
          )}

          <p className="text-sm leading-6 text-slate-200">
            {title.overview || 'No synopsis available.'}
          </p>

          {aliases.length > 0 && (
            <div className="pt-2">
              <h3 className="text-xs font-medium uppercase tracking-wide text-slate-400">
                Localized &amp; Alternative Titles
              </h3>
              <ul className="mt-1.5 flex flex-wrap gap-1.5">
                {aliases.map((a, idx) => (
                  <li
                    key={`${a.alias}-${idx}`}
                    className="rounded-md border border-slate-800 bg-slate-950/70 px-2 py-0.5 text-xs text-slate-300"
                  >
                    {a.alias}
                    {a.language_tag ? (
                      <span className="ml-1 text-slate-500">({a.language_tag})</span>
                    ) : null}
                  </li>
                ))}
              </ul>
            </div>
          )}

          <div className="pt-1 text-xs text-slate-500">
            Metadata fetched: {title.metadata_refreshed_at ?? title.fetched_at}
          </div>
        </div>
      </section>

      {profileId && (
        <TrackingPanel
          title={title}
          entry={entry}
          pending={trackingPending}
          error={actionError ?? libraryError}
          onChange={changeEntry}
          onMarkMovie={markMovie}
        />
      )}

      <AvailabilitySection
        offers={availability}
        region={title.region}
        refreshedAt={title.availability_refreshed_at}
      />

      {title.type === 'tv' && (
        <section className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm">
          <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-base font-semibold text-white">
              Seasons &amp; Episodes
              {title.season_count != null && title.season_count > 0
                ? ` (${title.season_count} season${title.season_count === 1 ? '' : 's'})`
                : ''}
            </h3>
            <div className="flex flex-wrap items-center gap-2">
              {profileId && (
                <>
                  <label className="flex items-center gap-1.5 text-xs text-slate-300">
                    <span>Watched date (blank = today)</span>
                    <input
                      type="date"
                      aria-label="Watched date"
                      value={watchedDate}
                      disabled={trackingPending}
                      onChange={(e) => setWatchedDate(e.target.value)}
                      className="rounded-lg border border-slate-700 bg-slate-950 px-2 py-1 text-xs text-white"
                    />
                  </label>
                  <button
                    type="button"
                    disabled={trackingPending || !episodesHydrated}
                    onClick={() => markBatch({ scope: 'all_released' })}
                    className="rounded-lg bg-emerald-500/20 px-3 py-1.5 text-xs font-medium text-emerald-200 ring-1 ring-inset ring-emerald-400/40 transition hover:bg-emerald-500/30 disabled:opacity-50"
                  >
                    Mark all released watched
                  </button>
                </>
              )}
              <HydrationBadge
                status={title.hydration_status}
                episodesFetchedAt={title.episodes_fetched_at}
              />
            </div>
          </div>

          {undoState && (
            <div className="mb-4">
              <BulkUndoBanner
                message={undoState.message}
                eventCount={undoState.eventIds.length}
                undoing={undoMutation.isPending}
                undone={undoState.undone}
                error={undoError}
                onUndo={() => {
                  if (!profileId) {
                    return;
                  }
                  undoMutation.mutate({
                    gen: requestGenRef.current,
                    profileId,
                    undoBatchId: undoState.undoBatchId,
                    eventIds: undoState.eventIds,
                  });
                }}
                onDismiss={() => {
                  setUndoState(null);
                  setUndoError(null);
                }}
              />
            </div>
          )}

          {seasons.length === 0 ? (
            <p className="text-sm text-slate-400">
              {title.hydration_status === 'hydrating'
                ? 'Fetching season and episode details in the background...'
                : 'No episodes cached yet.'}
            </p>
          ) : (
            <SeasonAccordion
              key={`${profileId ?? 'anon'}/${titleId}`}
              seasons={seasons}
              watchedIds={watchedIds}
              lastWatchedSeasonNumber={entry?.last_watched_season_number}
              asOfDate={entry?.as_of_date}
              libraryReady={libraryReady}
              libraryProvisionalFallback={libraryProvisionalFallback}
              canMark={Boolean(profileId)}
              hydrated={episodesHydrated}
              pending={trackingPending}
              onMarkEpisode={markEpisode}
              onMarkSelected={(ids) => markBatch({ scope: 'selected', episode_ids: ids })}
              onMarkSeason={(n) => markBatch({ scope: 'season', season_number: n })}
              onMarkUpToEpisode={(epId) => markBatch({ scope: 'up_to_episode', episode_id: epId })}
            />
          )}
        </section>
      )}

      <footer className="space-y-1 border-t border-slate-800/80 pt-3 text-xs text-slate-500">
        <p>{title.attribution.tmdb_notice}</p>
        <p>{title.attribution.justwatch_notice}</p>
      </footer>
    </div>
  );
}
