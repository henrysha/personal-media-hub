package tmdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

const (
	// AvailabilityTTL is 24 hours per Design Doc Section 6.1.
	AvailabilityTTL = 24 * time.Hour
	// OngoingTVMetadataTTL is 24 hours for returning/in-production TV series (Design Doc 6.1).
	OngoingTVMetadataTTL = 24 * time.Hour
	// EndedOrMovieMetadataTTL is 7 days for movies and ended/canceled TV series (Design Doc 6.1).
	EndedOrMovieMetadataTTL = 7 * 24 * time.Hour

	TMDBAttributionNotice      = "This product uses the TMDB API but is not endorsed or certified by TMDB."
	JustWatchAttributionNotice = "Streaming availability data is provided by TMDB via JustWatch."
)

// MetadataTTL returns the configured refresh TTL for a title's metadata.
func MetadataTTL(titleType, seriesStatus string) time.Duration {
	if titleType == "tv" {
		s := normalizeSeriesStatus(seriesStatus)
		if s != "ended" && s != "canceled" {
			return OngoingTVMetadataTTL
		}
	}
	return EndedOrMovieMetadataTTL
}

// LocalizedTitleMetadata stores per-language localized text fields and refresh
// timestamps inside media_titles.metadata_json so requests in one language
// (e.g. ko-KR) never overwrite canonical DEFAULT_LANGUAGE (e.g. en-US) fields.
type LocalizedTitleMetadata struct {
	Title       string   `json:"title,omitempty"`
	Overview    string   `json:"overview,omitempty"`
	Tagline     string   `json:"tagline,omitempty"`
	Genres      []string `json:"genres,omitempty"`
	RefreshedAt string   `json:"refreshed_at,omitempty"`
}

// TitleMetadata is the structured JSON stored in media_titles.metadata_json.
type TitleMetadata struct {
	Overview                string                            `json:"overview,omitempty"`
	Tagline                 string                            `json:"tagline,omitempty"`
	Genres                  []string                          `json:"genres,omitempty"`
	Keywords                []string                          `json:"keywords,omitempty"`
	CollectionID            *int64                            `json:"collection_id,omitempty"`
	CollectionName          string                            `json:"collection_name,omitempty"`
	VoteAverage             float64                           `json:"vote_average,omitempty"`
	VoteCount               int64                             `json:"vote_count,omitempty"`
	Popularity              float64                           `json:"popularity,omitempty"`
	PosterPath              string                            `json:"poster_path,omitempty"`
	BackdropPath            string                            `json:"backdrop_path,omitempty"`
	ReleaseDate             string                            `json:"release_date,omitempty"`
	FirstAirDate            string                            `json:"first_air_date,omitempty"`
	IMDBID                  string                            `json:"imdb_id,omitempty"`
	EpisodeCount            int                               `json:"episode_count,omitempty"`
	EpisodesNeedsRefresh    bool                              `json:"episodes_needs_refresh,omitempty"`
	DetailsFetched          bool                              `json:"details_fetched,omitempty"`
	MetadataRefreshedAt     string                            `json:"metadata_refreshed_at,omitempty"`
	AvailabilityRefreshedAt map[string]string                 `json:"availability_refreshed_at,omitempty"`
	Localizations           map[string]LocalizedTitleMetadata `json:"localizations,omitempty"`
}

// ParseTitleMetadata decodes media_titles.metadata_json safely.
func ParseTitleMetadata(raw string) TitleMetadata {
	return parseTitleMetadata(raw)
}

func parseTitleMetadata(raw string) TitleMetadata {
	var m TitleMetadata
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &m)
	}
	if m.AvailabilityRefreshedAt == nil {
		m.AvailabilityRefreshedAt = map[string]string{}
	}
	if m.Localizations == nil {
		m.Localizations = map[string]LocalizedTitleMetadata{}
	}
	return m
}

