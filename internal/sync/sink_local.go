package sync

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

// ErrSyncRunConflict indicates a sync_run_id was previously used for another commit.
var ErrSyncRunConflict = errors.New("sync_run_id already used by a different commit")

type commitReceipt struct {
	LeaseOwner string        `json:"lease_owner"`
	Summary    CommitSummary `json:"summary"`
}

// LocalDBSyncSink commits ValidatedBatch observations directly into dbWrite
// inside a single BEGIN IMMEDIATE transaction guarded by LeaseFence verification.
type LocalDBSyncSink struct {
	db  *db.DB
	now func() time.Time
}

// NewLocalDBSyncSink creates an in-process SyncSink backed by database.
func NewLocalDBSyncSink(database *db.DB, now func() time.Time) *LocalDBSyncSink {
	if now == nil {
		now = time.Now
	}
	return &LocalDBSyncSink{
		db:  database,
		now: now,
	}
}

// Commit replays the saved summary for an exact retry of a previously committed
// fence and batch. A new commit requires an active fence inside BEGIN IMMEDIATE
// and writes the sync result, receipt, and optional lease release atomically.
func (s *LocalDBSyncSink) Commit(ctx context.Context, fence LeaseFence, batch ValidatedBatch) (CommitSummary, error) {
	if s == nil || s.db == nil {
		return CommitSummary{}, errors.New("sync sink database is nil")
	}
	if err := fence.Validate(); err != nil {
		return CommitSummary{}, err
	}
	if err := batch.Validate(); err != nil {
		return CommitSummary{}, err
	}

	batch.SyncRunID = strings.TrimSpace(batch.SyncRunID)
	payload, err := json.Marshal(batch)
	if err != nil {
		return CommitSummary{}, fmt.Errorf("marshal sync batch: %w", err)
	}
	hash := sha256.Sum256(payload)
	fingerprint := sql.NullString{String: hex.EncodeToString(hash[:]), Valid: true}
	startedStr := batch.StartedAt.UTC().Format(time.RFC3339)
	finishedStr := batch.FinishedAt.UTC().Format(time.RFC3339)
	syncRunID := batch.SyncRunID
	summary := CommitSummary{
		SyncRunID:     syncRunID,
		ConnectionID:  fence.ConnectionID,
		LeaseToken:    fence.LeaseToken,
		LeaseReleased: batch.ReleaseLease,
	}

	err = s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		run, runErr := q.GetSyncRun(ctx, syncRunID)
		if runErr != nil && !errors.Is(runErr, sql.ErrNoRows) {
			return fmt.Errorf("check existing sync run: %w", runErr)
		}
		if runErr == nil && run.ConnectionID == fence.ConnectionID && run.LeaseToken == fence.LeaseToken &&
			run.CommitPayloadSha256 == fingerprint && run.CommitReceiptJson.Valid {
			var receipt commitReceipt
			if err := json.Unmarshal([]byte(run.CommitReceiptJson.String), &receipt); err == nil &&
				receipt.LeaseOwner == fence.LeaseOwner {
				summary = receipt.Summary
				return nil
			}
		}

		// Sample the clock after the write lock is held and enforce the active fence
		// before handling any request that did not match a committed receipt.
		nowStr := s.now().UTC().Truncate(time.Second).Format(time.RFC3339)
		if err := verifyLeaseTx(ctx, q, fence, nowStr); err != nil {
			return err
		}
		if runErr == nil {
			return ErrSyncRunConflict
		}

		conn, err := q.GetConnection(ctx, fence.ConnectionID)
		if err != nil {
			return fmt.Errorf("load connection %s: %w", fence.ConnectionID, err)
		}
		if conn.Enabled == 0 {
			return ErrConnectionDisabled
		}
		capabilities, err := Capabilities(conn)
		if err != nil {
			return fmt.Errorf("read enabled connection capabilities: %w", err)
		}
		if !slices.Contains(capabilities, batch.Capability) {
			return ErrCapabilityDisabled
		}
		if err := validateBatchCapability(batch); err != nil {
			return err
		}

		// 2. Upsert observed provider profiles and index them by external_profile_key.
		profileMap := make(map[string]sqlc.ProviderProfile)
		existingProfiles, err := q.ListProviderProfilesByConnection(ctx, conn.ID)
		if err != nil {
			return fmt.Errorf("list provider profiles: %w", err)
		}
		for _, pp := range existingProfiles {
			profileMap[pp.ExternalProfileKey] = pp
		}

		if err := prepareBatch(ctx, q, &batch, profileMap); err != nil {
			return err
		}
		summary.ProfilesUpserted = len(batch.ProviderProfiles)
		summary.WatchlistUpserted = len(batch.WatchlistItems)

		for _, obs := range batch.ProviderProfiles {
			key := strings.TrimSpace(obs.ExternalProfileKey)
			if key == "" {
				return errors.New("provider profile external_profile_key is required")
			}
			displayName := strings.TrimSpace(obs.DisplayName)
			if displayName == "" {
				displayName = key
			}
			isKids := int64(0)
			if obs.IsKids {
				isKids = 1
			}
			pp, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
				ID:                 uuid.NewString(),
				ConnectionID:       conn.ID,
				ExternalProfileKey: key,
				DisplayName:        displayName,
				ProfileID:          sql.NullString{},
				IsKids:             isKids,
				CreatedAt:          nowStr,
				UpdatedAt:          nowStr,
			})
			if err != nil {
				return fmt.Errorf("upsert provider profile %q: %w", key, err)
			}
			profileMap[pp.ExternalProfileKey] = pp
		}

		if legacyKey := strings.TrimSpace(batch.RetiredLegacyProfileKey); legacyKey != "" &&
			(batch.Status == StatusComplete || batch.Status == StatusPartial) &&
			batch.Assertion != nil && batch.Assertion.AuthenticatedMarkerSeen &&
			IsNameOnlyProfileKey(legacyKey) {
			targetKey := strings.TrimSpace(batch.SnapshotProfileKey)
			legacyProfile, hasLegacy := profileMap[legacyKey]
			upgraded, hasUpgraded := profileMap[targetKey]
			upgradedObserved := slices.ContainsFunc(batch.ProviderProfiles, func(obs ProviderProfileObservation) bool {
				return strings.TrimSpace(obs.ExternalProfileKey) == targetKey
			})
			legacyName := strings.TrimPrefix(legacyKey, "name:")
			durableNameUpgrade := strings.HasPrefix(targetKey, "id:") &&
				sameNormalizedProfileName(upgraded.DisplayName, legacyName) &&
				sameNormalizedProfileName(legacyProfile.DisplayName, legacyName)
			primePlaceholderUpgrade := isPrimeVideoGenericProfilePlaceholder(conn.ProviderID, legacyKey) &&
				!isPrimeVideoGenericProfilePlaceholder(conn.ProviderID, targetKey) &&
				targetKey != "" &&
				targetKey != legacyKey &&
				strings.TrimSpace(upgraded.DisplayName) != "" &&
				strings.TrimSpace(upgraded.DisplayName) != legacyName
			if hasLegacy && !legacyProfile.SupersededByProfileKey.Valid &&
				hasUpgraded && upgradedObserved &&
				(durableNameUpgrade || primePlaceholderUpgrade) {
				if err := q.MarkProviderProfileSuperseded(ctx, sqlc.MarkProviderProfileSupersededParams{
					SupersededByProfileKey: nullString(targetKey),
					UpdatedAt:              nowStr,
					ConnectionID:           conn.ID,
					ExternalProfileKey:     legacyKey,
				}); err != nil {
					return fmt.Errorf("retire legacy provider profile %q: %w", legacyKey, err)
				}
			}
		}

		seen := completeWatchlistMemberships(batch)
		removals, massDrop, err := planWatchlistRemovals(ctx, q, seen, profileMap)
		if err != nil {
			return err
		}
		var proposal []proposedRemoval
		switch {
		case (conn.PendingRemovalRunID.Valid || conn.HealthState == "circuit_open") && batch.Capability == CapabilityWatchlist && batch.Status == StatusComplete:
			batch.Status = StatusPartial
			batch.Warnings = append(append([]string(nil), batch.Warnings...), "circuit_breaker_pending")
			removals = nil
		case massDrop:
			batch.Status = StatusPartial
			batch.HealthState = "circuit_open"
			batch.HealthDetail = "More than half of a provider profile watchlist disappeared. Review the proposed removals."
			batch.Warnings = append(append([]string(nil), batch.Warnings...), MassDropWarning)
			proposal, removals = removals, nil
		}
		if batch.Status == StatusPartial {
			batch.CheckpointCursor = ""
		}
		summary.Status = string(batch.Status)
		summary.WatchlistPending = len(proposal)

		// 3. Record sync_run row.
		warnings := batch.Warnings
		if warnings == nil {
			warnings = []string{}
		}
		warningsJSON, err := json.Marshal(warnings)
		if err != nil {
			return fmt.Errorf("marshal warnings: %w", err)
		}

		committedRun, err := q.CreateSyncRun(ctx, sqlc.CreateSyncRunParams{
			ID:                  syncRunID,
			ConnectionID:        conn.ID,
			LeaseToken:          fence.LeaseToken,
			Capability:          string(batch.Capability),
			StartedAt:           startedStr,
			FinishedAt:          nullString(batch.FinishedAt.UTC().Format(time.RFC3339Nano)),
			Status:              string(batch.Status),
			CheckpointCursor:    nullString(batch.CheckpointCursor),
			CountsJson:          "{}",
			WarningsJson:        string(warningsJSON),
			SanitizedError:      nullString(batch.SanitizedError),
			CommitPayloadSha256: fingerprint,
		})
		if err != nil {
			return fmt.Errorf("create sync run: %w", err)
		}

		// 4. Stage import_records linked to sync_run_id.
		var progressReviews map[progressReviewKey]pendingProgressReview
		for _, rec := range batch.StagedRecords {
			payloadStr := "{}"
			if len(rec.SanitizedPayloadJSON) > 0 {
				payloadStr = string(rec.SanitizedPayloadJSON)
			}
			sum := sha256.Sum256([]byte(payloadStr))
			digest := hex.EncodeToString(sum[:])
			matchStatus := strings.TrimSpace(rec.MatchStatus)
			if matchStatus == "" {
				matchStatus = "pending"
			}

			var ppID, targetProfileID sql.NullString
			if pp, ok := profileMap[stagedProfileKey(batch, rec)]; ok {
				ppID = nullString(pp.ID)
				targetProfileID = localProfile(pp)
			}

			var progressKey progressReviewKey
			var observedAt time.Time
			if matchStatus == "needs_review" && batch.Capability == CapabilityProgress {
				if progressReviews == nil {
					progressReviews, err = pendingProgressReviews(ctx, q, conn.ID)
					if err != nil {
						return fmt.Errorf("load pending progress reviews: %w", err)
					}
				}
				progressKey, observedAt = progressReviewObservation(payloadStr, ppID, targetProfileID, batch.FinishedAt)
				if pending, ok := progressReviews[progressKey]; ok {
					if observedAt.After(pending.observedAt) {
						if err := q.RefreshPendingProgressReview(ctx, sqlc.RefreshPendingProgressReviewParams{
							ID: pending.id, SyncRunID: nullString(syncRunID), SourceKey: rec.SourceKey,
							SanitizedPayloadJson: payloadStr, PayloadSha256: digest,
						}); err != nil {
							return fmt.Errorf("refresh pending progress review: %w", err)
						}
						progressReviews[progressKey] = pendingProgressReview{id: pending.id, observedAt: observedAt}
					}
					continue
				}
			}
			if matchStatus == "needs_review" && progressKey.content == "" {
				pending, err := q.HasPendingSyncObservation(ctx, sqlc.HasPendingSyncObservationParams{
					ConnectionID: conn.ID, Capability: string(batch.Capability),
					ProviderProfileID: ppID, TargetProfileID: targetProfileID, Payload: payloadStr,
				})
				if err != nil {
					return fmt.Errorf("check pending collector observation: %w", err)
				}
				if pending != 0 {
					continue
				}
			}
			var resolvedAt sql.NullString
			if matchStatus == "matched" || matchStatus == "skipped" {
				resolvedAt = sql.NullString{String: nowStr, Valid: true}
			}

			row, err := q.CreateSyncImportRecord(ctx, sqlc.CreateSyncImportRecordParams{
				ID:                   uuid.NewString(),
				SyncRunID:            sql.NullString{String: syncRunID, Valid: true},
				TargetProfileID:      targetProfileID,
				ProviderProfileID:    ppID,
				SourceKey:            rec.SourceKey,
				SanitizedPayloadJson: payloadStr,
				PayloadSha256:        digest,
				MatchStatus:          matchStatus,
				MatchedTitleID:       nullString(rec.MatchedTitleID),
				MatchedEpisodeID:     nullString(rec.MatchedEpisodeID),
				CreatedAt:            nowStr,
				ResolvedAt:           resolvedAt,
			})
			if err != nil {
				return fmt.Errorf("stage sync import record %q: %w", rec.SourceKey, err)
			}
			if progressKey.content != "" {
				progressReviews[progressKey] = pendingProgressReview{id: row.ID, observedAt: observedAt}
			}
			summary.RecordsStaged++
		}

		for _, event := range batch.WatchEvents {
			pp := profileMap[strings.TrimSpace(event.ExternalProfileKey)]
			inserted, err := insertWatchObservation(ctx, q, conn.ProviderID, syncRunID, pp, event, nowStr, "")
			if err != nil {
				return err
			}
			summary.WatchEventsInserted += int(inserted)
		}

		for _, snap := range batch.PlaybackSnapshots {
			pp := profileMap[strings.TrimSpace(snap.ExternalProfileKey)]
			inserted, err := insertPlaybackObservation(ctx, q, conn.ProviderID, pp, snap, batch.FinishedAt)
			if err != nil {
				return err
			}
			if inserted {
				summary.SnapshotsInserted++
			}
		}

		// 6. Upsert provider_watchlist_items.
		for _, item := range batch.WatchlistItems {
			pp, ok := profileMap[strings.TrimSpace(item.ExternalProfileKey)]
			if !ok {
				return fmt.Errorf("watchlist item references unknown provider profile %q", item.ExternalProfileKey)
			}
			_, err := q.UpsertProviderWatchlistItem(ctx, sqlc.UpsertProviderWatchlistItemParams{
				ID:                uuid.NewString(),
				ProviderProfileID: pp.ID,
				TitleID:           item.TitleID,
				ExternalItemKey:   nullString(item.ExternalItemKey),
				FirstSeenAt:       finishedStr,
				LastSeenAt:        finishedStr,
				RemovedAt:         sql.NullString{},
				LastSyncRunID:     sql.NullString{String: syncRunID, Valid: true},
			})
			if err != nil {
				return fmt.Errorf("upsert provider watchlist item for title %q: %w", item.TitleID, err)
			}
		}

		summary.WatchlistRemoved, err = applyWatchlistRemovals(ctx, q, conn.ID, syncRunID, nowStr, removals)
		if err != nil {
			return err
		}
		if batch.Status == StatusComplete {
			if err := recordCompleteWatchlists(ctx, q, seen, profileMap, batch.FinishedAt, committedRun); err != nil {
				return fmt.Errorf("record authoritative watchlist: %w", err)
			}
		}
		if len(proposal) > 0 {
			encoded, err := json.Marshal(proposal)
			if err != nil {
				return err
			}
			if err := q.SetRunProposedRemovals(ctx, sqlc.SetRunProposedRemovalsParams{ID: syncRunID, ProposedRemovalsJson: string(encoded)}); err != nil {
				return err
			}
			if err := q.SetConnectionPendingRemoval(ctx, sqlc.SetConnectionPendingRemovalParams{ID: conn.ID, PendingRemovalRunID: nullString(syncRunID)}); err != nil {
				return err
			}
		}

		countsJSON, err := json.Marshal(map[string]int{
			"profiles_upserted": summary.ProfilesUpserted, "records_staged": summary.RecordsStaged,
			"snapshots_inserted": summary.SnapshotsInserted, "watch_events_inserted": summary.WatchEventsInserted,
			"watchlist_upserted": summary.WatchlistUpserted, "watchlist_removed": summary.WatchlistRemoved,
			"watchlist_pending": summary.WatchlistPending,
		})
		if err != nil {
			return err
		}
		receiptJSON, err := json.Marshal(commitReceipt{LeaseOwner: fence.LeaseOwner, Summary: summary})
		if err != nil {
			return err
		}
		if err := q.FinalizeSyncCommit(ctx, sqlc.FinalizeSyncCommitParams{
			ID: syncRunID, CountsJson: string(countsJSON), CommitReceiptJson: nullString(string(receiptJSON)),
		}); err != nil {
			return err
		}

		// 7. Update connection health state and last_success_at.
		healthState := strings.TrimSpace(batch.HealthState)
		if healthState == "" {
			switch batch.Status {
			case StatusComplete, StatusPartial:
				healthState = "healthy"
			case StatusAuthRequired:
				healthState = "auth_required"
			case StatusFailed:
				healthState = "error"
			default:
				healthState = conn.HealthState
			}
		}
		if (conn.HealthState == "circuit_open" || conn.PendingRemovalRunID.Valid) &&
			batch.Status != StatusAuthRequired {
			healthState, batch.HealthDetail = "circuit_open", conn.HealthDetail
		}
		var lastSuccess sql.NullString
		if batch.Status == StatusComplete || (batch.Status == StatusPartial && healthState == "healthy") {
			lastSuccess = sql.NullString{String: finishedStr, Valid: true}
		}
		if _, err := q.UpdateConnectionHealth(ctx, sqlc.UpdateConnectionHealthParams{
			HealthState:   healthState,
			HealthDetail:  batch.HealthDetail,
			LastSuccessAt: lastSuccess,
			UpdatedAt:     nowStr,
			ID:            conn.ID,
		}); err != nil {
			return fmt.Errorf("update connection health: %w", err)
		}

		// 8. Optionally release lease atomically inside the same commit transaction.
		if batch.ReleaseLease {
			affected, err := q.ReleaseConnectionLease(ctx, sqlc.ReleaseConnectionLeaseParams{
				Now:        nowStr,
				ID:         fence.ConnectionID,
				LeaseOwner: sql.NullString{String: fence.LeaseOwner, Valid: true},
				LeaseToken: fence.LeaseToken,
			})
			if err != nil {
				return fmt.Errorf("release lease on commit: %w", err)
			}
			if affected == 0 {
				return ErrLeaseFenced
			}
		}

		return nil
	})
	if err != nil {
		return CommitSummary{}, err
	}
	return summary, nil
}

