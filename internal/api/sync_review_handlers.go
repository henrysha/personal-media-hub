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
	collect "github.com/henrysha/personal-media-hub/internal/sync"
)

type SyncReviewItem struct {
	ID              string `json:"id"`
	RunID           string `json:"run_id"`
	Title           string `json:"title,omitempty"`
	Capability      string `json:"capability"`
	ProviderID      string `json:"provider_id"`
	ProviderProfile string `json:"provider_profile,omitempty"`
	RequiresEpisode bool   `json:"requires_episode"`
}

type SyncReviewOutput struct {
	Body struct {
		Items       []SyncReviewItem `json:"items"`
		LockedCount int              `json:"locked_count"`
	}
}

type ResolveSyncReviewInput struct {
	ID   string `path:"recordId"`
	Body struct {
		TitleID   string `json:"title_id,omitempty"`
		EpisodeID string `json:"episode_id,omitempty"`
		Skip      bool   `json:"skip,omitempty"`
	}
}

func (s *Server) registerSyncReviewRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "list-sync-review", Method: http.MethodGet, Path: "/api/sync/review",
		Summary: "List collector catalog matches awaiting review", Tags: []string{"Integrations"},
	}, s.handleSyncReview)
	huma.Register(s.api, huma.Operation{
		OperationID: "resolve-sync-review", Method: http.MethodPost, Path: "/api/sync/review/{recordId}/resolve",
		Summary: "Resolve or skip a staged collector observation", DefaultStatus: http.StatusNoContent, Tags: []string{"Integrations"},
	}, s.handleResolveSyncReview)
}

func (s *Server) handleSyncReview(ctx context.Context, _ *struct{}) (*SyncReviewOutput, error) {
	rows, err := s.db.ReadQueries().ListSyncReviewRecords(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list collector review records")
	}
	out := &SyncReviewOutput{}
	out.Body.Items = make([]SyncReviewItem, 0, len(rows))
	for _, row := range rows {
		if lockedSyncProfile(ctx, row.TargetProfileID, row.TargetPinHash) ||
			lockedSyncProfile(ctx, row.CurrentProfileID, row.CurrentPinHash) {
			out.Body.LockedCount++
			continue
		}
		title, requiresEpisode := collect.ReviewLabel(row.SanitizedPayloadJson)
		out.Body.Items = append(out.Body.Items, SyncReviewItem{
			ID: row.ID, RunID: row.SyncRunID.String, Title: title, Capability: row.Capability,
			ProviderID: row.ProviderID, ProviderProfile: row.ProviderProfile, RequiresEpisode: requiresEpisode,
		})
	}
	return out, nil
}

func (s *Server) handleResolveSyncReview(ctx context.Context, in *ResolveSyncReviewInput) (*struct{}, error) {
	titleID, episodeID := strings.TrimSpace(in.Body.TitleID), strings.TrimSpace(in.Body.EpisodeID)
	if in.Body.Skip == (titleID != "") || (in.Body.Skip && episodeID != "") {
		return nil, huma.Error422UnprocessableEntity("select a catalog title or skip the observation")
	}
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		record, err := q.GetSyncReviewRecord(ctx, in.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return huma.Error404NotFound("collector review record not found")
		}
		if err != nil {
			return err
		}
		run, err := q.GetSyncRun(ctx, record.SyncRunID.String)
		if err != nil {
			return err
		}
		connection, err := q.GetConnection(ctx, run.ConnectionID)
		if err != nil {
			return err
		}
		var profile sqlc.ProviderProfile
		if record.ProviderProfileID.Valid {
			profile, err = q.GetProviderProfile(ctx, record.ProviderProfileID.String)
			if err != nil {
				return err
			}
			if profile.ConnectionID != connection.ID {
				return huma.Error422UnprocessableEntity("collector record references a different connection")
			}
		}
		if record.TargetProfileID.Valid {
			if _, err := s.authorizeProfile(ctx, q, record.TargetProfileID.String); err != nil {
				return err
			}
		}
		if !collect.IsNameOnlyProfileKey(profile.ExternalProfileKey) &&
			profile.ProfileID.Valid && record.TargetProfileID != profile.ProfileID {
			if _, err := s.authorizeProfile(ctx, q, profile.ProfileID.String); err != nil {
				return err
			}
		}
		if record.MatchStatus != "needs_review" {
			return huma.Error409Conflict("collector review record has already been resolved")
		}
		now := s.clock()
		status := "skipped"
		if !in.Body.Skip {
			if err := collect.MaterializeReviewMatch(ctx, q, record, run, connection, profile, titleID, episodeID, now); err != nil {
				if errors.Is(err, collect.ErrInvalidReviewMatch) {
					return huma.Error422UnprocessableEntity(err.Error())
				}
				return err
			}
			status = "matched"
		}
		changed, err := q.SetSyncReviewResolution(ctx, sqlc.SetSyncReviewResolutionParams{
			ID: record.ID, MatchStatus: status, MatchedTitleID: nullableIntegrationString(titleID),
			MatchedEpisodeID: nullableIntegrationString(episodeID), ResolvedAt: nullableIntegrationString(now.UTC().Format(time.RFC3339)),
		})
		if err == nil && changed != 1 {
			return huma.Error409Conflict("collector review record has already been resolved")
		}
		return err
	})
	if err != nil {
		return nil, integrationError(err, "failed to resolve collector review record")
	}
	return nil, nil
}