func marshalTitleMetadata(m TitleMetadata) string {
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// CatalogServiceOptions configures the catalog lookup, caching, and hydration service.
type CatalogServiceOptions struct {
	DB                      *db.DB
	Client                  *Client
	PosterCache             *PosterCache
	PosterPrefetcher        *PosterPrefetcher
	Hydrator                *SeasonHydrator
	DefaultRegion           string
	DefaultLanguage         string
	ColdEpisodeEnrichBudget time.Duration
	Now                     func() time.Time
}

// CatalogService coordinates local FTS5/prefix search, rate-limited TMDB lookups,
// local w342 poster caching, TTL-based refreshes, and async TV season hydration.
type CatalogService struct {
	db                      *db.DB
	client                  *Client
	posters                 *PosterCache
	posterPrefetcher        *PosterPrefetcher
	hydrator                *SeasonHydrator
	defaultRegion           string
	defaultLanguage         string
	coldEpisodeEnrichBudget time.Duration
	now                     func() time.Time
}

// NewCatalogService constructs a CatalogService.
func NewCatalogService(opts CatalogServiceOptions) *CatalogService {
	region := strings.ToUpper(strings.TrimSpace(opts.DefaultRegion))
	if region == "" {
		region = "US"
	}
	lang := strings.TrimSpace(opts.DefaultLanguage)
	if lang == "" {
		lang = "en-US"
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	enrichBudget := opts.ColdEpisodeEnrichBudget
	if enrichBudget <= 0 {
		enrichBudget = DefaultColdEpisodeEnrichBudget
	}
	return &CatalogService{
		db:                      opts.DB,
		client:                  opts.Client,
		posters:                 opts.PosterCache,
		posterPrefetcher:        opts.PosterPrefetcher,
		hydrator:                opts.Hydrator,
		defaultRegion:           region,
		defaultLanguage:         lang,
		coldEpisodeEnrichBudget: enrichBudget,
		now:                     nowFn,
	}
}

// Attribution holds required TMDB and JustWatch attribution strings.
type Attribution struct {
	TMDBNotice      string `json:"tmdb_notice"`
	JustWatchNotice string `json:"justwatch_notice"`
}

// SearchHit represents a single merged search result returned by GET /api/search.
type SearchHit struct {
	ID               string   `json:"id"`
	Type             string   `json:"type"`
	TMDBID           *int64   `json:"tmdb_id,omitempty"`
	Title            string   `json:"title"`
	OriginalTitle    string   `json:"original_title"`
	OriginalLanguage string   `json:"original_language"`
	ReleaseYear      *int64   `json:"release_year,omitempty"`
	Overview         string   `json:"overview,omitempty"`
	PosterURL        *string  `json:"poster_url,omitempty"`
	PosterPending    bool     `json:"poster_pending,omitempty"`
	MatchedAlias     string   `json:"matched_alias,omitempty"`
	Source           string   `json:"source"`
	VoteAverage      *float64 `json:"vote_average,omitempty"`
}

// SearchResponse is the merged output of CatalogService.Search.
type SearchResponse struct {
	Query       string      `json:"query"`
	Region      string      `json:"region"`
	Language    string      `json:"language"`
	Results     []SearchHit `json:"results"`
	Source      string      `json:"source"`
	Offline     bool        `json:"offline"`
	Stale       bool        `json:"stale"`
	Warning     *string     `json:"warning,omitempty"`
	Attribution Attribution `json:"attribution"`
}

// PosterStatusItem reports local poster cache and background prefetch state for a title ID.
type PosterStatusItem struct {
	TitleID       string  `json:"title_id"`
	PosterURL     *string `json:"poster_url,omitempty"`
	PosterPending bool    `json:"poster_pending"`
}

// PosterStatusResponse is returned by GET /api/posters/status.
type PosterStatusResponse struct {
	Posters []PosterStatusItem `json:"posters"`
}

// TitleAlias is a localized or alternative title alias.
type TitleAlias struct {
	Alias       string `json:"alias"`
	LanguageTag string `json:"language_tag"`
	Source      string `json:"source"`
}

// EpisodeItem represents a cached episode in a TV season.
type EpisodeItem struct {
	ID             string  `json:"id"`
	SeasonNumber   int64   `json:"season_number"`
	EpisodeNumber  int64   `json:"episode_number"`
	Name           string  `json:"name"`
	AirDate        *string `json:"air_date,omitempty"`
	RuntimeMinutes *int64  `json:"runtime_minutes,omitempty"`
}

// SeasonGroup groups episodes by season number.
type SeasonGroup struct {
	SeasonNumber int64         `json:"season_number"`
	EpisodeCount int           `json:"episode_count"`
	Episodes     []EpisodeItem `json:"episodes"`
}

// AvailabilityOffer represents a regional streaming, rent, or buy offer.
type AvailabilityOffer struct {
	ProviderID     string  `json:"provider_id"`
	ProviderName   string  `json:"provider_name"`
	TMDBProviderID int64   `json:"tmdb_provider_id"`
	Region         string  `json:"region"`
	OfferType      string  `json:"offer_type"`
	SourceLink     *string `json:"source_link,omitempty"`
	ObservedAt     string  `json:"observed_at"`
	ExpiresAt      string  `json:"expires_at"`
	IsStale        bool    `json:"is_stale"`
}

// TitleDetail represents the complete Title Details response for GET /api/titles/{id}.
type TitleDetail struct {
	ID                      string              `json:"id"`
	Type                    string              `json:"type"`
	TMDBID                  *int64              `json:"tmdb_id,omitempty"`
	Title                   string              `json:"title"`
	OriginalTitle           string              `json:"original_title"`
	OriginalLanguage        string              `json:"original_language"`
	ReleaseYear             *int64              `json:"release_year,omitempty"`
	RuntimeMinutes          *int64              `json:"runtime_minutes,omitempty"`
	SeriesStatus            *string             `json:"series_status,omitempty"`
	SeasonCount             *int64              `json:"season_count,omitempty"`
	Overview                string              `json:"overview"`
	Tagline                 string              `json:"tagline,omitempty"`
	Genres                  []string            `json:"genres"`
	VoteAverage             *float64            `json:"vote_average,omitempty"`
	PosterURL               *string             `json:"poster_url,omitempty"`
	FetchedAt               string              `json:"fetched_at"`
	EpisodesFetchedAt       *string             `json:"episodes_fetched_at,omitempty"`
	EpisodesStale           bool                `json:"episodes_stale"`
	HydrationStatus         string              `json:"hydration_status"`
	Region                  string              `json:"region"`
	MetadataRefreshedAt     *string             `json:"metadata_refreshed_at,omitempty"`
	AvailabilityRefreshedAt *string             `json:"availability_refreshed_at,omitempty"`
	Aliases                 []TitleAlias        `json:"aliases"`
	Seasons                 []SeasonGroup       `json:"seasons"`
	Availability            []AvailabilityOffer `json:"availability"`
	Offline                 bool                `json:"offline"`
	Stale                   bool                `json:"stale"`
	Warning                 *string             `json:"warning,omitempty"`
	Attribution             Attribution         `json:"attribution"`
}

// Search executes local FTS5/prefix search and merges with rate-limited TMDB
// /3/search/multi results when configured, online, and localOnly is false.
// When localOnly is true, it skips upstream TMDB calls and reads only local
// SQLite + local poster cache (used to pick up asynchronously prefetched posters).
func (s *CatalogService) Search(ctx context.Context, query, region, language string, limit int, localOnly ...bool) (*SearchResponse, error) {
	if s.db == nil {
		return nil, errors.New("database is not initialized")
	}
	skipUpstream := len(localOnly) > 0 && localOnly[0]
	region = s.resolveRegion(region)
	language = s.resolveLanguage(language)
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	trimmed := strings.TrimSpace(query)
	resp := &SearchResponse{
		Query:    trimmed,
		Region:   region,
		Language: language,
		Results:  []SearchHit{},
		Source:   "cache",
		Attribution: Attribution{
			TMDBNotice:      TMDBAttributionNotice,
			JustWatchNotice: JustWatchAttributionNotice,
		},
	}
	if trimmed == "" {
		resp.Offline = !s.client.Configured()
		return resp, nil
	}

	localHits, err := s.db.SearchMediaTitles(ctx, trimmed, limit)
	if err != nil {
		return nil, fmt.Errorf("local catalog search: %w", err)
	}

	if skipUpstream {
		resp.Offline = !s.client.Configured()
		resp.Source = "cache"
		resp.Results = s.localResultsToHits(localHits, "cache")
		return resp, nil
	}

	if !s.client.Configured() {
		resp.Offline = true
		resp.Source = "cache"
		warn := "TMDB API is not configured; showing locally cached results only."
		resp.Warning = &warn
		resp.Results = s.localResultsToHits(localHits, "cache")
		return resp, nil
	}

	tmdbResp, tmdbErr := s.client.SearchMulti(ctx, trimmed, language, 1)
	if tmdbErr != nil {
		resp.Offline = true
		resp.Stale = true
		resp.Source = "cache"
		warn := sanitizeTMDBError(tmdbErr)
		resp.Warning = &warn
		resp.Results = s.localResultsToHits(localHits, "cache")
		return resp, nil
	}

	// Upsert lightweight TMDB search hits + aliases + async w342 poster prefetch.
	nowStr := s.now().UTC().Format(time.RFC3339)
	merged := make([]SearchHit, 0, limit)
	seenIDs := make(map[string]struct{}, limit)

	for _, item := range tmdbResp.Results {
		if len(merged) >= limit {
			break
		}
		stored, posterPending, upsertErr := s.upsertLightweightSearchHit(ctx, item, language, nowStr)
		if upsertErr != nil {
			continue
		}
		if _, dup := seenIDs[stored.ID]; dup {
			continue
		}
		seenIDs[stored.ID] = struct{}{}
		hit := mediaTitleToSearchHit(stored, item.DisplayTitle(), "tmdb")
		hit.PosterPending = posterPending && hit.PosterURL == nil
		merged = append(merged, hit)
	}

	// Append local cached hits that were not already in the TMDB page.
	for _, lh := range localHits {
		if len(merged) >= limit {
			break
		}
		if _, dup := seenIDs[lh.Title.ID]; dup {
			continue
		}
		seenIDs[lh.Title.ID] = struct{}{}
		hit := mediaTitleToSearchHit(lh.Title, lh.MatchedAlias, "cache")
		if hit.PosterURL == nil && s.posterPrefetcher != nil && s.posterPrefetcher.IsPending(lh.Title.ID) {
			hit.PosterPending = true
		}
		merged = append(merged, hit)
	}

	resp.Results = merged
	resp.Source = "merged"
	if len(tmdbResp.Results) > 0 && len(localHits) == 0 {
		resp.Source = "tmdb"
	} else if len(tmdbResp.Results) == 0 && len(localHits) > 0 {
		resp.Source = "cache"
	}
	return resp, nil
}

// MaxPosterStatusIDs bounds the number of title IDs queried in one GET /api/posters/status call.
const MaxPosterStatusIDs = 50

// GetPosterStatuses inspects local SQLite poster paths and in-flight PosterPrefetcher
// state for the given title IDs without issuing any upstream TMDB calls.
func (s *CatalogService) GetPosterStatuses(ctx context.Context, titleIDs []string) (*PosterStatusResponse, error) {
	if s.db == nil {
		return nil, errors.New("database is not initialized")
	}
	resp := &PosterStatusResponse{
		Posters: make([]PosterStatusItem, 0, len(titleIDs)),
	}
	if len(titleIDs) == 0 {
		return resp, nil
	}

	q := s.db.ReadQueries()
	seen := make(map[string]struct{}, len(titleIDs))
	for _, rawID := range titleIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if len(seen) > MaxPosterStatusIDs {
			break
		}

		item := PosterStatusItem{TitleID: id}
		row, err := q.GetMediaTitle(ctx, id)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				resp.Posters = append(resp.Posters, item)
				continue
			}
			return nil, fmt.Errorf("lookup title %s poster status: %w", id, err)
		}

		if row.PosterLocalPath.Valid && row.PosterLocalPath.String != "" {
			if apiURL := PosterAPIURL(row.PosterLocalPath.String); apiURL != "" {
				item.PosterURL = &apiURL
				item.PosterPending = false
			}
		} else if s.posterPrefetcher != nil && s.posterPrefetcher.IsPending(id) {
			item.PosterPending = true
		}

		resp.Posters = append(resp.Posters, item)
	}

	return resp, nil
}