func insertWatchObservation(ctx context.Context, q *sqlc.Queries, providerID, runID string, pp sqlc.ProviderProfile, event WatchEventObservation, now, recordID string) (int64, error) {
	externalKey := nullString(event.ExternalEventKey)
	exists, err := q.ProviderWatchEventExists(ctx, sqlc.ProviderWatchEventExistsParams{
		ProviderProfileID: nullString(pp.ID), ProviderID: nullString(providerID), ExternalEventKey: externalKey,
	})
	if err != nil {
		return 0, fmt.Errorf("deduplicate provider watch event: %w", err)
	}
	if exists != 0 {
		return 0, nil
	}
	state := event.CompletionState
	if state == "" {
		state = "completed"
	}
	watchedAt := nullString(event.WatchedAt)
	if watchedAt.Valid {
		instant, _ := time.Parse(time.RFC3339, watchedAt.String)
		watchedAt.String = instant.UTC().Format(time.RFC3339Nano)
	}
	inserted, err := q.InsertProviderWatchEvent(ctx, sqlc.InsertProviderWatchEventParams{
		ID: uuid.NewString(), ProfileID: localProfile(pp), ProviderProfileID: nullString(pp.ID),
		TitleID: event.TitleID, EpisodeID: nullString(event.EpisodeID), ProviderID: nullString(providerID),
		SyncRunID: nullString(runID), ExternalEventKey: externalKey,
		WatchedDate: event.WatchedDate, WatchedAt: watchedAt, ProgressSeconds: nullInt64Ptr(event.ProgressSeconds),
		CompletionState: state, CreatedAt: now, ImportRecordID: nullString(recordID),
	})
	if err != nil {
		return 0, fmt.Errorf("insert provider watch event: %w", err)
	}
	return inserted, nil
}

