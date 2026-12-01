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
)

// EntitledProviderSummary summarizes an active entitled provider for a region.
type EntitledProviderSummary struct {
	ProviderID      string  `json:"provider_id"`
	ProviderName    string  `json:"provider_name"`
	TMDBProviderIDs []int64 `json:"tmdb_provider_ids"`
}

// ResolvedEntitlements holds active subscription entitlements expanded through
// provider_tmdb_mappings for a specific region.
type ResolvedEntitlements struct {
	Region                  string
	EntitledProviders       map[string]bool  // canonical provider_id -> true
	EntitledTMDBProviderIDs []int64          // sorted unique TMDB provider IDs for /3/discover
	EntitledAddonTMDBIDs    map[int64]bool   // explicitly entitled addon_channel TMDB IDs
	AddonTMDBIDs            map[int64]bool   // all addon_channel TMDB IDs in region
	MappingsByTMDB          map[int64]sqlc.ProviderTmdbMapping
	ProviderNames           map[string]string
	Summaries               []EntitledProviderSummary
}

// ReconciledTitleAvailability groups a title's regional availability with
// canonical provider IDs, separating entitled streaming offers from rent/buy.
type ReconciledTitleAvailability struct {
	EntitledOffers      []AvailabilityOffer
	StreamingOffers     []AvailabilityOffer
	TransactionalOffers []AvailabilityOffer
	HasEntitled         bool
	HasFreshEntitled    bool
	AvailabilityStale   bool
}

// DiscoverQuery specifies filters for GET /api/discover.
type DiscoverQuery struct {
	// EntitledOnly restricts results to actively subscribed streaming services.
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
	StreamingOffers        []AvailabilityOffer `json:"streaming_offers"`
	TransactionalOffers    []AvailabilityOffer `json:"transactional_offers"`
	AvailabilityStale      bool                `json:"availability_stale"`
	AvailabilityUnverified bool                `json:"availability_unverified"`
	Source                 string              `json:"source"`
}

// DiscoverCatalogResponse is returned by CatalogService.Discover and GET /api/discover.
type DiscoverCatalogResponse struct {
	Region                  string                    `json:"region"`
	Language                string                    `json:"language"`
	EntitledOnly            bool                      `json:"entitled_only"`
	ActiveEntitledProviders []EntitledProviderSummary `json:"active_entitled_providers"`
	Results                 []DiscoverItem            `json:"results"`
	Source                  string                    `json:"source"`
	Offline                 bool                      `json:"offline"`
	Stale                   bool                      `json:"stale"`
	Warning                 *string                   `json:"warning,omitempty"`
	Attribution             Attribution               `json:"attribution"`
}