// GetTitleDetails loads full title details by local UUID, refreshing metadata
// and regional availability from TMDB when past TTL (24h ongoing TV / availability,
// 7d ended TV / movies) with stale-if-error fallback, and triggering async TV
// season hydration when episodes_fetched_at is NULL.
func (s *CatalogService) GetTitleDetails(ctx context.Context, titleID, region, language string) (*TitleDetail, error) {
	if s.db == nil {
		return nil, errors.New("database is not initialized")
	}
	region = s.resolveRegion(region)
	language = s.resolveLanguage(language)

	title, err := s.db.ReadQueries().GetMediaTitle(ctx, titleID)
	if err != nil {
		return nil, err
	}

	return s.buildAndRefreshTitleDetail(ctx, title, region, language)
}

// GetTitleByTMDB resolves a title by (mediaType, tmdbID), importing it from TMDB
// on first access if needed, refreshing when stale, and triggering TV season hydration.
func (s *CatalogService) GetTitleByTMDB(ctx context.Context, mediaType string, tmdbID int64, region, language string) (*TitleDetail, error) {
	if s.db == nil {
		return nil, errors.New("database is not initialized")
	}
	if mediaType != "movie" && mediaType != "tv" {
		return nil, fmt.Errorf("invalid media type %q", mediaType)
	}
	if tmdbID <= 0 {
		return nil, errors.New("tmdb_id must be positive")
	}
	region = s.resolveRegion(region)
	language = s.resolveLanguage(language)

	existing, err := s.db.ReadQueries().GetMediaTitleByTMDB(ctx, sqlc.GetMediaTitleByTMDBParams{
		Type:   mediaType,
		TmdbID: sql.NullInt64{Int64: tmdbID, Valid: true},
	})
	if err == nil {
		return s.buildAndRefreshTitleDetail(ctx, existing, region, language)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// Not in local DB yet: must fetch from TMDB.
	if !s.client.Configured() {
		return nil, ErrNotConfigured
	}

	created, err := s.fetchAndPersistFullTitle(ctx, "", mediaType, tmdbID, region, language)
	if err != nil {
		return nil, err
	}

	return s.assembleTitleDetail(ctx, created, region, language, false, false, nil)
}

// EnsureTitleByTMDB resolves a canonical media_titles row by (mediaType, tmdbID).
// If already persisted locally, it is returned directly without making network calls.
// Otherwise it fetches full metadata from TMDB and persists it without enqueuing
// background season hydration (callers that need hydration can invoke SeasonHydrator.HydrateNow).
func (s *CatalogService) EnsureTitleByTMDB(ctx context.Context, mediaType string, tmdbID int64) (sqlc.MediaTitle, error) {
	if s.db == nil {
		return sqlc.MediaTitle{}, errors.New("database is not initialized")
	}
	if mediaType != "movie" && mediaType != "tv" {
		return sqlc.MediaTitle{}, fmt.Errorf("invalid media type %q", mediaType)
	}
	if tmdbID <= 0 {
		return sqlc.MediaTitle{}, errors.New("tmdb_id must be positive")
	}

	existing, err := s.db.ReadQueries().GetMediaTitleByTMDB(ctx, sqlc.GetMediaTitleByTMDBParams{
		Type:   mediaType,
		TmdbID: sql.NullInt64{Int64: tmdbID, Valid: true},
	})
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return sqlc.MediaTitle{}, err
	}
	if !s.client.Configured() {
		return sqlc.MediaTitle{}, ErrNotConfigured
	}
	return s.fetchAndPersistFullTitle(ctx, "", mediaType, tmdbID, s.defaultRegion, s.defaultLanguage)
}

func (s *CatalogService) buildAndRefreshTitleDetail(ctx context.Context, title sqlc.MediaTitle, region, language string) (*TitleDetail, error) {
	now := s.now().UTC()
	meta := parseTitleMetadata(title.MetadataJson)

	availRows, err := s.db.ReadQueries().ListAvailabilityByTitle(ctx, sqlc.ListAvailabilityByTitleParams{
		TitleID: title.ID,
		Region:  region,
	})
	if err != nil {
		return nil, fmt.Errorf("list availability: %w", err)
	}

	metaStale := isMetadataStaleForLanguage(title, meta, normalizeLanguageKey(language), normalizeLanguageKey(s.defaultLanguage), now)
	availStale := isAvailabilityStale(availRows, meta, region, now)

	offline := false
	stale := false
	var warning *string

	if (metaStale || availStale) && title.TmdbID.Valid && title.TmdbID.Int64 > 0 {
		if !s.client.Configured() {
			offline = true
			stale = metaStale || availStale
			w := "TMDB API is not configured; showing locally cached metadata."
			warning = &w
		} else if metaStale {
			refreshed, refreshErr := s.fetchAndPersistFullTitle(ctx, title.ID, title.Type, title.TmdbID.Int64, region, language)
			if refreshErr != nil {
				// Stale-if-error fallback: serve cached DB record with stale indicator.
				offline = true
				stale = true
				w := sanitizeTMDBError(refreshErr)
				warning = &w
			} else {
				title = refreshed
			}
		} else if availStale {
			refreshed, refreshErr := s.refreshAvailabilityOnly(ctx, title, region)
			if refreshErr != nil {
				offline = true
				stale = true
				w := sanitizeTMDBError(refreshErr)
				warning = &w
			} else {
				title = refreshed
			}
		}
	}

	return s.assembleTitleDetail(ctx, title, region, language, offline, stale, warning)
}

