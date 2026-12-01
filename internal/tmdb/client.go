package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

const (
	DefaultBaseURL        = "https://api.themoviedb.org"
	DefaultImageBaseURL   = "https://image.tmdb.org/t/p"
	DefaultRateLimit      = rate.Limit(20)
	DefaultRateBurst      = 30
	DefaultRequestTimeout = 10 * time.Second
	DefaultMaxRetries     = 2
	maxRetryAfterDelay    = 30 * time.Second
	defaultRetryDelay     = 1 * time.Second
	maxAPIResponseBytes   = 8 * 1024 * 1024 // 8 MiB safety cap for JSON API responses
)

var (
	// ErrNotConfigured is returned when no TMDB credential (TMDB_READ_TOKEN or TMDB_API_KEY) is set.
	ErrNotConfigured = errors.New("tmdb client is not configured")
	// ErrRateLimited is wrapped by RateLimitError when TMDB responds with HTTP 429 after retries.
	ErrRateLimited = errors.New("tmdb rate limit exceeded")
	// ErrNotFound is returned when TMDB responds with HTTP 404.
	ErrNotFound = errors.New("tmdb resource not found")
)

// RateLimitError represents an HTTP 429 response from TMDB.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("%s (retry after %s)", ErrRateLimited.Error(), e.RetryAfter)
	}
	return ErrRateLimited.Error()
}

func (e *RateLimitError) Unwrap() error {
	return ErrRateLimited
}

// APIError represents a non-2xx HTTP error from TMDB.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("tmdb api error (status %d): %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("tmdb api error (status %d)", e.StatusCode)
}

// ClientOptions configures the rate-limited TMDB client.
type ClientOptions struct {
	// ReadToken is the TMDB v4 Read Access Token sent via Authorization: Bearer.
	ReadToken string
	// APIKey is an optional TMDB v3 API key fallback (sent as api_key query param
	// when ReadToken is empty, or as Bearer if it looks like a JWT).
	APIKey string
	// BaseURL overrides https://api.themoviedb.org (useful for httptest.NewServer).
	BaseURL string
	// ImageBaseURL overrides https://image.tmdb.org/t/p (useful for httptest.NewServer).
	ImageBaseURL string
	// HTTPClient overrides the underlying HTTP client.
	HTTPClient *http.Client
	// RequestTimeout is the per-request timeout (defaults to 10s).
	RequestTimeout time.Duration
	// RateLimit is the steady-state token bucket rate (defaults to 20 req/s).
	RateLimit rate.Limit
	// RateBurst is the token bucket burst capacity (defaults to 30).
	RateBurst int
	// MaxRetries is the maximum number of retries on HTTP 429 (defaults to 2).
	MaxRetries int
	// MaxRetryAfter is the maximum Retry-After delay the client is willing to wait
	// before failing fast with ErrRateLimited (defaults to 30s). Delays exceeding
	// this budget are never clamped or retried early.
	MaxRetryAfter time.Duration
	// Now overrides time.Now for deterministic tests.
	Now func() time.Time
	// Sleep overrides context-aware sleeping for deterministic Retry-After tests.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Client is a concurrency-safe, rate-limited TMDB HTTP client.
type Client struct {
	readToken      string
	apiKey         string
	baseURL        string
	imageBaseURL   string
	httpClient     *http.Client
	limiter        *rate.Limiter
	requestTimeout time.Duration
	maxRetries     int
	maxRetryAfter  time.Duration
	now            func() time.Time
	sleep          func(ctx context.Context, d time.Duration) error
}

// NewClient constructs a rate-limited TMDB client with safe defaults.
func NewClient(opts ClientOptions) *Client {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	imageBaseURL := strings.TrimRight(strings.TrimSpace(opts.ImageBaseURL), "/")
	if imageBaseURL == "" {
		imageBaseURL = DefaultImageBaseURL
	}
	timeout := opts.RequestTimeout
	if timeout <= 0 {
		timeout = DefaultRequestTimeout
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: timeout}
	}
	rl := opts.RateLimit
	if rl <= 0 {
		rl = DefaultRateLimit
	}
	burst := opts.RateBurst
	if burst <= 0 {
		burst = DefaultRateBurst
	}
	maxRetries := opts.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	} else if maxRetries == 0 && opts.MaxRetries == 0 {
		maxRetries = DefaultMaxRetries
	}
	maxRetryAfter := opts.MaxRetryAfter
	if maxRetryAfter <= 0 {
		maxRetryAfter = maxRetryAfterDelay
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	sleepFn := opts.Sleep
	if sleepFn == nil {
		sleepFn = sleepContext
	}

	return &Client{
		readToken:      strings.TrimSpace(opts.ReadToken),
		apiKey:         strings.TrimSpace(opts.APIKey),
		baseURL:        baseURL,
		imageBaseURL:   imageBaseURL,
		httpClient:     httpClient,
		limiter:        rate.NewLimiter(rl, burst),
		requestTimeout: timeout,
		maxRetries:     maxRetries,
		maxRetryAfter:  maxRetryAfter,
		now:            nowFn,
		sleep:          sleepFn,
	}
}