func insertPlaybackObservation(ctx context.Context, q *sqlc.Queries, providerID string, pp sqlc.ProviderProfile, snap PlaybackSnapshotObservation, finishedAt time.Time) (bool, error) {
	obsTime := snap.ObservedAt
	if obsTime.IsZero() {
		obsTime = finishedAt
	}
	observedAt := obsTime.UTC().Format(time.RFC3339Nano)
	episode := nullString(snap.EpisodeID)
	progress, duration := nullInt64Ptr(snap.ProgressSeconds), nullInt64Ptr(snap.DurationSeconds)
	exists, err := q.PlaybackSnapshotExists(ctx, sqlc.PlaybackSnapshotExistsParams{
		ProviderProfileID: nullString(pp.ID), TitleID: snap.TitleID, EpisodeID: episode,
		ObservedAt: observedAt, ProgressSeconds: progress, DurationSeconds: duration,
	})
	if err != nil {
		return false, fmt.Errorf("deduplicate playback snapshot: %w", err)
	}
	if exists != 0 {
		return false, nil
	}
	_, err = q.CreatePlaybackSnapshot(ctx, sqlc.CreatePlaybackSnapshotParams{
		ID:                uuid.NewString(),
		ProfileID:         localProfile(pp),
		ProviderProfileID: sql.NullString{String: pp.ID, Valid: true},
		TitleID:           snap.TitleID,
		EpisodeID:         episode,
		ProviderID:        providerID,
		ProgressSeconds:   progress,
		DurationSeconds:   duration,
		ObservedAt:        observedAt,
	})
	if err != nil {
		return false, fmt.Errorf("create playback snapshot for title %q: %w", snap.TitleID, err)
	}
	return true, nil
}

func nullString(s string) sql.NullString {
	s = strings.TrimSpace(s)
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func nullInt64Ptr(v *int64) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *v, Valid: true}
}