func (s *CatalogService) assembleTitleDetail(
	ctx context.Context,
	title sqlc.MediaTitle,
	region, language string,
	offline, stale bool,
	warning *string,
) (*TitleDetail, error) {
	now := s.now().UTC()
	meta := parseTitleMetadata(title.MetadataJson)

	epNeedsHydration := needsEpisodeHydration(title, meta, now)
	hasEpisodesFetched := title.EpisodesFetchedAt.Valid && strings.TrimSpace(title.EpisodesFetchedAt.String) != ""

	// Trigger async TV season hydration when never hydrated, stale past TTL,
	// or upstream season/episode counts changed on metadata refresh.
	// Per-title failure backoff inside SeasonHydrator prevents repeated polls
	// from re-triggering a failing job.
	if epNeedsHydration {
		if s.hydrator != nil && s.client.Configured() {
			s.hydrator.Enqueue(title.ID, title.TmdbID.Int64, s.defaultLanguage)
		}
	}

	q := s.db.ReadQueries()
	aliasesRows, err := q.ListAliasesByTitle(ctx, title.ID)
	if err != nil {
		return nil, fmt.Errorf("list aliases: %w", err)
	}
	episodeRows, err := q.ListEpisodesByTitle(ctx, title.ID)
	if err != nil {
		return nil, fmt.Errorf("list episodes: %w", err)
	}
	availRows, err := q.ListAvailabilityByTitle(ctx, sqlc.ListAvailabilityByTitleParams{
		TitleID: title.ID,
		Region:  region,
	})
	if err != nil {
		return nil, fmt.Errorf("list availability: %w", err)
	}
	providerRows, err := q.ListProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list providers: %w", err)
	}
	providerNames := make(map[string]string, len(providerRows))
	for _, p := range providerRows {
		providerNames[p.ID] = p.DisplayName
	}

	aliases := make([]TitleAlias, 0, len(aliasesRows))
	for _, a := range aliasesRows {
		aliases = append(aliases, TitleAlias{
			Alias:       a.Alias,
			LanguageTag: a.LanguageTag,
			Source:      a.Source,
		})
	}

	seasons := groupEpisodesBySeason(episodeRows)

	offers := make([]AvailabilityOffer, 0, len(availRows))
	for _, av := range availRows {
		var linkPtr *string
		if av.SourceLink.Valid && av.SourceLink.String != "" {
			// Defense-in-depth: validate https:-only link on read as well as write.
			if _, urlErr := auth.ValidateHTTPSURL(av.SourceLink.String); urlErr == nil {
				link := av.SourceLink.String
				linkPtr = &link
			}
		}
		offerStale := true
		if exp, parseErr := time.Parse(time.RFC3339, av.ExpiresAt); parseErr == nil {
			offerStale = !exp.After(now)
		}
		if offerStale {
			stale = true
		}
		pName := providerNames[av.ProviderID]
		if pName == "" {
			pName = av.ProviderID
		}
		offers = append(offers, AvailabilityOffer{
			ProviderID:     av.ProviderID,
			ProviderName:   pName,
			TMDBProviderID: av.TmdbProviderID,
			Region:         av.Region,
			OfferType:      av.OfferType,
			SourceLink:     linkPtr,
			ObservedAt:     av.ObservedAt,
			ExpiresAt:      av.ExpiresAt,
			IsStale:        offerStale,
		})
	}

	hydrationStatus := "not_applicable"
	episodesStale := false
	if title.Type == "tv" {
		episodesStale = epNeedsHydration
		isHydrating := s.hydrator != nil && s.hydrator.IsHydrating(title.ID)
		hasFailed, _ := false, false
		if s.hydrator != nil {
			hasFailed, _ = s.hydrator.FailureState(title.ID)
		}

		switch {
		case isHydrating:
			hydrationStatus = "hydrating"
		case hasFailed && epNeedsHydration:
			hydrationStatus = "failed"
		case epNeedsHydration && hasEpisodesFetched:
			hydrationStatus = "stale"
		case epNeedsHydration && !hasEpisodesFetched:
			hydrationStatus = "pending"
		default:
			hydrationStatus = "complete"
		}
	}

	// Apply per-language localization overlay when cached for the requested language.
	displayTitle := title.Title
	displayOverview := meta.Overview
	displayTagline := meta.Tagline
	displayGenres := meta.Genres
	metadataRefreshedAt := meta.MetadataRefreshedAt

	langKey := normalizeLanguageKey(language)
	if loc, ok := meta.Localizations[langKey]; ok {
		if loc.Title != "" {
			displayTitle = loc.Title
		}
		displayOverview = loc.Overview
		displayTagline = loc.Tagline
		if loc.Genres != nil {
			displayGenres = loc.Genres
		}
		if loc.RefreshedAt != "" {
			metadataRefreshedAt = loc.RefreshedAt
		}
	}
	if displayGenres == nil {
		displayGenres = []string{}
	}

	detail := &TitleDetail{
		ID:               title.ID,
		Type:             title.Type,
		Title:            displayTitle,
		OriginalTitle:    title.OriginalTitle,
		OriginalLanguage: title.OriginalLanguage,
		Overview:         displayOverview,
		Tagline:          displayTagline,
		Genres:           displayGenres,
		FetchedAt:        title.FetchedAt,
		EpisodesStale:    episodesStale,
		HydrationStatus:  hydrationStatus,
		Region:           region,
		Aliases:          aliases,
		Seasons:          seasons,
		Availability:     offers,
		Offline:          offline,
		Stale:            stale,
		Warning:          warning,
		Attribution: Attribution{
			TMDBNotice:      TMDBAttributionNotice,
			JustWatchNotice: JustWatchAttributionNotice,
		},
	}

	if title.TmdbID.Valid {
		v := title.TmdbID.Int64
		detail.TMDBID = &v
	}
	if title.ReleaseYear.Valid {
		v := title.ReleaseYear.Int64
		detail.ReleaseYear = &v
	}
	if title.RuntimeMinutes.Valid {
		v := title.RuntimeMinutes.Int64
		detail.RuntimeMinutes = &v
	}
	if title.SeriesStatus.Valid && title.SeriesStatus.String != "" {
		v := title.SeriesStatus.String
		detail.SeriesStatus = &v
	}
	if title.SeasonCount.Valid {
		v := title.SeasonCount.Int64
		detail.SeasonCount = &v
	}
	if meta.VoteAverage > 0 {
		v := meta.VoteAverage
		detail.VoteAverage = &v
	}
	if title.PosterLocalPath.Valid && title.PosterLocalPath.String != "" {
		if apiURL := PosterAPIURL(title.PosterLocalPath.String); apiURL != "" {
			detail.PosterURL = &apiURL
		}
	}
	if title.EpisodesFetchedAt.Valid && title.EpisodesFetchedAt.String != "" {
		v := title.EpisodesFetchedAt.String
		detail.EpisodesFetchedAt = &v
	}
	if metadataRefreshedAt != "" {
		v := metadataRefreshedAt
		detail.MetadataRefreshedAt = &v
	}
	if ts := meta.AvailabilityRefreshedAt[region]; ts != "" {
		v := ts
		detail.AvailabilityRefreshedAt = &v
	}

	return detail, nil
}