// Configured reports whether the client has a TMDB credential configured.
func (c *Client) Configured() bool {
	if c == nil {
		return false
	}
	return c.readToken != "" || c.apiKey != ""
}

// ImageBaseURL returns the configured TMDB image base URL.
func (c *Client) ImageBaseURL() string {
	if c == nil {
		return DefaultImageBaseURL
	}
	return c.imageBaseURL
}

// RequestTimeout returns the configured per-request timeout.
func (c *Client) RequestTimeout() time.Duration {
	if c == nil {
		return DefaultRequestTimeout
	}
	return c.requestTimeout
}

// SearchMultiResult represents a single movie or TV result from /3/search/multi.
type SearchMultiResult struct {
	ID               int64   `json:"id"`
	MediaType        string  `json:"media_type"`
	Title            string  `json:"title,omitempty"`
	OriginalTitle    string  `json:"original_title,omitempty"`
	Name             string  `json:"name,omitempty"`
	OriginalName     string  `json:"original_name,omitempty"`
	OriginalLanguage string  `json:"original_language,omitempty"`
	Overview         string  `json:"overview,omitempty"`
	PosterPath       string  `json:"poster_path,omitempty"`
	BackdropPath     string  `json:"backdrop_path,omitempty"`
	ReleaseDate      string  `json:"release_date,omitempty"`
	FirstAirDate     string  `json:"first_air_date,omitempty"`
	VoteAverage      float64 `json:"vote_average,omitempty"`
	VoteCount        int64   `json:"vote_count,omitempty"`
	Popularity       float64 `json:"popularity,omitempty"`
}

// DisplayTitle returns the localized title (movie) or name (TV).
func (r SearchMultiResult) DisplayTitle() string {
	if r.MediaType == "tv" {
		if r.Name != "" {
			return r.Name
		}
		return r.Title
	}
	if r.Title != "" {
		return r.Title
	}
	return r.Name
}

// DisplayOriginalTitle returns the original title (movie) or original name (TV).
func (r SearchMultiResult) DisplayOriginalTitle() string {
	if r.MediaType == "tv" {
		if r.OriginalName != "" {
			return r.OriginalName
		}
		return r.OriginalTitle
	}
	if r.OriginalTitle != "" {
		return r.OriginalTitle
	}
	return r.OriginalName
}

// SearchMultiResponse is the filtered response from /3/search/multi (movies + TV only).
type SearchMultiResponse struct {
	Page         int                 `json:"page"`
	Results      []SearchMultiResult `json:"results"`
	TotalPages   int                 `json:"total_pages"`
	TotalResults int                 `json:"total_results"`
}

// Genre represents a TMDB genre entry.
type Genre struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// AlternativeTitle represents an alternative/localized title from TMDB.
type AlternativeTitle struct {
	ISO31661 string `json:"iso_3166_1"`
	Title    string `json:"title"`
	Type     string `json:"type"`
}

