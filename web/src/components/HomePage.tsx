import { useOffline } from '../offline/connection';
import { useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import {
  createHistoryEvent,
  getHome,
  getRecommendations,
  putLibraryEntry,
  type LibraryItem,
  type NewlyAiredEpisode,
  type RecommendationItem,
  type UpcomingRenewal,
} from '../api/client';
import { formatMoneyMinor } from './SubscriptionsPage';
import { useActiveProfileId, useInvalidateTracking } from '../hooks/useLibrary';
import {
  ErrorAlert,
  Poster,
  StatusBadge,
  errorMessage,
  formatEpisodeCode,
  progressSummary,
} from './libraryUi';

function ContinueCard({
  item,
  onMark,
  pending,
}: {
  item: LibraryItem;
  onMark: (body: { title_id: string; episode_id?: string }) => void;
  pending: boolean;
}) {
  const next = item.next_episode;
  return (
    <li
      data-testid="continue-card"
      className="flex gap-4 rounded-2xl border border-slate-800 bg-slate-900/60 p-4"
    >
      <Poster url={item.poster_url} title={item.title} />
      <div className="min-w-0 flex-1 space-y-2">
        <div className="flex flex-wrap items-center gap-2">
          <Link
            to="/titles/$titleId"
            params={{ titleId: item.title_id }}
            className="text-base font-semibold text-white hover:text-sky-300"
          >
            {item.title}
          </Link>
          <StatusBadge status={item.status} />
        </div>
        <p className="text-xs text-slate-400">{progressSummary(item)}</p>
        {next ? (
          <p className="text-sm text-slate-200">
            Next: {formatEpisodeCode(next.season_number, next.episode_number)}
            {next.name ? ` · ${next.name}` : ''}
          </p>
        ) : null}
        {next || item.type === 'movie' ? (
          <button
            type="button"
            disabled={pending}
            onClick={() =>
              onMark(
                next
                  ? { title_id: item.title_id, episode_id: next.episode_id }
                  : { title_id: item.title_id },
              )
            }
            className="rounded-lg bg-sky-500/20 px-3 py-1.5 text-xs font-medium text-sky-200 ring-1 ring-inset ring-sky-400/40 transition hover:bg-sky-500/30 disabled:opacity-60"
          >
            {next
              ? `Mark ${formatEpisodeCode(next.season_number, next.episode_number)} watched`
              : 'Mark watched'}
          </button>
        ) : null}
      </div>
    </li>
  );
}

function RecommendationCard({
  item,
  pending,
  onAddWatchlist,
  onDismiss,
}: {
  item: RecommendationItem;
  pending: boolean;
  onAddWatchlist: (titleId: string) => void;
  onDismiss: (titleId: string) => void;
}) {
  const providerNames = Array.from(
    new Set((item.entitled_offers ?? []).map((o) => o.provider_name)),
  );

  return (
    <li
      data-testid="recommendation-card"
      className="flex gap-4 rounded-2xl border border-slate-800 bg-slate-900/60 p-4"
    >
      <Poster url={item.poster_url} title={item.title} />
      <div className="min-w-0 flex-1 space-y-2">
        <div className="flex flex-wrap items-center gap-2">
          <Link
            to="/titles/$titleId"
            params={{ titleId: item.title_id }}
            className="text-base font-semibold text-white hover:text-sky-300"
          >
            {item.title}
          </Link>
          <span className="rounded-md border border-slate-700 bg-slate-800 px-1.5 py-0.5 text-[10px] font-medium uppercase text-sky-300">
            {item.type === 'tv' ? 'TV' : 'Movie'}
          </span>
          {item.release_year && (
            <span className="text-xs text-slate-400">{item.release_year}</span>
          )}
          {item.runtime_minutes && (
            <span className="text-xs text-slate-400">{item.runtime_minutes}m</span>
          )}
        </div>

        {/* Rule-based human-readable reasons (never raw scores) */}
        {(item.reasons ?? []).length > 0 && (
          <div className="flex flex-wrap gap-1.5">
            {(item.reasons ?? []).map((reason) => (
              <span
                key={reason}
                data-testid="recommendation-reason"
                className="rounded-full bg-sky-500/15 px-2.5 py-0.5 text-[11px] font-medium text-sky-200 ring-1 ring-inset ring-sky-400/30"
              >
                {reason}
              </span>
            ))}
          </div>
        )}

        {/* Availability badges */}
        <div className="flex flex-wrap items-center gap-1.5">
          {providerNames.map((name) => (
            <span
              key={name}
              data-testid="recommendation-provider"
              className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-[11px] font-medium text-emerald-300 ring-1 ring-inset ring-emerald-500/30"
            >
              {name}
            </span>
          ))}
          {item.availability_stale && (
            <span
              data-testid="recommendation-stale"
              className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[11px] text-amber-300 ring-1 ring-inset ring-amber-500/30"
            >
              Stale availability
            </span>
          )}
        </div>

        {/* Quick actions */}
        <div className="flex flex-wrap items-center gap-2 pt-1">
          <Link
            to="/titles/$titleId"
            params={{ titleId: item.title_id }}
            className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs font-medium text-slate-200 transition hover:border-sky-400/50 hover:text-sky-200"
          >
            Details
          </Link>
          <button
            type="button"
            disabled={pending || item.in_watchlist}
            onClick={() => onAddWatchlist(item.title_id)}
            className="rounded-lg bg-sky-500/20 px-2.5 py-1 text-xs font-medium text-sky-200 ring-1 ring-inset ring-sky-400/40 transition hover:bg-sky-500/30 disabled:opacity-60"
          >
            {item.in_watchlist ? 'In watchlist' : 'Add to watchlist'}
          </button>
          <button
            type="button"
            disabled={pending}
            onClick={() => onDismiss(item.title_id)}
            className="rounded-lg border border-slate-700 px-2.5 py-1 text-xs font-medium text-slate-400 transition hover:border-rose-400/50 hover:text-rose-200 disabled:opacity-60"
          >
            Dismiss
          </button>
        </div>
      </div>
    </li>
  );
}

function NewlyAiredRow({
  ep,
  onMark,
  pending,
}: {
  ep: NewlyAiredEpisode;
  onMark: (body: { title_id: string; episode_id: string }) => void;
  pending: boolean;
}) {
  return (
    <li
      data-testid="newly-aired-row"
      className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-800 bg-slate-900/60 px-4 py-3"
    >
      <div className="min-w-0">
        <Link
          to="/titles/$titleId"
          params={{ titleId: ep.title_id }}
          className="text-sm font-semibold text-white hover:text-sky-300"
        >
          {ep.title}
        </Link>
        <p className="text-xs text-slate-400">
          {formatEpisodeCode(ep.season_number, ep.episode_number)}
          {ep.episode_name ? ` · ${ep.episode_name}` : ''} · aired {ep.air_date}
        </p>
      </div>
      <button
        type="button"
        disabled={pending}
        onClick={() => onMark({ title_id: ep.title_id, episode_id: ep.episode_id })}
        className="rounded-lg border border-slate-700 px-3 py-1.5 text-xs font-medium text-slate-200 transition hover:border-sky-400/50 hover:text-sky-200 disabled:opacity-60"
      >
        Mark watched
      </button>
    </li>
  );
}

export function HomePage() {
  const offline = useOffline();
  const profileId = useActiveProfileId();
  const invalidate = useInvalidateTracking();
  const [rewatch, setRewatch] = useState(false);

  const homeQuery = useQuery({
    queryKey: ['home', profileId],
    queryFn: ({ signal }) => getHome(profileId as string, signal),
    enabled: Boolean(profileId),
    retry: false,
  });

  const recsQuery = useQuery({
    queryKey: ['recommendations', profileId, rewatch],
    queryFn: ({ signal }) =>
      getRecommendations(profileId as string, { rewatch, limit: 8 }, signal),
    enabled: Boolean(profileId),
    retry: false,
  });

  const markMutation = useMutation({
    mutationFn: (body: { title_id: string; episode_id?: string }) =>
      createHistoryEvent(profileId as string, body),
    onSuccess: () => invalidate(),
  });

  const libraryActionMutation = useMutation({
    mutationFn: ({
      titleId,
      body,
    }: {
      titleId: string;
      body: { in_watchlist?: boolean; dismissed?: boolean };
    }) => putLibraryEntry(profileId as string, titleId, body),
    onSuccess: () => invalidate(),
  });

  const continueItems = homeQuery.data?.continue_watching ?? [];
  const newlyAired = homeQuery.data?.newly_aired ?? [];
  const upcomingRenewals: UpcomingRenewal[] = homeQuery.data?.upcoming_renewals ?? [];
  const recsData = recsQuery.data;
  const recItems = recsData?.items ?? [];
  const staleRecItems = recsData?.stale_items ?? [];

  return (
    <div className="space-y-8">
      <h2 className="text-xl font-semibold text-white">Home</h2>

      {markMutation.isError && (
        <ErrorAlert message={errorMessage(markMutation.error, 'Failed to mark watched.')} />
      )}
      {libraryActionMutation.isError && (
        <ErrorAlert
          message={errorMessage(
            libraryActionMutation.error,
            'Failed to update library entry.',
          )}
        />
      )}
      {!offline && homeQuery.isError && !homeQuery.data && (
        <ErrorAlert message={errorMessage(homeQuery.error, 'Failed to load Home.')} />
      )}
      {!homeQuery.data && profileId && (offline || homeQuery.isPending) && (
        <p className="text-sm text-slate-400">
          {offline ? 'Your Home view has not been cached.' : 'Loading your shows...'}
        </p>
      )}

      {homeQuery.data && (
        <>
          <section aria-labelledby="continue-heading" className="space-y-3">
            <h3 id="continue-heading" className="text-base font-semibold text-white">
              Continue watching
            </h3>
            {continueItems.length === 0 ? (
              <p
                data-testid="continue-empty"
                className="rounded-xl border border-dashed border-slate-700 px-4 py-6 text-sm text-slate-400"
              >
                Nothing in progress. Mark an episode watched from a title page to
                start tracking it here.
              </p>
            ) : (
              <ul className="grid gap-4 md:grid-cols-2">
                {continueItems.map((item) => (
                  <ContinueCard
                    key={item.title_id}
                    item={item}
                    pending={offline || markMutation.isPending}
                    onMark={(body) => markMutation.mutate(body)}
                  />
                ))}
              </ul>
            )}
          </section>

          <section aria-labelledby="recommended-heading" className="space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <h3 id="recommended-heading" className="text-base font-semibold text-white">
                  Recommended tonight
                </h3>
                {recsData?.profile_kind === 'household' && (
                  <span className="rounded-full bg-indigo-500/15 px-2.5 py-0.5 text-xs font-medium text-indigo-300">
                    Household ({recsData.included_member_count} member
                    {recsData.included_member_count === 1 ? '' : 's'})
                  </span>
                )}
              </div>
              <label className="flex items-center gap-2 text-xs text-slate-300">
                <input
                  type="checkbox"
                  aria-label="Include rewatches"
                  checked={rewatch}
                  onChange={(e) => setRewatch(e.target.checked)}
                  className="h-3.5 w-3.5 rounded border-slate-600 bg-slate-950 text-sky-500 focus:ring-sky-400"
                />
                <span>Include rewatches</span>
              </label>
            </div>

            {recsData && recsData.locked_member_count > 0 && (
              <p
                data-testid="locked-members-notice"
                className="rounded-xl border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-200"
              >
                {recsData.locked_member_count} PIN-locked household member profile
                {recsData.locked_member_count === 1 ? ' is' : 's are'} excluded until unlocked.
              </p>
            )}

            {recsQuery.data && recItems.length === 0 && staleRecItems.length === 0 ? (
              <p
                data-testid="recommended-empty"
                className="rounded-xl border border-dashed border-slate-700 px-4 py-6 text-sm text-slate-400"
              >
                No recommendations ready yet. Browse{' '}
                <Link to="/discover" className="text-sky-300 underline">
                  Discover
                </Link>{' '}
                or add active subscriptions to build your personalized picks.
              </p>
            ) : recsQuery.data ? (
              <div className="space-y-4">
                {recItems.length > 0 && (
                  <ul className="grid gap-4 md:grid-cols-2">
                    {recItems.map((item) => (
                      <RecommendationCard
                        key={item.title_id}
                        item={item}
                        pending={offline || libraryActionMutation.isPending}
                        onAddWatchlist={(titleId) =>
                          libraryActionMutation.mutate({
                            titleId,
                            body: { in_watchlist: true },
                          })
                        }
                        onDismiss={(titleId) =>
                          libraryActionMutation.mutate({
                            titleId,
                            body: { dismissed: true },
                          })
                        }
                      />
                    ))}
                  </ul>
                )}

                {staleRecItems.length > 0 && (
                  <div data-testid="recommended-stale-section" className="space-y-2">
                    <p className="text-xs font-medium text-amber-200">
                      Needs availability refresh (cached offers expired)
                    </p>
                    <ul className="grid gap-4 md:grid-cols-2">
                      {staleRecItems.map((item) => (
                        <RecommendationCard
                          key={item.title_id}
                          item={item}
                          pending={offline || libraryActionMutation.isPending}
                          onAddWatchlist={(titleId) =>
                            libraryActionMutation.mutate({
                              titleId,
                              body: { in_watchlist: true },
                            })
                          }
                          onDismiss={(titleId) =>
                            libraryActionMutation.mutate({
                              titleId,
                              body: { dismissed: true },
                            })
                          }
                        />
                      ))}
                    </ul>
                  </div>
                )}
              </div>
            ) : null}
          </section>

          <section aria-labelledby="aired-heading" className="space-y-3">
            <h3 id="aired-heading" className="text-base font-semibold text-white">
              Newly aired episodes
            </h3>
            {newlyAired.length === 0 ? (
              <p
                data-testid="aired-empty"
                className="rounded-xl border border-dashed border-slate-700 px-4 py-6 text-sm text-slate-400"
              >
                No new unwatched episodes from the shows you track.
              </p>
            ) : (
              <ul className="space-y-2">
                {newlyAired.map((ep) => (
                  <NewlyAiredRow
                    key={ep.episode_id}
                    ep={ep}
                    pending={offline || markMutation.isPending}
                    onMark={(body) => markMutation.mutate(body)}
                  />
                ))}
              </ul>
            )}
          </section>
          <section aria-labelledby="renewals-heading" className="space-y-3">
            <div className="flex items-center justify-between gap-2">
              <h3 id="renewals-heading" className="text-base font-semibold text-white">
                Upcoming subscription renewals
              </h3>
              <Link
                to="/subscriptions"
                className="text-xs font-medium text-sky-300 hover:text-sky-200"
              >
                Manage subscriptions
              </Link>
            </div>
            {upcomingRenewals.length === 0 ? (
              <p
                data-testid="renewals-empty"
                className="rounded-xl border border-dashed border-slate-700 px-4 py-6 text-sm text-slate-400"
              >
                No upcoming subscription renewals in the next 60 days.
              </p>
            ) : (
              <ul className="space-y-2">
                {upcomingRenewals.map((r) => (
                  <li
                    key={r.subscription_id}
                    data-testid="upcoming-renewal-row"
                    className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-800 bg-slate-900/60 px-4 py-3"
                  >
                    <div>
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-sm font-semibold text-white">{r.name}</span>
                        {r.must_keep && (
                          <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-xs text-amber-300">
                            Must keep
                          </span>
                        )}
                      </div>
                      <p className="text-xs text-slate-400">
                        Renews {r.next_renewal_on} (
                        {r.days_until === 0
                          ? 'today'
                          : `in ${r.days_until} day${r.days_until === 1 ? '' : 's'}`}
                        ) · {r.billing_interval}
                      </p>
                    </div>
                    <div className="text-right">
                      <p className="text-sm font-semibold text-white">
                        {formatMoneyMinor(r.amount_minor, r.currency)}
                      </p>
                      {r.currency !== r.reporting_currency && (
                        <p className="text-xs text-slate-400">
                          ≈{' '}
                          {formatMoneyMinor(
                            r.reporting_amount_minor,
                            r.reporting_currency,
                          )}
                        </p>
                      )}
                    </div>
                  </li>
                ))}
              </ul>
            )}
          </section>
        </>
      )}
    </div>
  );
}