func (s *CatalogService) upsertLightweightSearchHit(ctx context.Context, item SearchMultiResult, language, nowStr string) (sqlc.MediaTitle, bool, error) {
	displayTitle := strings.TrimSpace(item.DisplayTitle())
	originalTitle := strings.TrimSpace(item.DisplayOriginalTitle())
	if displayTitle == "" {
		displayTitle = originalTitle
	}
	if displayTitle == "" {
		return sqlc.MediaTitle{}, false, errors.New("empty title")
	}

	// Non-blocking disk-only check so GET /api/search never stalls on slow image hosts.
	// Uncached posters are prefetched asynchronously after the row is persisted.
	var cachedPoster string
	if s.posters != nil && item.PosterPath != "" {
		if fname, ok := s.posters.LookupCached(item.MediaType, item.ID, item.PosterPath); ok {
			cachedPoster = fname
		}
	}

	releaseYear := parseYearFromDate(item.ReleaseDate)
	if item.MediaType == "tv" {
		releaseYear = parseYearFromDate(item.FirstAirDate)
	}

	var stored sqlc.MediaTitle
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		existing, lookupErr := q.GetMediaTitleByTMDB(ctx, sqlc.GetMediaTitleByTMDBParams{
			Type:   item.MediaType,
			TmdbID: sql.NullInt64{Int64: item.ID, Valid: true},
		})

		if lookupErr == nil {
			// Preserve existing rich metadata, episodes_fetched_at, and fetched_at.
			meta := parseTitleMetadata(existing.MetadataJson)
			if meta.Overview == "" && item.Overview != "" {
				meta.Overview = item.Overview
			}
			if meta.PosterPath == "" && item.PosterPath != "" {
				meta.PosterPath = item.PosterPath
			}
			if meta.VoteAverage == 0 && item.VoteAverage > 0 {
				meta.VoteAverage = item.VoteAverage
			}
			posterPath := existing.PosterLocalPath
			if cachedPoster != "" {
				posterPath = sql.NullString{String: cachedPoster, Valid: true}
			}
			var err error
			stored, err = q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID:                existing.ID,
				Type:              existing.Type,
				TmdbID:            existing.TmdbID,
				Title:             existing.Title,
				OriginalTitle:     nonEmptyOr(existing.OriginalTitle, originalTitle),
				OriginalLanguage:  nonEmptyOr(existing.OriginalLanguage, item.OriginalLanguage),
				ReleaseYear:       nullInt64Or(existing.ReleaseYear, releaseYear),
				RuntimeMinutes:    existing.RuntimeMinutes,
				SeriesStatus:      existing.SeriesStatus,
				SeasonCount:       existing.SeasonCount,
				PosterLocalPath:   posterPath,
				MetadataJson:      marshalTitleMetadata(meta),
				FetchedAt:         existing.FetchedAt,
				EpisodesFetchedAt: existing.EpisodesFetchedAt,
			})
			if err != nil {
				return err
			}
		} else if errors.Is(lookupErr, sql.ErrNoRows) {
			meta := TitleMetadata{
				Overview:       item.Overview,
				VoteAverage:    item.VoteAverage,
				VoteCount:      item.VoteCount,
				Popularity:     item.Popularity,
				PosterPath:     item.PosterPath,
				BackdropPath:   item.BackdropPath,
				ReleaseDate:    item.ReleaseDate,
				FirstAirDate:   item.FirstAirDate,
				DetailsFetched: false,
			}
			var posterNull sql.NullString
			if cachedPoster != "" {
				posterNull = sql.NullString{String: cachedPoster, Valid: true}
			}
			var err error
			stored, err = q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID:               uuid.NewString(),
				Type:             item.MediaType,
				TmdbID:           sql.NullInt64{Int64: item.ID, Valid: true},
				Title:            displayTitle,
				OriginalTitle:    originalTitle,
				OriginalLanguage: item.OriginalLanguage,
				ReleaseYear:      releaseYear,
				PosterLocalPath:  posterNull,
				MetadataJson:     marshalTitleMetadata(meta),
				FetchedAt:        nowStr,
			})
			if err != nil {
				return err
			}
		} else {
			return lookupErr
		}

		if err := upsertAliasIfValid(ctx, q, stored.ID, displayTitle, primaryLangTag(language), "tmdb"); err != nil {
			return err
		}
		if originalTitle != "" {
			origTag := item.OriginalLanguage
			if origTag == "" {
				origTag = "original"
			}
			if err := upsertAliasIfValid(ctx, q, stored.ID, originalTitle, origTag, "tmdb"); err != nil {
				return err
			}
		}
		return nil
	})
	posterPending := false
	if err == nil && cachedPoster == "" && item.PosterPath != "" && (!stored.PosterLocalPath.Valid || stored.PosterLocalPath.String == "") {
		if s.posterPrefetcher != nil {
			enqueued := s.posterPrefetcher.Enqueue(stored.ID, item.MediaType, item.ID, item.PosterPath)
			posterPending = enqueued || s.posterPrefetcher.IsPending(stored.ID)
		}
	}
	return stored, posterPending, err
}

