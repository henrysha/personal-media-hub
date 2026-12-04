package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

type UnmappedEventDTO struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	WatchedDate     string `json:"watched_date"`
	WatchedAt       string `json:"watched_at,omitempty"`
	SeasonNumber    *int64 `json:"season_number,omitempty"`
	EpisodeNumber   *int64 `json:"episode_number,omitempty"`
	Provider        string `json:"provider,omitempty"`
	ProviderProfile string `json:"provider_profile"`
}

type ListUnmappedHistoryInput struct {
	Limit  int64 `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset int64 `query:"offset" minimum:"0" default:"0"`
}

type ListUnmappedHistoryOutput struct {
	Body struct {
		Items   []UnmappedEventDTO `json:"items"`
		HasMore bool               `json:"has_more"`
	}
}

type ResolveUnmappedEventInput struct {
	EventID string `path:"eventId"`
	Body    struct {
		ProfileID string `json:"profile_id,omitempty"`
		Dismiss   bool   `json:"dismiss,omitempty"`
	}
}

type ProviderWatchlistItemDTO struct {
	ID              string `json:"id"`
	TitleID         string `json:"title_id"`
	Title           string `json:"title"`
	Type            string `json:"type" enum:"movie,tv"`
	ProviderID      string `json:"provider_id"`
	Provider        string `json:"provider"`
	ProviderProfile string `json:"provider_profile"`
	InWatchlist     bool   `json:"in_watchlist"`
}

type ProviderWatchlistOutput struct {
	Body struct {
		Items []ProviderWatchlistItemDTO `json:"items"`
	}
}

type PromoteProviderWatchlistInput struct {
	ProfileID string `path:"id"`
	ItemID    string `path:"itemId"`
}

func (s *Server) registerProviderObservationRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "list-unmapped-history", Method: http.MethodGet, Path: "/api/history/unmapped",
		Summary: "List active watch events awaiting profile assignment", Tags: []string{"History"},
	}, s.handleUnmappedHistory)
	huma.Register(s.api, huma.Operation{
		OperationID: "resolve-unmapped-event", Method: http.MethodPost, Path: "/api/history/unmapped/{eventId}/assign",
		Summary: "Assign or dismiss an unmapped watch event", DefaultStatus: http.StatusNoContent, Tags: []string{"History"},
	}, s.handleResolveUnmappedEvent)
	huma.Register(s.api, huma.Operation{
		OperationID: "list-provider-watchlist", Method: http.MethodGet, Path: "/api/profiles/{id}/provider-watchlist",
		Summary: "List watchlist items observed on providers mapped to a local profile", Tags: []string{"Library"},
	}, s.handleProviderWatchlist)
	huma.Register(s.api, huma.Operation{
		OperationID: "promote-provider-watchlist-item", Method: http.MethodPost, Path: "/api/profiles/{id}/provider-watchlist/{itemId}/promote",
		Summary: "Add an observed provider item to the local watchlist", DefaultStatus: http.StatusNoContent, Tags: []string{"Library"},
	}, s.handlePromoteProviderWatchlistItem)
}

func (s *Server) handleUnmappedHistory(ctx context.Context, in *ListUnmappedHistoryInput) (*ListUnmappedHistoryOutput, error) {
	rows, err := s.db.ReadQueries().ListUnmappedEvents(ctx, sqlc.ListUnmappedEventsParams{Limit: in.Limit + 1, Offset: in.Offset})
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load the unmapped history inbox")
	}
	out := &ListUnmappedHistoryOutput{}
	if int64(len(rows)) > in.Limit {
		out.Body.HasMore = true
		rows = rows[:in.Limit]
	}
	out.Body.Items = make([]UnmappedEventDTO, 0, len(rows))
	for _, row := range rows {
		item := UnmappedEventDTO{
			ID: row.ID, Title: row.Title, WatchedDate: row.WatchedDate, WatchedAt: row.WatchedAt.String,
			Provider: row.Provider.String, ProviderProfile: row.ProviderProfile,
		}
		if row.SeasonNumber.Valid {
			item.SeasonNumber = &row.SeasonNumber.Int64
		}
		if row.EpisodeNumber.Valid {
			item.EpisodeNumber = &row.EpisodeNumber.Int64
		}
		out.Body.Items = append(out.Body.Items, item)
	}
	return out, nil
}

func (s *Server) handleResolveUnmappedEvent(ctx context.Context, in *ResolveUnmappedEventInput) (*struct{}, error) {
	target := strings.TrimSpace(in.Body.ProfileID)
	if in.Body.Dismiss == (target != "") {
		return nil, huma.Error422UnprocessableEntity("choose a target profile or dismiss the event")
	}
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		event, err := q.GetUnmappedEvent(ctx, in.EventID)
		if errors.Is(err, sql.ErrNoRows) {
			return huma.Error404NotFound("unmapped event not found")
		}
		if err != nil {
			return err
		}
		if in.Body.Dismiss {
			return q.VoidWatchEvent(ctx, sqlc.VoidWatchEventParams{
				ID: event.ID, VoidedAt: nullableIntegrationString(s.clock().UTC().Format(time.RFC3339)),
			})
		}
		if _, err := s.authorizeProfile(ctx, q, target); err != nil {
			return err
		}
		assigned, err := q.AssignUnmappedEvent(ctx, sqlc.AssignUnmappedEventParams{ID: event.ID, ProfileID: nullableIntegrationString(target)})
		if err != nil {
			return err
		}
		if assigned == 0 {
			return huma.Error409Conflict("this profile already has an event with the same provider key")
		}
		now := s.clock().UTC().Format(time.RFC3339)
		return q.EnsureLibraryEntry(ctx, sqlc.EnsureLibraryEntryParams{
			ProfileID: target, TitleID: event.TitleID, CreatedAt: now, UpdatedAt: now,
		})
	})
	if err != nil {
		return nil, integrationError(err, "failed to resolve the unmapped event")
	}
	return nil, nil
}

func (s *Server) handleProviderWatchlist(ctx context.Context, in *HomeInput) (*ProviderWatchlistOutput, error) {
	q := s.db.ReadQueries()
	if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
		return nil, err
	}
	rows, err := q.ListProfileProviderWatchlist(ctx, nullableIntegrationString(in.ProfileID))
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list provider watchlist items")
	}
	out := &ProviderWatchlistOutput{}
	out.Body.Items = make([]ProviderWatchlistItemDTO, 0, len(rows))
	for _, row := range rows {
		out.Body.Items = append(out.Body.Items, ProviderWatchlistItemDTO{
			ID: row.ID, TitleID: row.TitleID, Title: row.Title, Type: row.Type,
			ProviderID: row.ProviderID, Provider: row.Provider, ProviderProfile: row.ProviderProfile, InWatchlist: row.InWatchlist == 1,
		})
	}
	return out, nil
}

func (s *Server) handlePromoteProviderWatchlistItem(ctx context.Context, in *PromoteProviderWatchlistInput) (*struct{}, error) {
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
			return err
		}
		titleID, err := q.GetProfileProviderWatchlistItem(ctx, sqlc.GetProfileProviderWatchlistItemParams{
			ID: in.ItemID, ProfileID: nullableIntegrationString(in.ProfileID),
		})
		if errors.Is(err, sql.ErrNoRows) {
			return huma.Error404NotFound("active provider watchlist item not found for this profile")
		}
		if err != nil {
			return err
		}
		now := s.clock().UTC().Format(time.RFC3339)
		return q.PromoteProviderWatchlistItem(ctx, sqlc.PromoteProviderWatchlistItemParams{
			ProfileID: in.ProfileID, TitleID: titleID, CreatedAt: now, UpdatedAt: now,
		})
	})
	if err != nil {
		return nil, integrationError(err, "failed to promote the provider watchlist item")
	}
	return nil, nil
}
