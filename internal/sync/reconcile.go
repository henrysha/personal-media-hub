package sync

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

const (
	MassDropWarning = "mass_drop_circuit_breaker"
	EmptyDOMWarning = "empty_dom_circuit_breaker"
)

var ErrRemovalProposalChanged = errors.New("the pending removal proposal has changed")

var (
	ErrCapabilityDisabled = errors.New("sync capability is disabled for this connection")
	ErrMixedCapabilities  = errors.New("sync observations do not match the batch capability")
)

func validateBatchCapability(batch ValidatedBatch) error {
	if (len(batch.WatchEvents) > 0 && batch.Capability != CapabilityHistory) ||
		(len(batch.WatchlistItems) > 0 && batch.Capability != CapabilityWatchlist) ||
		(len(batch.PlaybackSnapshots) > 0 && batch.Capability != CapabilityProgress) {
		return ErrMixedCapabilities
	}
	for _, staged := range batch.StagedRecords {
		var fields map[string]json.RawMessage
		if json.Unmarshal(staged.SanitizedPayloadJSON, &fields) != nil {
			continue
		}
		has := func(keys ...string) bool {
			for _, key := range keys {
				if value := fields[key]; len(value) > 0 && string(value) != "null" && string(value) != "\"\"" {
					return true
				}
			}
			return false
		}
		if !allowsCollectorFields(batch.Capability,
			has("external_event_key", "watched_date", "watched_at", "completion_state"),
			has("progress_seconds", "duration_seconds", "remaining_seconds", "progress_percent"),
			has("observed_at"), has("external_item_key"), has("episode_id", "external_episode_id", "season_number", "episode_number")) {
			return ErrMixedCapabilities
		}
	}
	return nil
}

type proposedRemoval struct {
	ID            string  `json:"id"`
	PreviousRunID *string `json:"previous_run_id,omitempty"`
}

var collectorFailureReasons = map[string]string{
	"provider_profile_unverified":  "active provider profile could not be verified.",
	"ambiguous_profile":            "multiple matching provider profiles found.",
	"profile_identity_mismatch":    "active provider profile does not match the expected profile.",
	"target_profile_not_found":     "configured target profile was not found on the provider.",
	"target_profile_locked":        "configured target profile is PIN-locked and cannot be selected automatically.",
	"provider_selectors_changed":   "provider page layout or selectors changed.",
	"unexpected_empty_state":       "no records found and no empty-state marker was seen.",
	EmptyDOMWarning:                "empty watchlist without a verified empty-state sentinel.",
	"authenticated_marker_missing": "authenticated page marker was not found.",
	"provider_page_blocked":        "provider page was blocked by an error or verification prompt.",
	"collector_deadline_exceeded":  "collector timed out before finishing.",
	"browser_operation_failed":     "browser operation failed during collection.",
	"unsupported_history_date":     "unrecognized viewing history date format.",
	"conflicting_empty_state":      "page reported both records and an empty-state marker.",
	"unexpected_provider_origin":   "provider navigated to an unexpected origin.",
	"tab_cleanup_failed":           "collector tab could not be closed cleanly.",
}

func failedHealthDetail(capability Capability, warnings []string) string {
	prefix := "The provider collector failed"
	if capability != "" {
		prefix = fmt.Sprintf("%s collector failed", capability)
	}
	if len(warnings) == 0 {
		return prefix + "."
	}
	code := strings.TrimSpace(warnings[0])
	if reason, ok := collectorFailureReasons[code]; ok {
		return fmt.Sprintf("%s (%s): %s", prefix, code, reason)
	}
	return fmt.Sprintf("%s (%s).", prefix, strings.Join(warnings, ", "))
}

func failBatch(batch *ValidatedBatch, state, code, detail string) {
	batch.Status = StatusFailed
	batch.HealthState = state
	batch.HealthDetail = detail
	batch.SanitizedError = detail
	batch.Warnings = append(append([]string(nil), batch.Warnings...), code)
}