func (s *CatalogService) fetchAndPersistFullTitle(ctx context.Context, existingID, mediaType string, tmdbID int64, region, language string) (sqlc.MediaTitle, error) {
	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	availExpiresStr := now.Add(AvailabilityTTL).Format(time.RFC3339)
	langKey := normalizeLanguageKey(language)
	isDefaultLang := langKey == normalizeLanguageKey(s.defaultLanguage)

	var (
		titleStr         string
		originalTitle    string
		originalLanguage string
		releaseYear      sql.NullInt64
		runtimeMinutes   sql.NullInt64
		seriesStatus     sql.NullString
		seasonCount      sql.NullInt64
		episodeCount     int
		posterPath       string
		fetchedOverview  string
		fetchedTagline   string
		fetchedGenres    []string
		fetchedKeywords  []string
		collectionID     *int64
		collectionName   string
		voteAverage      float64
		voteCount        int64
		popularity       float64
		backdropPath     string
		releaseDate      string
		firstAirDate     string
		altTitles        []AlternativeTitle
		watchProviders   WatchProvidersResponse
		imdbID           string
	)

	switch mediaType {
	case "movie":
		mv, err := s.client.GetMovieDetails(ctx, tmdbID, language)
		if err != nil {
			return sqlc.MediaTitle{}, err
		}
		titleStr = strings.TrimSpace(mv.Title)
		originalTitle = strings.TrimSpace(mv.OriginalTitle)
		originalLanguage = mv.OriginalLanguage
		releaseYear = parseYearFromDate(mv.ReleaseDate)
		if mv.Runtime > 0 {
			runtimeMinutes = sql.NullInt64{Int64: int64(mv.Runtime), Valid: true}
		}
		posterPath = mv.PosterPath
		backdropPath = mv.BackdropPath
		releaseDate = mv.ReleaseDate
		imdbID = nonEmptyOr(mv.IMDBID, mv.ExternalIDs.IMDBID)
		fetchedOverview = mv.Overview
		fetchedTagline = mv.Tagline
		fetchedGenres = genreNames(mv.Genres)
		fetchedKeywords = keywordNames(mv.Keywords.All())
		if mv.BelongsToCollection != nil && mv.BelongsToCollection.ID > 0 {
			cid := mv.BelongsToCollection.ID
			collectionID = &cid
			collectionName = strings.TrimSpace(mv.BelongsToCollection.Name)
		}
		voteAverage = mv.VoteAverage
		voteCount = mv.VoteCount
		popularity = mv.Popularity
		altTitles = mv.AlternativeTitles.All()
		watchProviders = mv.WatchProviders
	case "tv":
		tv, err := s.client.GetTVDetails(ctx, tmdbID, language)
		if err != nil {
			return sqlc.MediaTitle{}, err
		}
		titleStr = strings.TrimSpace(tv.Name)
		originalTitle = strings.TrimSpace(tv.OriginalName)
		originalLanguage = tv.OriginalLanguage
		releaseYear = parseYearFromDate(tv.FirstAirDate)
		if len(tv.EpisodeRunTime) > 0 && tv.EpisodeRunTime[0] > 0 {
			runtimeMinutes = sql.NullInt64{Int64: int64(tv.EpisodeRunTime[0]), Valid: true}
		}
		if st := normalizeSeriesStatus(tv.Status); st != "" {
			seriesStatus = sql.NullString{String: st, Valid: true}
		}
		if tv.NumberOfSeasons > 0 {
			seasonCount = sql.NullInt64{Int64: int64(tv.NumberOfSeasons), Valid: true}
		}
		episodeCount = tv.NumberOfEpisodes
		posterPath = tv.PosterPath
		backdropPath = tv.BackdropPath
		firstAirDate = tv.FirstAirDate
		imdbID = tv.ExternalIDs.IMDBID
		fetchedOverview = tv.Overview
		fetchedTagline = tv.Tagline
		fetchedGenres = genreNames(tv.Genres)
		fetchedKeywords = keywordNames(tv.Keywords.All())
		voteAverage = tv.VoteAverage
		voteCount = tv.VoteCount
		popularity = tv.Popularity
		altTitles = tv.AlternativeTitles.All()
		watchProviders = tv.WatchProviders
	default:
		return sqlc.MediaTitle{}, fmt.Errorf("unsupported media type %q", mediaType)
	}

	if titleStr == "" {
		titleStr = originalTitle
	}

	// Best-effort local w342 poster caching outside the write transaction.
	var cachedPoster string
	if s.posters != nil && posterPath != "" {
		if fname, err := s.posters.EnsureCached(ctx, mediaType, tmdbID, posterPath); err == nil {
			cachedPoster = fname
		}
	}

	var stored sqlc.MediaTitle
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		var existing sqlc.MediaTitle
		hasExisting := false
		if existingID != "" {
			if row, err := q.GetMediaTitle(ctx, existingID); err == nil {
				existing = row
				hasExisting = true
			}
		}
		if !hasExisting {
			if row, err := q.GetMediaTitleByTMDB(ctx, sqlc.GetMediaTitleByTMDBParams{
				Type:   mediaType,
				TmdbID: sql.NullInt64{Int64: tmdbID, Valid: true},
			}); err == nil {
				existing = row
				hasExisting = true
			}
		}

		titleID := existingID
		var episodesFetchedAt sql.NullString
		var posterLocalPath sql.NullString
		var meta TitleMetadata

		canonicalTitle := titleStr
		fetchedAtStr := nowStr

		if hasExisting {
			titleID = existing.ID
			episodesFetchedAt = existing.EpisodesFetchedAt
			posterLocalPath = existing.PosterLocalPath
			meta = parseTitleMetadata(existing.MetadataJson)
			if !isDefaultLang {
				// Preserve canonical DEFAULT_LANGUAGE fields when fetching a secondary language.
				canonicalTitle = existing.Title
				fetchedAtStr = existing.FetchedAt
			}
		} else {
			meta = parseTitleMetadata("{}")
		}
		if titleID == "" {
			titleID = uuid.NewString()
		}
		if cachedPoster != "" {
			posterLocalPath = sql.NullString{String: cachedPoster, Valid: true}
		}

		// Detect upstream TV season/episode count changes so background re-hydration runs
		// while retaining existing cached episodes and episodes_fetched_at until complete.
		if mediaType == "tv" && hasExisting && existing.EpisodesFetchedAt.Valid && existing.EpisodesFetchedAt.String != "" {
			seasonChanged := seasonCount.Valid && existing.SeasonCount.Valid && seasonCount.Int64 != existing.SeasonCount.Int64
			episodeChanged := episodeCount > 0 && meta.EpisodeCount > 0 && episodeCount != meta.EpisodeCount
			if seasonChanged || episodeChanged {
				meta.EpisodesNeedsRefresh = true
			}
		}
		if episodeCount > 0 {
			meta.EpisodeCount = episodeCount
		}

		// Update language-agnostic structural metadata fields.
		meta.VoteAverage = voteAverage
		meta.VoteCount = voteCount
		meta.Popularity = popularity
		if posterPath != "" {
			meta.PosterPath = posterPath
		}
		if backdropPath != "" {
			meta.BackdropPath = backdropPath
		}
		if releaseDate != "" {
			meta.ReleaseDate = releaseDate
		}
		if firstAirDate != "" {
			meta.FirstAirDate = firstAirDate
		}
		if imdbID != "" {
			meta.IMDBID = imdbID
		}
		if len(fetchedKeywords) > 0 {
			meta.Keywords = fetchedKeywords
		}
		if collectionID != nil {
			meta.CollectionID = collectionID
			meta.CollectionName = collectionName
		}
		meta.AvailabilityRefreshedAt[region] = nowStr

		// Record language-specific localized overlay.
		meta.Localizations[langKey] = LocalizedTitleMetadata{
			Title:       titleStr,
			Overview:    fetchedOverview,
			Tagline:     fetchedTagline,
			Genres:      fetchedGenres,
			RefreshedAt: nowStr,
		}

		if isDefaultLang {
			meta.Overview = fetchedOverview
			meta.Tagline = fetchedTagline
			meta.Genres = fetchedGenres
			meta.DetailsFetched = true
			meta.MetadataRefreshedAt = nowStr
		}

		var err error
		stored, err = q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID:                titleID,
			Type:              mediaType,
			TmdbID:            sql.NullInt64{Int64: tmdbID, Valid: true},
			Title:             canonicalTitle,
			OriginalTitle:     originalTitle,
			OriginalLanguage:  originalLanguage,
			ReleaseYear:       releaseYear,
			RuntimeMinutes:    runtimeMinutes,
			SeriesStatus:      seriesStatus,
			SeasonCount:       seasonCount,
			PosterLocalPath:   posterLocalPath,
			MetadataJson:      marshalTitleMetadata(meta),
			FetchedAt:         fetchedAtStr,
			EpisodesFetchedAt: episodesFetchedAt,
		})
		if err != nil {
			return fmt.Errorf("upsert media title: %w", err)
		}

		// Aliases: localized, original, and TMDB alternative titles.
		if err := upsertAliasIfValid(ctx, q, stored.ID, titleStr, primaryLangTag(language), "tmdb"); err != nil {
			return err
		}
		if originalTitle != "" {
			origTag := originalLanguage
			if origTag == "" {
				origTag = "original"
			}
			if err := upsertAliasIfValid(ctx, q, stored.ID, originalTitle, origTag, "tmdb"); err != nil {
				return err
			}
		}
		for _, alt := range altTitles {
			langTag := strings.ToLower(strings.TrimSpace(alt.ISO31661))
			if err := upsertAliasIfValid(ctx, q, stored.ID, alt.Title, langTag, "tmdb_alt"); err != nil {
				return err
			}
		}

		if imdbID != "" {
			if _, err := q.UpsertExternalID(ctx, sqlc.UpsertExternalIDParams{
				ID:         uuid.NewString(),
				Namespace:  "imdb",
				ExternalID: imdbID,
				EntityType: "title",
				TitleID:    sql.NullString{String: stored.ID, Valid: true},
				Confidence: 1.0,
			}); err != nil {
				return fmt.Errorf("upsert imdb external id: %w", err)
			}
		}

		// Persist regional watch providers (validating https:-only source_link).
		if err := persistRegionalAvailability(ctx, q, stored.ID, region, watchProviders.Results[region], nowStr, availExpiresStr); err != nil {
			return err
		}

		return nil
	})
	return stored, err
}

