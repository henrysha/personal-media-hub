import { OFFLINE_MESSAGE, useOffline } from '../offline/connection';
import { useEffect, useState, type FormEvent } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  confirmImport,
  getImport,
  getTitleDetails,
  listImports,
  listProfiles,
  searchCatalog,
  uploadImport,
  type ImportJobDetail,
  type ImportJobSummary,
  type ImportRecord,
  type Profile,
  type SearchHit,
} from '../api/client';
import { useActiveProfileId, useInvalidateTracking } from '../hooks/useLibrary';
import { ErrorAlert, errorMessage } from './libraryUi';
import { BackupsPanel } from './BackupsPanel';
import { AboutCreditsCard } from './AboutCreditsCard';
import { HouseholdPasswordCard } from './HouseholdPasswordCard';

type UploadFormat = 'auto' | 'netflix_2col' | 'netflix_gdpr' | 'generic_json';

function formatLabel(format: ImportJobSummary['format']): string {
  switch (format) {
    case 'netflix_csv_basic':
      return 'Netflix 2-col CSV';
    case 'netflix_csv_gdpr':
      return 'Netflix GDPR CSV';
    case 'generic_json':
      return 'Generic JSON';
    default:
      return format;
  }
}

function statusBadgeTone(status: ImportJobSummary['status']): string {
  switch (status) {
    case 'completed':
      return 'border-emerald-500/40 bg-emerald-500/10 text-emerald-200';
    case 'pending_confirmation':
      return 'border-amber-500/40 bg-amber-500/10 text-amber-200';
    case 'failed':
      return 'border-rose-500/40 bg-rose-500/10 text-rose-200';
    default:
      return 'border-sky-500/40 bg-sky-500/10 text-sky-200';
  }
}

function reviewReasonLabel(reason?: string): string {
  switch (reason) {
    case 'unmapped_profile':
      return 'Unmapped profile';
    case 'unresolved_title':
      return 'Unresolved title';
    case 'ambiguous_title':
      return 'Ambiguous title';
    case 'unresolved_episode':
      return 'Unresolved episode';
    case 'ambiguous_episode':
      return 'Ambiguous episode';
    default:
      return 'Needs review';
  }
}