// AlternativeTitlesBlock handles TMDB's inconsistent movie ("titles") vs TV ("results") field names.
type AlternativeTitlesBlock struct {
	Titles  []AlternativeTitle `json:"titles,omitempty"`
	Results []AlternativeTitle `json:"results,omitempty"`
}

// All returns the combined alternative titles slice.
func (b AlternativeTitlesBlock) All() []AlternativeTitle {
	if len(b.Titles) > 0 {
		return b.Titles
	}
	return b.Results
}

// WatchProviderEntry represents a single streaming/rent/buy provider entry in TMDB watch/providers.
type WatchProviderEntry struct {
	ProviderID      int64  `json:"provider_id"`
	ProviderName    string `json:"provider_name"`
	LogoPath        string `json:"logo_path,omitempty"`
	DisplayPriority int    `json:"display_priority,omitempty"`
}

// RegionWatchProviders holds regional offers from TMDB watch/providers.
type RegionWatchProviders struct {
	Link     string               `json:"link,omitempty"`
	Flatrate []WatchProviderEntry `json:"flatrate,omitempty"`
	Ads      []WatchProviderEntry `json:"ads,omitempty"`
	Free     []WatchProviderEntry `json:"free,omitempty"`
	Rent     []WatchProviderEntry `json:"rent,omitempty"`
	Buy      []WatchProviderEntry `json:"buy,omitempty"`
}

// WatchProvidersResponse wraps regional watch provider results keyed by ISO 3166-1 region code.
type WatchProvidersResponse struct {
	ID      int64                           `json:"id,omitempty"`
	Results map[string]RegionWatchProviders `json:"results"`
}

// ExternalIDs holds external catalog identifiers returned by TMDB.
type ExternalIDs struct {
	IMDBID string `json:"imdb_id,omitempty"`
	TVDBID int64  `json:"tvdb_id,omitempty"`
}

// CollectionRef represents a TMDB movie franchise/collection reference.
type CollectionRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Keyword represents a TMDB keyword entry.
type Keyword struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// KeywordsBlock handles TMDB's movie ("keywords") vs TV ("results") keyword field names.
type KeywordsBlock struct {
	Keywords []Keyword `json:"keywords,omitempty"`
	Results  []Keyword `json:"results,omitempty"`
}

// All returns the combined keywords slice.
func (b KeywordsBlock) All() []Keyword {
	if len(b.Keywords) > 0 {
		return b.Keywords
	}
	return b.Results
}

// MovieDetails represents /3/movie/{id} with optional appended sub-resources.
type MovieDetails struct {
	ID                  int64                  `json:"id"`
	Title               string                 `json:"title"`
	OriginalTitle       string                 `json:"original_title"`
	OriginalLanguage    string                 `json:"original_language"`
	Overview            string                 `json:"overview"`
	Tagline             string                 `json:"tagline"`
	ReleaseDate         string                 `json:"release_date"`
	Runtime             int                    `json:"runtime"`
	Status              string                 `json:"status"`
	PosterPath          string                 `json:"poster_path"`
	BackdropPath        string                 `json:"backdrop_path"`
	VoteAverage         float64                `json:"vote_average"`
	VoteCount           int64                  `json:"vote_count"`
	Popularity          float64                `json:"popularity"`
	IMDBID              string                 `json:"imdb_id"`
	BelongsToCollection *CollectionRef         `json:"belongs_to_collection,omitempty"`
	Genres              []Genre                `json:"genres"`
	Keywords            KeywordsBlock          `json:"keywords,omitempty"`
	AlternativeTitles   AlternativeTitlesBlock `json:"alternative_titles"`
	WatchProviders      WatchProvidersResponse `json:"watch/providers"`
	ExternalIDs         ExternalIDs            `json:"external_ids"`
}

