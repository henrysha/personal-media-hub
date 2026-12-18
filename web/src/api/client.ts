import type { components, paths } from './schema';
import { isOffline, OFFLINE_MESSAGE, setHostUnavailable } from '../offline/connection';

export type HealthResponse =
  paths['/api/health']['get']['responses']['200']['content']['application/json'];
export type SessionResponse = components['schemas']['SessionResponseBody'];
export type LogoutResponse = components['schemas']['LogoutOutputBody'];
export type ChangePasswordBody = components['schemas']['ChangePasswordInputBody'];
export type ChangePasswordResponse = components['schemas']['ChangePasswordOutputBody'];
export type Profile = components['schemas']['ProfileDTO'];
export type CreateProfileBody = components['schemas']['CreateProfileInputBody'];
export type UpdateProfileBody = components['schemas']['UpdateProfileInputBody'];
export type SelectProfileResponse = components['schemas']['SelectProfileOutputBody'];
export type SearchResponse = components['schemas']['SearchResponse'];
export type SearchHit = components['schemas']['SearchHit'];
export type DiscoverResponse = components['schemas']['DiscoverCatalogResponse'];
export type DiscoverItem = components['schemas']['DiscoverItem'];
export type EntitledProviderSummary = components['schemas']['EntitledProviderSummary'];
export type RecommendationsResponse = components['schemas']['RecommendationsOutputBody'];
export type RecommendationItem = components['schemas']['RecommendationItemDTO'];
export type TitleDetail = components['schemas']['TitleDetail'];
export type SeasonGroup = components['schemas']['SeasonGroup'];
export type EpisodeItem = components['schemas']['EpisodeItem'];
export type AvailabilityOffer = components['schemas']['AvailabilityOffer'];
export type TitleAlias = components['schemas']['TitleAlias'];
export type PosterStatusItem = components['schemas']['PosterStatusItem'];
export type PosterStatusResponse = components['schemas']['PosterStatusResponse'];
export type LibraryItem = components['schemas']['LibraryItemDTO'];
export type LibraryListResponse = components['schemas']['ListLibraryOutputBody'];
export type HomeResponse = components['schemas']['HomeOutputBody'];
export type NewlyAiredEpisode = components['schemas']['NewlyAiredDTO'];
export type WatchEvent = components['schemas']['WatchEventDTO'];
export type HistoryListResponse = components['schemas']['ListHistoryOutputBody'];
export type PutLibraryBody = components['schemas']['PutLibraryEntryInputBody'];
export type CreateHistoryBody = components['schemas']['CreateHistoryInputBody'];
export type CreateHistoryResponse = components['schemas']['CreateHistoryOutputBody'];
export type BatchHistoryBody = components['schemas']['BatchHistoryInputBody'];
export type BatchHistoryResponse = components['schemas']['BatchHistoryOutputBody'];
export type BatchVoidHistoryBody = components['schemas']['BatchVoidHistoryInputBody'];
export type BatchVoidHistoryResponse = components['schemas']['BatchVoidHistoryOutputBody'];
export type BatchTitleTarget = components['schemas']['BatchTitleTargetInput'];
export type BatchTitlesBody = components['schemas']['BatchTitlesInputBody'];
export type BatchTitlesJob = components['schemas']['BatchTitlesJobDTO'];
export type BatchTitleResult = components['schemas']['BatchTitleResultDTO'];
export type CorrectHistoryBody = components['schemas']['PatchHistoryInputBody'];
export type CorrectHistoryResponse = components['schemas']['PatchHistoryOutputBody'];
export type Provider = components['schemas']['ProviderDTO'];
export type ProviderTMDBMapping = components['schemas']['ProviderTMDBMappingDTO'];
export type ProvidersResponse = components['schemas']['ListProvidersOutputBody'];
export type Subscription = components['schemas']['SubscriptionDTO'];
export type SubscriptionPricePeriod = components['schemas']['SubscriptionPricePeriodDTO'];
export type SubscriptionEntitlement = components['schemas']['SubscriptionEntitlementDTO'];
export type SubscriptionsResponse = components['schemas']['ListSubscriptionsOutputBody'];
export type CreateSubscriptionBody = components['schemas']['CreateSubscriptionInputBody'];
export type PatchSubscriptionBody = components['schemas']['PatchSubscriptionInputBody'];
export type SubscriptionInsights = components['schemas']['SubscriptionInsightsOutputBody'];
export type SubscriptionInsight = components['schemas']['SubscriptionInsightDTO'];
export type ProviderInsight = components['schemas']['ProviderInsightDTO'];
export type UpcomingRenewal = components['schemas']['UpcomingRenewalDTO'];
export type RotationPlan = components['schemas']['RotationPlanDTO'];
export type RotationOption = components['schemas']['RotationOptionDTO'];
export type ImportJobSummary = components['schemas']['ImportJobSummaryDTO'];
export type ImportJobDetail = components['schemas']['ImportJobDetailDTO'];
export type ImportRecord = components['schemas']['ImportRecordDTO'];
export type ImportCounts = components['schemas']['ImportCountsDTO'];
export type ImportCandidate = components['schemas']['ImportCandidateDTO'];
export type ListImportsResponse = components['schemas']['ListImportsOutputBody'];
export type ConfirmImportBody = components['schemas']['ConfirmImportInputBody'];
export type ConfirmImportResolution = components['schemas']['ConfirmImportResolutionDTO'];

