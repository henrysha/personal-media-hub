import { useMutation, useQuery } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import {
  createHistoryEvent,
  getHome,
  type LibraryItem,
  type NewlyAiredEpisode,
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
  const profileId = useActiveProfileId();
  const invalidate = useInvalidateTracking();

  const homeQuery = useQuery({
    queryKey: ['home', profileId],
    queryFn: ({ signal }) => getHome(profileId as string, signal),
    enabled: Boolean(profileId),
    retry: false,
  });

  const markMutation = useMutation({
    mutationFn: (body: { title_id: string; episode_id?: string }) =>
      createHistoryEvent(profileId as string, body),
    onSuccess: () => invalidate(),
  });

  const continueItems = homeQuery.data?.continue_watching ?? [];
  const newlyAired = homeQuery.data?.newly_aired ?? [];
  const upcomingRenewals: UpcomingRenewal[] = homeQuery.data?.upcoming_renewals ?? [];

  return (
    <div className="space-y-8">
      <h2 className="text-xl font-semibold text-white">Home</h2>

      {markMutation.isError && (
        <ErrorAlert message={errorMessage(markMutation.error, 'Failed to mark watched.')} />
      )}
      {homeQuery.isError && (
        <ErrorAlert message={errorMessage(homeQuery.error, 'Failed to load Home.')} />
      )}
      {homeQuery.isPending && profileId && (
        <p className="text-sm text-slate-400">Loading your shows...</p>
      )}

      {homeQuery.isSuccess && (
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
                    pending={markMutation.isPending}
                    onMark={(body) => markMutation.mutate(body)}
                  />
                ))}
              </ul>
            )}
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
                    pending={markMutation.isPending}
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