// TVSeasonSummary represents a season summary embedded in /3/tv/{id}.
type TVSeasonSummary struct {
	ID           int64  `json:"id"`
	SeasonNumber int    `json:"season_number"`
	Name         string `json:"name"`
	AirDate      string `json:"air_date"`
	EpisodeCount int    `json:"episode_count"`
	PosterPath   string `json:"poster_path"`
}

// TVDetails represents /3/tv/{id} with optional appended sub-resources.
type TVDetails struct {
	ID                int64                  `json:"id"`
	Name              string                 `json:"name"`
	OriginalName      string                 `json:"original_name"`
	OriginalLanguage  string                 `json:"original_language"`
	Overview          string                 `json:"overview"`
	Tagline           string                 `json:"tagline"`
	FirstAirDate      string                 `json:"first_air_date"`
	LastAirDate       string                 `json:"last_air_date"`
	EpisodeRunTime    []int                  `json:"episode_run_time"`
	Status            string                 `json:"status"`
	NumberOfSeasons   int                    `json:"number_of_seasons"`
	NumberOfEpisodes  int                    `json:"number_of_episodes"`
	PosterPath        string                 `json:"poster_path"`
	BackdropPath      string                 `json:"backdrop_path"`
	VoteAverage       float64                `json:"vote_average"`
	VoteCount         int64                  `json:"vote_count"`
	Popularity        float64                `json:"popularity"`
	Genres            []Genre                `json:"genres"`
	Keywords          KeywordsBlock          `json:"keywords,omitempty"`
	Seasons           []TVSeasonSummary      `json:"seasons"`
	AlternativeTitles AlternativeTitlesBlock `json:"alternative_titles"`
	WatchProviders    WatchProvidersResponse `json:"watch/providers"`
	ExternalIDs       ExternalIDs            `json:"external_ids"`
}

// DiscoverParams configures TMDB /3/discover/movie and /3/discover/tv queries.
type DiscoverParams struct {
	WatchRegion                string
	WithWatchProviders         []int64
	WithWatchMonetizationTypes []string
	Language                   string
	WithOriginalLanguage       string
	WithGenres                 []int64
	RuntimeLTE                 int
	YearMin                    int
	YearMax                    int
	WithStatus                 string
	SortBy                     string
	Page                       int
}

// DiscoverResult represents a single item from /3/discover/movie or /3/discover/tv.
type DiscoverResult struct {
	ID               int64   `json:"id"`
	MediaType        string  `json:"media_type,omitempty"`
	Title            string  `json:"title,omitempty"`
	OriginalTitle    string  `json:"original_title,omitempty"`
	Name             string  `json:"name,omitempty"`
	OriginalName     string  `json:"original_name,omitempty"`
	OriginalLanguage string  `json:"original_language,omitempty"`
	Overview         string  `json:"overview,omitempty"`
	PosterPath       string  `json:"poster_path,omitempty"`
	BackdropPath     string  `json:"backdrop_path,omitempty"`
	ReleaseDate      string  `json:"release_date,omitempty"`
	FirstAirDate     string  `json:"first_air_date,omitempty"`
	VoteAverage      float64 `json:"vote_average,omitempty"`
	VoteCount        int64   `json:"vote_count,omitempty"`
	Popularity       float64 `json:"popularity,omitempty"`
	GenreIDs         []int64 `json:"genre_ids,omitempty"`
}

// DisplayTitle returns the localized title (movie) or name (TV).
func (r DiscoverResult) DisplayTitle() string {
	if r.MediaType == "tv" {
		if r.Name != "" {
			return r.Name
		}
		return r.Title
	}
	if r.Title != "" {
		return r.Title
	}
	return r.Name
}

// DisplayOriginalTitle returns the original title (movie) or original name (TV).
func (r DiscoverResult) DisplayOriginalTitle() string {
	if r.MediaType == "tv" {
		if r.OriginalName != "" {
			return r.OriginalName
		}
		return r.OriginalTitle
	}
	if r.OriginalTitle != "" {
		return r.OriginalTitle
	}
	return r.OriginalName
}

