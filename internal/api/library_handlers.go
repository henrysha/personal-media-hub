package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/library"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

type ListLibraryInput struct {
	ProfileID string `path:"id" doc:"Profile ID (must be unlocked when PIN-protected)"`
	Tab       string `query:"tab" enum:"all,want_to_watch,watching,caught_up,completed,paused,dropped,favorites,dismissed" default:"all" doc:"Canonical status tab"`
	Watchlist bool   `query:"watchlist" doc:"When true, only titles in the profile watchlist"`
	Favorite  bool   `query:"favorite" doc:"When true, only favorite titles"`
	Type      string `query:"type" enum:"movie,tv," doc:"Optional media type filter"`
	Q         string `query:"q" maxLength:"200" doc:"Case-insensitive title substring filter"`
	Limit     int    `query:"limit" minimum:"1" maximum:"100" default:"24" doc:"Page size"`
	Offset    int    `query:"offset" minimum:"0" default:"0" doc:"Page offset"`
}

type ListLibraryOutput struct {
	Body struct {
		Items  []LibraryItemDTO `json:"items"`
		Total  int              `json:"total" doc:"Total items matching the filters"`
		Limit  int              `json:"limit"`
		Offset int              `json:"offset"`
		Counts map[string]int   `json:"counts" doc:"Item counts per tab across the whole library, for tab badges"`
	}
}

type LibraryEntryPath struct {
	ProfileID string `path:"id" doc:"Profile ID"`
	TitleID   string `path:"titleId" doc:"Local media_titles UUID"`
}

type GetLibraryEntryInput = LibraryEntryPath

type PutLibraryEntryInput struct {
	ProfileID string `path:"id" doc:"Profile ID"`
	TitleID   string `path:"titleId" doc:"Local media_titles UUID"`
	Body      struct {
		InWatchlist    bool    `json:"in_watchlist,omitempty" doc:"Independent watchlist membership"`
		Favorite       bool    `json:"favorite,omitempty"`
		StatusOverride *string `json:"status_override,omitempty" enum:"want_to_watch,watching,caught_up,completed,paused,dropped" doc:"Explicit status; omit or null to use the derived status"`
		Rating         *int    `json:"rating,omitempty" minimum:"1" maximum:"10" doc:"Optional rating 1-10"`
		Notes          string  `json:"notes,omitempty" maxLength:"4000"`
		Dismissed      bool    `json:"dismissed,omitempty" doc:"When true dismissed_at is set (kept if already set); when false it is cleared"`
	}
}

type LibraryItemOutput struct {
	Body LibraryItemDTO
}

type HomeInput struct {
	ProfileID string `path:"id" doc:"Profile ID"`
}

// NewlyAiredDTO is a recently aired, unwatched episode of a tracked show.
type NewlyAiredDTO struct {
	TitleID       string `json:"title_id"`
	Title         string `json:"title"`
	PosterURL     string `json:"poster_url,omitempty"`
	EpisodeID     string `json:"episode_id"`
	SeasonNumber  int64  `json:"season_number"`
	EpisodeNumber int64  `json:"episode_number"`
	EpisodeName   string `json:"episode_name"`
	AirDate       string `json:"air_date"`
}

type HomeOutput struct {
	Body struct {
		Today            string               `json:"today" doc:"Local calendar date used for release comparisons"`
		ContinueWatching []LibraryItemDTO     `json:"continue_watching"`
		NewlyAired       []NewlyAiredDTO      `json:"newly_aired"`
		UpcomingRenewals []UpcomingRenewalDTO `json:"upcoming_renewals"`
	}
}

const (
	homeContinueLimit = 12
	homeAiredLimit    = 30
	homeAiredWindow   = 14 // days
)

