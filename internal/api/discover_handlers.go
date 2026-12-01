package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

type DiscoverInput struct {
	EntitledOnly  string `query:"entitled_only" enum:"true,false," doc:"Filter to actively subscribed streaming services (defaults to true when active subscriptions exist)"`
	MediaType     string `query:"media_type" enum:"movie,tv," doc:"Optional media type filter (movie or tv)"`
	Language      string `query:"language" maxLength:"16" doc:"Optional original language filter (e.g. en, ko, ja)"`
	Genre         string `query:"genre" maxLength:"64" doc:"Optional genre name or TMDB genre ID"`
	MaxRuntime    int    `query:"max_runtime" minimum:"0" maximum:"600" doc:"Optional maximum runtime in minutes"`
	YearMin       int    `query:"year_min" minimum:"0" maximum:"2200" doc:"Optional inclusive minimum release year"`
	YearMax       int    `query:"year_max" minimum:"0" maximum:"2200" doc:"Optional inclusive maximum release year"`
	CompletedOnly bool   `query:"completed_only" doc:"TV only: restrict to ended or canceled series"`
	MaxEpisodes   int    `query:"max_episodes" minimum:"0" maximum:"5000" doc:"TV only: maximum regular episode count"`
	Region        string `query:"region" maxLength:"8" doc:"Optional ISO 3166-1 region override (defaults to configured region)"`
	Limit         int    `query:"limit" minimum:"1" maximum:"50" default:"24" doc:"Maximum number of results to return"`
	LocalOnly     bool   `query:"local_only" doc:"When true, reads only local SQLite cache without calling upstream TMDB"`
}

type DiscoverOutput struct {
	Body tmdb.DiscoverCatalogResponse
}

func (s *Server) registerDiscoverRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "discover-catalog",
		Method:      http.MethodGet,
		Path:        "/api/discover",
		Summary:     "Discover titles on entitled streaming subscriptions",
		Description: "Joins active subscription entitlements with provider_tmdb_mappings (including ad tiers and excluding unentitled add-on channels) to query TMDB discover and local SQLite cached availability, keeping rent/buy offers separate and flagging stale availability.",
		Tags:        []string{"Catalog"},
	}, s.handleDiscoverCatalog)
}

func parseOptionalBoolParam(raw string) (*bool, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case "":
		return nil, nil
	case "true":
		v := true
		return &v, nil
	case "false":
		v := false
		return &v, nil
	default:
		return nil, huma.Error400BadRequest("entitled_only must be 'true' or 'false'")
	}
}

func (s *Server) handleDiscoverCatalog(ctx context.Context, input *DiscoverInput) (*DiscoverOutput, error) {
	if s.catalog == nil {
		return nil, huma.Error500InternalServerError("catalog service is not initialized")
	}

	entitledOnly, err := parseOptionalBoolParam(input.EntitledOnly)
	if err != nil {
		return nil, err
	}
	if input.YearMin > 0 && input.YearMax > 0 && input.YearMin > input.YearMax {
		return nil, huma.Error400BadRequest("year_min must be less than or equal to year_max")
	}

	region := strings.ToUpper(strings.TrimSpace(input.Region))
	today := ""
	if s.db != nil {
		q, closeSnapshot, snapErr := s.trackingReadQueries(ctx)
		if snapErr == nil {
			if region == "" {
				region = s.configuredRegion(ctx, q)
			}
			today, _ = s.localToday(ctx, q)
			closeSnapshot()
		}
	}

	resp, err := s.catalog.Discover(ctx, tmdb.DiscoverQuery{
		EntitledOnly:  entitledOnly,
		MediaType:     input.MediaType,
		Language:      input.Language,
		Genre:         input.Genre,
		MaxRuntime:    input.MaxRuntime,
		YearMin:       input.YearMin,
		YearMax:       input.YearMax,
		CompletedOnly: input.CompletedOnly,
		MaxEpisodes:   input.MaxEpisodes,
		Region:        region,
		Today:         today,
		Limit:         input.Limit,
		LocalOnly:     input.LocalOnly,
	})
	if err != nil {
		return nil, huma.Error500InternalServerError("catalog discovery failed")
	}

	return &DiscoverOutput{Body: *resp}, nil
}
