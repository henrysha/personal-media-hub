package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/recommendations"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

type RecommendationsInput struct {
	ProfileID     string `path:"id" doc:"Profile UUID (individual or household; must be unlocked when PIN-protected)"`
	EntitledOnly  string `query:"entitled_only" enum:"true,false," doc:"Restrict to actively subscribed streaming services (defaults to true when active subscriptions exist)"`
	Rewatch       bool   `query:"rewatch" doc:"When true, includes already-completed titles as rewatch candidates"`
	MediaType     string `query:"media_type" enum:"movie,tv," doc:"Optional media type filter"`
	Language      string `query:"language" maxLength:"16" doc:"Optional original language filter"`
	Genre         string `query:"genre" maxLength:"64" doc:"Optional genre filter"`
	MaxRuntime    int    `query:"max_runtime" minimum:"0" maximum:"600" doc:"Optional maximum runtime in minutes"`
	YearMin       int    `query:"year_min" minimum:"0" maximum:"2200" doc:"Optional inclusive minimum release year"`
	YearMax       int    `query:"year_max" minimum:"0" maximum:"2200" doc:"Optional inclusive maximum release year"`
	CompletedOnly bool   `query:"completed_only" doc:"TV only: restrict to ended or canceled series"`
	MaxEpisodes   int    `query:"max_episodes" minimum:"0" maximum:"5000" doc:"TV only: maximum regular episode count"`
	Region        string `query:"region" maxLength:"8" doc:"Optional ISO 3166-1 region override"`
	Limit         int    `query:"limit" minimum:"1" maximum:"50" default:"12" doc:"Maximum number of recommendations to return"`
}

// RecommendationItemDTO represents one recommended title with deterministic
// rule-based reasons and availability badges (never exposing raw internal scores).
type RecommendationItemDTO struct {
	TitleID             string                   `json:"title_id"`
	Type                string                   `json:"type" enum:"movie,tv"`
	Title               string                   `json:"title"`
	OriginalTitle       string                   `json:"original_title"`
	OriginalLanguage    string                   `json:"original_language"`
	ReleaseYear         *int64                   `json:"release_year,omitempty"`
	RuntimeMinutes      *int64                   `json:"runtime_minutes,omitempty"`
	SeriesStatus        *string                  `json:"series_status,omitempty"`
	EpisodeCount        *int                     `json:"episode_count,omitempty"`
	Genres              []string                 `json:"genres"`
	Overview            string                   `json:"overview,omitempty"`
	PosterURL           *string                  `json:"poster_url,omitempty"`
	PosterPending       bool                     `json:"poster_pending,omitempty"`
	VoteAverage         *float64                 `json:"vote_average,omitempty"`
	InWatchlist         bool                     `json:"in_watchlist"`
	Reasons             []string                 `json:"reasons" doc:"Deterministic human-readable recommendation reasons"`
	EntitledOffers      []tmdb.AvailabilityOffer `json:"entitled_offers"`
	StaleEntitledOffers []tmdb.AvailabilityOffer `json:"stale_entitled_offers"`
	StreamingOffers     []tmdb.AvailabilityOffer `json:"streaming_offers"`
	TransactionalOffers []tmdb.AvailabilityOffer `json:"transactional_offers"`
	AvailabilityStatus  string                   `json:"availability_status" enum:"verified,stale,unverified"`
	AvailabilityStale   bool                     `json:"availability_stale"`
}

type RecommendationsOutput struct {
	Body struct {
		ProfileID               string                         `json:"profile_id"`
		ProfileName             string                         `json:"profile_name"`
		ProfileKind             string                         `json:"profile_kind" enum:"individual,household"`
		Region                  string                         `json:"region"`
		EntitledOnly            bool                           `json:"entitled_only"`
		Rewatch                 bool                           `json:"rewatch"`
		IncludedMemberCount     int                            `json:"included_member_count"`
		LockedMemberCount       int                            `json:"locked_member_count" doc:"Count of PIN-locked household member profiles excluded until unlocked"`
		ActiveEntitledProviders []tmdb.EntitledProviderSummary `json:"active_entitled_providers"`
		Items                   []RecommendationItemDTO        `json:"items"`
		StaleItems              []RecommendationItemDTO        `json:"stale_items" doc:"Stale-only entitled candidates separated from confirmed subscription-only recommendations"`
		Attribution             tmdb.Attribution               `json:"attribution"`
	}
}