function ReviewRecordCard({
  record,
  profiles,
  defaultProfileId,
  busy,
  onResolve,
  onSkip,
}: {
  record: ImportRecord;
  profiles: Profile[];
  defaultProfileId: string;
  busy: boolean;
  onResolve: (params: {
    recordId: string;
    profileId?: string;
    titleId?: string;
    episodeId?: string;
    nonEpisodic?: boolean;
  }) => void;
  onSkip: (recordId: string) => void;
}) {
  const [profileId, setProfileId] = useState(
    record.target_profile_id || defaultProfileId || '',
  );
  const [titleId, setTitleId] = useState(record.matched_title_id || '');
  const [episodeId, setEpisodeId] = useState(record.matched_episode_id || '');
  const [nonEpisodic, setNonEpisodic] = useState(false);
  const [searchQuery, setSearchQuery] = useState(
    record.series_title || record.raw_title || '',
  );
  const [searchHits, setSearchHits] = useState<SearchHit[]>([]);
  const [searching, setSearching] = useState(false);

  const unlockedProfiles = profiles.filter((p) => !p.is_locked);
  const selectedTitleId = titleId.trim();
  const hasEpisodeHint =
    record.season_number != null ||
    record.episode_number != null ||
    Boolean(record.episode_name);
  const titleQuery = useQuery({
    queryKey: ['title-detail', selectedTitleId],
    queryFn: ({ signal }) => getTitleDetails(selectedTitleId, undefined, signal),
    enabled: Boolean(selectedTitleId),
    retry: false,
    refetchInterval: ({ state: { data } }) =>
      data?.hydration_status === 'hydrating' ? 2000 : false,
  });
  const isTV = titleQuery.data?.type === 'tv';
  const episodes = (titleQuery.data?.seasons ?? []).flatMap(
    (season) => season.episodes ?? [],
  );
  const selectedEpisodeId = episodes.some((episode) => episode.id === episodeId)
    ? episodeId
    : '';

  function selectTitle(id: string) {
    if (id.trim() !== selectedTitleId) {
      setEpisodeId('');
      setNonEpisodic(false);
    }
    setTitleId(id);
  }

  async function handleSearch() {
    const q = searchQuery.trim();
    if (!q) return;
    setSearching(true);
    try {
      const resp = await searchCatalog({ q, localOnly: true, limit: 6 });
      setSearchHits(resp.results ?? []);
    } catch {
      setSearchHits([]);
    } finally {
      setSearching(false);
    }
  }

  return (
    <li
      data-testid="review-record-row"
      className="rounded-xl border border-slate-800 bg-slate-950/70 p-4 space-y-3"
    >
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-sm font-semibold text-white">
              {record.raw_title}
            </span>
            <span className="rounded-full border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-xs text-amber-200">
              {reviewReasonLabel(record.review_reason)}
            </span>
          </div>
          <div className="flex flex-wrap gap-3 text-xs text-slate-400">
            <span>Row #{record.row_number}</span>
            {record.watched_date && <span>Date: {record.watched_date}</span>}
            {record.profile_name && (
              <span>Source profile: {record.profile_name}</span>
            )}
            {record.season_number != null && (
              <span>Season {record.season_number}</span>
            )}
            {record.episode_name && (
              <span>Episode: {record.episode_name}</span>
            )}
          </div>
        </div>

        <button
          type="button"
          disabled={busy}
          onClick={() => onSkip(record.id)}
          className="rounded-lg border border-slate-700 px-3 py-1 text-xs font-medium text-slate-300 hover:border-slate-500 hover:text-white disabled:opacity-50"
        >
          Skip
        </button>
      </div>

      {record.candidate_titles && record.candidate_titles.length > 0 && (
        <div className="flex flex-wrap items-center gap-2 text-xs">
          <span className="text-slate-400">Candidates:</span>
          {record.candidate_titles.map((c) => (
            <button
              key={c.title_id}
              type="button"
              onClick={() => selectTitle(c.title_id)}
              className={`rounded-lg border px-2.5 py-1 transition ${
                titleId === c.title_id
                  ? 'border-sky-400 bg-sky-500/20 text-sky-200'
                  : 'border-slate-700 bg-slate-900 text-slate-300 hover:border-slate-500'
              }`}
            >
              {c.title} ({c.type})
            </button>
          ))}
        </div>
      )}

      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
        <label className="space-y-1 text-xs text-slate-300">
          <span>Target profile</span>
          <select
            aria-label={`Target profile for row ${record.row_number}`}
            value={profileId}
            onChange={(e) => setProfileId(e.target.value)}
            className="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-white"
          >
            <option value="">Select profile...</option>
            {unlockedProfiles.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name} ({p.kind})
              </option>
            ))}
          </select>
        </label>

        <label className="space-y-1 text-xs text-slate-300">
          <span>Title ID</span>
          <input
            type="text"
            aria-label={`Title ID for row ${record.row_number}`}
            value={titleId}
            onChange={(e) => selectTitle(e.target.value)}
            placeholder="Select from search or paste title UUID"
            className="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-white placeholder:text-slate-500"
          />
        </label>

        {isTV && (
          <label className="space-y-1 text-xs text-slate-300">
            <span>Episode</span>
            <select
              aria-label={`Episode for row ${record.row_number}`}
              value={selectedEpisodeId}
              onChange={(e) => setEpisodeId(e.target.value)}
              disabled={episodes.length === 0 || nonEpisodic}
              className="w-full rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-white"
            >
              <option value="">
                {episodes.length > 0
                  ? 'Select episode…'
                  : titleQuery.data?.hydration_status === 'hydrating'
                    ? 'Loading episodes…'
                    : 'No episodes available'}
              </option>
              {episodes.map((episode) => (
                <option key={episode.id} value={episode.id}>
                  S{episode.season_number}E{episode.episode_number} — {episode.name}
                </option>
              ))}
            </select>
          </label>
        )}
      </div>

      {selectedTitleId && titleQuery.isError && (
        <ErrorAlert message={errorMessage(titleQuery.error, 'Failed to load title')} />
      )}
      {selectedTitleId && hasEpisodeHint && (
        <label className="flex items-center gap-2 text-xs text-slate-300">
          <input
            type="checkbox"
            checked={nonEpisodic}
            onChange={(e) => setNonEpisodic(e.target.checked)}
          />
          Treat as a title-level viewing
        </label>
      )}

      <div className="flex flex-wrap items-center gap-2">
        <input
          type="text"
          aria-label={`Search local catalog for row ${record.row_number}`}
          value={searchQuery}
          onChange={(e) => setSearchQuery(e.target.value)}
          placeholder="Search local catalog..."
          className="min-w-[180px] flex-1 rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-white placeholder:text-slate-500"
        />
        <button
          type="button"
          disabled={searching}
          onClick={() => void handleSearch()}
          className="rounded-lg border border-slate-700 bg-slate-800 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-700 disabled:opacity-50"
        >
          {searching ? 'Searching...' : 'Search catalog'}
        </button>
        <button
          type="button"
          disabled={
            busy || !selectedTitleId || !profileId.trim() ||
            (hasEpisodeHint && !nonEpisodic && !selectedEpisodeId)
          }
          onClick={() =>
            onResolve({
              recordId: record.id,
              profileId: profileId.trim() || undefined,
              titleId: selectedTitleId,
              episodeId: nonEpisodic ? undefined : selectedEpisodeId || undefined,
              nonEpisodic: nonEpisodic || undefined,
            })
          }
          className="rounded-lg bg-sky-500 px-3.5 py-1.5 text-xs font-semibold text-slate-950 transition hover:bg-sky-400 disabled:opacity-50"
        >
          Resolve match
        </button>
      </div>

      {searchHits.length > 0 && (
        <div className="flex flex-wrap gap-2 pt-1">
          {searchHits.map((hit) => (
            <button
              key={hit.id || `${hit.type}-${hit.tmdb_id ?? ''}`}
              type="button"
              disabled={!hit.id}
              onClick={() => {
                if (hit.id) selectTitle(hit.id);
              }}
              className="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1 text-xs text-slate-200 hover:border-sky-400 hover:text-sky-200 disabled:opacity-40"
            >
              {hit.title} ({hit.type}
              {hit.release_year ? `, ${hit.release_year}` : ''})
            </button>
          ))}
        </div>
      )}
    </li>
  );
}