func (s *Server) registerLibraryRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "list-library",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/library",
		Summary:     "List profile library",
		Description: "Paginated canonical library for a profile with derived status, watchlist/favorite flags, and watched/released episode progress. Season 0 specials are excluded from progress; caught_up/completed are never derived before episodes are hydrated.",
		Tags:        []string{"Library"},
	}, s.handleListLibrary)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-library-entry",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/library/{titleId}",
		Summary:     "Get one library entry",
		Tags:        []string{"Library"},
	}, s.handleGetLibraryEntry)

	huma.Register(s.api, huma.Operation{
		OperationID: "put-library-entry",
		Method:      http.MethodPut,
		Path:        "/api/profiles/{id}/library/{titleId}",
		Summary:     "Create or replace a library entry",
		Description: "Replaces the user-owned library state (watchlist, favorite, status_override, rating 1-10, notes, dismissal) for a title. Omitted fields reset to their defaults.",
		Tags:        []string{"Library"},
	}, s.handlePutLibraryEntry)

	huma.Register(s.api, huma.Operation{
		OperationID:   "delete-library-entry",
		Method:        http.MethodDelete,
		Path:          "/api/profiles/{id}/library/{titleId}",
		Summary:       "Remove a library entry",
		Description:   "Removes the library entry (watchlist, favorite, rating, override, notes, dismissal). Append-only watch history is preserved; a later watch event recreates a bare entry.",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Library"},
	}, s.handleDeleteLibraryEntry)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-profile-home",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/home",
		Summary:     "Home feed",
		Description: "Continue watching (titles whose effective status is watching, with next unwatched episode) and newly aired unwatched episodes of tracked shows.",
		Tags:        []string{"Library"},
	}, s.handleGetHome)
}

func (s *Server) handleListLibrary(ctx context.Context, in *ListLibraryInput) (*ListLibraryOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	q, closeSnapshot, err := s.trackingReadQueries(ctx)
	if err != nil {
		return nil, err
	}
	defer closeSnapshot()
	if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
		return nil, err
	}
	tab := in.Tab
	if tab == "" {
		tab = library.TabAll
	}
	if err := library.ValidateTab(tab); err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}

	today, _ := s.localToday(ctx, q)
	items, err := s.loadLibrary(ctx, q, in.ProfileID, "", today)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load library")
	}

	needle := strings.ToLower(strings.TrimSpace(in.Q))
	counts := make(map[string]int, len(library.Tabs))
	for _, t := range library.Tabs {
		counts[t] = 0
	}
	matched := make([]LibraryItemDTO, 0, len(items))
	for _, it := range items {
		for _, t := range library.Tabs {
			if library.MatchesTab(it.res, t) {
				counts[t]++
			}
		}
		if !library.MatchesTab(it.res, tab) {
			continue
		}
		if in.Watchlist && !it.res.Watchlist {
			continue
		}
		if in.Favorite && !it.res.Favorite {
			continue
		}
		if in.Type != "" && it.row.TitleType != in.Type {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(it.row.TitleName), needle) {
			continue
		}
		matched = append(matched, it.dto())
	}

	limit := in.Limit
	if limit <= 0 {
		limit = 24
	}
	offset := in.Offset
	total := len(matched)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}

	out := &ListLibraryOutput{}
	out.Body.Items = matched[offset:end]
	out.Body.Total = total
	out.Body.Limit = limit
	out.Body.Offset = offset
	out.Body.Counts = counts
	return out, nil
}

func (s *Server) handleGetLibraryEntry(ctx context.Context, in *GetLibraryEntryInput) (*LibraryItemOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	q, closeSnapshot, err := s.trackingReadQueries(ctx)
	if err != nil {
		return nil, err
	}
	defer closeSnapshot()
	if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
		return nil, err
	}
	item, err := s.libraryItemFor(ctx, q, in.ProfileID, in.TitleID)
	if err != nil {
		return nil, err
	}
	return &LibraryItemOutput{Body: item}, nil
}

func (s *Server) handlePutLibraryEntry(ctx context.Context, in *PutLibraryEntryInput) (*LibraryItemOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	override := ""
	if in.Body.StatusOverride != nil {
		override = *in.Body.StatusOverride
	}
	if err := library.ValidateOverride(override); err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}
	if err := library.ValidateRating(in.Body.Rating); err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}

	var out LibraryItemDTO
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
			return err
		}
		if _, err := q.GetMediaTitle(ctx, in.TitleID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error404NotFound("title not found")
			}
			return huma.Error500InternalServerError("failed to load title")
		}

		now := s.clock().UTC().Format(time.RFC3339)
		existing, getErr := q.GetLibraryEntry(ctx, sqlc.GetLibraryEntryParams{ProfileID: in.ProfileID, TitleID: in.TitleID})
		if getErr != nil && !errors.Is(getErr, sql.ErrNoRows) {
			return huma.Error500InternalServerError("failed to load library entry")
		}

		params := sqlc.UpsertLibraryEntryParams{
			ProfileID: in.ProfileID,
			TitleID:   in.TitleID,
			Notes:     in.Body.Notes,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if in.Body.InWatchlist {
			params.Watchlist = 1
		}
		if in.Body.Favorite {
			params.Favorite = 1
		}
		if override != "" {
			params.StatusOverride = sql.NullString{String: override, Valid: true}
		}
		if in.Body.Rating != nil {
			params.Rating = sql.NullInt64{Int64: int64(*in.Body.Rating), Valid: true}
		}
		if in.Body.Dismissed {
			if existing.DismissedAt.Valid {
				params.DismissedAt = existing.DismissedAt
			} else {
				params.DismissedAt = sql.NullString{String: now, Valid: true}
			}
		}
		if _, err := q.UpsertLibraryEntry(ctx, params); err != nil {
			return huma.Error500InternalServerError("failed to save library entry")
		}

		item, err := s.libraryItemFor(ctx, q, in.ProfileID, in.TitleID)
		if err != nil {
			return err
		}
		out = item
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &LibraryItemOutput{Body: out}, nil
}