func (s *Server) registerRecommendationRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "get-profile-recommendations",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/recommendations",
		Summary:     "Get personalized or household recommendations",
		Description: "Two-stage local recommendation engine with greedy MMR diversity reranking and 5-item sliding-window genre/franchise caps. Enforces profile PIN protection on both the target profile and household member profiles.",
		Tags:        []string{"Recommendations"},
	}, s.handleGetRecommendations)
}

func (s *Server) handleGetRecommendations(ctx context.Context, input *RecommendationsInput) (*RecommendationsOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	entitledOnlyPtr, err := parseOptionalBoolParam(input.EntitledOnly)
	if err != nil {
		return nil, err
	}
	if input.YearMin > 0 && input.YearMax > 0 && input.YearMin > input.YearMax {
		return nil, huma.Error400BadRequest("year_min must be less than or equal to year_max")
	}

	q, closeSnapshot, err := s.trackingReadQueries(ctx)
	if err != nil {
		return nil, err
	}
	defer closeSnapshot()

	profile, err := s.authorizeProfile(ctx, q, input.ProfileID)
	if err != nil {
		return nil, err
	}

	region := strings.ToUpper(strings.TrimSpace(input.Region))
	if region == "" {
		region = s.configuredRegion(ctx, q)
	}
	today, _ := s.localToday(ctx, q)
	now := s.clock().UTC()

	ent, err := tmdb.ResolveEntitledProviders(ctx, q, region, today)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to resolve subscription entitlements")
	}

	entitledOnly := len(ent.EntitledProviders) > 0
	if entitledOnlyPtr != nil {
		entitledOnly = *entitledOnlyPtr
	}

	// Build eligible member profiles while strictly excluding any PIN-locked
	// household member profiles so locked history/preferences/vetoes never leak.
	var members []recommendations.MemberProfile
	var householdSignals map[string]recommendations.LibrarySignal
	lockedMemberCount := 0

	if profile.Kind == "household" {
		hs, err := s.loadMemberSignals(ctx, q, profile.ID, today)
		if err != nil {
			return nil, huma.Error500InternalServerError("failed to load household library signals")
		}
		householdSignals = hs

		rawMembers, err := q.ListProfileMembers(ctx, profile.ID)
		if err != nil {
			return nil, huma.Error500InternalServerError("failed to load household members")
		}
		for _, m := range rawMembers {
			if pinErr := s.RequireProfileUnlocked(ctx, m); pinErr != nil {
				lockedMemberCount++
				continue
			}
			sigs, err := s.loadMemberSignals(ctx, q, m.ID, today)
			if err != nil {
				return nil, huma.Error500InternalServerError("failed to load member library signals")
			}
			members = append(members, recommendations.MemberProfile{
				ProfileID:   m.ID,
				Name:        m.Name,
				Preferences: parseExplicitPreferences(m.PreferencesJson),
				Signals:     sigs,
			})
		}
		// If a household has no mapped members at all (and none locked), fall back
		// to the household profile's own preferences and signals.
		if len(rawMembers) == 0 {
			members = append(members, recommendations.MemberProfile{
				ProfileID:   profile.ID,
				Name:        profile.Name,
				Preferences: parseExplicitPreferences(profile.PreferencesJson),
				Signals:     householdSignals,
			})
		}
	} else {
		sigs, err := s.loadMemberSignals(ctx, q, profile.ID, today)
		if err != nil {
			return nil, huma.Error500InternalServerError("failed to load profile library signals")
		}
		members = []recommendations.MemberProfile{{
			ProfileID:   profile.ID,
			Name:        profile.Name,
			Preferences: parseExplicitPreferences(profile.PreferencesJson),
			Signals:     sigs,
		}}
	}

	allTitles, err := q.ListMediaTitles(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load catalog titles")
	}
	availRows, err := q.ListAvailabilityByRegion(ctx, region)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load regional availability")
	}
	epCountRows, err := q.CountRegularEpisodesByTitle(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to count episodes")
	}

	epCounts := make(map[string]int, len(epCountRows))
	for _, r := range epCountRows {
		epCounts[r.TitleID] = int(r.RegularEpisodeCount)
	}

	availByTitle := tmdb.ReconcileAvailabilityForRegion(availRows, ent, now)

	titleByID := make(map[string]sqlc.MediaTitle, len(allTitles))
	metaByID := make(map[string]tmdb.TitleMetadata, len(allTitles))
	catalogMeta := make(map[string]recommendations.Candidate, len(allTitles))
	candidates := make([]recommendations.Candidate, 0, len(allTitles))

	for _, t := range allTitles {
		titleByID[t.ID] = t
		meta := tmdb.ParseTitleMetadata(t.MetadataJson)
		metaByID[t.ID] = meta

		epCount := epCounts[t.ID]
		if epCount == 0 {
			epCount = meta.EpisodeCount
		}
		franchiseID := ""
		if meta.CollectionID != nil && *meta.CollectionID > 0 {
			franchiseID = "col-" + strconv.FormatInt(*meta.CollectionID, 10)
		}

		var entitledPIDs, entitledNames []string
		var staleEntitledPIDs, staleEntitledNames []string
		primaryProvider := ""
		availStale := true
		if rec := availByTitle[t.ID]; rec != nil {
			availStale = rec.AvailabilityStale
			seenFresh := make(map[string]struct{})
			for _, o := range rec.EntitledOffers {
				if _, dup := seenFresh[o.ProviderID]; !dup {
					seenFresh[o.ProviderID] = struct{}{}
					entitledPIDs = append(entitledPIDs, o.ProviderID)
					entitledNames = append(entitledNames, o.ProviderName)
				}
			}
			seenStale := make(map[string]struct{})
			for _, o := range rec.StaleEntitledOffers {
				if _, dup := seenStale[o.ProviderID]; !dup {
					seenStale[o.ProviderID] = struct{}{}
					staleEntitledPIDs = append(staleEntitledPIDs, o.ProviderID)
					staleEntitledNames = append(staleEntitledNames, o.ProviderName)
				}
			}
			if len(entitledPIDs) > 0 {
				primaryProvider = entitledPIDs[0]
			} else if len(staleEntitledPIDs) > 0 {
				primaryProvider = staleEntitledPIDs[0]
			} else if len(rec.StreamingOffers) > 0 {
				primaryProvider = rec.StreamingOffers[0].ProviderID
			}
		}

		cand := recommendations.Candidate{
			TitleID:                    t.ID,
			Type:                       t.Type,
			Title:                      t.Title,
			OriginalLanguage:           t.OriginalLanguage,
			ReleaseYear:                int(t.ReleaseYear.Int64),
			RuntimeMinutes:             int(t.RuntimeMinutes.Int64),
			SeriesStatus:               nullStr(t.SeriesStatus),
			EpisodeCount:               epCount,
			Genres:                     meta.Genres,
			Keywords:                   meta.Keywords,
			FranchiseID:                franchiseID,
			VoteAverage:                meta.VoteAverage,
			VoteCount:                  meta.VoteCount,
			Popularity:                 meta.Popularity,
			EntitledProviderIDs:        entitledPIDs,
			EntitledProviderNames:      entitledNames,
			StaleEntitledProviderIDs:   staleEntitledPIDs,
			StaleEntitledProviderNames: staleEntitledNames,
			PrimaryProviderID:          primaryProvider,
			AvailabilityStale:          availStale,
		}
		catalogMeta[t.ID] = cand
		candidates = append(candidates, cand)
	}

	limit := input.Limit
	if limit <= 0 {
		limit = 12
	}

	// If a household profile has locked members and zero unlocked members,
	// return an empty recommendation list rather than guessing from locked data.
	var ranked []recommendations.ResultItem
	var staleRanked []recommendations.ResultItem
	canRank := !(profile.Kind == "household" && lockedMemberCount > 0 && len(members) == 0)
	if canRank {
		ranked = recommendations.Recommend(recommendations.Request{
			ProfileKind:      profile.Kind,
			ProfileName:      profile.Name,
			HouseholdSignals: householdSignals,
			Members:          members,
			Candidates:       candidates,
			CatalogMeta:      catalogMeta,
			Filters: recommendations.Filters{
				EntitledOnly:  entitledOnly,
				Rewatch:       input.Rewatch,
				MediaType:     input.MediaType,
				Language:      input.Language,
				Genre:         input.Genre,
				MaxRuntime:    input.MaxRuntime,
				YearMin:       input.YearMin,
				YearMax:       input.YearMax,
				CompletedOnly: input.CompletedOnly,
				MaxEpisodes:   input.MaxEpisodes,
			},
			Limit:   limit,
			NowYear: now.Year(),
			TopK:    recommendations.DefaultTopK,
			Lambda:  recommendations.DefaultLambda,
		})

		// When entitled_only=true, keep stale-only entitled candidates separate from
		// confirmed fresh recommendations, without emitting "Available on" reasons.
		if entitledOnly {
			staleOnlyCandidates := make([]recommendations.Candidate, 0)
			for _, c := range candidates {
				if len(c.EntitledProviderIDs) == 0 && len(c.StaleEntitledProviderIDs) > 0 {
					staleOnlyCandidates = append(staleOnlyCandidates, c)
				}
			}
			if len(staleOnlyCandidates) > 0 {
				staleRanked = recommendations.Recommend(recommendations.Request{
					ProfileKind:      profile.Kind,
					ProfileName:      profile.Name,
					HouseholdSignals: householdSignals,
					Members:          members,
					Candidates:       staleOnlyCandidates,
					CatalogMeta:      catalogMeta,
					Filters: recommendations.Filters{
						EntitledOnly:  false,
						Rewatch:       input.Rewatch,
						MediaType:     input.MediaType,
						Language:      input.Language,
						Genre:         input.Genre,
						MaxRuntime:    input.MaxRuntime,
						YearMin:       input.YearMin,
						YearMax:       input.YearMax,
						CompletedOnly: input.CompletedOnly,
						MaxEpisodes:   input.MaxEpisodes,
					},
					Limit:   limit,
					NowYear: now.Year(),
					TopK:    recommendations.DefaultTopK,
					Lambda:  recommendations.DefaultLambda,
				})
			}
		}
	}

	toDTOs := func(list []recommendations.ResultItem) []RecommendationItemDTO {
		outItems := make([]RecommendationItemDTO, 0, len(list))
		for _, r := range list {
			t := titleByID[r.Candidate.TitleID]
			meta := metaByID[r.Candidate.TitleID]
			genres := meta.Genres
			if genres == nil {
				genres = []string{}
			}
			entOffers := []tmdb.AvailabilityOffer{}
			staleEntOffers := []tmdb.AvailabilityOffer{}
			streamOffers := []tmdb.AvailabilityOffer{}
			transOffers := []tmdb.AvailabilityOffer{}
			availStatus := tmdb.AvailabilityStatusUnverified
			if rec := availByTitle[t.ID]; rec != nil {
				entOffers = rec.EntitledOffers
				staleEntOffers = rec.StaleEntitledOffers
				streamOffers = rec.StreamingOffers
				transOffers = rec.TransactionalOffers
				switch {
				case rec.HasFreshEntitled:
					availStatus = tmdb.AvailabilityStatusVerified
				case rec.HasStaleEntitled:
					availStatus = tmdb.AvailabilityStatusStale
				case len(rec.StreamingOffers) > 0 || len(rec.TransactionalOffers) > 0:
					if rec.AvailabilityStale {
						availStatus = tmdb.AvailabilityStatusStale
					} else {
						availStatus = tmdb.AvailabilityStatusVerified
					}
				}
			}

			dto := RecommendationItemDTO{
				TitleID:             t.ID,
				Type:                t.Type,
				Title:               t.Title,
				OriginalTitle:       t.OriginalTitle,
				OriginalLanguage:    t.OriginalLanguage,
				Genres:              genres,
				Overview:            meta.Overview,
				InWatchlist:         r.InWatchlist,
				Reasons:             r.Reasons,
				EntitledOffers:      entOffers,
				StaleEntitledOffers: staleEntOffers,
				StreamingOffers:     streamOffers,
				TransactionalOffers: transOffers,
				AvailabilityStatus:  availStatus,
				AvailabilityStale:   r.AvailabilityStale,
			}
			if t.ReleaseYear.Valid {
				v := t.ReleaseYear.Int64
				dto.ReleaseYear = &v
			}
			if t.RuntimeMinutes.Valid {
				v := t.RuntimeMinutes.Int64
				dto.RuntimeMinutes = &v
			}
			if t.SeriesStatus.Valid && t.SeriesStatus.String != "" {
				v := t.SeriesStatus.String
				dto.SeriesStatus = &v
			}
			if r.Candidate.EpisodeCount > 0 {
				v := r.Candidate.EpisodeCount
				dto.EpisodeCount = &v
			}
			if meta.VoteAverage > 0 {
				v := meta.VoteAverage
				dto.VoteAverage = &v
			}
			if t.PosterLocalPath.Valid && t.PosterLocalPath.String != "" {
				if apiURL := tmdb.PosterAPIURL(t.PosterLocalPath.String); apiURL != "" {
					dto.PosterURL = &apiURL
				}
			} else if s.posterPrefetcher != nil && s.posterPrefetcher.IsPending(t.ID) {
				dto.PosterPending = true
			}

			outItems = append(outItems, dto)
		}
		return outItems
	}

	out := &RecommendationsOutput{}
	out.Body.ProfileID = profile.ID
	out.Body.ProfileName = profile.Name
	out.Body.ProfileKind = profile.Kind
	out.Body.Region = region
	out.Body.EntitledOnly = entitledOnly
	out.Body.Rewatch = input.Rewatch
	out.Body.IncludedMemberCount = len(members)
	out.Body.LockedMemberCount = lockedMemberCount
	out.Body.ActiveEntitledProviders = ent.Summaries
	out.Body.Items = toDTOs(ranked)
	out.Body.StaleItems = toDTOs(staleRanked)
	out.Body.Attribution = tmdb.Attribution{
		TMDBNotice:      tmdb.TMDBAttributionNotice,
		JustWatchNotice: tmdb.JustWatchAttributionNotice,
	}
	return out, nil
}