func prepareBatch(ctx context.Context, q *sqlc.Queries, batch *ValidatedBatch, known map[string]sqlc.ProviderProfile) error {
	switch batch.Status {
	case StatusAuthRequired:
		batch.HealthState = "auth_required"
		if batch.HealthDetail == "" {
			batch.HealthDetail = "Sign in to the provider in the configured browser profile."
		}
	case StatusFailed:
		if batch.HealthState != "circuit_open" {
			batch.HealthState = "degraded"
		}
		if batch.HealthDetail == "" {
			batch.HealthDetail = failedHealthDetail(batch.Capability, batch.Warnings)
		}
		if batch.SanitizedError == "" {
			batch.SanitizedError = batch.HealthDetail
		}
	case StatusComplete, StatusPartial:
		recordCount := len(batch.StagedRecords) + len(batch.WatchEvents) + len(batch.PlaybackSnapshots) + len(batch.WatchlistItems)
		assertion := batch.Assertion
		if batch.Status == StatusComplete && recordCount == 0 &&
			(assertion == nil || !assertion.AuthenticatedMarkerSeen || !assertion.EmptyStateSentinelSeen) {
			failBatch(batch, "circuit_open", EmptyDOMWarning, "Empty snapshot without both the authenticated marker and the empty-state sentinel.")
			break
		}
		if assertion == nil || !assertion.AuthenticatedMarkerSeen {
			failBatch(batch, "degraded", "invalid_page_assertion", "Snapshot lacks an authenticated page marker.")
			break
		}
		probe := CollectionResult{Status: batch.Status, ObservedAt: batch.FinishedAt, Assertion: *assertion, Records: []json.RawMessage{}}
		if err := probe.Validate(); err != nil {
			failBatch(batch, "degraded", "invalid_page_assertion", "Snapshot has an invalid observed page URL.")
			break
		}
		valid, err := validObservations(ctx, q, *batch, known)
		if err != nil {
			return err
		}
		if !valid {
			failBatch(batch, "degraded", "invalid_observations", "Snapshot records have invalid fields, profile references, or catalog references.")
		} else if batch.Capability == CapabilityWatchlist && batch.Status == StatusComplete && hasNameOnlyWatchlist(*batch) {
			batch.Status = StatusPartial
			if !slices.Contains(batch.Warnings, "unverified_profile_identity") {
				batch.Warnings = append(append([]string(nil), batch.Warnings...), "unverified_profile_identity")
			}
		} else if batch.Capability == CapabilityWatchlist && batch.Status == StatusComplete &&
			!completeWatchlist(*batch, recordCount) {
			batch.Status = StatusPartial
			batch.Warnings = append(append([]string(nil), batch.Warnings...), "incomplete_watchlist_snapshot")
		}
	}

	if batch.Status != StatusComplete && batch.Status != StatusPartial {
		batch.CheckpointCursor = ""
		batch.ProviderProfiles = nil
		batch.StagedRecords = nil
		batch.PlaybackSnapshots = nil
		batch.WatchlistItems = nil
		batch.WatchEvents = nil
	}
	return nil
}

func hasNameOnlyWatchlist(batch ValidatedBatch) bool {
	return IsNameOnlyProfileKey(batch.SnapshotProfileKey) ||
		slices.ContainsFunc(batch.ProviderProfiles, func(profile ProviderProfileObservation) bool {
			return IsNameOnlyProfileKey(profile.ExternalProfileKey)
		}) || slices.ContainsFunc(batch.WatchlistItems, func(item WatchlistObservation) bool {
		return IsNameOnlyProfileKey(item.ExternalProfileKey)
	})
}

func completeWatchlist(batch ValidatedBatch, recordCount int) bool {
	if batch.CheckpointCursor != "" || (recordCount > 0 && len(batch.WatchlistItems) == 0) {
		return false
	}
	seen := make(map[[2]string]bool, len(batch.WatchlistItems))
	for _, item := range batch.WatchlistItems {
		seen[[2]string{strings.TrimSpace(item.ExternalProfileKey), item.TitleID}] = true
	}
	for _, record := range batch.StagedRecords {
		key := stagedProfileKey(batch, record)
		if strings.TrimSpace(record.MatchStatus) != "matched" || !seen[[2]string{key, record.MatchedTitleID}] {
			return false
		}
	}
	return true
}

func stagedProfileKey(batch ValidatedBatch, record StagedObservation) string {
	if key := strings.TrimSpace(record.ExternalProfileKey); key != "" {
		return key
	}
	return strings.TrimSpace(batch.SnapshotProfileKey)
}