// ResolveEntitledProviders loads active subscriptions, entitlements, providers,
// and provider_tmdb_mappings for region, expanding standard/ads tiers
// (include_by_default = 1) and explicitly entitled addon_channel tiers while
// excluding unentitled add-on channels.
func ResolveEntitledProviders(ctx context.Context, q *sqlc.Queries, region string) (*ResolvedEntitlements, error) {
	region = strings.ToUpper(strings.TrimSpace(region))
	if region == "" {
		region = "US"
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

	activeSubIDs := make(map[string]bool)
	for _, s := range subs {
		if s.Status == "active" {
			activeSubIDs[s.ID] = true
		}
	}

	// Map entitled provider_id -> slice of normalized plan_tier strings from active subscriptions.
	entitledTiersByProvider := make(map[string][]string)
	for _, e := range allEnts {
		if !activeSubIDs[e.SubscriptionID] {
			continue
		}
		tier := ""
		if e.PlanTier.Valid {
			tier = strings.ToLower(strings.TrimSpace(e.PlanTier.String))
		}
		entitledTiersByProvider[e.ProviderID] = append(entitledTiersByProvider[e.ProviderID], tier)
	}

	res := &ResolvedEntitlements{
		Region:               region,
		EntitledProviders:    make(map[string]bool, len(entitledTiersByProvider)),
		EntitledAddonTMDBIDs: make(map[int64]bool),
		AddonTMDBIDs:         make(map[int64]bool),
		MappingsByTMDB:       make(map[int64]sqlc.ProviderTmdbMapping, len(mappings)),
		ProviderNames:        providerNames,
		Summaries:            []EntitledProviderSummary{},
	}

	for pid := range entitledTiersByProvider {
		res.EntitledProviders[pid] = true
	}

	tmdbIDSet := make(map[int64]struct{})
	tmdbIDsByProvider := make(map[string][]int64)

	for _, m := range mappings {
		res.MappingsByTMDB[m.TmdbProviderID] = m
		if m.TierKind == "addon_channel" && m.IncludeByDefault == 0 {
			res.AddonTMDBIDs[m.TmdbProviderID] = true
		}

		tiers, isEntitled := entitledTiersByProvider[m.ProviderID]
		if !isEntitled {
			continue
		}

		include := m.IncludeByDefault == 1
		if !include && m.TierKind == "addon_channel" {
			if planTierEntitlesAddon(tiers, m.TmdbProviderID) {
				include = true
				res.EntitledAddonTMDBIDs[m.TmdbProviderID] = true
			}
		}
		if include {
			tmdbIDSet[m.TmdbProviderID] = struct{}{}
			tmdbIDsByProvider[m.ProviderID] = append(tmdbIDsByProvider[m.ProviderID], m.TmdbProviderID)
		}
	}

	res.EntitledTMDBProviderIDs = make([]int64, 0, len(tmdbIDSet))
	for id := range tmdbIDSet {
		res.EntitledTMDBProviderIDs = append(res.EntitledTMDBProviderIDs, id)
	}
	sort.Slice(res.EntitledTMDBProviderIDs, func(i, j int) bool {
		return res.EntitledTMDBProviderIDs[i] < res.EntitledTMDBProviderIDs[j]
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

func planTierEntitlesAddon(tiers []string, tmdbProviderID int64) bool {
	idStr := strconv.FormatInt(tmdbProviderID, 10)
	for _, t := range tiers {
		if t == "" {
			continue
		}
		if t == "addon_channel" || t == "addon" || t == idStr ||
			strings.Contains(t, "addon") || strings.Contains(t, "channel") {
			return true
		}
	}
	return false
}

// ReconcileAvailabilityForRegion reconciles all regional availability rows
// against provider_tmdb_mappings (including legacy Phase 1 tmdb-* provider IDs),
// enforces https:-only source_link validation, marks expires_at <= now as stale,
// and separates entitled streaming offers (flatrate/ads) from rent/buy offers.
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
	seen := make(map[dedupeKey]int) // index in StreamingOffers or TransactionalOffers

	for _, av := range rows {
		resolvedPID := av.ProviderID
		isUnentitledAddon := false

		if m, ok := ent.MappingsByTMDB[av.TmdbProviderID]; ok {
			if m.ProviderID == av.ProviderID || av.ProviderID == fmt.Sprintf("tmdb-%d", m.TmdbProviderID) {
				resolvedPID = m.ProviderID
			}
			if m.TierKind == "addon_channel" && m.IncludeByDefault == 0 && !ent.EntitledAddonTMDBIDs[av.TmdbProviderID] {
				isUnentitledAddon = true
			}
		} else if ent.AddonTMDBIDs[av.TmdbProviderID] && !ent.EntitledAddonTMDBIDs[av.TmdbProviderID] {
			isUnentitledAddon = true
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
		seen[key] = 1

		switch av.OfferType {
		case "rent", "buy":
			rec.TransactionalOffers = append(rec.TransactionalOffers, offer)
		case "flatrate", "ads", "free":
			rec.StreamingOffers = append(rec.StreamingOffers, offer)
			if (av.OfferType == "flatrate" || av.OfferType == "ads") &&
				ent.EntitledProviders[resolvedPID] &&
				!isUnentitledAddon {
				rec.EntitledOffers = append(rec.EntitledOffers, offer)
				rec.HasEntitled = true
				if !offerStale {
					rec.HasFreshEntitled = true
				}
			}
		}
	}

	for _, rec := range byTitle {
		if rec.HasEntitled {
			// Flag stale if any entitled offer is stale (never hide staleness).
			for _, o := range rec.EntitledOffers {
				if o.IsStale {
					rec.AvailabilityStale = true
					break
				}
			}
		} else {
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

	q := s.db.ReadQueries()
	ent, err := ResolveEntitledProviders(ctx, q, region)
	if err != nil {
		return nil, fmt.Errorf("resolve entitled providers: %w", err)
	}

	entitledOnly := len(ent.EntitledProviders) > 0
	if query.EntitledOnly != nil {
		entitledOnly = *query.EntitledOnly
	}

	resp := &DiscoverCatalogResponse{
		Region:                  region,
		Language:                displayLang,
		EntitledOnly:            entitledOnly,
		ActiveEntitledProviders: ent.Summaries,
		Results:                 []DiscoverItem{},
		Source:                  "cache",
		Attribution: Attribution{
			TMDBNotice:      TMDBAttributionNotice,
			JustWatchNotice: JustWatchAttributionNotice,
		},
	}

	// If the user explicitly requires entitled-only titles and has zero active subscriptions,
	// return an empty list immediately without calling TMDB.
	if entitledOnly && len(ent.EntitledProviders) == 0 {
		resp.Offline = !s.client.Configured()
		return resp, nil
	}

	// Track IDs returned by TMDB /3/discover in this request so newly discovered
	// titles that don't have per-provider local availability rows yet are still
	// surfaced (marked availability_unverified=true, availability_stale=true).
	tmdbDiscoveredIDs := make(map[string]bool)
	tmdbOrder := make(map[string]int)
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
		orderIdx := 0
		for _, mt := range typesToFetch {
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
				params.WithWatchProviders = ent.EntitledTMDBProviderIDs
				params.WithWatchMonetizationTypes = []string{"flatrate", "ads"}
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
				break
			}
			tmdbSucceeded = true

			for _, item := range dResp.Results {
				stored, _, upsertErr := s.upsertLightweightDiscoverHit(ctx, item, displayLang, nowStr)
				if upsertErr != nil {
					continue
				}
				if !tmdbDiscoveredIDs[stored.ID] {
					tmdbDiscoveredIDs[stored.ID] = true
					tmdbOrder[stored.ID] = orderIdx
					orderIdx++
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

	// Read local titles, regional availability, and regular episode counts.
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
	matched := make([]scoredItem, 0, len(allTitles))

	for _, t := range allTitles {
		if mediaType != "" && t.Type != mediaType {
			continue
		}
		if origLangFilter != "" && primaryLangTagOptional(t.OriginalLanguage) != origLangFilter {
			continue
		}

		meta := parseTitleMetadata(t.MetadataJson)
		genres := meta.Genres
		if genres == nil {
			genres = []string{}
		}
		if genreFilter != "" && !matchesGenreFilter(t.Type, genres, genreFilter) {
			continue
		}
		if query.MaxRuntime > 0 {
			if !t.RuntimeMinutes.Valid || t.RuntimeMinutes.Int64 <= 0 || int(t.RuntimeMinutes.Int64) > query.MaxRuntime {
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
			st := normalizeSeriesStatus(t.SeriesStatus.String)
			if st != "ended" && st != "canceled" {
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
		fromTMDB := tmdbDiscoveredIDs[t.ID]

		var entitledOffers, streamingOffers, transactionalOffers []AvailabilityOffer
		hasEntitled := false
		availStale := false
		availUnverified := false

		if rec != nil {
			entitledOffers = rec.EntitledOffers
			streamingOffers = rec.StreamingOffers
			transactionalOffers = rec.TransactionalOffers
			hasEntitled = rec.HasEntitled
			availStale = rec.AvailabilityStale
		} else {
			entitledOffers = []AvailabilityOffer{}
			streamingOffers = []AvailabilityOffer{}
			transactionalOffers = []AvailabilityOffer{}
			availUnverified = true
			availStale = true
		}

		if entitledOnly {
			if !hasEntitled && !fromTMDB {
				continue
			}
			if !hasEntitled && fromTMDB {
				// TMDB discover matched our entitled providers, but we don't yet have
				// per-provider availability rows cached locally.
				availUnverified = true
				availStale = true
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
			StreamingOffers:        streamingOffers,
			TransactionalOffers:    transactionalOffers,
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

		matched = append(matched, scoredItem{
			item:       item,
			fromTMDB:   fromTMDB,
			tmdbRank:   tmdbOrder[t.ID],
			popularity: meta.Popularity,
			voteAvg:    meta.VoteAverage,
		})
	}

	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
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

	if len(matched) > limit {
		matched = matched[:limit]
	}

	hasTMDB := false
	hasCache := false
	for _, m := range matched {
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
	// Support numeric TMDB genre ID as filter too.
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
