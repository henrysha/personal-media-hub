package tmdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/subscriptions"
)

const (
	// AvailabilityStatusVerified indicates at least one fresh (expires_at > now)
	// eligible entitled streaming offer exists locally.
	AvailabilityStatusVerified = "verified"
	// AvailabilityStatusStale indicates only expired (expires_at <= now) offers
	// exist locally and need refresh.
	AvailabilityStatusStale = "stale"
	// AvailabilityStatusUnverified indicates no local regional availability rows
	// exist yet (for example a cold-cache upstream TMDB discover hit).
	AvailabilityStatusUnverified = "unverified"

	// maxColdEpisodeDetailsLookups caps per-request TMDB /3/tv/{id} lookups
	// used to resolve unknown episode_count on cold-cache max_episodes queries.
	maxColdEpisodeDetailsLookups = 10
	// DefaultColdEpisodeEnrichBudget is the shared time budget for all cold-cache
	// TV episode_count metadata lookups in a single Discover request.
	DefaultColdEpisodeEnrichBudget = 2500 * time.Millisecond
)

// EntitledProviderSummary summarizes an active entitled provider for a region.
type EntitledProviderSummary struct {
	ProviderID      string  `json:"provider_id"`
	ProviderName    string  `json:"provider_name"`
	TMDBProviderIDs []int64 `json:"tmdb_provider_ids"`
}

// ResolvedEntitlements holds active subscription entitlements expanded through
// provider_tmdb_mappings for a specific region and calendar date.
type ResolvedEntitlements struct {
	Region                  string
	Today                   string
	EntitledProviders       map[string]bool               // canonical provider_id -> true
	ProviderOfferTypes      map[string]map[string]bool    // canonical provider_id -> allowed offer types
	EligibleTMDBMappings    map[int64]string              // eligible tmdb_provider_id -> canonical provider_id
	TMDBOfferTypes          map[int64]map[string]bool     // eligible tmdb_provider_id -> allowed offer types
	EntitledTMDBProviderIDs []int64                       // sorted keys of EligibleTMDBMappings
	PaidTMDBProviderIDs     []int64                       // sorted eligible TMDB IDs allowing flatrate+ads
	FreeTMDBProviderIDs     []int64                       // sorted eligible TMDB IDs allowing free+ads
	MappingsByTMDB          map[int64]sqlc.ProviderTmdbMapping
	ProviderNames           map[string]string
	Summaries               []EntitledProviderSummary
}

func (e *ResolvedEntitlements) allowsOffer(providerID string, tmdbID int64, offerType string) bool {
	if e == nil {
		return false
	}
	if len(e.TMDBOfferTypes) > 0 || len(e.ProviderOfferTypes) > 0 {
		if offers, ok := e.TMDBOfferTypes[tmdbID]; ok {
			return offers[offerType]
		}
		if offers, ok := e.ProviderOfferTypes[providerID]; ok {
			return offers[offerType]
		}
		return false
	}
	return offerType == "flatrate" || offerType == "ads"
}

func offerTypesForPlanTier(planTier string) []string {
	if strings.EqualFold(strings.TrimSpace(planTier), subscriptions.PlanTierFree) {
		return []string{"free", "ads"}
	}
	return []string{"flatrate", "ads"}
}

// ReconciledTitleAvailability groups a title's regional availability with
// canonical provider IDs, separating fresh entitled streaming offers, stale
// entitled streaming offers, and rent/buy transactional offers.
type ReconciledTitleAvailability struct {
	EntitledOffers      []AvailabilityOffer // ONLY fresh (expires_at > now) eligible entitled offers
	StaleEntitledOffers []AvailabilityOffer // expired (expires_at <= now) eligible entitled offers
	StreamingOffers     []AvailabilityOffer // all flatrate/ads/free offers
	TransactionalOffers []AvailabilityOffer // rent/buy offers, strictly separate
	HasFreshEntitled    bool
	HasStaleEntitled    bool
	AvailabilityStale   bool
}

// DiscoverQuery specifies filters for GET /api/discover.
type DiscoverQuery struct {
	// EntitledOnly restricts confirmed results to actively subscribed streaming services.
	// When nil, defaults to true if active subscriptions exist, false otherwise.
	EntitledOnly    *bool
	MediaType       string // "", "movie", "tv"
	Language        string // original language filter (e.g. "ko", "en")
	Genre           string // genre name or TMDB genre ID
	MaxRuntime      int    // maximum runtime in minutes (<= 0 disables)
	YearMin         int    // inclusive release year minimum
	YearMax         int    // inclusive release year maximum
	CompletedOnly   bool   // TV only: series_status IN ('ended', 'canceled')
	MaxEpisodes     int    // TV only: regular episode count <= MaxEpisodes
	Region          string
	Today           string // YYYY-MM-DD in household timezone; defaults to UTC today
	DisplayLanguage string
	Limit           int
	LocalOnly       bool
}

// DiscoverItem is one title returned by GET /api/discover.
type DiscoverItem struct {
	ID                     string              `json:"id"`
	Type                   string              `json:"type" enum:"movie,tv"`
	TMDBID                 *int64              `json:"tmdb_id,omitempty"`
	Title                  string              `json:"title"`
	OriginalTitle          string              `json:"original_title"`
	OriginalLanguage       string              `json:"original_language"`
	ReleaseYear            *int64              `json:"release_year,omitempty"`
	RuntimeMinutes         *int64              `json:"runtime_minutes,omitempty"`
	SeriesStatus           *string             `json:"series_status,omitempty"`
	EpisodeCount           *int                `json:"episode_count,omitempty"`
	Genres                 []string            `json:"genres"`
	Overview               string              `json:"overview,omitempty"`
	PosterURL              *string             `json:"poster_url,omitempty"`
	PosterPending          bool                `json:"poster_pending,omitempty"`
	VoteAverage            *float64            `json:"vote_average,omitempty"`
	EntitledOffers         []AvailabilityOffer `json:"entitled_offers"`
	StaleEntitledOffers    []AvailabilityOffer `json:"stale_entitled_offers"`
	StreamingOffers        []AvailabilityOffer `json:"streaming_offers"`
	TransactionalOffers    []AvailabilityOffer `json:"transactional_offers"`
	AvailabilityStatus     string              `json:"availability_status" enum:"verified,stale,unverified"`
	AvailabilityStale      bool                `json:"availability_stale"`
	AvailabilityUnverified bool                `json:"availability_unverified"`
	Source                 string              `json:"source"`
}