func (s *CatalogService) refreshAvailabilityOnly(ctx context.Context, title sqlc.MediaTitle, region string) (sqlc.MediaTitle, error) {
	wp, err := s.client.GetWatchProviders(ctx, title.Type, title.TmdbID.Int64)
	if err != nil {
		return sqlc.MediaTitle{}, err
	}

	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	availExpiresStr := now.Add(AvailabilityTTL).Format(time.RFC3339)

	var stored sqlc.MediaTitle
	err = s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		existing, err := q.GetMediaTitle(ctx, title.ID)
		if err != nil {
			return err
		}
		meta := parseTitleMetadata(existing.MetadataJson)
		meta.AvailabilityRefreshedAt[region] = nowStr

		stored, err = q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID:                existing.ID,
			Type:              existing.Type,
			TmdbID:            existing.TmdbID,
			Title:             existing.Title,
			OriginalTitle:     existing.OriginalTitle,
			OriginalLanguage:  existing.OriginalLanguage,
			ReleaseYear:       existing.ReleaseYear,
			RuntimeMinutes:    existing.RuntimeMinutes,
			SeriesStatus:      existing.SeriesStatus,
			SeasonCount:       existing.SeasonCount,
			PosterLocalPath:   existing.PosterLocalPath,
			MetadataJson:      marshalTitleMetadata(meta),
			FetchedAt:         existing.FetchedAt,
			EpisodesFetchedAt: existing.EpisodesFetchedAt,
		})
		if err != nil {
			return err
		}
		return persistRegionalAvailability(ctx, q, stored.ID, region, wp.Results[region], nowStr, availExpiresStr)
	})
	return stored, err
}

func persistRegionalAvailability(
	ctx context.Context,
	q *sqlc.Queries,
	titleID, region string,
	regOffers RegionWatchProviders,
	observedAt, expiresAt string,
) error {
	if err := q.DeleteAvailabilityByTitleRegion(ctx, sqlc.DeleteAvailabilityByTitleRegionParams{
		TitleID: titleID,
		Region:  region,
	}); err != nil {
		return fmt.Errorf("clear stale availability: %w", err)
	}

	// Validate source_link strictly as https: (Design Doc 6.1 & 12.3).
	var validLink sql.NullString
	if rawLink := strings.TrimSpace(regOffers.Link); rawLink != "" {
		if _, err := auth.ValidateHTTPSURL(rawLink); err == nil {
			validLink = sql.NullString{String: rawLink, Valid: true}
		}
	}

	// Load existing provider_tmdb_mappings for region to reuse canonical provider IDs.
	mappings, err := q.ListProviderTMDBMappings(ctx, region)
	if err != nil {
		return fmt.Errorf("list provider tmdb mappings: %w", err)
	}
	mappedProviderByTMDB := make(map[int64]string, len(mappings))
	for _, m := range mappings {
		mappedProviderByTMDB[m.TmdbProviderID] = m.ProviderID
	}

	offerGroups := []struct {
		offerType string
		entries   []WatchProviderEntry
	}{
		{"flatrate", regOffers.Flatrate},
		{"ads", regOffers.Ads},
		{"free", regOffers.Free},
		{"rent", regOffers.Rent},
		{"buy", regOffers.Buy},
	}

	for _, group := range offerGroups {
		for _, entry := range group.entries {
			if entry.ProviderID <= 0 {
				continue
			}
			providerID, ok := mappedProviderByTMDB[entry.ProviderID]
			if !ok {
				providerID = fmt.Sprintf("tmdb-%d", entry.ProviderID)
				displayName := strings.TrimSpace(entry.ProviderName)
				if displayName == "" {
					displayName = fmt.Sprintf("Provider %d", entry.ProviderID)
				}
				if _, err := q.UpsertProvider(ctx, sqlc.UpsertProviderParams{
					ID:          providerID,
					DisplayName: displayName,
					HomeUrl:     "https://www.themoviedb.org",
					IsActive:    1,
				}); err != nil {
					return fmt.Errorf("upsert tmdb provider %s: %w", providerID, err)
				}
				mappedProviderByTMDB[entry.ProviderID] = providerID
			}

			if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
				ID:             uuid.NewString(),
				TitleID:        titleID,
				ProviderID:     providerID,
				TmdbProviderID: entry.ProviderID,
				Region:         region,
				OfferType:      group.offerType,
				SourceLink:     validLink,
				ObservedAt:     observedAt,
				ExpiresAt:      expiresAt,
			}); err != nil {
				return fmt.Errorf("upsert availability (%s/%s): %w", providerID, group.offerType, err)
			}
		}
	}

	return nil
}

func normalizeLanguageKey(language string) string {
	return strings.ToLower(strings.TrimSpace(language))
}

func isMetadataStaleForLanguage(title sqlc.MediaTitle, meta TitleMetadata, langKey, defaultLangKey string, now time.Time) bool {
	ttl := MetadataTTL(title.Type, title.SeriesStatus.String)
	if langKey != "" && langKey != defaultLangKey {
		loc, ok := meta.Localizations[langKey]
		if !ok || loc.RefreshedAt == "" {
			return true
		}
		refreshedAt, err := time.Parse(time.RFC3339, loc.RefreshedAt)
		if err != nil {
			return true
		}
		return !now.Before(refreshedAt.Add(ttl))
	}

	if !meta.DetailsFetched {
		return true
	}
	tsStr := meta.MetadataRefreshedAt
	if tsStr == "" {
		tsStr = title.FetchedAt
	}
	refreshedAt, err := time.Parse(time.RFC3339, tsStr)
	if err != nil {
		return true
	}
	return !now.Before(refreshedAt.Add(ttl))
}

