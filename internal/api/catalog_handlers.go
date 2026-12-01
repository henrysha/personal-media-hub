package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

type SearchInput struct {
	Query     string `query:"q" doc:"Search query in English, Korean, original, or localized script"`
	Region    string `query:"region" maxLength:"8" doc:"Optional ISO 3166-1 region override (defaults to DEFAULT_REGION)"`
	Language  string `query:"language" maxLength:"16" doc:"Optional BCP 47 language override (defaults to DEFAULT_LANGUAGE)"`
	Limit     int    `query:"limit" minimum:"1" maximum:"50" default:"20" doc:"Maximum number of results to return"`
	LocalOnly bool   `query:"local_only" doc:"When true, reads only local SQLite and poster cache without calling upstream TMDB"`
}

type SearchOutput struct {
	Body tmdb.SearchResponse
}

type GetTitleInput struct {
	ID       string `path:"id" doc:"Local media_titles UUID"`
	Region   string `query:"region" maxLength:"8" doc:"Optional ISO 3166-1 region override for watch providers"`
	Language string `query:"language" maxLength:"16" doc:"Optional BCP 47 language override for TMDB metadata"`
}

type GetTitleByTMDBInput struct {
	MediaType string `path:"mediaType" enum:"movie,tv" doc:"TMDB media type (movie or tv)"`
	TMDBID    int64  `path:"tmdbId" minimum:"1" doc:"TMDB numeric title ID"`
	Region    string `query:"region" maxLength:"8" doc:"Optional ISO 3166-1 region override for watch providers"`
	Language  string `query:"language" maxLength:"16" doc:"Optional BCP 47 language override for TMDB metadata"`
}

type TitleDetailOutput struct {
	Body tmdb.TitleDetail
}

type PosterStatusInput struct {
	IDs string `query:"ids" doc:"Comma-separated local media_titles UUIDs (max 50)"`
}

type PosterStatusOutput struct {
	Body tmdb.PosterStatusResponse
}

func (s *Server) registerCatalogRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "search-catalog",
		Method:      http.MethodGet,
		Path:        "/api/search",
		Summary:     "Search movies and TV series",
		Description: "Searches local FTS5 trigram / short-query prefix cache and merges with rate-limited TMDB /3/search/multi results when configured and online.",
		Tags:        []string{"Catalog"},
	}, s.handleSearchCatalog)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-title-by-tmdb",
		Method:      http.MethodGet,
		Path:        "/api/titles/tmdb/{mediaType}/{tmdbId}",
		Summary:     "Get or import title details by TMDB ID",
		Description: "Resolves or imports a movie or TV series by TMDB ID, caches its w342 poster locally, refreshes metadata/availability per TTL, and triggers async TV season hydration.",
		Tags:        []string{"Catalog"},
	}, s.handleGetTitleByTMDB)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-title",
		Method:      http.MethodGet,
		Path:        "/api/titles/{id}",
		Summary:     "Get title details",
		Description: "Returns title metadata, localized aliases, seasons and episodes, hydration status, regional availability with https-only links, and TMDB/JustWatch attribution.",
		Tags:        []string{"Catalog"},
	}, s.handleGetTitle)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-poster-statuses",
		Method:      http.MethodGet,
		Path:        "/api/posters/status",
		Summary:     "Get local poster cache status by title ID",
		Description: "Checks local SQLite poster cache and background prefetcher status for up to 50 displayed title IDs without making upstream TMDB calls.",
		Tags:        []string{"Catalog"},
	}, s.handleGetPosterStatuses)
}

func (s *Server) handleSearchCatalog(ctx context.Context, input *SearchInput) (*SearchOutput, error) {
	if s.catalog == nil {
		return nil, huma.Error500InternalServerError("catalog service is not initialized")
	}

	resp, err := s.catalog.Search(ctx, input.Query, input.Region, input.Language, input.Limit, input.LocalOnly)
	if err != nil {
		return nil, huma.Error500InternalServerError("catalog search failed")
	}

	return &SearchOutput{Body: *resp}, nil
}

func (s *Server) handleGetTitle(ctx context.Context, input *GetTitleInput) (*TitleDetailOutput, error) {
	if s.catalog == nil {
		return nil, huma.Error500InternalServerError("catalog service is not initialized")
	}

	detail, err := s.catalog.GetTitleDetails(ctx, input.ID, input.Region, input.Language)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, huma.Error404NotFound("title not found")
		}
		return nil, huma.Error500InternalServerError("failed to load title details")
	}

	return &TitleDetailOutput{Body: *detail}, nil
}

func (s *Server) handleGetTitleByTMDB(ctx context.Context, input *GetTitleByTMDBInput) (*TitleDetailOutput, error) {
	if s.catalog == nil {
		return nil, huma.Error500InternalServerError("catalog service is not initialized")
	}

	detail, err := s.catalog.GetTitleByTMDB(ctx, input.MediaType, input.TMDBID, input.Region, input.Language)
	if err != nil {
		if errors.Is(err, tmdb.ErrNotFound) {
			return nil, huma.Error404NotFound("title not found on TMDB")
		}
		if errors.Is(err, tmdb.ErrNotConfigured) {
			return nil, huma.Error503ServiceUnavailable("TMDB API is not configured and title is not in local cache")
		}
		if errors.Is(err, tmdb.ErrRateLimited) {
			return nil, huma.Error503ServiceUnavailable("TMDB rate limit exceeded; please retry shortly")
		}
		return nil, huma.Error502BadGateway("failed to fetch title from TMDB")
	}

	return &TitleDetailOutput{Body: *detail}, nil
}

func (s *Server) handleGetPosterStatuses(ctx context.Context, input *PosterStatusInput) (*PosterStatusOutput, error) {
	if s.catalog == nil {
		return nil, huma.Error500InternalServerError("catalog service is not initialized")
	}

	rawParts := strings.Split(input.IDs, ",")
	ids := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			ids = append(ids, trimmed)
		}
	}
	if len(ids) > tmdb.MaxPosterStatusIDs {
		return nil, huma.Error400BadRequest("at most 50 title IDs may be requested at once")
	}

	resp, err := s.catalog.GetPosterStatuses(ctx, ids)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to check poster statuses")
	}

	return &PosterStatusOutput{Body: *resp}, nil
}