// DiscoverCatalogResponse is returned by CatalogService.Discover and GET /api/discover.
type DiscoverCatalogResponse struct {
	Region                   string                    `json:"region"`
	Language                 string                    `json:"language"`
	EntitledOnly             bool                      `json:"entitled_only"`
	ActiveEntitledProviders  []EntitledProviderSummary `json:"active_entitled_providers"`
	Results                  []DiscoverItem            `json:"results"`
	UnverifiedOrStaleResults []DiscoverItem            `json:"unverified_or_stale_results"`
	Source                   string                    `json:"source"`
	Offline                  bool                      `json:"offline"`
	Stale                    bool                      `json:"stale"`
	Warning                  *string                   `json:"warning,omitempty"`
	Attribution              Attribution               `json:"attribution"`
}

// ResolveEntitledProviders loads subscriptions active on today (honoring status,
// started_on <= today, and ended_on == "" || ended_on >= today), expands
// provider_tmdb_mappings for region, and enforces explicit per-mapping
// eligibility: include_by_default = 1 mappings are included for their entitled
// provider, while include_by_default = 0 (including addon_channel) mappings
// require an explicit mapping ID token in plan_tier (e.g. "1825", "tmdb:1825",
// or "addon_channel:1825"). Free-text plan_tier strings never unlock add-ons or
// sibling non-default mappings.
func ResolveEntitledProviders(ctx context.Context, q *sqlc.Queries, region, today string) (*ResolvedEntitlements, error) {
	region = strings.ToUpper(strings.TrimSpace(region))
	if region == "" {
		region = "US"
	}
	today = strings.TrimSpace(today)
	if today == "" {
		today = time.Now().UTC().Format("2006-01-02")
	}

	subs, err := q.ListSubscriptions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list subscriptions: %w", err)
	}
	allEnts, err := q.ListAllSubscriptionEntitlements(ctx)
	if err != nil {
		return nil, fmt.Errorf("list subscription entitlements: %w", err)
	}
	providers, err := q.ListProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list providers: %w", err)
	}
	mappings, err := q.ListProviderTMDBMappings(ctx, region)
	if err != nil {
		return nil, fmt.Errorf("list provider tmdb mappings: %w", err)
	}

	providerNames := make(map[string]string, len(providers))
	for _, p := range providers {
		providerNames[p.ID] = p.DisplayName
	}

	activeSubPlanTier := make(map[string]string)
	for _, s := range subs {
		endedOn := ""
		if s.EndedOn.Valid {
			endedOn = s.EndedOn.String
		}
		if subscriptions.IsActiveOn(s.Status, s.StartedOn, endedOn, today) {
			tier := s.PlanTier
			if tier == "" {
				tier = subscriptions.PlanTierPaid
			}
			activeSubPlanTier[s.ID] = tier
		}
	}

	// Map entitled provider_id -> allowed offer types and explicitly targeted TMDB mapping IDs.
	providerOfferTypes := make(map[string]map[string]bool)
	entitledExplicitTMDBOffers := make(map[string]map[int64]map[string]bool)
	for _, e := range allEnts {
		tier, active := activeSubPlanTier[e.SubscriptionID]
		if !active {
			continue
		}
		allowedOffers := offerTypesForPlanTier(tier)
		if providerOfferTypes[e.ProviderID] == nil {
			providerOfferTypes[e.ProviderID] = make(map[string]bool)
		}
		for _, ot := range allowedOffers {
			providerOfferTypes[e.ProviderID][ot] = true
		}
		if entitledExplicitTMDBOffers[e.ProviderID] == nil {
			entitledExplicitTMDBOffers[e.ProviderID] = make(map[int64]map[string]bool)
		}
		if e.PlanTier.Valid {
			for _, id := range parseExplicitMappingIDs(e.PlanTier.String) {
				if entitledExplicitTMDBOffers[e.ProviderID][id] == nil {
					entitledExplicitTMDBOffers[e.ProviderID][id] = make(map[string]bool)
				}
				for _, ot := range allowedOffers {
					entitledExplicitTMDBOffers[e.ProviderID][id][ot] = true
				}
			}
		}
	}

	res := &ResolvedEntitlements{
		Region:               region,
		Today:                today,
		EntitledProviders:    make(map[string]bool, len(providerOfferTypes)),
		ProviderOfferTypes:   providerOfferTypes,
		EligibleTMDBMappings: make(map[int64]string),
		TMDBOfferTypes:       make(map[int64]map[string]bool),
		MappingsByTMDB:       make(map[int64]sqlc.ProviderTmdbMapping, len(mappings)),
		ProviderNames:        providerNames,
		Summaries:            []EntitledProviderSummary{},
	}

	for pid := range providerOfferTypes {
		res.EntitledProviders[pid] = true
	}

	tmdbIDsByProvider := make(map[string][]int64)

	for _, m := range mappings {
		res.MappingsByTMDB[m.TmdbProviderID] = m

		defaultOffers, isEntitled := providerOfferTypes[m.ProviderID]
		if !isEntitled {
			continue
		}

		explicitOffers := entitledExplicitTMDBOffers[m.ProviderID][m.TmdbProviderID]
		if m.IncludeByDefault != 1 && len(explicitOffers) == 0 {
			continue
		}

		offerSet := make(map[string]bool)
		if m.IncludeByDefault == 1 {
			for ot := range defaultOffers {
				offerSet[ot] = true
			}
		}
		for ot := range explicitOffers {
			offerSet[ot] = true
		}
		if len(offerSet) == 0 {
			continue
		}

		res.EligibleTMDBMappings[m.TmdbProviderID] = m.ProviderID
		res.TMDBOfferTypes[m.TmdbProviderID] = offerSet
		tmdbIDsByProvider[m.ProviderID] = append(tmdbIDsByProvider[m.ProviderID], m.TmdbProviderID)
	}

	res.EntitledTMDBProviderIDs = make([]int64, 0, len(res.EligibleTMDBMappings))
	res.PaidTMDBProviderIDs = make([]int64, 0, len(res.EligibleTMDBMappings))
	res.FreeTMDBProviderIDs = make([]int64, 0, len(res.EligibleTMDBMappings))
	for id := range res.EligibleTMDBMappings {
		res.EntitledTMDBProviderIDs = append(res.EntitledTMDBProviderIDs, id)
		if offers := res.TMDBOfferTypes[id]; offers != nil {
			if offers["flatrate"] {
				res.PaidTMDBProviderIDs = append(res.PaidTMDBProviderIDs, id)
			}
			if offers["free"] {
				res.FreeTMDBProviderIDs = append(res.FreeTMDBProviderIDs, id)
			}
		}
	}
	sort.Slice(res.EntitledTMDBProviderIDs, func(i, j int) bool {
		return res.EntitledTMDBProviderIDs[i] < res.EntitledTMDBProviderIDs[j]
	})
	sort.Slice(res.PaidTMDBProviderIDs, func(i, j int) bool {
		return res.PaidTMDBProviderIDs[i] < res.PaidTMDBProviderIDs[j]
	})
	sort.Slice(res.FreeTMDBProviderIDs, func(i, j int) bool {
		return res.FreeTMDBProviderIDs[i] < res.FreeTMDBProviderIDs[j]
	})

	entitledPIDs := make([]string, 0, len(res.EntitledProviders))
	for pid := range res.EntitledProviders {
		entitledPIDs = append(entitledPIDs, pid)
	}
	sort.Strings(entitledPIDs)
	for _, pid := range entitledPIDs {
		ids := tmdbIDsByProvider[pid]
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		if ids == nil {
			ids = []int64{}
		}
		pName := providerNames[pid]
		if pName == "" {
			pName = pid
		}
		res.Summaries = append(res.Summaries, EntitledProviderSummary{
			ProviderID:      pid,
			ProviderName:    pName,
			TMDBProviderIDs: ids,
		})
	}

	return res, nil
}

