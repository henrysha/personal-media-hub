import { useEffect, useState, type FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import {
  ApiError,
  fetchPosterStatuses,
  searchCatalog,
  type PosterStatusItem,
  type SearchHit,
  type SearchResponse,
} from '../api/client';

// 18 polls x 1s = 18s bounded window to accommodate queued downloads + 10s image timeout.
const MAX_POSTER_REFRESH_POLLS = 18;
const POSTER_REFRESH_INTERVAL_MS = 1000;

function PosterThumb({ hit }: { hit: SearchHit }) {
  if (hit.poster_url) {
    return (
      <img
        src={hit.poster_url}
        alt={`${hit.title} poster`}
        loading="lazy"
        className="h-36 w-24 shrink-0 rounded-lg border border-slate-800 bg-slate-950 object-cover"
      />
    );
  }
  return (
    <div
      aria-hidden="true"
      className="flex h-36 w-24 shrink-0 items-center justify-center rounded-lg border border-slate-800 bg-slate-950/90 px-2 text-center text-xs font-medium text-slate-500"
    >
      {hit.poster_pending ? 'Caching poster...' : 'No poster'}
    </div>
  );
}

export function DiscoverPage() {
  const queryClient = useQueryClient();
  const [inputValue, setInputValue] = useState('');
  const [submittedQuery, setSubmittedQuery] = useState('');

  const trimmedQuery = submittedQuery.trim();

  const searchQuery = useQuery({
    queryKey: ['catalog-search', trimmedQuery],
    queryFn: ({ signal }) => searchCatalog({ q: trimmedQuery }, signal),
    enabled: trimmedQuery.length > 0,
    retry: false,
  });

  const data = searchQuery.data;
  const results = data?.results ?? [];
  const hasPendingPosters = results.some(
    (hit) => Boolean(hit.poster_pending) && !hit.poster_url,
  );

  // Bounded local-only poster status polling by displayed title ID.
  // Never replays upstream TMDB searches and clears "Caching poster..." when the
  // bounded window expires or when prefetch finishes without a poster.
  useEffect(() => {
    if (!trimmedQuery || !hasPendingPosters) {
      return;
    }

    let cancelled = false;
    let attempts = 0;
    let timerId: ReturnType<typeof setTimeout> | undefined;
    let activeController: AbortController | null = null;

    function getPendingIds(): string[] {
      const cached = queryClient.getQueryData<SearchResponse>([
        'catalog-search',
        trimmedQuery,
      ]);
      return (cached?.results ?? [])
        .filter((hit) => Boolean(hit.poster_pending) && !hit.poster_url)
        .map((hit) => hit.id);
    }

    function clearRemainingPending() {
      queryClient.setQueryData<SearchResponse>(
        ['catalog-search', trimmedQuery],
        (prev) => {
          if (!prev) {
            return prev;
          }
          return {
            ...prev,
            results: (prev.results ?? []).map((hit) =>
              hit.poster_pending ? { ...hit, poster_pending: false } : hit,
            ),
          };
        },
      );
    }

    async function pollPosterStatuses() {
      const pendingIds = getPendingIds();
      if (cancelled || pendingIds.length === 0) {
        return;
      }
      attempts += 1;
      activeController = new AbortController();

      try {
        const statusResp = await fetchPosterStatuses(
          pendingIds,
          activeController.signal,
        );
        if (cancelled) {
          return;
        }

        const statusById = new Map<string, PosterStatusItem>();
        for (const item of statusResp.posters ?? []) {
          statusById.set(item.title_id, item);
        }

        const expired = attempts >= MAX_POSTER_REFRESH_POLLS;
        let stillPending = false;

        queryClient.setQueryData<SearchResponse>(
          ['catalog-search', trimmedQuery],
          (prev) => {
            if (!prev) {
              return prev;
            }
            const nextResults = (prev.results ?? []).map((hit) => {
              const st = statusById.get(hit.id);
              if (!st) {
                if (hit.poster_pending && !hit.poster_url) {
                  if (expired) {
                    return { ...hit, poster_pending: false };
                  }
                  stillPending = true;
                }
                return hit;
              }
              const nextPosterURL = st.poster_url ?? hit.poster_url;
              const nextPending =
                !expired && !nextPosterURL && Boolean(st.poster_pending);
              if (nextPending) {
                stillPending = true;
              }
              return {
                ...hit,
                poster_url: nextPosterURL,
                poster_pending: nextPending,
              };
            });
            return { ...prev, results: nextResults };
          },
        );

        if (stillPending && !expired && !cancelled) {
          timerId = setTimeout(
            () => void pollPosterStatuses(),
            POSTER_REFRESH_INTERVAL_MS,
          );
        }
      } catch {
        if (!cancelled) {
          clearRemainingPending();
        }
      }
    }

    timerId = setTimeout(
      () => void pollPosterStatuses(),
      POSTER_REFRESH_INTERVAL_MS,
    );

    return () => {
      cancelled = true;
      if (timerId !== undefined) {
        clearTimeout(timerId);
      }
      activeController?.abort();
    };
  }, [trimmedQuery, hasPendingPosters, queryClient]);

  function handleSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setSubmittedQuery(inputValue.trim());
  }

  return (
    <div className="space-y-6">
      <section className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <div>
            <h2 className="text-xl font-semibold text-white">Discover</h2>
            <p className="mt-1 text-sm text-slate-400">
              Search movies and TV series in English, Korean (e.g. 오징어 게임, 킹덤), or short titles (e.g. Up).
            </p>
          </div>
          {data && (
            <span className="rounded-full border border-slate-700 bg-slate-800/70 px-2.5 py-0.5 text-xs text-slate-300">
              Region: {data.region}
            </span>
          )}
        </div>

        <form onSubmit={handleSubmit} className="mt-4 flex flex-col gap-3 sm:flex-row">
          <label htmlFor="catalog-search-input" className="sr-only">
            Search movies and TV series
          </label>
          <input
            id="catalog-search-input"
            type="search"
            value={inputValue}
            onChange={(e) => setInputValue(e.target.value)}
            placeholder="Search by English, Korean, or original title..."
            className="flex-1 rounded-xl border border-slate-700 bg-slate-950 px-4 py-2.5 text-sm text-white placeholder-slate-500 focus:border-sky-400 focus:outline-none focus:ring-1 focus:ring-sky-400"
          />
          <button
            type="submit"
            className="rounded-xl bg-sky-500 px-5 py-2.5 text-sm font-medium text-slate-950 transition hover:bg-sky-400 focus:outline-none focus:ring-2 focus:ring-sky-300"
          >
            Search
          </button>
        </form>
      </section>

      {data && (data.offline || data.stale || data.warning) && (
        <div
          role="status"
          data-testid="search-offline-banner"
          className="rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm text-amber-200"
        >
          <span className="font-semibold">
            {data.offline ? 'Offline / cached mode: ' : 'Stale cache notice: '}
          </span>
          {data.warning ?? 'Showing locally cached results.'}
        </div>
      )}

      {searchQuery.isPending && trimmedQuery.length > 0 && (
        <div className="rounded-2xl border border-slate-800 bg-slate-900/40 p-6 text-sm text-slate-400">
          Searching catalog for &ldquo;{trimmedQuery}&rdquo;...
        </div>
      )}

      {searchQuery.isError && (
        <div
          role="alert"
          className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-4 py-3 text-sm text-rose-200"
        >
          {searchQuery.error instanceof ApiError
            ? searchQuery.error.detail
            : 'Failed to search catalog.'}
        </div>
      )}

      {data && !searchQuery.isPending && (
        <section className="space-y-4">
          <div className="flex items-center justify-between text-xs text-slate-400">
            <span>
              {results.length === 0
                ? `No matches found for "${data.query}".`
                : `Showing ${results.length} result${results.length === 1 ? '' : 's'} for "${data.query}"`}
            </span>
            <span className="uppercase tracking-wide text-slate-500">
              Source: {data.source}
            </span>
          </div>

          {results.length > 0 && (
            <ul className="grid gap-4 md:grid-cols-2">
              {results.map((hit) => (
                <li key={hit.id}>
                  <Link
                    to="/titles/$titleId"
                    params={{ titleId: hit.id }}
                    className="flex gap-4 rounded-2xl border border-slate-800 bg-slate-900/60 p-4 transition hover:border-sky-500/50 hover:bg-slate-900"
                  >
                    <PosterThumb hit={hit} />
                    <div className="min-w-0 flex-1 space-y-1.5">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="rounded-md border border-slate-700 bg-slate-800 px-2 py-0.5 text-[11px] font-medium uppercase text-sky-300">
                          {hit.type === 'tv' ? 'TV Series' : 'Movie'}
                        </span>
                        {hit.release_year && (
                          <span className="text-xs text-slate-400">
                            {hit.release_year}
                          </span>
                        )}
                        {hit.vote_average != null && hit.vote_average > 0 && (
                          <span className="text-xs text-amber-300">
                            ★ {hit.vote_average.toFixed(1)}
                          </span>
                        )}
                      </div>

                      <h3 className="truncate text-base font-semibold text-white">
                        {hit.title}
                      </h3>

                      {hit.original_title && hit.original_title !== hit.title && (
                        <p className="truncate text-xs text-slate-400">
                          {hit.original_title}
                        </p>
                      )}

                      {hit.matched_alias &&
                        hit.matched_alias !== hit.title &&
                        hit.matched_alias !== hit.original_title && (
                          <p className="text-xs text-sky-300/90">
                            Matched alias: {hit.matched_alias}
                          </p>
                        )}

                      {hit.overview && (
                        <p className="line-clamp-2 text-xs leading-5 text-slate-300">
                          {hit.overview}
                        </p>
                      )}
                    </div>
                  </Link>
                </li>
              ))}
            </ul>
          )}

          <footer className="border-t border-slate-800/80 pt-3 text-xs text-slate-500">
            <p>{data.attribution.tmdb_notice}</p>
          </footer>
        </section>
      )}
    </div>
  );
}