func (s *Server) loadMemberSignals(
	ctx context.Context,
	q *sqlc.Queries,
	profileID, today string,
) (map[string]recommendations.LibrarySignal, error) {
	derived, err := s.loadLibrary(ctx, q, profileID, "", today)
	if err != nil {
		return nil, err
	}
	watchEvents, err := q.ListActiveWatchEventsByProfile(ctx, sql.NullString{String: profileID, Valid: true})
	if err != nil {
		return nil, err
	}
	watchCountByTitle := make(map[string]int)
	for _, ev := range watchEvents {
		if ev.CompletionState == "completed" {
			watchCountByTitle[ev.TitleID]++
		}
	}

	sigs := make(map[string]recommendations.LibrarySignal, len(derived))
	for _, d := range derived {
		var ratingPtr *int
		if d.row.Rating.Valid {
			v := int(d.row.Rating.Int64)
			ratingPtr = &v
		}
		sigs[d.row.TitleID] = recommendations.LibrarySignal{
			TitleID:        d.row.TitleID,
			Status:         d.res.Status,
			StatusOverride: nullStr(d.row.StatusOverride),
			Watchlist:      d.res.Watchlist,
			Favorite:       d.res.Favorite,
			Rating:         ratingPtr,
			Dismissed:      d.res.Dismissed,
			WatchCount:     watchCountByTitle[d.row.TitleID],
		}
	}
	return sigs, nil
}