// parseExplicitMappingIDs extracts explicitly targeted TMDB watch-provider IDs
// from subscription_entitlements.plan_tier. Accepted tokens (comma or semicolon
// separated) are:
//   - exact positive integer: "1825"
//   - explicit prefix + positive integer: "tmdb:1825", "addon_channel:1825", "mapping:1825"
//
// Free-text descriptions such as "no add-on channels" or "with ads" return nil.
func parseExplicitMappingIDs(planTier string) []int64 {
	raw := strings.TrimSpace(planTier)
	if raw == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';'
	})
	var ids []int64
	for _, part := range parts {
		tok := strings.ToLower(strings.TrimSpace(part))
		if tok == "" {
			continue
		}
		for _, prefix := range []string{"addon_channel:", "tmdb:", "mapping:"} {
			if strings.HasPrefix(tok, prefix) {
				tok = strings.TrimSpace(strings.TrimPrefix(tok, prefix))
				break
			}
		}
		if id, err := strconv.ParseInt(tok, 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

// ReconcileAvailabilityForRegion reconciles all regional availability rows
// against provider_tmdb_mappings (including legacy Phase 1 tmdb-* provider IDs),
// applies the exact same per-mapping eligibility check used by upstream TMDB
// Discover, validates https:-only source_link URLs, marks expires_at <= now as
// stale, and separates fresh entitled offers, stale entitled offers, and
// rent/buy transactional offers.
func ReconcileAvailabilityForRegion(
	rows []sqlc.Availability,
	ent *ResolvedEntitlements,
	now time.Time,
) map[string]*ReconciledTitleAvailability {
	byTitle := make(map[string]*ReconciledTitleAvailability)

	type dedupeKey struct {
		titleID    string
		providerID string
		tmdbID     int64
		offerType  string
	}
	seen := make(map[dedupeKey]struct{})

	for _, av := range rows {
		resolvedPID := av.ProviderID
		eligibleForEntitlement := false

		if m, hasMapping := ent.MappingsByTMDB[av.TmdbProviderID]; hasMapping {
			if m.ProviderID == av.ProviderID || av.ProviderID == fmt.Sprintf("tmdb-%d", m.TmdbProviderID) {
				resolvedPID = m.ProviderID
			}
			// Exact same per-mapping eligibility predicate as upstream TMDB Discover:
			// both addon_channel and any other include_by_default = 0 mapping must be
			// explicitly present in EligibleTMDBMappings.
			if eligiblePID, ok := ent.EligibleTMDBMappings[av.TmdbProviderID]; ok && eligiblePID == resolvedPID {
				eligibleForEntitlement = true
			}
		} else if ent.EntitledProviders[resolvedPID] && av.ProviderID == resolvedPID {
			// Unmapped custom provider explicitly entitled directly.
			eligibleForEntitlement = true
		}

		var linkPtr *string
		if av.SourceLink.Valid && av.SourceLink.String != "" {
			if _, err := auth.ValidateHTTPSURL(av.SourceLink.String); err == nil {
				link := av.SourceLink.String
				linkPtr = &link
			}
		}

		offerStale := true
		if exp, err := time.Parse(time.RFC3339, av.ExpiresAt); err == nil {
			offerStale = !exp.After(now)
		}

		pName := ent.ProviderNames[resolvedPID]
		if pName == "" {
			pName = ent.ProviderNames[av.ProviderID]
		}
		if pName == "" {
			pName = resolvedPID
		}

		offer := AvailabilityOffer{
			ProviderID:     resolvedPID,
			ProviderName:   pName,
			TMDBProviderID: av.TmdbProviderID,
			Region:         av.Region,
			OfferType:      av.OfferType,
			SourceLink:     linkPtr,
			ObservedAt:     av.ObservedAt,
			ExpiresAt:      av.ExpiresAt,
			IsStale:        offerStale,
		}

		rec := byTitle[av.TitleID]
		if rec == nil {
			rec = &ReconciledTitleAvailability{
				EntitledOffers:      []AvailabilityOffer{},
				StaleEntitledOffers: []AvailabilityOffer{},
				StreamingOffers:     []AvailabilityOffer{},
				TransactionalOffers: []AvailabilityOffer{},
			}
			byTitle[av.TitleID] = rec
		}

		key := dedupeKey{
			titleID:    av.TitleID,
			providerID: resolvedPID,
			tmdbID:     av.TmdbProviderID,
			offerType:  av.OfferType,
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		switch av.OfferType {
		case "rent", "buy":
			rec.TransactionalOffers = append(rec.TransactionalOffers, offer)
		case "flatrate", "ads", "free":
			rec.StreamingOffers = append(rec.StreamingOffers, offer)
			if eligibleForEntitlement && ent.allowsOffer(resolvedPID, av.TmdbProviderID, av.OfferType) {
				if offerStale {
					rec.StaleEntitledOffers = append(rec.StaleEntitledOffers, offer)
					rec.HasStaleEntitled = true
				} else {
					rec.EntitledOffers = append(rec.EntitledOffers, offer)
					rec.HasFreshEntitled = true
				}
			}
		}
	}

	for _, rec := range byTitle {
		switch {
		case rec.HasFreshEntitled:
			rec.AvailabilityStale = rec.HasStaleEntitled
		case rec.HasStaleEntitled:
			rec.AvailabilityStale = true
		default:
			for _, o := range rec.StreamingOffers {
				if o.IsStale {
					rec.AvailabilityStale = true
					break
				}
			}
		}
	}

	return byTitle
}

// Discover executes entitled-subscription and filtered catalog discovery,
// combining rate-limited TMDB /3/discover/{movie|tv} (when configured/online)
// with locally cached SQLite titles and regional availability.
func (s *CatalogService) Discover(ctx context.Context, query DiscoverQuery) (*DiscoverCatalogResponse, error) {
	if s.db == nil {
		return nil, errors.New("database is not initialized")
	}

	region := s.resolveRegion(query.Region)
	displayLang := s.resolveLanguage(query.DisplayLanguage)
	limit := query.Limit
	if limit <= 0 {
		limit = 24
	}
	if limit > 50 {
		limit = 50
	}
	mediaType := strings.ToLower(strings.TrimSpace(query.MediaType))
	if mediaType != "" && mediaType != "movie" && mediaType != "tv" {
		return nil, fmt.Errorf("invalid media_type %q", query.MediaType)
	}
	origLangFilter := primaryLangTagOptional(query.Language)
	genreFilter := strings.TrimSpace(query.Genre)
	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	today := strings.TrimSpace(query.Today)
	if today == "" {
		today = now.Format("2006-01-02")
	}

	q := s.db.ReadQueries()
	ent, err := ResolveEntitledProviders(ctx, q, region, today)
	if err != nil {
		return nil, fmt.Errorf("resolve entitled providers: %w", err)
	}

	entitledOnly := len(ent.EntitledProviders) > 0
	if query.EntitledOnly != nil {
		entitledOnly = *query.EntitledOnly
	}

	resp := &DiscoverCatalogResponse{
		Region:                   region,
		Language:                 displayLang,
		EntitledOnly:             entitledOnly,
		ActiveEntitledProviders:  ent.Summaries,
		Results:                  []DiscoverItem{},
		UnverifiedOrStaleResults: []DiscoverItem{},
		Source:                   "cache",
		Attribution: Attribution{
			TMDBNotice:      TMDBAttributionNotice,
			JustWatchNotice: JustWatchAttributionNotice,
		},
	}

	if entitledOnly && len(ent.EntitledProviders) == 0 {
		resp.Offline = !s.client.Configured()
		return resp, nil
	}

	tmdbOrder := make(map[string]int)
	upstreamRuntimeFiltered := make(map[string]bool)
	upstreamCompletedFiltered := false
	tmdbSucceeded := false

	canCallTMDB := !query.LocalOnly && s.client.Configured() && (!entitledOnly || len(ent.EntitledTMDBProviderIDs) > 0)
	if !query.LocalOnly && !s.client.Configured() {
		resp.Offline = true
		warn := "TMDB API is not configured; showing locally cached titles only."
		resp.Warning = &warn
	}

	if canCallTMDB {
		typesToFetch := []string{}
		switch {
		case mediaType == "movie":
			if !query.CompletedOnly && query.MaxEpisodes <= 0 {
				typesToFetch = append(typesToFetch, "movie")
			}
		case mediaType == "tv":
			typesToFetch = append(typesToFetch, "tv")
		default:
			if !query.CompletedOnly && query.MaxEpisodes <= 0 {
				typesToFetch = append(typesToFetch, "movie")
			}
			typesToFetch = append(typesToFetch, "tv")
		}

		var tmdbErr error

		type discoverBucket struct {
			providers    []int64
			monetization []string
		}
		var buckets []discoverBucket
		if entitledOnly {
			if len(ent.PaidTMDBProviderIDs) > 0 {
				buckets = append(buckets, discoverBucket{
					providers:    ent.PaidTMDBProviderIDs,
					monetization: []string{"flatrate", "ads"},
				})
			}
			if len(ent.FreeTMDBProviderIDs) > 0 {
				buckets = append(buckets, discoverBucket{
					providers:    ent.FreeTMDBProviderIDs,
					monetization: []string{"free", "ads"},
				})
			}
		} else {
			buckets = append(buckets, discoverBucket{})
		}

		var candidates []DiscoverResult
		for _, mt := range typesToFetch {
			for _, bucket := range buckets {
				params := DiscoverParams{
					WatchRegion:          region,
					Language:             displayLang,
					WithOriginalLanguage: origLangFilter,
					RuntimeLTE:           query.MaxRuntime,
					YearMin:              query.YearMin,
					YearMax:              query.YearMax,
					SortBy:               "popularity.desc",
					Page:                 1,
				}
				if entitledOnly {
					params.WithWatchProviders = bucket.providers
					params.WithWatchMonetizationTypes = bucket.monetization
				}
				if genreFilter != "" {
					if gids := resolveTMDBGenreIDs(mt, genreFilter); len(gids) > 0 {
						params.WithGenres = gids
					}
				}
				if mt == "tv" && query.CompletedOnly {
					params.WithStatus = "3|4" // Ended | Canceled
				}

				var dResp *DiscoverResponse
				if mt == "movie" {
					dResp, tmdbErr = s.client.DiscoverMovies(ctx, params)
				} else {
					dResp, tmdbErr = s.client.DiscoverTV(ctx, params)
				}
				if tmdbErr != nil {
					continue
				}
				tmdbSucceeded = true
				if query.MaxRuntime > 0 {
					upstreamRuntimeFiltered[mt] = true
				}
				if mt == "tv" && query.CompletedOnly {
					upstreamCompletedFiltered = true
				}

				candidates = append(candidates, dResp.Results...)
			}
		}

		if len(buckets) > 1 {
			// Each tier has its own popularity-sorted response. Rank across
			// tiers before deduplication, enrichment, and the result limit.
			sort.SliceStable(candidates, func(i, j int) bool {
				a, b := candidates[i], candidates[j]
				if a.Popularity != b.Popularity {
					return a.Popularity > b.Popularity
				}
				if a.VoteAverage != b.VoteAverage {
					return a.VoteAverage > b.VoteAverage
				}
				if a.MediaType != b.MediaType {
					return a.MediaType < b.MediaType
				}
				return a.ID < b.ID
			})
		}
		type candidateKey struct {
			mediaType string
			id        int64
		}
		seen := make(map[candidateKey]bool)

		// Give episode lookups their own budget after the Discover requests finish.
		coldEpisodeLookups := 0
		var enrichCtx context.Context
		if query.MaxEpisodes > 0 && len(candidates) > 0 {
			budget := s.coldEpisodeEnrichBudget
			if budget <= 0 {
				budget = DefaultColdEpisodeEnrichBudget
			}
			var cancelEnrich context.CancelFunc
			enrichCtx, cancelEnrich = context.WithTimeout(ctx, budget)
			defer cancelEnrich()
		}

		for _, item := range candidates {
			key := candidateKey{item.MediaType, item.ID}
			if seen[key] {
				continue
			}
			stored, _, upsertErr := s.upsertLightweightDiscoverHit(ctx, item, displayLang, nowStr)
			if upsertErr != nil {
				continue
			}
			seen[key] = true
			tmdbOrder[stored.ID] = len(tmdbOrder)

			// Bounded, metadata-only TV details lookup under a shared short deadline
			// for cold-cache max_episodes queries. Never downloads posters synchronously.
			if item.MediaType == "tv" && enrichCtx != nil && enrichCtx.Err() == nil && coldEpisodeLookups < maxColdEpisodeDetailsLookups {
				meta := parseTitleMetadata(stored.MetadataJson)
				if meta.EpisodeCount <= 0 && stored.TmdbID.Valid && stored.TmdbID.Int64 > 0 {
					coldEpisodeLookups++
					_, _ = s.enrichColdTVMetadata(enrichCtx, stored, region, displayLang)
				}
			}
		}

		if tmdbErr != nil && !tmdbSucceeded {
			resp.Offline = true
			resp.Stale = true
			warn := sanitizeTMDBError(tmdbErr)
			resp.Warning = &warn
		}
	}

	allTitles, err := q.ListMediaTitles(ctx)
	if err != nil {
		return nil, fmt.Errorf("list media titles: %w", err)
	}
	availRows, err := q.ListAvailabilityByRegion(ctx, region)
	if err != nil {
		return nil, fmt.Errorf("list regional availability: %w", err)
	}
	epCountRows, err := q.CountRegularEpisodesByTitle(ctx)
	if err != nil {
		return nil, fmt.Errorf("count regular episodes: %w", err)
	}

	epCounts := make(map[string]int, len(epCountRows))
	for _, r := range epCountRows {
		epCounts[r.TitleID] = int(r.RegularEpisodeCount)
	}

	availByTitle := ReconcileAvailabilityForRegion(availRows, ent, now)

	type scoredItem struct {
		item       DiscoverItem
		fromTMDB   bool
		tmdbRank   int
		popularity float64
		voteAvg    float64
	}
	confirmed := make([]scoredItem, 0, len(allTitles))
	unverifiedOrStale := make([]scoredItem, 0)

	for _, t := range allTitles {
		if mediaType != "" && t.Type != mediaType {
			continue
		}
		if origLangFilter != "" && primaryLangTagOptional(t.OriginalLanguage) != origLangFilter {
			continue
		}

		upstreamRank, fromTMDB := tmdbOrder[t.ID]
		meta := parseTitleMetadata(t.MetadataJson)
		genres := meta.Genres
		if genres == nil {
			genres = []string{}
		}
		if genreFilter != "" && !matchesGenreFilter(t.Type, genres, genreFilter) {
			continue
		}
		if query.MaxRuntime > 0 {
			if t.RuntimeMinutes.Valid && t.RuntimeMinutes.Int64 > 0 {
				if int(t.RuntimeMinutes.Int64) > query.MaxRuntime {
					continue
				}
			} else if !(fromTMDB && upstreamRuntimeFiltered[t.Type]) {
				continue
			}
		}
		if query.YearMin > 0 {
			if !t.ReleaseYear.Valid || int(t.ReleaseYear.Int64) < query.YearMin {
				continue
			}
		}
		if query.YearMax > 0 {
			if !t.ReleaseYear.Valid || int(t.ReleaseYear.Int64) > query.YearMax {
				continue
			}
		}

		epCount := resolveEpisodeCount(t, meta, epCounts)
		if query.CompletedOnly {
			if t.Type != "tv" {
				continue
			}
			if t.SeriesStatus.Valid && strings.TrimSpace(t.SeriesStatus.String) != "" {
				st := normalizeSeriesStatus(t.SeriesStatus.String)
				if st != "ended" && st != "canceled" {
					continue
				}
			} else if !(fromTMDB && upstreamCompletedFiltered) {
				continue
			}
		}
		if query.MaxEpisodes > 0 {
			if t.Type != "tv" {
				continue
			}
			if epCount <= 0 || epCount > query.MaxEpisodes {
				continue
			}
		}

		rec := availByTitle[t.ID]

		entitledOffers := []AvailabilityOffer{}
		staleEntitledOffers := []AvailabilityOffer{}
		streamingOffers := []AvailabilityOffer{}
		transactionalOffers := []AvailabilityOffer{}
		hasFreshEntitled := false
		hasStaleEntitled := false
		availStatus := AvailabilityStatusUnverified
		availStale := true
		availUnverified := true

		if rec != nil {
			entitledOffers = rec.EntitledOffers
			staleEntitledOffers = rec.StaleEntitledOffers
			streamingOffers = rec.StreamingOffers
			transactionalOffers = rec.TransactionalOffers
			hasFreshEntitled = rec.HasFreshEntitled
			hasStaleEntitled = rec.HasStaleEntitled
			availUnverified = false
			switch {
			case hasFreshEntitled:
				availStatus = AvailabilityStatusVerified
				availStale = rec.AvailabilityStale
			case hasStaleEntitled:
				availStatus = AvailabilityStatusStale
				availStale = true
			case len(streamingOffers) > 0 || len(transactionalOffers) > 0:
				availStale = rec.AvailabilityStale
				if availStale {
					availStatus = AvailabilityStatusStale
				} else {
					availStatus = AvailabilityStatusVerified
				}
			default:
				availStatus = AvailabilityStatusUnverified
				availStale = true
				availUnverified = true
			}
		}

		// When entitled_only=true, only titles with a FRESH eligible entitled offer
		// enter confirmed Results; stale-only or unverified upstream matches are
		// routed to UnverifiedOrStaleResults so expired/unverified offers never
		// masquerade as confirmed subscription-only availability.
		isConfirmed := true
		if entitledOnly {
			switch {
			case hasFreshEntitled:
				isConfirmed = true
			case hasStaleEntitled:
				isConfirmed = false
				availStatus = AvailabilityStatusStale
				availStale = true
			case fromTMDB:
				isConfirmed = false
				availStatus = AvailabilityStatusUnverified
				availStale = true
				availUnverified = true
			default:
				continue
			}
		}

		item := DiscoverItem{
			ID:                     t.ID,
			Type:                   t.Type,
			Title:                  t.Title,
			OriginalTitle:          t.OriginalTitle,
			OriginalLanguage:       t.OriginalLanguage,
			Genres:                 genres,
			Overview:               meta.Overview,
			EntitledOffers:         entitledOffers,
			StaleEntitledOffers:    staleEntitledOffers,
			StreamingOffers:        streamingOffers,
			TransactionalOffers:    transactionalOffers,
			AvailabilityStatus:     availStatus,
			AvailabilityStale:      availStale,
			AvailabilityUnverified: availUnverified,
			Source:                 "cache",
		}
		if fromTMDB {
			item.Source = "tmdb"
		}
		if t.TmdbID.Valid {
			v := t.TmdbID.Int64
			item.TMDBID = &v
		}
		if t.ReleaseYear.Valid {
			v := t.ReleaseYear.Int64
			item.ReleaseYear = &v
		}
		if t.RuntimeMinutes.Valid {
			v := t.RuntimeMinutes.Int64
			item.RuntimeMinutes = &v
		}
		if t.SeriesStatus.Valid && t.SeriesStatus.String != "" {
			v := t.SeriesStatus.String
			item.SeriesStatus = &v
		}
		if epCount > 0 {
			v := epCount
			item.EpisodeCount = &v
		}
		if meta.VoteAverage > 0 {
			v := meta.VoteAverage
			item.VoteAverage = &v
		}
		if t.PosterLocalPath.Valid && t.PosterLocalPath.String != "" {
			if apiURL := PosterAPIURL(t.PosterLocalPath.String); apiURL != "" {
				item.PosterURL = &apiURL
			}
		} else if s.posterPrefetcher != nil && s.posterPrefetcher.IsPending(t.ID) {
			item.PosterPending = true
		}

		si := scoredItem{
			item:       item,
			fromTMDB:   fromTMDB,
			tmdbRank:   upstreamRank,
			popularity: meta.Popularity,
			voteAvg:    meta.VoteAverage,
		}
		if isConfirmed {
			confirmed = append(confirmed, si)
		} else {
			unverifiedOrStale = append(unverifiedOrStale, si)
		}
	}

	sortScored := func(list []scoredItem) {
		sort.SliceStable(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if a.fromTMDB != b.fromTMDB {
				return a.fromTMDB
			}
			if a.fromTMDB && b.fromTMDB && a.tmdbRank != b.tmdbRank {
				return a.tmdbRank < b.tmdbRank
			}
			if a.popularity != b.popularity {
				return a.popularity > b.popularity
			}
			if a.voteAvg != b.voteAvg {
				return a.voteAvg > b.voteAvg
			}
			return a.item.Title < b.item.Title
		})
	}
	sortScored(confirmed)
	sortScored(unverifiedOrStale)

	if len(confirmed) > limit {
		confirmed = confirmed[:limit]
	}
	if len(unverifiedOrStale) > limit {
		unverifiedOrStale = unverifiedOrStale[:limit]
	}

	hasTMDB := false
	hasCache := false
	for _, m := range confirmed {
		if m.item.Source == "tmdb" {
			hasTMDB = true
		} else {
			hasCache = true
		}
		if m.item.AvailabilityStale {
			resp.Stale = true
		}
		resp.Results = append(resp.Results, m.item)
	}
	for _, m := range unverifiedOrStale {
		if m.item.Source == "tmdb" {
			hasTMDB = true
		} else {
			hasCache = true
		}
		resp.Stale = true
		resp.UnverifiedOrStaleResults = append(resp.UnverifiedOrStaleResults, m.item)
	}

	switch {
	case hasTMDB && hasCache:
		resp.Source = "merged"
	case hasTMDB:
		resp.Source = "tmdb"
	default:
		resp.Source = "cache"
	}

	return resp, nil
}

func (s *CatalogService) upsertLightweightDiscoverHit(ctx context.Context, item DiscoverResult, language, nowStr string) (sqlc.MediaTitle, bool, error) {
	displayTitle := strings.TrimSpace(item.DisplayTitle())
	originalTitle := strings.TrimSpace(item.DisplayOriginalTitle())
	if displayTitle == "" {
		displayTitle = originalTitle
	}
	if displayTitle == "" {
		return sqlc.MediaTitle{}, false, errors.New("empty title")
	}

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
	mappedGenres := genreNamesFromIDs(item.MediaType, item.GenreIDs)

	var stored sqlc.MediaTitle
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		existing, lookupErr := q.GetMediaTitleByTMDB(ctx, sqlc.GetMediaTitleByTMDBParams{
			Type:   item.MediaType,
			TmdbID: sql.NullInt64{Int64: item.ID, Valid: true},
		})

		if lookupErr == nil {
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
			if meta.VoteCount == 0 && item.VoteCount > 0 {
				meta.VoteCount = item.VoteCount
			}
			if meta.Popularity == 0 && item.Popularity > 0 {
				meta.Popularity = item.Popularity
			}
			if len(meta.Genres) == 0 && len(mappedGenres) > 0 {
				meta.Genres = mappedGenres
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
				Genres:         mappedGenres,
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

// enrichColdTVMetadata performs a metadata-only /3/tv/{id} lookup under the
// caller's bounded context to populate episode_count, season_count,
// series_status, runtime_minutes, and regional watch providers for cold-cache
// max_episodes Discover queries. It NEVER performs synchronous poster downloads
// (leaving artwork exclusively to the async PosterPrefetcher).
func (s *CatalogService) enrichColdTVMetadata(
	ctx context.Context,
	existing sqlc.MediaTitle,
	region, language string,
) (sqlc.MediaTitle, error) {
	if !existing.TmdbID.Valid || existing.TmdbID.Int64 <= 0 {
		return existing, errors.New("missing tmdb_id")
	}
	tv, err := s.client.GetTVDetails(ctx, existing.TmdbID.Int64, language)
	if err != nil {
		return existing, err
	}

	now := s.now().UTC()
	nowStr := now.Format(time.RFC3339)
	availExpiresStr := now.Add(AvailabilityTTL).Format(time.RFC3339)

	// Disk-only poster check; never download synchronously on the Discover request path.
	var cachedPoster string
	if s.posters != nil && tv.PosterPath != "" {
		if fname, ok := s.posters.LookupCached("tv", tv.ID, tv.PosterPath); ok {
			cachedPoster = fname
		}
	}

	var stored sqlc.MediaTitle
	err = s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		cur, err := q.GetMediaTitle(ctx, existing.ID)
		if err != nil {
			return err
		}
		meta := parseTitleMetadata(cur.MetadataJson)
		if tv.NumberOfEpisodes > 0 {
			meta.EpisodeCount = tv.NumberOfEpisodes
		}
		if tv.Overview != "" && meta.Overview == "" {
			meta.Overview = tv.Overview
		}
		if len(meta.Genres) == 0 && len(tv.Genres) > 0 {
			meta.Genres = genreNames(tv.Genres)
		}
		if tv.PosterPath != "" && meta.PosterPath == "" {
			meta.PosterPath = tv.PosterPath
		}
		if tv.VoteAverage > 0 {
			meta.VoteAverage = tv.VoteAverage
		}
		if tv.VoteCount > 0 {
			meta.VoteCount = tv.VoteCount
		}
		if tv.Popularity > 0 {
			meta.Popularity = tv.Popularity
		}

		runtimeMinutes := cur.RuntimeMinutes
		if !runtimeMinutes.Valid && len(tv.EpisodeRunTime) > 0 && tv.EpisodeRunTime[0] > 0 {
			runtimeMinutes = sql.NullInt64{Int64: int64(tv.EpisodeRunTime[0]), Valid: true}
		}
		seriesStatus := cur.SeriesStatus
		if st := normalizeSeriesStatus(tv.Status); st != "" {
			seriesStatus = sql.NullString{String: st, Valid: true}
		}
		seasonCount := cur.SeasonCount
		if tv.NumberOfSeasons > 0 {
			seasonCount = sql.NullInt64{Int64: int64(tv.NumberOfSeasons), Valid: true}
		}
		posterPath := cur.PosterLocalPath
		if cachedPoster != "" {
			posterPath = sql.NullString{String: cachedPoster, Valid: true}
		}

		regOffers, hasRegOffers := tv.WatchProviders.Results[region]
		if hasRegOffers {
			meta.AvailabilityRefreshedAt[region] = nowStr
		}

		stored, err = q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID:                cur.ID,
			Type:              cur.Type,
			TmdbID:            cur.TmdbID,
			Title:             cur.Title,
			OriginalTitle:     cur.OriginalTitle,
			OriginalLanguage:  cur.OriginalLanguage,
			ReleaseYear:       cur.ReleaseYear,
			RuntimeMinutes:    runtimeMinutes,
			SeriesStatus:      seriesStatus,
			SeasonCount:       seasonCount,
			PosterLocalPath:   posterPath,
			MetadataJson:      marshalTitleMetadata(meta),
			FetchedAt:         cur.FetchedAt,
			EpisodesFetchedAt: cur.EpisodesFetchedAt,
		})
		if err != nil {
			return err
		}

		if hasRegOffers {
			if err := persistRegionalAvailability(ctx, q, stored.ID, region, regOffers, nowStr, availExpiresStr); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && cachedPoster == "" && tv.PosterPath != "" && (!stored.PosterLocalPath.Valid || stored.PosterLocalPath.String == "") {
		if s.posterPrefetcher != nil {
			s.posterPrefetcher.Enqueue(stored.ID, "tv", tv.ID, tv.PosterPath)
		}
	}
	return stored, err
}

func resolveEpisodeCount(t sqlc.MediaTitle, meta TitleMetadata, epCounts map[string]int) int {
	if c := epCounts[t.ID]; c > 0 {
		return c
	}
	return meta.EpisodeCount
}

func primaryLangTagOptional(language string) string {
	language = strings.TrimSpace(language)
	if language == "" {
		return ""
	}
	if idx := strings.IndexAny(language, "-_"); idx > 0 {
		return strings.ToLower(language[:idx])
	}
	return strings.ToLower(language)
}

var tmdbMovieGenreNames = map[int64]string{
	28:    "Action",
	12:    "Adventure",
	16:    "Animation",
	35:    "Comedy",
	80:    "Crime",
	99:    "Documentary",
	18:    "Drama",
	10751: "Family",
	14:    "Fantasy",
	36:    "History",
	27:    "Horror",
	10402: "Music",
	9648:  "Mystery",
	10749: "Romance",
	878:   "Science Fiction",
	10770: "TV Movie",
	53:    "Thriller",
	10752: "War",
	37:    "Western",
}

var tmdbTVGenreNames = map[int64]string{
	10759: "Action & Adventure",
	16:    "Animation",
	35:    "Comedy",
	80:    "Crime",
	99:    "Documentary",
	18:    "Drama",
	10751: "Family",
	10762: "Kids",
	9648:  "Mystery",
	10763: "News",
	10764: "Reality",
	10765: "Sci-Fi & Fantasy",
	10766: "Soap",
	10767: "Talk",
	10768: "War & Politics",
	37:    "Western",
}

func genreNamesFromIDs(mediaType string, ids []int64) []string {
	if len(ids) == 0 {
		return nil
	}
	lookup := tmdbMovieGenreNames
	if mediaType == "tv" {
		lookup = tmdbTVGenreNames
	}
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		name, ok := lookup[id]
		if !ok {
			if mediaType == "tv" {
				name, ok = tmdbMovieGenreNames[id]
			} else {
				name, ok = tmdbTVGenreNames[id]
			}
		}
		if ok {
			if _, dup := seen[name]; !dup {
				seen[name] = struct{}{}
				out = append(out, name)
			}
		}
	}
	return out
}

func normalizeGenreToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "sci-fi", "scifi", "science fiction", "sci-fi & fantasy":
		return "sci-fi"
	case "action", "action & adventure":
		return "action"
	case "war", "war & politics":
		return "war"
	default:
		return s
	}
}

func resolveTMDBGenreIDs(mediaType, genre string) []int64 {
	trimmed := strings.TrimSpace(genre)
	if trimmed == "" {
		return nil
	}
	if id, err := strconv.ParseInt(trimmed, 10, 64); err == nil && id > 0 {
		return []int64{id}
	}
	needle := normalizeGenreToken(trimmed)
	lookup := tmdbMovieGenreNames
	if mediaType == "tv" {
		lookup = tmdbTVGenreNames
	}
	var ids []int64
	for id, name := range lookup {
		if strings.EqualFold(name, trimmed) || normalizeGenreToken(name) == needle {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func matchesGenreFilter(mediaType string, titleGenres []string, filter string) bool {
	trimmed := strings.TrimSpace(filter)
	if trimmed == "" {
		return true
	}
	if id, err := strconv.ParseInt(trimmed, 10, 64); err == nil && id > 0 {
		if names := genreNamesFromIDs(mediaType, []int64{id}); len(names) > 0 {
			trimmed = names[0]
		}
	}
	needle := normalizeGenreToken(trimmed)
	for _, g := range titleGenres {
		if strings.EqualFold(g, trimmed) || normalizeGenreToken(g) == needle {
			return true
		}
		if strings.Contains(strings.ToLower(g), strings.ToLower(trimmed)) {
			return true
		}
	}
	return false
}