func (s *Server) handleDeleteLibraryEntry(ctx context.Context, in *GetLibraryEntryInput) (*struct{}, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
			return err
		}
		if err := q.DeleteLibraryEntry(ctx, sqlc.DeleteLibraryEntryParams{ProfileID: in.ProfileID, TitleID: in.TitleID}); err != nil {
			return huma.Error500InternalServerError("failed to delete library entry")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return nil, nil
}

func (s *Server) handleGetHome(ctx context.Context, in *HomeInput) (*HomeOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	q, closeSnapshot, err := s.trackingReadQueries(ctx)
	if err != nil {
		return nil, err
	}
	defer closeSnapshot()
	if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
		return nil, err
	}
	today, loc := s.localToday(ctx, q)
	items, err := s.loadLibrary(ctx, q, in.ProfileID, "", today)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load library")
	}

	cutoff := s.clock().In(loc).AddDate(0, 0, -homeAiredWindow).Format("2006-01-02")
	out := &HomeOutput{}
	out.Body.Today = today
	out.Body.ContinueWatching = []LibraryItemDTO{}
	out.Body.NewlyAired = []NewlyAiredDTO{}
	renewals, err := s.loadUpcomingRenewalsForHome(ctx, q, today)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load upcoming subscription renewals")
	}
	out.Body.UpcomingRenewals = renewals

	for _, it := range items { // already ordered by last activity (updated_at DESC)
		if it.res.Dismissed {
			continue
		}
		if it.res.Status == library.StatusWatching && len(out.Body.ContinueWatching) < homeContinueLimit {
			out.Body.ContinueWatching = append(out.Body.ContinueWatching, it.dto())
		}
		if it.row.TitleType != "tv" {
			continue
		}
		switch it.res.Status {
		case library.StatusWatching, library.StatusCaughtUp, library.StatusWantToWatch:
		default:
			continue
		}
		poster := ""
		if it.row.PosterLocalPath.Valid && it.row.PosterLocalPath.String != "" {
			poster = tmdb.PosterAPIURL(it.row.PosterLocalPath.String)
		}
		for _, e := range it.episodes {
			if !e.Regular() || e.Watched || !e.Released(today) || e.AirDate < cutoff {
				continue
			}
			out.Body.NewlyAired = append(out.Body.NewlyAired, NewlyAiredDTO{
				TitleID: it.row.TitleID, Title: it.row.TitleName, PosterURL: poster,
				EpisodeID: e.ID, SeasonNumber: e.SeasonNumber, EpisodeNumber: e.EpisodeNumber,
				EpisodeName: e.Name, AirDate: e.AirDate,
			})
		}
	}
	sort.SliceStable(out.Body.NewlyAired, func(i, j int) bool {
		a, b := out.Body.NewlyAired[i], out.Body.NewlyAired[j]
		if a.AirDate != b.AirDate {
			return a.AirDate > b.AirDate
		}
		if a.TitleID != b.TitleID {
			return a.TitleID < b.TitleID
		}
		if a.SeasonNumber != b.SeasonNumber {
			return a.SeasonNumber < b.SeasonNumber
		}
		return a.EpisodeNumber < b.EpisodeNumber
	})
	if len(out.Body.NewlyAired) > homeAiredLimit {
		out.Body.NewlyAired = out.Body.NewlyAired[:homeAiredLimit]
	}
	return out, nil
}
