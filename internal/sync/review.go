package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

var ErrInvalidReviewMatch = errors.New("the selected catalog match is invalid for this observation")

// ReviewLabel exposes only display fields from the staged observation.
func ReviewLabel(payload string) (string, bool) {
	var rec collectorRecord
	if json.Unmarshal([]byte(payload), &rec) != nil {
		return "", false
	}
	for _, value := range []string{rec.Title, rec.ExternalTitleID, rec.ExternalEpisodeID} {
		if value = strings.TrimSpace(value); value != "" {
			return value, rec.hasEpisode()
		}
	}
	return "", rec.hasEpisode()
}

// MaterializeReviewMatch runs inside the caller's authorized write
// transaction. The staged target keeps historical observations from being
// silently moved when the provider profile is mapped to another viewer.
func MaterializeReviewMatch(ctx context.Context, q *sqlc.Queries, record sqlc.ImportRecord, run sqlc.SyncRun,
	connection sqlc.Connection, profile sqlc.ProviderProfile, titleID, episodeID string, now time.Time,
) error {
	var rec collectorRecord
	capability := Capability(run.Capability)
	if json.Unmarshal([]byte(record.SanitizedPayloadJson), &rec) != nil || !rec.supports(capability) ||
		(strings.TrimSpace(rec.Title) == "" && rec.ExternalTitleID == "" && rec.ExternalEpisodeID == "" && rec.TitleID == "") ||
		(profile.ID == "" || profile.ConnectionID != connection.ID) ||
		(rec.ExternalProfileKey != "" && rec.ExternalProfileKey != profile.ExternalProfileKey) ||
		(rec.hasEpisode() && episodeID == "") {
		return ErrInvalidReviewMatch
	}
	finishedAt, err := time.Parse(time.RFC3339, run.FinishedAt.String)
	if err != nil {
		return ErrInvalidReviewMatch
	}
	batch := ValidatedBatch{Capability: capability, SnapshotProfileKey: profile.ExternalProfileKey}
	if localProfile(profile) != record.TargetProfileID {
		profile.ProfileID.Valid = false
	}
	key := profile.ExternalProfileKey
	switch capability {
	case CapabilityHistory:
		batch.WatchEvents = []WatchEventObservation{{
			ExternalProfileKey: key, ExternalEventKey: rec.ExternalEventKey,
			TitleID: titleID, EpisodeID: episodeID, WatchedDate: rec.WatchedDate, WatchedAt: rec.WatchedAt,
			ProgressSeconds: rec.ProgressSeconds, CompletionState: rec.CompletionState,
		}}
	case CapabilityWatchlist:
		if episodeID != "" {
			return ErrInvalidReviewMatch
		}
		batch.WatchlistItems = []WatchlistObservation{{ExternalProfileKey: key, TitleID: titleID, ExternalItemKey: rec.ExternalItemKey}}
	case CapabilityProgress:
		observedAt := finishedAt
		if rec.ObservedAt != "" {
			observedAt, err = time.Parse(time.RFC3339, rec.ObservedAt)
			if err != nil {
				return ErrInvalidReviewMatch
			}
		}
		batch.PlaybackSnapshots = []PlaybackSnapshotObservation{{
			ExternalProfileKey: key, TitleID: titleID, EpisodeID: episodeID,
			ProgressSeconds: rec.ProgressSeconds, DurationSeconds: rec.DurationSeconds, ObservedAt: observedAt,
		}}
	default:
		return ErrInvalidReviewMatch
	}
	valid, err := validObservations(ctx, q, batch, map[string]sqlc.ProviderProfile{key: profile})
	if err != nil {
		return err
	}
	if !valid {
		return ErrInvalidReviewMatch
	}
	if err := rememberCollectorMatch(ctx, q, rec.titleLookup(connection.ProviderID), titleID, ""); err != nil {
		return err
	}
	if episodeID != "" && rec.ExternalEpisodeID != "" {
		lookup := sqlc.GetExternalIDParams{Namespace: connection.ProviderID, EntityType: "episode", ExternalID: rec.ExternalEpisodeID}
		if err := rememberCollectorMatch(ctx, q, lookup, "", episodeID); err != nil {
			return err
		}
	}
	switch capability {
	case CapabilityHistory:
		_, err = insertWatchObservation(ctx, q, connection.ProviderID, run.ID, profile, batch.WatchEvents[0], now.UTC().Format(time.RFC3339), record.ID)
	case CapabilityWatchlist:
		order, err := compareCompleteWatchlist(profile, finishedAt, run)
		if err != nil {
			return err
		}
		if order > 0 {
			// The complete snapshot already reconciled this title's membership.
			return nil
		}
		// A reviewed observation can refresh a membership when its run is newer
		// than the observation or removal already recorded.
		stamp := finishedAt.UTC().Format(time.RFC3339)
		return q.InsertReviewedWatchlistItem(ctx, sqlc.InsertReviewedWatchlistItemParams{
			ID: uuid.NewString(), ProviderProfileID: profile.ID, TitleID: titleID,
			ExternalItemKey: nullString(rec.ExternalItemKey), FirstSeenAt: stamp, LastSeenAt: stamp, LastSyncRunID: nullString(run.ID),
		})
	case CapabilityProgress:
		_, err = insertPlaybackObservation(ctx, q, connection.ProviderID, profile, batch.PlaybackSnapshots[0], finishedAt)
	}
	return err
}

// Keep existing provider mappings consistent across connections and profiles.
// The caller holds the write transaction across the lookup and insertion.
func rememberCollectorMatch(ctx context.Context, q *sqlc.Queries, lookup sqlc.GetExternalIDParams, titleID, episodeID string) error {
	if lookup.ExternalID == "" {
		return nil
	}
	existing, err := q.GetExternalID(ctx, lookup)
	if err == nil {
		if existing.TitleID.String != titleID || existing.EpisodeID.String != episodeID {
			return ErrInvalidReviewMatch
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = q.UpsertExternalID(ctx, sqlc.UpsertExternalIDParams{
		ID: uuid.NewString(), Namespace: lookup.Namespace, ExternalID: lookup.ExternalID,
		EntityType: lookup.EntityType, TitleID: nullString(titleID), EpisodeID: nullString(episodeID), Confidence: 1,
	})
	return err
}