func parseExplicitPreferences(rawJSON string) recommendations.ExplicitPreferences {
	if strings.TrimSpace(rawJSON) == "" {
		return recommendations.ExplicitPreferences{}
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &raw); err != nil {
		return recommendations.ExplicitPreferences{}
	}
	return recommendations.ExplicitPreferences{
		PreferredGenres:    extractStringSlice(raw, "preferred_genres", "favorite_genres", "genres"),
		DislikedGenres:     extractStringSlice(raw, "disliked_genres", "excluded_genres", "vetoed_genres"),
		PreferredLanguages: extractStringSlice(raw, "preferred_languages", "languages"),
		MaxRuntimeMinutes:  extractInt(raw, "max_runtime_minutes", "max_runtime"),
	}
}

func extractStringSlice(m map[string]any, keys ...string) []string {
	for _, k := range keys {
		val, ok := m[k]
		if !ok || val == nil {
			continue
		}
		switch v := val.(type) {
		case []any:
			out := make([]string, 0, len(v))
			for _, elem := range v {
				if s, ok := elem.(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, strings.TrimSpace(s))
				}
			}
			return out
		case string:
			if strings.TrimSpace(v) != "" {
				return []string{strings.TrimSpace(v)}
			}
		}
	}
	return nil
}

func extractInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		val, ok := m[k]
		if !ok || val == nil {
			continue
		}
		switch v := val.(type) {
		case float64:
			if v > 0 {
				return int(v)
			}
		case int:
			if v > 0 {
				return v
			}
		}
	}
	return 0
}