func validObservations(ctx context.Context, q *sqlc.Queries, batch ValidatedBatch, known map[string]sqlc.ProviderProfile) (bool, error) {
	keys := make(map[string]bool, len(known)+len(batch.ProviderProfiles))
	for key := range known {
		keys[key] = true
	}
	for _, profile := range batch.ProviderProfiles {
		key := strings.TrimSpace(profile.ExternalProfileKey)
		if key == "" {
			return false, nil
		}
		keys[key] = true
	}
	scope := strings.TrimSpace(batch.SnapshotProfileKey)
	if scope != "" && !keys[scope] {
		return false, nil
	}
	inScope := func(key string) bool {
		key = strings.TrimSpace(key)
		return keys[key] && (scope == "" || key == scope)
	}
	// A provider record whose title is unresolved may still be staged, but it
	// cannot provide evidence about missing watchlist memberships.
	for _, record := range batch.StagedRecords {
		key := stagedProfileKey(batch, record)
		status := strings.TrimSpace(record.MatchStatus)
		if strings.TrimSpace(record.SourceKey) == "" ||
			(len(record.SanitizedPayloadJSON) != 0 && !json.Valid(record.SanitizedPayloadJSON)) ||
			(key != "" && !inScope(key)) || (key == "" && status == "needs_review") {
			return false, nil
		}
		switch status {
		case "", "pending", "matched", "needs_review", "skipped", "failed":
		default:
			return false, nil
		}
		if record.MatchedTitleID != "" || record.MatchedEpisodeID != "" {
			valid, err := validCatalogReference(ctx, q, record.MatchedTitleID, record.MatchedEpisodeID)
			if err != nil || !valid {
				return valid, err
			}
		}
	}
	for _, item := range batch.WatchlistItems {
		if !inScope(item.ExternalProfileKey) {
			return false, nil
		}
		valid, err := validCatalogReference(ctx, q, item.TitleID, "")
		if err != nil || !valid {
			return valid, err
		}
	}
	for _, snap := range batch.PlaybackSnapshots {
		if !inScope(snap.ExternalProfileKey) || negative(snap.ProgressSeconds) || negative(snap.DurationSeconds) {
			return false, nil
		}
		valid, err := validCatalogReference(ctx, q, snap.TitleID, snap.EpisodeID)
		if err != nil || !valid {
			return valid, err
		}
	}
	for _, event := range batch.WatchEvents {
		if !inScope(event.ExternalProfileKey) || strings.TrimSpace(event.ExternalEventKey) == "" || negative(event.ProgressSeconds) {
			return false, nil
		}
		if _, err := time.Parse(time.DateOnly, event.WatchedDate); err != nil {
			return false, nil
		}
		if event.WatchedAt != "" {
			if _, err := time.Parse(time.RFC3339, event.WatchedAt); err != nil {
				return false, nil
			}
		}
		switch event.CompletionState {
		case "", "started", "in_progress", "completed":
		default:
			return false, nil
		}
		valid, err := validCatalogReference(ctx, q, event.TitleID, event.EpisodeID)
		if err != nil || !valid {
			return valid, err
		}
	}
	return true, nil
}

func negative(value *int64) bool {
	return value != nil && *value < 0
}