func needsEpisodeHydration(title sqlc.MediaTitle, meta TitleMetadata, now time.Time) bool {
	if title.Type != "tv" || !title.TmdbID.Valid || title.TmdbID.Int64 <= 0 {
		return false
	}
	if !title.EpisodesFetchedAt.Valid || strings.TrimSpace(title.EpisodesFetchedAt.String) == "" {
		return true
	}
	if meta.EpisodesNeedsRefresh {
		return true
	}
	fetchedAt, err := time.Parse(time.RFC3339, title.EpisodesFetchedAt.String)
	if err != nil {
		return true
	}
	ttl := MetadataTTL("tv", title.SeriesStatus.String)
	return !now.Before(fetchedAt.Add(ttl))
}

func isAvailabilityStale(rows []sqlc.Availability, meta TitleMetadata, region string, now time.Time) bool {
	tsStr := meta.AvailabilityRefreshedAt[region]
	if tsStr == "" {
		// If availability was seeded directly in SQLite without metadata_json timestamp,
		// rely on the row expires_at timestamps.
		if len(rows) == 0 {
			return true
		}
		for _, r := range rows {
			exp, err := time.Parse(time.RFC3339, r.ExpiresAt)
			if err != nil || !exp.After(now) {
				return true
			}
		}
		return false
	}
	refreshedAt, err := time.Parse(time.RFC3339, tsStr)
	if err != nil {
		return true
	}
	if !now.Before(refreshedAt.Add(AvailabilityTTL)) {
		return true
	}
	for _, r := range rows {
		exp, err := time.Parse(time.RFC3339, r.ExpiresAt)
		if err != nil || !exp.After(now) {
			return true
		}
	}
	return false
}

func (s *CatalogService) resolveRegion(region string) string {
	r := strings.ToUpper(strings.TrimSpace(region))
	if r == "" {
		return s.defaultRegion
	}
	return r
}

func (s *CatalogService) resolveLanguage(language string) string {
	l := strings.TrimSpace(language)
	if l == "" {
		return s.defaultLanguage
	}
	return l
}

func upsertAliasIfValid(ctx context.Context, q *sqlc.Queries, titleID, alias, langTag, source string) error {
	alias = strings.TrimSpace(alias)
	normalized := db.NormalizeAlias(alias)
	if normalized == "" {
		return nil
	}
	_, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
		TitleID:         titleID,
		Alias:           alias,
		NormalizedAlias: normalized,
		LanguageTag:     langTag,
		Source:          source,
	})
	return err
}

func (s *CatalogService) localResultsToHits(local []db.SearchResult, source string) []SearchHit {
	out := make([]SearchHit, 0, len(local))
	for _, r := range local {
		hit := mediaTitleToSearchHit(r.Title, r.MatchedAlias, source)
		if hit.PosterURL == nil && s.posterPrefetcher != nil && s.posterPrefetcher.IsPending(r.Title.ID) {
			hit.PosterPending = true
		}
		out = append(out, hit)
	}
	return out
}

func mediaTitleToSearchHit(t sqlc.MediaTitle, matchedAlias, source string) SearchHit {
	meta := parseTitleMetadata(t.MetadataJson)
	hit := SearchHit{
		ID:               t.ID,
		Type:             t.Type,
		Title:            t.Title,
		OriginalTitle:    t.OriginalTitle,
		OriginalLanguage: t.OriginalLanguage,
		Overview:         meta.Overview,
		MatchedAlias:     matchedAlias,
		Source:           source,
	}
	if t.TmdbID.Valid {
		v := t.TmdbID.Int64
		hit.TMDBID = &v
	}
	if t.ReleaseYear.Valid {
		v := t.ReleaseYear.Int64
		hit.ReleaseYear = &v
	}
	if t.PosterLocalPath.Valid && t.PosterLocalPath.String != "" {
		if apiURL := PosterAPIURL(t.PosterLocalPath.String); apiURL != "" {
			hit.PosterURL = &apiURL
		}
	}
	if meta.VoteAverage > 0 {
		v := meta.VoteAverage
		hit.VoteAverage = &v
	}
	return hit
}

func groupEpisodesBySeason(rows []sqlc.Episode) []SeasonGroup {
	if len(rows) == 0 {
		return []SeasonGroup{}
	}
	bySeason := make(map[int64][]EpisodeItem)
	seasonNums := make([]int64, 0)
	for _, ep := range rows {
		if _, exists := bySeason[ep.SeasonNumber]; !exists {
			seasonNums = append(seasonNums, ep.SeasonNumber)
		}
		item := EpisodeItem{
			ID:            ep.ID,
			SeasonNumber:  ep.SeasonNumber,
			EpisodeNumber: ep.EpisodeNumber,
			Name:          ep.Name,
		}
		if ep.AirDate.Valid && ep.AirDate.String != "" {
			v := ep.AirDate.String
			item.AirDate = &v
		}
		if ep.RuntimeSeconds.Valid && ep.RuntimeSeconds.Int64 > 0 {
			mins := ep.RuntimeSeconds.Int64 / 60
			item.RuntimeMinutes = &mins
		}
		bySeason[ep.SeasonNumber] = append(bySeason[ep.SeasonNumber], item)
	}
	sort.Slice(seasonNums, func(i, j int) bool { return seasonNums[i] < seasonNums[j] })

	groups := make([]SeasonGroup, 0, len(seasonNums))
	for _, num := range seasonNums {
		eps := bySeason[num]
		groups = append(groups, SeasonGroup{
			SeasonNumber: num,
			EpisodeCount: len(eps),
			Episodes:     eps,
		})
	}
	return groups
}

func parseYearFromDate(dateStr string) sql.NullInt64 {
	dateStr = strings.TrimSpace(dateStr)
	if len(dateStr) < 4 {
		return sql.NullInt64{}
	}
	y, err := strconv.ParseInt(dateStr[:4], 10, 64)
	if err != nil || y < 1800 || y > 2200 {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: y, Valid: true}
}

func genreNames(genres []Genre) []string {
	out := make([]string, 0, len(genres))
	for _, g := range genres {
		if name := strings.TrimSpace(g.Name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func keywordNames(kws []Keyword) []string {
	out := make([]string, 0, len(kws))
	for _, k := range kws {
		if name := strings.TrimSpace(k.Name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func primaryLangTag(language string) string {
	language = strings.TrimSpace(language)
	if language == "" {
		return "en"
	}
	if idx := strings.IndexAny(language, "-_"); idx > 0 {
		return strings.ToLower(language[:idx])
	}
	return strings.ToLower(language)
}

func nonEmptyOr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func nullInt64Or(a, b sql.NullInt64) sql.NullInt64 {
	if a.Valid {
		return a
	}
	return b
}

func sanitizeTMDBError(err error) string {
	if errors.Is(err, ErrNotConfigured) {
		return "TMDB API is not configured; showing locally cached results."
	}
	if errors.Is(err, ErrRateLimited) {
		return "TMDB rate limit reached; showing locally cached data."
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "TMDB request timed out; showing locally cached data."
	}
	return "TMDB is currently unavailable; showing locally cached data."
}