export type LibraryTab =
  | 'all'
  | 'want_to_watch'
  | 'watching'
  | 'caught_up'
  | 'completed'
  | 'paused'
  | 'dropped'
  | 'favorites'
  | 'dismissed';

export class ApiError extends Error {
  readonly status: number;
  readonly detail: string;
  readonly retryAfter?: string;

  constructor(status: number, detail: string, retryAfter?: string) {
    super(detail);
    this.name = 'ApiError';
    this.status = status;
    this.detail = detail;
    this.retryAfter = retryAfter;
  }
}

let currentCSRFToken: string | null = null;
let sessionGeneration = 0;
const sessionRevocationListeners = new Set<() => void>();

export function onSessionRevoked(listener: () => void) {
  sessionRevocationListeners.add(listener);
  return () => {
    sessionRevocationListeners.delete(listener);
  };
}

export function setCSRFToken(token: string | null): void {
  currentCSRFToken = token;
}

export function getCSRFToken(): string | null {
  return currentCSRFToken;
}

export function clearCSRFToken(): void {
  currentCSRFToken = null;
  sessionGeneration++;
}

async function parseErrorDetail(response: Response): Promise<string> {
  try {
    const data = (await response.json()) as { detail?: string; title?: string };
    if (data.detail) {
      return data.detail;
    }
    if (data.title) {
      return data.title;
    }
  } catch {
    // Fall through to status text
  }
  return response.statusText || `Request failed with status ${response.status}`;
}

type ApiRequestOptions = {
  method: 'GET' | 'POST' | 'PATCH' | 'PUT' | 'DELETE';
  body?: unknown;
  rawBody?: BodyInit;
  contentType?: string;
  signal?: AbortSignal;
  includeCSRF?: boolean;
};

async function apiResponse(path: string, options: ApiRequestOptions): Promise<Response> {
  const requestGeneration = sessionGeneration;
  const headers: Record<string, string> = {
    Accept: 'application/json',
  };

  if (options.contentType) {
    headers['Content-Type'] = options.contentType;
  } else if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json';
  }

  const isMutation = options.method !== 'GET';
  if (isMutation && isOffline()) throw new Error(OFFLINE_MESSAGE);
  if (isMutation && options.includeCSRF !== false && currentCSRFToken) {
    headers['X-CSRF-Token'] = currentCSRFToken;
  }

  const sessionProbe = path === '/api/auth/session';
  const controller = sessionProbe ? new AbortController() : undefined;
  const abort = () => controller?.abort();
  if (controller && options.signal?.aborted) abort();
  else if (controller) options.signal?.addEventListener('abort', abort, { once: true });
  const timeout = controller ? window.setTimeout(abort, 5000) : undefined;
  let response: Response;
  try {
    response = await fetch(path, {
      method: options.method,
      credentials: 'same-origin',
      cache: 'no-store',
      headers,
      body: options.rawBody ?? (options.body !== undefined ? JSON.stringify(options.body) : undefined),
      signal: controller?.signal ?? options.signal,
    });
  } catch (error) {
    if (!options.signal?.aborted) setHostUnavailable(true);
    throw error;
  } finally {
    window.clearTimeout(timeout);
    options.signal?.removeEventListener('abort', abort);
  }

  // The proxy may still be reachable when the upstream mediahub process is down.
  if (sessionProbe && response.status >= 500) setHostUnavailable(true);

  if (!response.ok) {
    const loginRequest = path === '/api/auth/login' && options.method === 'POST';
    if (response.status === 401 && !loginRequest && requestGeneration === sessionGeneration) {
      clearCSRFToken();
      sessionRevocationListeners.forEach((listener) => listener());
      if (sessionProbe) setHostUnavailable(false);
    }
    const detail = await parseErrorDetail(response);
    throw new ApiError(
      response.status,
      detail,
      response.headers.get('Retry-After') ?? undefined,
    );
  }
  return response;
}