func validCatalogReference(ctx context.Context, q *sqlc.Queries, titleID, episodeID string) (bool, error) {
	_, err := q.GetMediaTitle(ctx, titleID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if episodeID == "" {
		return true, nil
	}
	episode, err := q.GetEpisode(ctx, episodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && episode.TitleID == titleID, err
}

func localProfile(profile sqlc.ProviderProfile) sql.NullString {
	if profile.IsShared != 0 || IsNameOnlyProfileKey(profile.ExternalProfileKey) {
		return sql.NullString{}
	}
	return profile.ProfileID
}

// IsNameOnlyProfileKey reports whether a browser observed only a display name.
func IsNameOnlyProfileKey(key string) bool {
	return strings.HasPrefix(strings.TrimSpace(key), "name:")
}

func completeWatchlistMemberships(batch ValidatedBatch) map[string]map[string]bool {
	if batch.Capability != CapabilityWatchlist || batch.Status != StatusComplete {
		return nil
	}
	seen := make(map[string]map[string]bool)
	if scope := strings.TrimSpace(batch.SnapshotProfileKey); scope != "" {
		seen[scope] = make(map[string]bool)
	}
	for _, item := range batch.WatchlistItems {
		key := strings.TrimSpace(item.ExternalProfileKey)
		if seen[key] == nil {
			seen[key] = make(map[string]bool)
		}
		seen[key][item.TitleID] = true
	}
	return seen
}

func planWatchlistRemovals(ctx context.Context, q *sqlc.Queries, seen map[string]map[string]bool, profiles map[string]sqlc.ProviderProfile) ([]proposedRemoval, bool, error) {
	var missing []proposedRemoval
	massDrop := false
	for key, titles := range seen {
		active, err := q.ListActiveProviderWatchlistItems(ctx, profiles[key].ID)
		if err != nil {
			return nil, false, err
		}
		before := len(missing)
		for _, item := range active {
			if titles[item.TitleID] {
				continue
			}
			removal := proposedRemoval{ID: item.ID}
			if item.LastSyncRunID.Valid {
				removal.PreviousRunID = &item.LastSyncRunID.String
			}
			missing = append(missing, removal)
		}
		if len(active) >= 5 && len(missing)-before > len(active)/2 {
			massDrop = true
		}
	}
	return missing, massDrop, nil
}

// compareCompleteWatchlist compares the stored complete snapshot to a run
// on the same connection. The commit sequence breaks ties within a lease.
func compareCompleteWatchlist(profile sqlc.ProviderProfile, finished time.Time, run sqlc.SyncRun) (int, error) {
	if !profile.LastCompleteWatchlistAt.Valid {
		return -1, nil
	}
	previous, err := time.Parse(time.RFC3339, profile.LastCompleteWatchlistAt.String)
	if err != nil {
		return 0, fmt.Errorf("parse complete watchlist timestamp: %w", err)
	}
	if order := previous.Compare(finished); order != 0 {
		return order, nil
	}
	if order := cmp.Compare(profile.LastCompleteWatchlistLeaseToken.Int64, run.LeaseToken); order != 0 {
		return order, nil
	}
	return cmp.Compare(profile.LastCompleteWatchlistCommitSeq.Int64, run.CommitSeq.Int64), nil
}

func recordCompleteWatchlists(ctx context.Context, q *sqlc.Queries, seen map[string]map[string]bool, profiles map[string]sqlc.ProviderProfile, finished time.Time, run sqlc.SyncRun) error {
	for key := range seen {
		profile := profiles[key]
		order, err := compareCompleteWatchlist(profile, finished, run)
		if err != nil {
			return err
		}
		if order >= 0 {
			continue
		}
		if err := q.SetProviderWatchlistComplete(ctx, sqlc.SetProviderWatchlistCompleteParams{
			ID:                              profile.ID,
			LastCompleteWatchlistAt:         nullString(finished.UTC().Format(time.RFC3339Nano)),
			LastCompleteWatchlistLeaseToken: sql.NullInt64{Int64: run.LeaseToken, Valid: true},
			LastCompleteWatchlistCommitSeq:  run.CommitSeq,
		}); err != nil {
			return err
		}
	}
	return nil
}

func applyWatchlistRemovals(ctx context.Context, q *sqlc.Queries, connectionID, runID, now string, removals []proposedRemoval) (int, error) {
	var count int
	for _, removal := range removals {
		var previous sql.NullString
		if removal.PreviousRunID != nil {
			previous = nullString(*removal.PreviousRunID)
		}
		changed, err := q.ApplyProviderWatchlistRemoval(ctx, sqlc.ApplyProviderWatchlistRemovalParams{
			ID: removal.ID, ConnectionID: connectionID, RunID: nullString(runID),
			RemovedAt: nullString(now), PreviousRunID: previous,
		})
		if err != nil {
			return 0, err
		}
		count += int(changed)
	}
	return count, nil
}

// ResolveCircuitBreaker must run under the same write transaction as the
// connection update. Confirmation applies only the reviewed proposal.
func ResolveCircuitBreaker(ctx context.Context, q *sqlc.Queries, conn sqlc.Connection, action, runID, now string) error {
	if action == "confirm" {
		if runID == "" || runID != conn.PendingRemovalRunID.String {
			return ErrRemovalProposalChanged
		}
		run, err := q.GetSyncRun(ctx, runID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && run.ConnectionID != conn.ID) {
			return ErrRemovalProposalChanged
		}
		if err != nil {
			return err
		}
		var removals []proposedRemoval
		if err := json.Unmarshal([]byte(run.ProposedRemovalsJson), &removals); err != nil {
			return fmt.Errorf("decode proposed removals: %w", err)
		}
		if _, err := applyWatchlistRemovals(ctx, q, conn.ID, runID, now, removals); err != nil {
			return err
		}
	}
	if err := q.SetConnectionPendingRemoval(ctx, sqlc.SetConnectionPendingRemovalParams{ID: conn.ID}); err != nil {
		return err
	}
	_, err := q.UpdateConnectionHealth(ctx, sqlc.UpdateConnectionHealthParams{
		ID: conn.ID, HealthState: "unknown", UpdatedAt: now,
	})
	return err
}