export function ImportsPage() {
  const offline = useOffline();
  const queryClient = useQueryClient();
  const activeProfileId = useActiveProfileId();
  const invalidateTracking = useInvalidateTracking();

  const [format, setFormat] = useState<UploadFormat>('auto');
  const [targetProfileId, setTargetProfileId] = useState(activeProfileId ?? '');
  const [includeSupplemental, setIncludeSupplemental] = useState(false);
  const [gdprProfileName, setGdprProfileName] = useState('');
  const [gdprLocalProfileId, setGdprLocalProfileId] = useState('');
  const [selectedFile, setSelectedFile] = useState<File | null>(null);
  const [selectedJobId, setSelectedJobId] = useState<string | null>(null);
  const [formError, setFormError] = useState<string | null>(null);

  useEffect(() => {
    if (!targetProfileId && activeProfileId) {
      setTargetProfileId(activeProfileId);
    }
  }, [activeProfileId, targetProfileId]);

  const profilesQuery = useQuery({
    queryKey: ['profiles'],
    queryFn: ({ signal }) => listProfiles(signal),
    retry: false,
  });

  const importsQuery = useQuery({
    queryKey: ['imports'],
    queryFn: ({ signal }) => listImports({ limit: 20 }, signal),
    retry: false,
  });

  const activeJobQuery = useQuery({
    queryKey: ['import-job', selectedJobId],
    queryFn: ({ signal }) => getImport(selectedJobId!, undefined, signal),
    enabled: Boolean(selectedJobId),
    retry: false,
  });

  const uploadMutation = useMutation({
    mutationFn: uploadImport,
    onSuccess: (job) => {
      setFormError(null);
      setSelectedFile(null);
      setSelectedJobId(job.id);
      queryClient.setQueryData<ImportJobDetail>(['import-job', job.id], job);
      void queryClient.invalidateQueries({ queryKey: ['imports'] });
      invalidateTracking();
    },
    onError: (err) => {
      setFormError(errorMessage(err, 'Failed to upload import'));
    },
  });

  const confirmMutation = useMutation({
    mutationFn: ({
      jobId,
      body,
    }: {
      jobId: string;
      body: Parameters<typeof confirmImport>[1];
    }) => confirmImport(jobId, body),
    onSuccess: (job) => {
      setFormError(null);
      queryClient.setQueryData<ImportJobDetail>(['import-job', job.id], job);
      void queryClient.invalidateQueries({ queryKey: ['imports'] });
      invalidateTracking();
    },
    onError: (err) => {
      setFormError(errorMessage(err, 'Failed to confirm import'));
    },
  });

  const profiles = profilesQuery.data ?? [];
  const unlockedProfiles = profiles.filter((p) => !p.is_locked);
  const jobs = importsQuery.data ?? [];
  const activeJob = activeJobQuery.data ?? null;

  function handleUploadSubmit(e: FormEvent) {
    e.preventDefault();
    setFormError(null);
    if (!selectedFile) {
      setFormError('Please select a CSV or JSON file to import.');
      return;
    }

    const profileMappings: Record<string, string> = {};
    if (gdprProfileName.trim() && gdprLocalProfileId.trim()) {
      profileMappings[gdprProfileName.trim()] = gdprLocalProfileId.trim();
    }

    uploadMutation.mutate({
      file: selectedFile,
      format,
      targetProfileId: targetProfileId || undefined,
      includeSupplemental,
      profileMappings:
        Object.keys(profileMappings).length > 0 ? profileMappings : undefined,
    });
  }

  const reviewRecords = (activeJob?.records ?? []).filter(
    (r) => r.match_status === 'needs_review',
  );

  return (
    <div className="space-y-8">
      <HouseholdPasswordCard />
      <BackupsPanel />
      <section className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm">
        <div className="space-y-1">
          <h2 className="text-xl font-semibold text-white">
            Settings &amp; Imports
          </h2>
          <p className="text-sm text-slate-300">
            Import Netflix viewing history (2-column or GDPR{' '}
            <code className="text-sky-300">ViewingActivity.csv</code>) or
            generic JSON viewing history. Uploads are strictly bounded to 10 MiB
            and deduplicated against existing watch events and tombstones.
          </p>
        </div>

        <form onSubmit={handleUploadSubmit} className="mt-6 space-y-4">
          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
            <label className="space-y-1.5 text-xs font-medium text-slate-300">
              <span>Import format</span>
              <select
                aria-label="Import format"
                value={format}
                onChange={(e) => setFormat(e.target.value as UploadFormat)}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              >
                <option value="auto">Auto-detect (CSV / JSON)</option>
                <option value="netflix_2col">
                  Netflix 2-column CSV (Title, Date)
                </option>
                <option value="netflix_gdpr">
                  Netflix GDPR CSV (ViewingActivity.csv)
                </option>
                <option value="generic_json">Generic JSON</option>
              </select>
            </label>

            <label className="space-y-1.5 text-xs font-medium text-slate-300">
              <span>Target profile</span>
              <select
                aria-label="Target profile"
                value={targetProfileId}
                onChange={(e) => setTargetProfileId(e.target.value)}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white"
              >
                <option value="">None (use GDPR profile mappings)</option>
                {unlockedProfiles.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name} ({p.kind})
                  </option>
                ))}
              </select>
            </label>

            <label className="space-y-1.5 text-xs font-medium text-slate-300">
              <span>File (max 10 MiB)</span>
              <input
                type="file"
                aria-label="Import file"
                accept=".csv,.json,text/csv,application/json"
                onChange={(e) => setSelectedFile(e.target.files?.[0] ?? null)}
                className="block w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-sm text-slate-200 file:mr-3 file:rounded-md file:border-0 file:bg-sky-500/20 file:px-3 file:py-1 file:text-xs file:font-semibold file:text-sky-200"
              />
            </label>
          </div>

          {(format === 'netflix_gdpr' || format === 'auto') && (
            <div className="rounded-xl border border-slate-800 bg-slate-950/50 p-4 space-y-3">
              <p className="text-xs font-medium text-slate-300">
                Optional GDPR profile mapping (unmapped profiles are held for
                review instead of guessed)
              </p>
              <div className="grid gap-3 sm:grid-cols-2">
                <input
                  type="text"
                  aria-label="GDPR Netflix profile name"
                  value={gdprProfileName}
                  onChange={(e) => setGdprProfileName(e.target.value)}
                  placeholder="Netflix Profile Name (e.g. Alex)"
                  className="rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-xs text-white placeholder:text-slate-500"
                />
                <select
                  aria-label="Mapped local profile"
                  value={gdprLocalProfileId}
                  onChange={(e) => setGdprLocalProfileId(e.target.value)}
                  className="rounded-lg border border-slate-700 bg-slate-900 px-3 py-1.5 text-xs text-white"
                >
                  <option value="">Map to local profile...</option>
                  {unlockedProfiles.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name} ({p.kind})
                    </option>
                  ))}
                </select>
              </div>
              <label className="inline-flex items-center gap-2 text-xs text-slate-300">
                <input
                  type="checkbox"
                  checked={includeSupplemental}
                  onChange={(e) => setIncludeSupplemental(e.target.checked)}
                  className="rounded border-slate-600 bg-slate-900 text-sky-500"
                />
                Include trailers, hooks, and promos (Supplemental Video Type)
              </label>
            </div>
          )}

          {formError && <ErrorAlert message={formError} />}

          <button
            type="submit"
            disabled={offline || uploadMutation.isPending}
            title={offline ? OFFLINE_MESSAGE : undefined}
            className="rounded-lg bg-sky-500 px-4 py-2 text-sm font-semibold text-slate-950 transition hover:bg-sky-400 disabled:opacity-50"
          >
            {uploadMutation.isPending ? 'Importing...' : 'Upload & Import'}
          </button>
        </form>
      </section>

      {activeJob && (
        <section
          data-testid="import-job-detail"
          className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm space-y-5"
        >
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <h3 className="text-lg font-semibold text-white">
                Import Job: {formatLabel(activeJob.format)}
              </h3>
              <p className="text-xs text-slate-400">
                ID: {activeJob.id} · SHA-256:{' '}
                {activeJob.source_sha256.slice(0, 12)}…
              </p>
            </div>
            <span
              data-testid="import-job-status"
              className={`rounded-full border px-3 py-1 text-xs font-medium ${statusBadgeTone(activeJob.status)}`}
            >
              {activeJob.status}
            </span>
          </div>

          <dl className="grid grid-cols-2 gap-3 sm:grid-cols-4">
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Total rows</dt>
              <dd className="mt-1 text-lg font-semibold text-white">
                {activeJob.counts.total_rows}
              </dd>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Imported events</dt>
              <dd className="mt-1 text-lg font-semibold text-emerald-300">
                {activeJob.counts.imported_events}
              </dd>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Needs review</dt>
              <dd className="mt-1 text-lg font-semibold text-amber-300">
                {activeJob.counts.needs_review}
              </dd>
            </div>
            <div className="rounded-xl border border-slate-800 bg-slate-950/60 p-3">
              <dt className="text-xs text-slate-400">Duplicates / Skipped</dt>
              <dd className="mt-1 text-lg font-semibold text-slate-300">
                {activeJob.counts.skipped_duplicates +
                  activeJob.counts.suppressed_tombstones +
                  activeJob.counts.skipped_supplemental +
                  activeJob.counts.skipped_manual}
              </dd>
            </div>
          </dl>

          {activeJob.requires_date_order && (
            <div
              data-testid="date-order-confirmation"
              className="rounded-xl border border-amber-500/40 bg-amber-500/10 p-4 space-y-3"
            >
              <h4 className="text-sm font-semibold text-amber-200">
                Confirm Date Format (MDY vs DMY)
              </h4>
              <p className="text-xs text-amber-100/90">
                All dates in this CSV have day and month values &le; 12, so the
                date order is ambiguous. Choose how these dates should be
                interpreted before importing:
              </p>
              {activeJob.counts.ambiguous_date_samples &&
                activeJob.counts.ambiguous_date_samples.length > 0 && (
                  <p className="text-xs font-mono text-amber-200">
                    Samples:{' '}
                    {activeJob.counts.ambiguous_date_samples.join(', ')}
                  </p>
                )}
              <div className="flex flex-wrap gap-3">
                <button
                  type="button"
                  disabled={offline || confirmMutation.isPending}
                  title={offline ? OFFLINE_MESSAGE : undefined}
                  onClick={() =>
                    confirmMutation.mutate({
                      jobId: activeJob.id,
                      body: { date_order: 'MDY' },
                    })
                  }
                  className="rounded-lg bg-amber-400 px-3.5 py-1.5 text-xs font-semibold text-slate-950 hover:bg-amber-300 disabled:opacity-50"
                >
                  Confirm MDY (MM/DD/YYYY)
                </button>
                <button
                  type="button"
                  disabled={offline || confirmMutation.isPending}
                  title={offline ? OFFLINE_MESSAGE : undefined}
                  onClick={() =>
                    confirmMutation.mutate({
                      jobId: activeJob.id,
                      body: { date_order: 'DMY' },
                    })
                  }
                  className="rounded-lg border border-amber-300/60 bg-slate-950/60 px-3.5 py-1.5 text-xs font-semibold text-amber-200 hover:bg-amber-500/20 disabled:opacity-50"
                >
                  Confirm DMY (DD/MM/YYYY)
                </button>
              </div>
            </div>
          )}

          {reviewRecords.length > 0 && (
            <div data-testid="match-review-queue" className="space-y-3">
              <h4 className="text-sm font-semibold text-white">
                Match Review Queue ({reviewRecords.length})
              </h4>
              <ul className="space-y-3">
                {reviewRecords.map((rec) => (
                  <ReviewRecordCard
                    key={rec.id}
                    record={rec}
                    profiles={profiles}
                    defaultProfileId={
                      activeJob.profile_id || activeProfileId || ''
                    }
                    busy={offline || confirmMutation.isPending}
                    onResolve={({
                      recordId,
                      profileId,
                      titleId,
                      episodeId,
                      nonEpisodic,
                    }) => {
                      confirmMutation.mutate({
                        jobId: activeJob.id,
                        body: {
                          resolutions: [
                            {
                              record_id: recordId,
                              action: 'resolve',
                              profile_id: profileId,
                              title_id: titleId,
                              episode_id: episodeId,
                              non_episodic: nonEpisodic,
                            },
                          ],
                        },
                      });
                    }}
                    onSkip={(recordId) => {
                      confirmMutation.mutate({
                        jobId: activeJob.id,
                        body: {
                          resolutions: [
                            {
                              record_id: recordId,
                              action: 'skip',
                            },
                          ],
                        },
                      });
                    }}
                  />
                ))}
              </ul>
            </div>
          )}
        </section>
      )}

      <section className="rounded-2xl border border-slate-800 bg-slate-900/60 p-6 shadow-sm space-y-4">
        <h3 className="text-lg font-semibold text-white">Recent Imports</h3>
        {importsQuery.isPending ? (
          <p className="text-sm text-slate-400">Loading recent imports...</p>
        ) : jobs.length === 0 ? (
          <p className="text-sm text-slate-400">No imports yet.</p>
        ) : (
          <ul className="space-y-2">
            {jobs.map((job) => (
              <li key={job.id}>
                <button
                  type="button"
                  onClick={() => setSelectedJobId(job.id)}
                  className={`flex w-full flex-wrap items-center justify-between gap-2 rounded-xl border px-4 py-3 text-left transition ${
                    selectedJobId === job.id
                      ? 'border-sky-500/50 bg-sky-500/10'
                      : 'border-slate-800 bg-slate-950/60 hover:border-slate-700'
                  }`}
                >
                  <div>
                    <p className="text-sm font-medium text-white">
                      {formatLabel(job.format)}
                    </p>
                    <p className="text-xs text-slate-400">
                      {job.counts.imported_events} imported ·{' '}
                      {job.counts.needs_review} needs review ·{' '}
                      {job.created_at}
                    </p>
                  </div>
                  <span
                    className={`rounded-full border px-2.5 py-0.5 text-xs font-medium ${statusBadgeTone(job.status)}`}
                  >
                    {job.status}
                  </span>
                </button>
              </li>
            ))}
          </ul>
        )}
      </section>

      <AboutCreditsCard />
    </div>
  );
}