async function apiRequest<T>(path: string, options: ApiRequestOptions): Promise<T> {
  const response = await apiResponse(path, options);
  if (response.status === 204) {
    return undefined as T;
  }

  return (await response.json()) as T;
}

export async function fetchHealth(signal?: AbortSignal): Promise<HealthResponse> {
  return apiRequest<HealthResponse>('/api/health', { method: 'GET', signal });
}

export async function fetchSession(
  signal?: AbortSignal,
): Promise<SessionResponse | null> {
  try {
    const session = await apiRequest<SessionResponse>('/api/auth/session', {
      method: 'GET',
      signal,
    });
    if (!signal?.aborted) setCSRFToken(session.csrf_token);
    return session;
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      return null;
    }
    throw err;
  }
}

export async function login(password: string): Promise<SessionResponse> {
  const session = await apiRequest<SessionResponse>('/api/auth/login', {
    method: 'POST',
    body: { password },
    includeCSRF: false,
  });
  sessionGeneration++;
  setCSRFToken(session.csrf_token);
  setHostUnavailable(false);
  return session;
}

export function logout(): Promise<LogoutResponse> {
  return apiRequest<LogoutResponse>('/api/auth/logout', { method: 'POST' });
}

export function changePassword(
  body: ChangePasswordBody,
): Promise<ChangePasswordResponse> {
  return apiRequest<ChangePasswordResponse>('/api/auth/password', {
    method: 'POST',
    body,
  });
}

export async function listProfiles(signal?: AbortSignal): Promise<Profile[]> {
  const resp = await apiRequest<{ profiles: Profile[] | null }>('/api/profiles', {
    method: 'GET',
    signal,
  });
  return resp.profiles ?? [];
}

export async function createProfile(body: CreateProfileBody): Promise<Profile> {
  return apiRequest<Profile>('/api/profiles', {
    method: 'POST',
    body,
  });
}

