import { useEffect, useMemo, useState, type FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import {
  ApiError,
  discoverCatalog,
  fetchPosterStatuses,
  searchCatalog,
  type AvailabilityOffer,
  type BatchTitleTarget,
  type DiscoverItem,
  type DiscoverParams,
  type DiscoverResponse,
  type PosterStatusItem,
  type SearchResponse,
} from '../api/client';
import { useActiveProfileId } from '../hooks/useLibrary';
import { useBulkTitlesJob } from '../hooks/useBulkTitlesJob';
import { useOffline } from '../offline/connection';
import {
  BulkActionBar,
  BulkJobStatusBanner,
  BulkSelectionToolbar,
  SelectionCheckBadge,
} from './BulkMarkControls';

// 18 polls x 1s = 18s bounded window to accommodate queued downloads + 10s image timeout.
const MAX_POSTER_REFRESH_POLLS = 18;
const POSTER_REFRESH_INTERVAL_MS = 1000;

const GENRE_OPTIONS = [
  'Sci-Fi',
  'Drama',
  'Thriller',
  'Comedy',
  'Action',
  'Mystery',
  'Animation',
  'Documentary',
  'Horror',
  'Romance',
];

const LANGUAGE_OPTIONS = [
  { code: 'en', label: 'English (en)' },
  { code: 'ko', label: 'Korean (ko)' },
  { code: 'ja', label: 'Japanese (ja)' },
  { code: 'es', label: 'Spanish (es)' },
  { code: 'fr', label: 'French (fr)' },
];

function PosterThumb({
  title,
  posterUrl,
  posterPending,
}: {
  title: string;
  posterUrl?: string;
  posterPending?: boolean;
}) {
  if (posterUrl) {
    return (
      <img
        src={posterUrl}
        alt={`${title} poster`}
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
      {posterPending ? 'Caching poster...' : 'No poster'}
    </div>
  );
}

function dedupeProviderBadges(offers: AvailabilityOffer[] | null | undefined): AvailabilityOffer[] {
  const seen = new Set<string>();
  const out: AvailabilityOffer[] = [];
  for (const o of offers ?? []) {
    const key = `${o.provider_id}:${o.offer_type}`;
    if (!seen.has(key)) {
      seen.add(key);
      out.push(o);
    }
  }
  return out;
}

function AvailabilityBadges({ item }: { item: DiscoverItem }) {
  const entitled = dedupeProviderBadges(item.entitled_offers);
  const transactional = dedupeProviderBadges(item.transactional_offers);

  return (
    <div className="flex flex-wrap items-center gap-1.5 pt-1">
      {entitled.map((o) => (
        <span
          key={`${o.provider_id}-${o.offer_type}`}
          data-testid="entitled-provider-badge"
          className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-[11px] font-medium text-emerald-300 ring-1 ring-inset ring-emerald-500/30"
        >
          {o.provider_name}
          {o.offer_type === 'ads' ? ' (Ads)' : ''}
        </span>
      ))}
      {transactional.length > 0 && (
        <span
          data-testid="transactional-badge"
          className="rounded-full bg-slate-800 px-2 py-0.5 text-[11px] text-slate-300 ring-1 ring-inset ring-slate-700"
        >
          Rent/Buy: {transactional.map((o) => o.provider_name).slice(0, 2).join(', ')}
        </span>
      )}
      {(item.availability_stale || item.availability_unverified) && (
        <span
          data-testid="availability-stale-badge"
          className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[11px] font-medium text-amber-300 ring-1 ring-inset ring-amber-500/30"
        >
          {item.availability_unverified ? 'Unverified availability' : 'Stale availability'}
        </span>
      )}
    </div>
  );
}

function catalogTargetFor(item: {
  id?: string;
  type: string;
  tmdb_id?: number;
}): { key: string; target: BatchTitleTarget } | null {
  if (item.id && !item.id.startsWith('tmdb:')) {
    return { key: `title:${item.id}`, target: { title_id: item.id } };
  }
  if (item.tmdb_id && (item.type === 'movie' || item.type === 'tv')) {
    return {
      key: `tmdb:${item.type}:${item.tmdb_id}`,
      target: { media_type: item.type, tmdb_id: item.tmdb_id },
    };
  }
  return null;
}

export function DiscoverPage() {
  const queryClient = useQueryClient();
  const offline = useOffline();
  const profileId = useActiveProfileId();
  const [inputValue, setInputValue] = useState('');
  const [submittedQuery, setSubmittedQuery] = useState('');

  // Multi-select bulk mark-as-watched state (shared across Discover and Search modes).
  const [selectMode, setSelectMode] = useState(false);
  const [selectedTargets, setSelectedTargets] = useState<Record<string, BatchTitleTarget>>({});
  const [watchedDate, setWatchedDate] = useState<string>('');
  const bulkJob = useBulkTitlesJob(profileId);

  // Scope multi-select state strictly to the active profile.
  useEffect(() => {
    setSelectMode(false);
    setSelectedTargets({});
    setWatchedDate('');
  }, [profileId]);

  // Discover filter state
  const [entitledOnly, setEntitledOnly] = useState<boolean>(true);
  const [mediaType, setMediaType] = useState<'' | 'movie' | 'tv'>('');
  const [language, setLanguage] = useState('');
  const [genre, setGenre] = useState('');
  const [maxRuntime, setMaxRuntime] = useState('');
  const [yearMin, setYearMin] = useState('');
  const [yearMax, setYearMax] = useState('');
  const [completedOnly, setCompletedOnly] = useState(false);
  const [maxEpisodes, setMaxEpisodes] = useState('');

  const trimmedQuery = submittedQuery.trim();
  const isSearchMode = trimmedQuery.length > 0;

  const discoverParams = useMemo<DiscoverParams>(() => {
    const p: DiscoverParams = {
      entitledOnly,
      completedOnly,
    };
    if (mediaType) p.mediaType = mediaType;
    if (language) p.language = language;
    if (genre) p.genre = genre;
    const rt = Number.parseInt(maxRuntime, 10);
    if (Number.isFinite(rt) && rt > 0) p.maxRuntime = rt;
    const ymin = Number.parseInt(yearMin, 10);
    if (Number.isFinite(ymin) && ymin > 0) p.yearMin = ymin;
    const ymax = Number.parseInt(yearMax, 10);
    if (Number.isFinite(ymax) && ymax > 0) p.yearMax = ymax;
    const mep = Number.parseInt(maxEpisodes, 10);
    if (Number.isFinite(mep) && mep > 0) p.maxEpisodes = mep;
    return p;
  }, [
    entitledOnly,
    mediaType,
    language,
    genre,
    maxRuntime,
    yearMin,
    yearMax,
    completedOnly,
    maxEpisodes,
  ]);

  const searchQuery = useQuery({
    queryKey: ['catalog-search', trimmedQuery],
    queryFn: ({ signal }) => searchCatalog({ q: trimmedQuery }, signal),
    enabled: isSearchMode,
    retry: false,
  });

  const discoverQueryKey = useMemo(
    () => ['discover', discoverParams] as const,
    [discoverParams],
  );

  const discoverQuery = useQuery({
    queryKey: discoverQueryKey,
    queryFn: ({ signal }) => discoverCatalog(discoverParams, signal),
    enabled: !isSearchMode,
    retry: false,
  });

  const searchData = searchQuery.data;
  const searchResults = searchData?.results ?? [];
  const hasPendingSearchPosters =
    isSearchMode &&
    searchResults.some((hit) => Boolean(hit.poster_pending) && !hit.poster_url);

  const discoverData = discoverQuery.data;
  const discoverResults = discoverData?.results ?? [];
  const discoverUnverifiedOrStale = discoverData?.unverified_or_stale_results ?? [];
  const hasPendingDiscoverPosters =
    !isSearchMode &&
    [...discoverResults, ...discoverUnverifiedOrStale].some(
      (item) => Boolean(item.poster_pending) && !item.poster_url,
    );

  // Bounded local-only poster status polling for search results.
  useEffect(() => {
    if (!trimmedQuery || !hasPendingSearchPosters) {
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
  }, [trimmedQuery, hasPendingSearchPosters, queryClient]);

  // Bounded local-only poster status polling for Discover results.
  useEffect(() => {
    if (isSearchMode || !hasPendingDiscoverPosters) {
      return;
    }

    let cancelled = false;
    let attempts = 0;
    let timerId: ReturnType<typeof setTimeout> | undefined;
    let activeController: AbortController | null = null;

    function getPendingIds(): string[] {
      const cached = queryClient.getQueryData<DiscoverResponse>(discoverQueryKey);
      return [
        ...(cached?.results ?? []),
        ...(cached?.unverified_or_stale_results ?? []),
      ]
        .filter((item) => Boolean(item.poster_pending) && !item.poster_url)
        .map((item) => item.id);
    }

    async function pollDiscoverPosters() {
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

        queryClient.setQueryData<DiscoverResponse>(discoverQueryKey, (prev) => {
          if (!prev) {
            return prev;
          }
          const applyUpdate = (list: DiscoverItem[] | null | undefined) =>
            (list ?? []).map((item) => {
              const st = statusById.get(item.id);
              if (!st) {
                if (item.poster_pending && !item.poster_url) {
                  if (expired) {
                    return { ...item, poster_pending: false };
                  }
                  stillPending = true;
                }
                return item;
              }
              const nextPosterURL = st.poster_url ?? item.poster_url;
              const nextPending =
                !expired && !nextPosterURL && Boolean(st.poster_pending);
              if (nextPending) {
                stillPending = true;
              }
              return {
                ...item,
                poster_url: nextPosterURL,
                poster_pending: nextPending,
              };
            });
          return {
            ...prev,
            results: applyUpdate(prev.results),
            unverified_or_stale_results: applyUpdate(prev.unverified_or_stale_results),
          };
        });

        if (stillPending && !expired && !cancelled) {
          timerId = setTimeout(
            () => void pollDiscoverPosters(),
            POSTER_REFRESH_INTERVAL_MS,
          );
        }
      } catch {
        // Ignore transient poll errors; next render or expiry clears pending.
      }
    }

    timerId = setTimeout(
      () => void pollDiscoverPosters(),
      POSTER_REFRESH_INTERVAL_MS,
    );

    return () => {
      cancelled = true;
      if (timerId !== undefined) {
        clearTimeout(timerId);
      }
      activeController?.abort();
    };
  }, [isSearchMode, hasPendingDiscoverPosters, discoverQueryKey, queryClient]);

  function handleSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setSubmittedQuery(inputValue.trim());
  }

  function handleClearSearch() {
    setInputValue('');
    setSubmittedQuery('');
  }

  const activeRegion = searchData?.region ?? discoverData?.region;
  const visibleCatalogItems = isSearchMode
    ? searchResults
    : [...discoverResults, ...discoverUnverifiedOrStale];
  const selectedTargetList = Object.values(selectedTargets);

  function toggleSelectMode() {
    setSelectMode((prev) => {
      if (prev) {
        setSelectedTargets({});
      }
      return !prev;
    });
  }

  function toggleCatalogItem(item: { id?: string; type: string; tmdb_id?: number }) {
    const entry = catalogTargetFor(item);
    if (!entry) {
      return;
    }
    setSelectedTargets((prev) => {
      const next = { ...prev };
      if (next[entry.key]) {
        delete next[entry.key];
      } else if (Object.keys(next).length < 100) {
        next[entry.key] = entry.target;
      }
      return next;
    });
  }

  function selectVisibleCatalogItems() {
    setSelectedTargets((prev) => {
      const next = { ...prev };
      for (const item of visibleCatalogItems) {
        if (Object.keys(next).length >= 100) {
          break;
        }
        const entry = catalogTargetFor(item);
        if (entry) {
          next[entry.key] = entry.target;
        }
      }
      return next;
    });
  }

  async function handleBulkMarkWatched() {
    if (selectedTargetList.length === 0) {
      return;
    }
    const started = await bulkJob.start(selectedTargetList, watchedDate);
    if (started) {
      setSelectedTargets({});
      setSelectMode(false);
    }
  }

  return (
    <div className="space-y-6">
      <section className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <div>
            <h2 className="text-xl font-semibold text-white">Discover</h2>
            <p className="mt-1 text-sm text-slate-400">
              Search in English, Korean (e.g. 오징어 게임, 킹덤), or browse titles included with your active subscriptions.
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {profileId && (
              <BulkSelectionToolbar
                selectMode={selectMode}
                selectedCount={selectedTargetList.length}
                visibleCount={visibleCatalogItems.length}
                disabled={offline}
                onToggleSelectMode={toggleSelectMode}
                onSelectVisible={selectVisibleCatalogItems}
                onClear={() => setSelectedTargets({})}
              />
            )}
            {activeRegion && (
              <span className="rounded-full border border-slate-700 bg-slate-800/70 px-2.5 py-0.5 text-xs text-slate-300">
                Region: {activeRegion}
              </span>
            )}
          </div>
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
          {isSearchMode && (
            <button
              type="button"
              onClick={handleClearSearch}
              className="rounded-xl border border-slate-700 px-4 py-2.5 text-sm font-medium text-slate-200 transition hover:border-slate-500"
            >
              Clear search
            </button>
          )}
        </form>

        {/* Entitled-subscription Discover filter bar */}
        <div
          data-testid="discover-filter-bar"
          className="mt-5 grid gap-3 border-t border-slate-800 pt-4 sm:grid-cols-2 lg:grid-cols-4"
        >
          <label className="flex items-center gap-2 text-xs font-medium text-slate-200 sm:col-span-2 lg:col-span-4">
            <input
              type="checkbox"
              aria-label="My subscriptions only"
              checked={entitledOnly}
              onChange={(e) => setEntitledOnly(e.target.checked)}
              className="h-4 w-4 rounded border-slate-600 bg-slate-950 text-sky-500 focus:ring-sky-400"
            />
            <span>My subscriptions only (entitled streaming offers)</span>
          </label>

          <label className="flex flex-col gap-1 text-xs text-slate-400">
            <span>Media type</span>
            <select
              aria-label="Media type"
              value={mediaType}
              onChange={(e) => setMediaType(e.target.value as '' | 'movie' | 'tv')}
              className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-white"
            >
              <option value="">All types</option>
              <option value="movie">Movies</option>
              <option value="tv">TV Series</option>
            </select>
          </label>

          <label className="flex flex-col gap-1 text-xs text-slate-400">
            <span>Language</span>
            <select
              aria-label="Language"
              value={language}
              onChange={(e) => setLanguage(e.target.value)}
              className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-white"
            >
              <option value="">Any language</option>
              {LANGUAGE_OPTIONS.map((l) => (
                <option key={l.code} value={l.code}>
                  {l.label}
                </option>
              ))}
            </select>
          </label>

          <label className="flex flex-col gap-1 text-xs text-slate-400">
            <span>Genre</span>
            <select
              aria-label="Genre"
              value={genre}
              onChange={(e) => setGenre(e.target.value)}
              className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-white"
            >
              <option value="">Any genre</option>
              {GENRE_OPTIONS.map((g) => (
                <option key={g} value={g}>
                  {g}
                </option>
              ))}
            </select>
          </label>

          <label className="flex flex-col gap-1 text-xs text-slate-400">
            <span>Max runtime (min)</span>
            <input
              type="number"
              min={1}
              max={600}
              aria-label="Max runtime (min)"
              value={maxRuntime}
              onChange={(e) => setMaxRuntime(e.target.value)}
              placeholder="e.g. 120"
              className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-white placeholder-slate-600"
            />
          </label>

          <label className="flex flex-col gap-1 text-xs text-slate-400">
            <span>Release year from</span>
            <input
              type="number"
              min={1900}
              max={2100}
              aria-label="Release year from"
              value={yearMin}
              onChange={(e) => setYearMin(e.target.value)}
              placeholder="e.g. 2018"
              className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-white placeholder-slate-600"
            />
          </label>

          <label className="flex flex-col gap-1 text-xs text-slate-400">
            <span>Release year to</span>
            <input
              type="number"
              min={1900}
              max={2100}
              aria-label="Release year to"
              value={yearMax}
              onChange={(e) => setYearMax(e.target.value)}
              placeholder="e.g. 2026"
              className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-white placeholder-slate-600"
            />
          </label>

          <label className="flex flex-col gap-1 text-xs text-slate-400">
            <span>Max episodes (TV)</span>
            <input
              type="number"
              min={1}
              max={5000}
              aria-label="Max episodes"
              value={maxEpisodes}
              onChange={(e) => setMaxEpisodes(e.target.value)}
              placeholder="e.g. 12"
              className="rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs text-white placeholder-slate-600"
            />
          </label>

          <label className="flex items-center gap-2 self-end pb-1.5 text-xs font-medium text-slate-200">
            <input
              type="checkbox"
              aria-label="Completed series only"
              checked={completedOnly}
              onChange={(e) => setCompletedOnly(e.target.checked)}
              className="h-4 w-4 rounded border-slate-600 bg-slate-950 text-sky-500 focus:ring-sky-400"
            />
            <span>Completed series only</span>
          </label>
        </div>
      </section>

      <BulkJobStatusBanner controller={bulkJob} />

      {/* Search mode results */}
      {isSearchMode && (
        <>
          {searchData && (searchData.offline || searchData.stale || searchData.warning) && (
            <div
              role="status"
              data-testid="search-offline-banner"
              className="rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm text-amber-200"
            >
              <span className="font-semibold">
                {searchData.offline ? 'Offline / cached mode: ' : 'Stale cache notice: '}
              </span>
              {searchData.warning ?? 'Showing locally cached results.'}
            </div>
          )}

          {searchQuery.isPending && (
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

          {searchData && !searchQuery.isPending && (
            <section className="space-y-4">
              <div className="flex items-center justify-between text-xs text-slate-400">
                <span>
                  {searchResults.length === 0
                    ? `No matches found for "${searchData.query}".`
                    : `Showing ${searchResults.length} result${searchResults.length === 1 ? '' : 's'} for "${searchData.query}"`}
                </span>
                <span className="uppercase tracking-wide text-slate-500">
                  Source: {searchData.source}
                </span>
              </div>

              {searchResults.length > 0 && (
                <ul className="grid gap-4 md:grid-cols-2">
                  {searchResults.map((hit) => {
                    const targetEntry = catalogTargetFor(hit);
                    const isSelected = Boolean(targetEntry && selectedTargets[targetEntry.key]);
                    const cardContent = (
                      <>
                        <PosterThumb
                          title={hit.title}
                          posterUrl={hit.poster_url}
                          posterPending={hit.poster_pending}
                        />
                        <div className="min-w-0 flex-1 space-y-1.5">
                          <div className="flex items-start justify-between gap-2">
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
                            {selectMode && <SelectionCheckBadge selected={isSelected} />}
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
                      </>
                    );

                    return (
                      <li key={hit.id} data-testid="search-card">
                        {selectMode ? (
                          <button
                            type="button"
                            aria-pressed={isSelected}
                            aria-label={`Select ${hit.title}`}
                            onClick={() => toggleCatalogItem(hit)}
                            className={`flex w-full gap-4 rounded-2xl border p-4 text-left transition ${
                              isSelected
                                ? 'border-sky-400/80 bg-sky-500/10 ring-2 ring-sky-400/60'
                                : 'border-slate-800 bg-slate-900/60 hover:border-slate-600'
                            }`}
                          >
                            {cardContent}
                          </button>
                        ) : (
                          <Link
                            to="/titles/$titleId"
                            params={{ titleId: hit.id }}
                            className="flex gap-4 rounded-2xl border border-slate-800 bg-slate-900/60 p-4 transition hover:border-sky-500/50 hover:bg-slate-900"
                          >
                            {cardContent}
                          </Link>
                        )}
                      </li>
                    );
                  })}
                </ul>
              )}

              <footer className="border-t border-slate-800/80 pt-3 text-xs text-slate-500">
                <p>{searchData.attribution.tmdb_notice}</p>
              </footer>
            </section>
          )}
        </>
      )}

      {/* Entitled-subscription Discover browse mode */}
      {!isSearchMode && (
        <>
          {discoverData && (discoverData.offline || discoverData.warning) && (
            <div
              role="status"
              data-testid="discover-status-banner"
              className="rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-3 text-sm text-amber-200"
            >
              <span className="font-semibold">
                {discoverData.offline ? 'Offline / cached mode: ' : 'Notice: '}
              </span>
              {discoverData.warning ?? 'Showing locally cached catalog titles.'}
            </div>
          )}

          {discoverQuery.isPending && (
            <div className="rounded-2xl border border-slate-800 bg-slate-900/40 p-6 text-sm text-slate-400">
              Loading entitled catalog...
            </div>
          )}

          {discoverData && !discoverQuery.isPending && (
            <section className="space-y-4">
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-slate-400">
                <div className="flex flex-wrap items-center gap-2">
                  <span>
                    Showing {discoverResults.length} title
                    {discoverResults.length === 1 ? '' : 's'}
                  </span>
                  {(discoverData.active_entitled_providers ?? []).length > 0 && (
                    <span className="text-slate-500">
                      · Active subscriptions:{' '}
                      {(discoverData.active_entitled_providers ?? [])
                        .map((p) => p.provider_name)
                        .join(', ')}
                    </span>
                  )}
                </div>
                <span className="uppercase tracking-wide text-slate-500">
                  Source: {discoverData.source}
                </span>
              </div>

              {discoverResults.length === 0 && discoverUnverifiedOrStale.length === 0 ? (
                <div
                  data-testid="discover-empty"
                  className="rounded-2xl border border-dashed border-slate-700 px-5 py-8 text-sm text-slate-400"
                >
                  No titles matched your current filters.
                  {entitledOnly &&
                    (discoverData.active_entitled_providers ?? []).length === 0 && (
                      <span>
                        {' '}
                        Add an active subscription in{' '}
                        <Link to="/subscriptions" className="text-sky-300 underline">
                          Subscriptions
                        </Link>{' '}
                        or uncheck &ldquo;My subscriptions only&rdquo;.
                      </span>
                    )}
                </div>
              ) : (
                <>
                  {discoverResults.length > 0 && (
                    <ul className="grid gap-4 md:grid-cols-2">
                      {discoverResults.map((item) => {
                        const targetEntry = catalogTargetFor(item);
                        const isSelected = Boolean(targetEntry && selectedTargets[targetEntry.key]);
                        const cardContent = (
                          <>
                            <PosterThumb
                              title={item.title}
                              posterUrl={item.poster_url}
                              posterPending={item.poster_pending}
                            />
                            <div className="min-w-0 flex-1 space-y-1.5">
                              <div className="flex items-start justify-between gap-2">
                                <div className="flex flex-wrap items-center gap-2">
                                  <span className="rounded-md border border-slate-700 bg-slate-800 px-2 py-0.5 text-[11px] font-medium uppercase text-sky-300">
                                    {item.type === 'tv' ? 'TV Series' : 'Movie'}
                                  </span>
                                  {item.release_year && (
                                    <span className="text-xs text-slate-400">
                                      {item.release_year}
                                    </span>
                                  )}
                                  {item.runtime_minutes && (
                                    <span className="text-xs text-slate-400">
                                      {item.runtime_minutes}m
                                    </span>
                                  )}
                                  {item.episode_count && item.type === 'tv' && (
                                    <span className="text-xs text-slate-400">
                                      {item.episode_count} eps
                                    </span>
                                  )}
                                  {item.vote_average != null && item.vote_average > 0 && (
                                    <span className="text-xs text-amber-300">
                                      ★ {item.vote_average.toFixed(1)}
                                    </span>
                                  )}
                                </div>
                                {selectMode && <SelectionCheckBadge selected={isSelected} />}
                              </div>

                              <h3 className="truncate text-base font-semibold text-white">
                                {item.title}
                              </h3>

                              {item.genres && item.genres.length > 0 && (
                                <p className="truncate text-xs text-slate-400">
                                  {item.genres.slice(0, 3).join(' · ')}
                                </p>
                              )}

                              {item.overview && (
                                <p className="line-clamp-2 text-xs leading-5 text-slate-300">
                                  {item.overview}
                                </p>
                              )}

                              <AvailabilityBadges item={item} />
                            </div>
                          </>
                        );
                        return (
                          <li key={item.id} data-testid="discover-card">
                            {selectMode ? (
                              <button
                                type="button"
                                aria-pressed={isSelected}
                                aria-label={`Select ${item.title}`}
                                onClick={() => toggleCatalogItem(item)}
                                className={`flex w-full gap-4 rounded-2xl border p-4 text-left transition ${
                                  isSelected
                                    ? 'border-sky-400/80 bg-sky-500/10 ring-2 ring-sky-400/60'
                                    : 'border-slate-800 bg-slate-900/60 hover:border-slate-600'
                                }`}
                              >
                                {cardContent}
                              </button>
                            ) : (
                              <Link
                                to="/titles/$titleId"
                                params={{ titleId: item.id }}
                                className="flex gap-4 rounded-2xl border border-slate-800 bg-slate-900/60 p-4 transition hover:border-sky-500/50 hover:bg-slate-900"
                              >
                                {cardContent}
                              </Link>
                            )}
                          </li>
                        );
                      })}
                    </ul>
                  )}

                  {discoverUnverifiedOrStale.length > 0 && (
                    <div
                      data-testid="discover-stale-section"
                      className="space-y-3 border-t border-slate-800/80 pt-4"
                    >
                      <h3 className="text-sm font-semibold text-amber-200">
                        Stale or unverified availability (open title to refresh)
                      </h3>
                      <ul className="grid gap-4 md:grid-cols-2">
                        {discoverUnverifiedOrStale.map((item) => {
                          const targetEntry = catalogTargetFor(item);
                          const isSelected = Boolean(
                            targetEntry && selectedTargets[targetEntry.key],
                          );
                          const cardContent = (
                            <>
                              <PosterThumb
                                title={item.title}
                                posterUrl={item.poster_url}
                                posterPending={item.poster_pending}
                              />
                              <div className="min-w-0 flex-1 space-y-1.5">
                                <div className="flex items-start justify-between gap-2">
                                  <div className="flex flex-wrap items-center gap-2">
                                    <span className="rounded-md border border-slate-700 bg-slate-800 px-2 py-0.5 text-[11px] font-medium uppercase text-sky-300">
                                      {item.type === 'tv' ? 'TV Series' : 'Movie'}
                                    </span>
                                    {item.release_year && (
                                      <span className="text-xs text-slate-400">
                                        {item.release_year}
                                      </span>
                                    )}
                                    {item.vote_average != null && item.vote_average > 0 && (
                                      <span className="text-xs text-amber-300">
                                        ★ {item.vote_average.toFixed(1)}
                                      </span>
                                    )}
                                  </div>
                                  {selectMode && <SelectionCheckBadge selected={isSelected} />}
                                </div>
                                <h4 className="truncate text-base font-semibold text-white">
                                  {item.title}
                                </h4>
                                <AvailabilityBadges item={item} />
                              </div>
                            </>
                          );
                          return (
                            <li key={item.id} data-testid="discover-stale-card">
                              {selectMode ? (
                                <button
                                  type="button"
                                  aria-pressed={isSelected}
                                  aria-label={`Select ${item.title}`}
                                  onClick={() => toggleCatalogItem(item)}
                                  className={`flex w-full gap-4 rounded-2xl border p-4 text-left transition ${
                                    isSelected
                                      ? 'border-sky-400/80 bg-sky-500/10 ring-2 ring-sky-400/60'
                                      : 'border-amber-500/30 bg-slate-900/50 hover:border-amber-400/60'
                                  }`}
                                >
                                  {cardContent}
                                </button>
                              ) : (
                                <Link
                                  to="/titles/$titleId"
                                  params={{ titleId: item.id }}
                                  className="flex gap-4 rounded-2xl border border-amber-500/30 bg-slate-900/50 p-4 transition hover:border-amber-400/60 hover:bg-slate-900"
                                >
                                  {cardContent}
                                </Link>
                              )}
                            </li>
                          );
                        })}
                      </ul>
                    </div>
                  )}
                </>
              )}

              <footer className="border-t border-slate-800/80 pt-3 text-xs text-slate-500">
                <p>{discoverData.attribution.tmdb_notice}</p>
                <p>{discoverData.attribution.justwatch_notice}</p>
              </footer>
            </section>
          )}
        </>
      )}

      {selectMode && profileId && (
        <BulkActionBar
          selectedCount={selectedTargetList.length}
          watchedDate={watchedDate}
          onWatchedDateChange={setWatchedDate}
          disabled={offline}
          running={bulkJob.isRunning || bulkJob.isStarting}
          onMarkWatched={() => void handleBulkMarkWatched()}
          onClear={() => setSelectedTargets({})}
        />
      )}
    </div>
  );
}