// DiscoverResponse wraps a page of TMDB /3/discover/{movie|tv} results.
type DiscoverResponse struct {
	Page         int              `json:"page"`
	Results      []DiscoverResult `json:"results"`
	TotalPages   int              `json:"total_pages"`
	TotalResults int              `json:"total_results"`
}

// TVEpisode represents an episode returned by /3/tv/{id}/season/{season_number}.
type TVEpisode struct {
	ID            int64  `json:"id"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	Name          string `json:"name"`
	Overview      string `json:"overview"`
	AirDate       string `json:"air_date"`
	Runtime       *int   `json:"runtime"`
}

// TVSeasonDetails represents /3/tv/{id}/season/{season_number}.
type TVSeasonDetails struct {
	ID           int64       `json:"id"`
	SeasonNumber int         `json:"season_number"`
	Name         string      `json:"name"`
	AirDate      string      `json:"air_date"`
	Episodes     []TVEpisode `json:"episodes"`
}

// SearchMulti calls /3/search/multi and filters results to movies and TV series only (excluding person).
func (c *Client) SearchMulti(ctx context.Context, query, language string, page int) (*SearchMultiResponse, error) {
	q := url.Values{}
	q.Set("query", query)
	q.Set("include_adult", "false")
	if language != "" {
		q.Set("language", language)
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}

	var raw SearchMultiResponse
	if err := c.getJSON(ctx, "/3/search/multi", q, &raw); err != nil {
		return nil, err
	}

	filtered := make([]SearchMultiResult, 0, len(raw.Results))
	for _, item := range raw.Results {
		if item.MediaType == "movie" || item.MediaType == "tv" {
			filtered = append(filtered, item)
		}
	}
	raw.Results = filtered
	return &raw, nil
}

// GetMovieDetails fetches /3/movie/{id} with alternative_titles, watch/providers, and external_ids.
func (c *Client) GetMovieDetails(ctx context.Context, tmdbID int64, language string) (*MovieDetails, error) {
	q := url.Values{}
	if language != "" {
		q.Set("language", language)
	}
	q.Set("append_to_response", "alternative_titles,watch/providers,external_ids")

	var out MovieDetails
	if err := c.getJSON(ctx, fmt.Sprintf("/3/movie/%d", tmdbID), q, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTVDetails fetches /3/tv/{id} with alternative_titles, watch/providers, and external_ids.
func (c *Client) GetTVDetails(ctx context.Context, tmdbID int64, language string) (*TVDetails, error) {
	q := url.Values{}
	if language != "" {
		q.Set("language", language)
	}
	q.Set("append_to_response", "alternative_titles,watch/providers,external_ids")

	var out TVDetails
	if err := c.getJSON(ctx, fmt.Sprintf("/3/tv/%d", tmdbID), q, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTVSeason fetches /3/tv/{id}/season/{seasonNumber}.
func (c *Client) GetTVSeason(ctx context.Context, tmdbID int64, seasonNumber int, language string) (*TVSeasonDetails, error) {
	q := url.Values{}
	if language != "" {
		q.Set("language", language)
	}

	var out TVSeasonDetails
	if err := c.getJSON(ctx, fmt.Sprintf("/3/tv/%d/season/%d", tmdbID, seasonNumber), q, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetAlternativeTitles fetches /3/{movie|tv}/{id}/alternative_titles.
func (c *Client) GetAlternativeTitles(ctx context.Context, mediaType string, tmdbID int64) ([]AlternativeTitle, error) {
	if mediaType != "movie" && mediaType != "tv" {
		return nil, fmt.Errorf("unsupported media type %q", mediaType)
	}
	var out AlternativeTitlesBlock
	if err := c.getJSON(ctx, fmt.Sprintf("/3/%s/%d/alternative_titles", mediaType, tmdbID), nil, &out); err != nil {
		return nil, err
	}
	return out.All(), nil
}

// DiscoverMovies calls /3/discover/movie with regional watch-provider and catalog filters.
func (c *Client) DiscoverMovies(ctx context.Context, params DiscoverParams) (*DiscoverResponse, error) {
	q := buildDiscoverQuery("movie", params)
	var out DiscoverResponse
	if err := c.getJSON(ctx, "/3/discover/movie", q, &out); err != nil {
		return nil, err
	}
	for i := range out.Results {
		out.Results[i].MediaType = "movie"
	}
	return &out, nil
}

// DiscoverTV calls /3/discover/tv with regional watch-provider and catalog filters.
func (c *Client) DiscoverTV(ctx context.Context, params DiscoverParams) (*DiscoverResponse, error) {
	q := buildDiscoverQuery("tv", params)
	var out DiscoverResponse
	if err := c.getJSON(ctx, "/3/discover/tv", q, &out); err != nil {
		return nil, err
	}
	for i := range out.Results {
		out.Results[i].MediaType = "tv"
	}
	return &out, nil
}

func buildDiscoverQuery(mediaType string, params DiscoverParams) url.Values {
	q := url.Values{}
	q.Set("include_adult", "false")
	if params.Language != "" {
		q.Set("language", params.Language)
	}
	if params.WatchRegion != "" {
		q.Set("watch_region", strings.ToUpper(strings.TrimSpace(params.WatchRegion)))
	}
	if len(params.WithWatchProviders) > 0 {
		parts := make([]string, 0, len(params.WithWatchProviders))
		for _, id := range params.WithWatchProviders {
			if id > 0 {
				parts = append(parts, strconv.FormatInt(id, 10))
			}
		}
		if len(parts) > 0 {
			q.Set("with_watch_providers", strings.Join(parts, "|"))
		}
	}
	if len(params.WithWatchMonetizationTypes) > 0 {
		q.Set("with_watch_monetization_types", strings.Join(params.WithWatchMonetizationTypes, "|"))
	}
	if params.WithOriginalLanguage != "" {
		q.Set("with_original_language", strings.ToLower(strings.TrimSpace(params.WithOriginalLanguage)))
	}
	if len(params.WithGenres) > 0 {
		parts := make([]string, 0, len(params.WithGenres))
		for _, id := range params.WithGenres {
			if id > 0 {
				parts = append(parts, strconv.FormatInt(id, 10))
			}
		}
		if len(parts) > 0 {
			q.Set("with_genres", strings.Join(parts, ","))
		}
	}
	if params.RuntimeLTE > 0 {
		q.Set("with_runtime.lte", strconv.Itoa(params.RuntimeLTE))
	}
	if params.YearMin > 0 {
		if mediaType == "tv" {
			q.Set("first_air_date.gte", fmt.Sprintf("%04d-01-01", params.YearMin))
		} else {
			q.Set("primary_release_date.gte", fmt.Sprintf("%04d-01-01", params.YearMin))
		}
	}
	if params.YearMax > 0 {
		if mediaType == "tv" {
			q.Set("first_air_date.lte", fmt.Sprintf("%04d-12-31", params.YearMax))
		} else {
			q.Set("primary_release_date.lte", fmt.Sprintf("%04d-12-31", params.YearMax))
		}
	}
	if mediaType == "tv" && strings.TrimSpace(params.WithStatus) != "" {
		q.Set("with_status", strings.TrimSpace(params.WithStatus))
	}
	sortBy := strings.TrimSpace(params.SortBy)
	if sortBy == "" {
		sortBy = "popularity.desc"
	}
	q.Set("sort_by", sortBy)
	if params.Page > 0 {
		q.Set("page", strconv.Itoa(params.Page))
	}
	return q
}

// GetWatchProviders fetches /3/{movie|tv}/{id}/watch/providers.
func (c *Client) GetWatchProviders(ctx context.Context, mediaType string, tmdbID int64) (*WatchProvidersResponse, error) {
	if mediaType != "movie" && mediaType != "tv" {
		return nil, fmt.Errorf("unsupported media type %q", mediaType)
	}
	var out WatchProvidersResponse
	if err := c.getJSON(ctx, fmt.Sprintf("/3/%s/%d/watch/providers", mediaType, tmdbID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FetchW342Poster downloads a w342 poster image through the shared rate limiter and bounded HTTP client.
func (c *Client) FetchW342Poster(ctx context.Context, posterPath string, maxBytes int64) ([]byte, string, error) {
	if err := validateTMDBPosterPath(posterPath); err != nil {
		return nil, "", err
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxPosterBytes
	}

	imgURL := c.imageBaseURL + "/w342" + posterPath
	resp, err := c.doWithRetry(ctx, func(reqCtx context.Context) (*http.Request, error) {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, imgURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "image/webp,image/jpeg,image/png,*/*;q=0.8")
		return req, nil
	})
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, "", ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", &APIError{StatusCode: resp.StatusCode, Message: "image fetch failed"}
	}

	// Read up to maxBytes + 1 to detect oversized responses without buffering unbounded memory.
	limited := io.LimitReader(resp.Body, maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, "", fmt.Errorf("read poster body: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, "", ErrPosterTooLarge
	}

	return data, resp.Header.Get("Content-Type"), nil
}

func (c *Client) getJSON(ctx context.Context, path string, query url.Values, dst any) error {
	if !c.Configured() {
		return ErrNotConfigured
	}

	fullURL := c.baseURL + path
	q := url.Values{}
	for k, vals := range query {
		for _, v := range vals {
			q.Add(k, v)
		}
	}

	useBearer := c.readToken != ""
	bearerToken := c.readToken
	if !useBearer && c.apiKey != "" {
		// Support v4 JWT tokens even if placed in TMDB_API_KEY; otherwise send v3 api_key query param.
		if strings.Count(c.apiKey, ".") == 2 {
			useBearer = true
			bearerToken = c.apiKey
		} else {
			q.Set("api_key", c.apiKey)
		}
	}

	if encoded := q.Encode(); encoded != "" {
		fullURL += "?" + encoded
	}

	resp, err := c.doWithRetry(ctx, func(reqCtx context.Context) (*http.Request, error) {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fullURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		if useBearer {
			req.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return fmt.Errorf("read tmdb response: %w", err)
	}

	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errPayload struct {
			StatusMessage string `json:"status_message"`
		}
		_ = json.Unmarshal(body, &errPayload)
		return &APIError{
			StatusCode: resp.StatusCode,
			Message:    errPayload.StatusMessage,
		}
	}

	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode tmdb response: %w", err)
	}
	return nil
}

func (c *Client) doWithRetry(ctx context.Context, buildReq func(reqCtx context.Context) (*http.Request, error)) (*http.Response, error) {
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if err := c.limiter.Wait(ctx); err != nil {
			return nil, err
		}

		reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
		req, err := buildReq(reqCtx)
		if err != nil {
			cancel()
			return nil, err
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			cancel()
			return nil, err
		}

		if resp.StatusCode != http.StatusTooManyRequests {
			// Attach cancel to body close so the request context stays alive while reading body.
			resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}
			return resp, nil
		}

		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), c.now())
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		cancel()

		// Never clamp and retry early when Retry-After exceeds the local wait budget.
		if retryAfter > c.maxRetryAfter || attempt >= c.maxRetries {
			return nil, &RateLimitError{RetryAfter: retryAfter}
		}

		if err := c.sleep(ctx, retryAfter); err != nil {
			return nil, err
		}
	}

	return nil, &RateLimitError{}
}

func parseRetryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return defaultRetryDelay
	}
	if secs, err := strconv.Atoi(header); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(header); err == nil {
		d := t.Sub(now)
		if d <= 0 {
			return 0
		}
		return d
	}
	return defaultRetryDelay
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type cancelOnCloseReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnCloseReadCloser) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}