export async function updateProfile(
  id: string,
  body: UpdateProfileBody,
): Promise<Profile> {
  return apiRequest<Profile>(`/api/profiles/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body,
  });
}

export async function deleteProfile(id: string): Promise<void> {
  return apiRequest<void>(`/api/profiles/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

export async function selectProfile(
  id: string,
  pin?: string,
): Promise<SelectProfileResponse> {
  return apiRequest<SelectProfileResponse>(
    `/api/profiles/${encodeURIComponent(id)}/select`,
    {
      method: 'POST',
      body: pin ? { pin } : {},
    },
  );
}

export async function searchCatalog(
  params: {
    q: string;
    region?: string;
    language?: string;
    limit?: number;
    localOnly?: boolean;
  },
  signal?: AbortSignal,
): Promise<SearchResponse> {
  const qs = new URLSearchParams();
  qs.set('q', params.q);
  if (params.region) {
    qs.set('region', params.region);
  }
  if (params.language) {
    qs.set('language', params.language);
  }
  if (params.limit) {
    qs.set('limit', String(params.limit));
  }
  if (params.localOnly) {
    qs.set('local_only', 'true');
  }
  return apiRequest<SearchResponse>(`/api/search?${qs.toString()}`, {
    method: 'GET',
    signal,
  });
}

export async function fetchPosterStatuses(
  ids: string[],
  signal?: AbortSignal,
): Promise<PosterStatusResponse> {
  const qs = new URLSearchParams();
  qs.set('ids', ids.join(','));
  return apiRequest<PosterStatusResponse>(`/api/posters/status?${qs.toString()}`, {
    method: 'GET',
    signal,
  });
}

export interface DiscoverParams {
  entitledOnly?: boolean;
  mediaType?: 'movie' | 'tv' | '';
  language?: string;
  genre?: string;
  maxRuntime?: number;
  yearMin?: number;
  yearMax?: number;
  completedOnly?: boolean;
  maxEpisodes?: number;
  region?: string;
  limit?: number;
  localOnly?: boolean;
}

export async function discoverCatalog(
  params: DiscoverParams = {},
  signal?: AbortSignal,
): Promise<DiscoverResponse> {
  const qs = new URLSearchParams();
  if (params.entitledOnly !== undefined) {
    qs.set('entitled_only', params.entitledOnly ? 'true' : 'false');
  }
  if (params.mediaType) {
    qs.set('media_type', params.mediaType);
  }
  if (params.language) {
    qs.set('language', params.language);
  }
  if (params.genre) {
    qs.set('genre', params.genre);
  }
  if (params.maxRuntime && params.maxRuntime > 0) {
    qs.set('max_runtime', String(params.maxRuntime));
  }
  if (params.yearMin && params.yearMin > 0) {
    qs.set('year_min', String(params.yearMin));
  }
  if (params.yearMax && params.yearMax > 0) {
    qs.set('year_max', String(params.yearMax));
  }
  if (params.completedOnly) {
    qs.set('completed_only', 'true');
  }
  if (params.maxEpisodes && params.maxEpisodes > 0) {
    qs.set('max_episodes', String(params.maxEpisodes));
  }
  if (params.region) {
    qs.set('region', params.region);
  }
  if (params.limit && params.limit > 0) {
    qs.set('limit', String(params.limit));
  }
  if (params.localOnly) {
    qs.set('local_only', 'true');
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  return apiRequest<DiscoverResponse>(`/api/discover${suffix}`, {
    method: 'GET',
    signal,
  });
}

export interface RecommendationsParams {
  entitledOnly?: boolean;
  rewatch?: boolean;
  mediaType?: 'movie' | 'tv' | '';
  language?: string;
  genre?: string;
  maxRuntime?: number;
  yearMin?: number;
  yearMax?: number;
  completedOnly?: boolean;
  maxEpisodes?: number;
  region?: string;
  limit?: number;
}

export async function getRecommendations(
  profileId: string,
  params: RecommendationsParams = {},
  signal?: AbortSignal,
): Promise<RecommendationsResponse> {
  const qs = new URLSearchParams();
  if (params.entitledOnly !== undefined) {
    qs.set('entitled_only', params.entitledOnly ? 'true' : 'false');
  }
  if (params.rewatch) {
    qs.set('rewatch', 'true');
  }
  if (params.mediaType) {
    qs.set('media_type', params.mediaType);
  }
  if (params.language) {
    qs.set('language', params.language);
  }
  if (params.genre) {
    qs.set('genre', params.genre);
  }
  if (params.maxRuntime && params.maxRuntime > 0) {
    qs.set('max_runtime', String(params.maxRuntime));
  }
  if (params.yearMin && params.yearMin > 0) {
    qs.set('year_min', String(params.yearMin));
  }
  if (params.yearMax && params.yearMax > 0) {
    qs.set('year_max', String(params.yearMax));
  }
  if (params.completedOnly) {
    qs.set('completed_only', 'true');
  }
  if (params.maxEpisodes && params.maxEpisodes > 0) {
    qs.set('max_episodes', String(params.maxEpisodes));
  }
  if (params.region) {
    qs.set('region', params.region);
  }
  if (params.limit && params.limit > 0) {
    qs.set('limit', String(params.limit));
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  return apiRequest<RecommendationsResponse>(
    `/api/profiles/${encodeURIComponent(profileId)}/recommendations${suffix}`,
    { method: 'GET', signal },
  );
}

export async function getTitleDetails(
  id: string,
  params?: { region?: string; language?: string },
  signal?: AbortSignal,
): Promise<TitleDetail> {
  const qs = new URLSearchParams();
  if (params?.region) {
    qs.set('region', params.region);
  }
  if (params?.language) {
    qs.set('language', params.language);
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  return apiRequest<TitleDetail>(
    `/api/titles/${encodeURIComponent(id)}${suffix}`,
    {
      method: 'GET',
      signal,
    },
  );
}

export async function getTitleByTMDB(
  mediaType: 'movie' | 'tv',
  tmdbId: number,
  params?: { region?: string; language?: string },
  signal?: AbortSignal,
): Promise<TitleDetail> {
  const qs = new URLSearchParams();
  if (params?.region) {
    qs.set('region', params.region);
  }
  if (params?.language) {
    qs.set('language', params.language);
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  return apiRequest<TitleDetail>(
    `/api/titles/tmdb/${encodeURIComponent(mediaType)}/${tmdbId}${suffix}`,
    {
      method: 'GET',
      signal,
    },
  );
}

export async function listLibrary(
  profileId: string,
  params: {
    tab?: LibraryTab;
    watchlist?: boolean;
    favorite?: boolean;
    type?: 'movie' | 'tv';
    q?: string;
    limit?: number;
    offset?: number;
  },
  signal?: AbortSignal,
): Promise<LibraryListResponse> {
  const qs = new URLSearchParams();
  if (params.tab) {
    qs.set('tab', params.tab);
  }
  if (params.watchlist) {
    qs.set('watchlist', 'true');
  }
  if (params.favorite) {
    qs.set('favorite', 'true');
  }
  if (params.type) {
    qs.set('type', params.type);
  }
  if (params.q) {
    qs.set('q', params.q);
  }
  if (params.limit) {
    qs.set('limit', String(params.limit));
  }
  if (params.offset) {
    qs.set('offset', String(params.offset));
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  return apiRequest<LibraryListResponse>(
    `/api/profiles/${encodeURIComponent(profileId)}/library${suffix}`,
    { method: 'GET', signal },
  );
}

/** Returns null when the title is not in the profile library (404). */
export async function getLibraryEntry(
  profileId: string,
  titleId: string,
  signal?: AbortSignal,
): Promise<LibraryItem | null> {
  try {
    return await apiRequest<LibraryItem>(
      `/api/profiles/${encodeURIComponent(profileId)}/library/${encodeURIComponent(titleId)}`,
      { method: 'GET', signal },
    );
  } catch (err) {
    if (err instanceof ApiError && err.status === 404) {
      return null;
    }
    throw err;
  }
}

export async function putLibraryEntry(
  profileId: string,
  titleId: string,
  body: PutLibraryBody,
): Promise<LibraryItem> {
  return apiRequest<LibraryItem>(
    `/api/profiles/${encodeURIComponent(profileId)}/library/${encodeURIComponent(titleId)}`,
    { method: 'PUT', body },
  );
}

export async function deleteLibraryEntry(
  profileId: string,
  titleId: string,
): Promise<void> {
  return apiRequest<void>(
    `/api/profiles/${encodeURIComponent(profileId)}/library/${encodeURIComponent(titleId)}`,
    { method: 'DELETE' },
  );
}

export async function getHome(
  profileId: string,
  signal?: AbortSignal,
): Promise<HomeResponse> {
  return apiRequest<HomeResponse>(
    `/api/profiles/${encodeURIComponent(profileId)}/home`,
    { method: 'GET', signal },
  );
}

export async function listHistory(
  profileId: string,
  params: { limit?: number; offset?: number; includeInactive?: boolean },
  signal?: AbortSignal,
): Promise<HistoryListResponse> {
  const qs = new URLSearchParams();
  if (params.limit) {
    qs.set('limit', String(params.limit));
  }
  if (params.offset) {
    qs.set('offset', String(params.offset));
  }
  if (params.includeInactive) {
    qs.set('include_inactive', 'true');
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  return apiRequest<HistoryListResponse>(
    `/api/profiles/${encodeURIComponent(profileId)}/history${suffix}`,
    { method: 'GET', signal },
  );
}

export async function createHistoryEvent(
  profileId: string,
  body: CreateHistoryBody,
): Promise<CreateHistoryResponse> {
  return apiRequest<CreateHistoryResponse>(
    `/api/profiles/${encodeURIComponent(profileId)}/history`,
    { method: 'POST', body },
  );
}

export async function batchHistory(
  profileId: string,
  body: BatchHistoryBody,
): Promise<BatchHistoryResponse> {
  return apiRequest<BatchHistoryResponse>(
    `/api/profiles/${encodeURIComponent(profileId)}/history/batch`,
    { method: 'POST', body },
  );
}

export async function batchVoidHistory(
  profileId: string,
  eventIds: string[],
): Promise<BatchVoidHistoryResponse> {
  return apiRequest<BatchVoidHistoryResponse>(
    `/api/profiles/${encodeURIComponent(profileId)}/history/batch-void`,
    { method: 'POST', body: { event_ids: eventIds } },
  );
}

export async function startBatchTitles(
  profileId: string,
  body: BatchTitlesBody,
): Promise<BatchTitlesJob> {
  return apiRequest<BatchTitlesJob>(
    `/api/profiles/${encodeURIComponent(profileId)}/history/batch-titles`,
    { method: 'POST', body },
  );
}

export async function getBatchTitlesJob(
  profileId: string,
  jobId: string,
  signal?: AbortSignal,
): Promise<BatchTitlesJob> {
  return apiRequest<BatchTitlesJob>(
    `/api/profiles/${encodeURIComponent(profileId)}/history/batch-titles/${encodeURIComponent(jobId)}`,
    { method: 'GET', signal },
  );
}

export async function getBatchTitlesStatus(
  profileId: string,
  signal?: AbortSignal,
): Promise<BatchTitlesJob> {
  return apiRequest<BatchTitlesJob>(
    `/api/profiles/${encodeURIComponent(profileId)}/history/batch-titles/status`,
    { method: 'GET', signal },
  );
}

export async function correctHistoryEvent(
  eventId: string,
  body: CorrectHistoryBody,
): Promise<CorrectHistoryResponse> {
  return apiRequest<CorrectHistoryResponse>(
    `/api/history/${encodeURIComponent(eventId)}`,
    { method: 'PATCH', body },
  );
}

export async function voidHistoryEvent(eventId: string): Promise<void> {
  return apiRequest<void>(`/api/history/${encodeURIComponent(eventId)}`, {
    method: 'DELETE',
  });
}

export async function listProviders(
  region?: string,
  signal?: AbortSignal,
): Promise<ProvidersResponse> {
  const qs = region ? `?region=${encodeURIComponent(region)}` : '';
  return apiRequest<ProvidersResponse>(`/api/providers${qs}`, {
    method: 'GET',
    signal,
  });
}

export async function listSubscriptions(
  signal?: AbortSignal,
): Promise<SubscriptionsResponse> {
  return apiRequest<SubscriptionsResponse>('/api/subscriptions', {
    method: 'GET',
    signal,
  });
}

export async function createSubscription(
  body: CreateSubscriptionBody,
): Promise<Subscription> {
  return apiRequest<Subscription>('/api/subscriptions', {
    method: 'POST',
    body,
  });
}

export async function patchSubscription(
  id: string,
  body: PatchSubscriptionBody,
): Promise<Subscription> {
  return apiRequest<Subscription>(`/api/subscriptions/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body,
  });
}

export async function getSubscriptionInsights(
  params?: {
    profileId?: string;
    windowDays?: number;
    startDate?: string;
    endDate?: string;
    coverageTarget?: number;
  },
  signal?: AbortSignal,
): Promise<SubscriptionInsights> {
  const qs = new URLSearchParams();
  if (params?.profileId) {
    qs.set('profile_id', params.profileId);
  }
  if (params?.windowDays) {
    qs.set('window_days', String(params.windowDays));
  }
  if (params?.startDate) {
    qs.set('start_date', params.startDate);
  }
  if (params?.endDate) {
    qs.set('end_date', params.endDate);
  }
  if (params?.coverageTarget !== undefined) {
    qs.set('coverage_target', String(params.coverageTarget));
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  return apiRequest<SubscriptionInsights>(`/api/subscriptions/insights${suffix}`, {
    method: 'GET',
    signal,
  });
}

export async function listImports(
  params?: { limit?: number; offset?: number },
  signal?: AbortSignal,
): Promise<ImportJobSummary[]> {
  const qs = new URLSearchParams();
  if (params?.limit) {
    qs.set('limit', String(params.limit));
  }
  if (params?.offset) {
    qs.set('offset', String(params.offset));
  }
  const suffix = qs.toString() ? `?${qs.toString()}` : '';
  const resp = await apiRequest<ListImportsResponse>(`/api/imports${suffix}`, {
    method: 'GET',
    signal,
  });
  return resp.jobs ?? [];
}

export async function getImport(
  id: string,
  matchStatus?: 'pending' | 'matched' | 'needs_review' | 'skipped' | 'failed',
  signal?: AbortSignal,
): Promise<ImportJobDetail> {
  const qs = matchStatus ? `?match_status=${encodeURIComponent(matchStatus)}` : '';
  return apiRequest<ImportJobDetail>(`/api/imports/${encodeURIComponent(id)}${qs}`, {
    method: 'GET',
    signal,
  });
}

export interface UploadImportParams {
  file: File;
  format?: 'auto' | 'netflix_2col' | 'netflix_gdpr' | 'generic_json';
  targetProfileId?: string;
  dateOrder?: 'MDY' | 'DMY' | 'YMD' | '';
  includeSupplemental?: boolean;
  profileMappings?: Record<string, string>;
}

export async function uploadImport(
  params: UploadImportParams,
): Promise<ImportJobDetail> {
  const form = new FormData();
  if (params.format && params.format !== 'auto') {
    form.append('format', params.format);
  }
  if (params.targetProfileId) {
    form.append('target_profile_id', params.targetProfileId);
  }
  if (params.dateOrder) {
    form.append('date_order', params.dateOrder);
  }
  if (params.includeSupplemental) {
    form.append('include_supplemental', 'true');
  }
  if (params.profileMappings && Object.keys(params.profileMappings).length > 0) {
    form.append('profile_mappings', JSON.stringify(params.profileMappings));
  }
  form.append('file', params.file);

  return apiRequest<ImportJobDetail>('/api/imports', { method: 'POST', rawBody: form });
}

type Snapshot = components['schemas']['SnapshotInfo'];
type BackupList = components['schemas']['ListBackupsOutputBody'];
type RestoreResult = components['schemas']['RestoreOutput'];

export function listBackups(signal?: AbortSignal): Promise<BackupList> {
  return apiRequest<BackupList>('/api/backups', { method: 'GET', signal });
}

export function createBackup(): Promise<Snapshot> {
  return apiRequest<Snapshot>('/api/backups', { method: 'POST' });
}

export async function downloadArchive(): Promise<void> {
  const response = await apiResponse('/api/export', { method: 'GET' });
  const disposition = response.headers.get('Content-Disposition');
  const filename = disposition?.match(/filename="(mediahub-export-[0-9TZ]+\.json)"/)?.[1];
  const url = URL.createObjectURL(await response.blob());
  const link = document.createElement('a');
  link.href = url;
  link.download = filename ?? 'mediahub-export.json';
  document.body.appendChild(link);
  link.click();
  link.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function restoreArchive(file: File): Promise<RestoreResult> {
  // Send the file bytes directly to preserve 64-bit integers in the archive.
  return apiRequest<RestoreResult>('/api/restore', {
    method: 'POST',
    rawBody: file,
    contentType: 'application/json',
  });
}

export async function confirmImport(
  id: string,
  body: ConfirmImportBody,
): Promise<ImportJobDetail> {
  return apiRequest<ImportJobDetail>(
    `/api/imports/${encodeURIComponent(id)}/confirm`,
    {
      method: 'POST',
      body,
    },
  );
}

export type Connection = components['schemas']['ConnectionDTO'];
export type CreateConnectionBody = components['schemas']['CreateConnectionInputBody'];
export type PatchConnectionBody = components['schemas']['PatchConnectionInputBody'];
export type ProviderProfile = components['schemas']['ProviderProfileDTO'];
export type ProviderProfileMapping = components['schemas']['PatchProviderProfileInputBody'];
export type SyncRun = components['schemas']['SyncRunDTO'];
export type SyncAllStatus = components['schemas']['SyncAllStatusDTO'];
export type SyncAllConnectionResult = components['schemas']['SyncAllConnectionResultDTO'];
export type ResolveUnmappedBody = components['schemas']['ResolveUnmappedEventInputBody'];
export type UnmappedEvent = components['schemas']['UnmappedEventDTO'];
export type ProviderWatchlistItem = components['schemas']['ProviderWatchlistItemDTO'];

function connectionPath(id: string) {
  return `/api/connections/${encodeURIComponent(id)}`;
}

export async function listConnections(signal?: AbortSignal): Promise<Connection[]> {
  const result = await apiRequest<components['schemas']['ConnectionsOutputBody']>('/api/connections', { method: 'GET', signal });
  return result.connections ?? [];
}

export function createConnection(body: CreateConnectionBody): Promise<Connection> {
  return apiRequest('/api/connections', { method: 'POST', body });
}

export function updateConnection(id: string, body: PatchConnectionBody): Promise<Connection> {
  return apiRequest(connectionPath(id), { method: 'PATCH', body });
}

export async function listConnectionProfiles(id: string, signal?: AbortSignal): Promise<ProviderProfile[]> {
  const result = await apiRequest<components['schemas']['ConnectionProfilesOutputBody']>(`${connectionPath(id)}/profiles`, { method: 'GET', signal });
  return result.profiles ?? [];
}

export function updateConnectionProfile(id: string, profileId: string, body: ProviderProfileMapping): Promise<ProviderProfile> {
  return apiRequest(`${connectionPath(id)}/profiles/${encodeURIComponent(profileId)}`, { method: 'PATCH', body });
}

export async function triggerConnectionSync(id: string): Promise<SyncRun[]> {
  const result = await apiRequest<components['schemas']['ManualSyncOutputBody']>(`${connectionPath(id)}/sync`, { method: 'POST' });
  return result.runs ?? [];
}

export function triggerSyncAll(): Promise<SyncAllStatus> {
  return apiRequest<SyncAllStatus>('/api/connections/sync-all', { method: 'POST' });
}

export function getSyncAllStatus(signal?: AbortSignal): Promise<SyncAllStatus> {
  return apiRequest<SyncAllStatus>('/api/connections/sync-all/status', { method: 'GET', signal });
}

export function getSyncRun(id: string, signal?: AbortSignal): Promise<SyncRun> {
  return apiRequest(`/api/sync-runs/${encodeURIComponent(id)}`, { method: 'GET', signal });
}

export function listUnmappedHistory(offset: number, signal?: AbortSignal): Promise<components['schemas']['ListUnmappedHistoryOutputBody']> {
  return apiRequest(`/api/history/unmapped?limit=25&offset=${offset}`, { method: 'GET', signal });
}

export function resolveUnmappedEvent(id: string, body: ResolveUnmappedBody): Promise<void> {
  return apiRequest(`/api/history/unmapped/${encodeURIComponent(id)}/assign`, { method: 'POST', body });
}

export async function listProviderWatchlist(profileId: string, signal?: AbortSignal): Promise<ProviderWatchlistItem[]> {
  const result = await apiRequest<components['schemas']['ProviderWatchlistOutputBody']>(
    `/api/profiles/${encodeURIComponent(profileId)}/provider-watchlist`, { method: 'GET', signal },
  );
  return result.items ?? [];
}

export function promoteProviderWatchlistItem(profileId: string, itemId: string): Promise<void> {
  return apiRequest(
    `/api/profiles/${encodeURIComponent(profileId)}/provider-watchlist/${encodeURIComponent(itemId)}/promote`,
    { method: 'POST' },
  );
}

export type SyncReviewItem = components['schemas']['SyncReviewItem'];
export type ResolveSyncReviewBody = components['schemas']['ResolveSyncReviewInputBody'];

export function listSyncReview(signal?: AbortSignal): Promise<components['schemas']['SyncReviewOutputBody']> {
  return apiRequest('/api/sync/review', { method: 'GET', signal });
}

export function resolveSyncReview(id: string, body: ResolveSyncReviewBody): Promise<void> {
  return apiRequest(`/api/sync/review/${encodeURIComponent(id)}/resolve`, { method: 'POST', body });
}
