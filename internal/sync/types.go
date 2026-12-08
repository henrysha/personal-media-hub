package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Capability identifies a provider collection capability per Design Doc §7.2.
type Capability string

const (
	CapabilityHistory   Capability = "history"
	CapabilityWatchlist Capability = "watchlist"
	CapabilityProgress  Capability = "progress"
	CapabilityBilling   Capability = "billing"
)

// Valid reports whether c is a supported Capability.
func (c Capability) Valid() bool {
	switch c {
	case CapabilityHistory, CapabilityWatchlist, CapabilityProgress, CapabilityBilling:
		return true
	default:
		return false
	}
}

// CollectionStatus reports the outcome of a collector execution per Design Doc §7.2.
type CollectionStatus string

const (
	StatusComplete     CollectionStatus = "complete"
	StatusPartial      CollectionStatus = "partial"
	StatusAuthRequired CollectionStatus = "auth_required"
	StatusUnsupported  CollectionStatus = "unsupported"
	StatusFailed       CollectionStatus = "failed"
)

// Valid reports whether s is a supported CollectionStatus.
func (s CollectionStatus) Valid() bool {
	switch s {
	case StatusComplete, StatusPartial, StatusAuthRequired, StatusUnsupported, StatusFailed:
		return true
	default:
		return false
	}
}

// CollectInput is the structured JSON payload passed to static collector scripts.
type CollectInput struct {
	Capability         Capability `json:"capability"`
	ProviderProfileKey string     `json:"provider_profile_key"`
	ProfileName        string     `json:"profileName,omitempty"`
	TargetProfileName  string     `json:"target_profile_name,omitempty"`
	Cursor             string     `json:"cursor,omitempty"`
	Since              string     `json:"since,omitempty"`
	MaxItems           int        `json:"max_items"`
	TimeoutMs          int64      `json:"timeoutMs"`
}

// PageAssertion supplies mandatory DOM verification signals for the empty-snapshot circuit breaker.
type PageAssertion struct {
	AuthenticatedMarkerSeen bool   `json:"authenticated_marker_seen"`
	EmptyStateSentinelSeen  bool   `json:"empty_state_sentinel_seen"`
	ObservedURL             string `json:"observed_url"`
}

// CollectionResult is the schema-validated output emitted by a collector script.
type CollectionResult struct {
	ProviderProfile *ProviderProfileObservation `json:"provider_profile,omitempty"`
	Status          CollectionStatus            `json:"status"`
	Records         []json.RawMessage           `json:"records"`
	NextCursor      string                      `json:"next_cursor,omitempty"`
	ObservedAt      time.Time                   `json:"observed_at"`
	Assertion       PageAssertion               `json:"assertion"`
	Warnings        []string                    `json:"warnings,omitempty"`
}

// Validate enforces the fail-closed schema invariants from Phase 0 Spike Report §2.3
// and Design Doc §7.2 before a CollectionResult can be handed off to SyncSink.
func (r CollectionResult) Validate() error {
	if !r.Status.Valid() {
		return fmt.Errorf("invalid collection status %q", r.Status)
	}
	if r.ObservedAt.IsZero() {
		return errors.New("observed_at is required")
	}
	rawURL := strings.TrimSpace(r.Assertion.ObservedURL)
	if rawURL == "" {
		return errors.New("assertion.observed_url is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("assertion.observed_url must be a valid http(s) URL, got %q", rawURL)
	}
	if r.Records == nil {
		return errors.New("records must be a JSON array (non-nil)")
	}
	for i, rec := range r.Records {
		if len(rec) == 0 || !json.Valid(rec) {
			return fmt.Errorf("records[%d] is not valid JSON", i)
		}
	}
	return nil
}

// BrowserRuntime invokes allowlisted static collector scripts inside a hardened subprocess boundary.
type BrowserRuntime interface {
	// Run executes scriptID (which must exist in the static reviewed collector registry).
	Run(ctx context.Context, scriptID string, input CollectInput) (CollectionResult, error)
}

// ProviderCollector collects observations for a single streaming provider.
type ProviderCollector interface {
	ProviderID() string
	Capabilities() []Capability
	Collect(ctx context.Context, input CollectInput) (CollectionResult, error)
}

// LeaseFence carries the monotonic fencing token acquired on a connection.
type LeaseFence struct {
	ConnectionID string `json:"connection_id"`
	LeaseOwner   string `json:"lease_owner"`
	LeaseToken   int64  `json:"lease_token"`
}

// Validate checks that all fencing fields are populated.
func (f LeaseFence) Validate() error {
	if strings.TrimSpace(f.ConnectionID) == "" {
		return errors.New("lease fence connection_id is required")
	}
	if strings.TrimSpace(f.LeaseOwner) == "" {
		return errors.New("lease fence lease_owner is required")
	}
	if f.LeaseToken < 1 {
		return errors.New("lease fence lease_token must be >= 1")
	}
	return nil
}

// ProviderProfileObservation describes a provider profile observed during a sync run.
type ProviderProfileObservation struct {
	ExternalProfileKey string `json:"external_profile_key"`
	DisplayName        string `json:"display_name"`
	IsKids             bool   `json:"is_kids"`
}

// StagedObservation is a schema-validated observation staged into import_records under a sync_run.
type StagedObservation struct {
	SourceKey            string          `json:"source_key"`
	ExternalProfileKey   string          `json:"external_profile_key,omitempty"`
	SanitizedPayloadJSON json.RawMessage `json:"sanitized_payload_json"`
	MatchStatus          string          `json:"match_status,omitempty"`
	MatchedTitleID       string          `json:"matched_title_id,omitempty"`
	MatchedEpisodeID     string          `json:"matched_episode_id,omitempty"`
}

// PlaybackSnapshotObservation represents a validated playback progress observation.
type PlaybackSnapshotObservation struct {
	ExternalProfileKey string    `json:"external_profile_key"`
	TitleID            string    `json:"title_id"`
	EpisodeID          string    `json:"episode_id,omitempty"`
	ProgressSeconds    *int64    `json:"progress_seconds,omitempty"`
	DurationSeconds    *int64    `json:"duration_seconds,omitempty"`
	ObservedAt         time.Time `json:"observed_at"`
}

// WatchlistObservation represents a validated remote watchlist item observation.
type WatchlistObservation struct {
	ExternalProfileKey string `json:"external_profile_key"`
	TitleID            string `json:"title_id"`
	ExternalItemKey    string `json:"external_item_key,omitempty"`
}

// WatchEventObservation represents a matched viewing with a stable provider event key.
type WatchEventObservation struct {
	ExternalProfileKey string `json:"external_profile_key"`
	ExternalEventKey   string `json:"external_event_key"`
	TitleID            string `json:"title_id"`
	EpisodeID          string `json:"episode_id,omitempty"`
	WatchedDate        string `json:"watched_date"`
	WatchedAt          string `json:"watched_at,omitempty"`
	ProgressSeconds    *int64 `json:"progress_seconds,omitempty"`
	CompletionState    string `json:"completion_state,omitempty"`
}

// ValidatedBatch is the fenced payload committed atomically by SyncSink.Commit.
// Callers must supply a unique SyncRunID and reuse it with the original fence on retries.
type ValidatedBatch struct {
	SyncRunID          string                        `json:"sync_run_id"`
	Capability         Capability                    `json:"capability"`
	StartedAt          time.Time                     `json:"started_at"`
	FinishedAt         time.Time                     `json:"finished_at"`
	Status             CollectionStatus              `json:"status"`
	CheckpointCursor   string                        `json:"checkpoint_cursor,omitempty"`
	HealthState        string                        `json:"health_state,omitempty"`
	HealthDetail       string                        `json:"health_detail,omitempty"`
	Warnings           []string                      `json:"warnings,omitempty"`
	SanitizedError     string                        `json:"sanitized_error,omitempty"`
	ReleaseLease       bool                          `json:"release_lease"`
	Assertion               *PageAssertion                `json:"assertion,omitempty"`
	SnapshotProfileKey      string                        `json:"snapshot_profile_key,omitempty"`
	RetiredLegacyProfileKey string                        `json:"-"`
	WatchEvents             []WatchEventObservation       `json:"watch_events,omitempty"`
	ProviderProfiles   []ProviderProfileObservation  `json:"provider_profiles,omitempty"`
	StagedRecords      []StagedObservation           `json:"staged_records,omitempty"`
	PlaybackSnapshots  []PlaybackSnapshotObservation `json:"playback_snapshots,omitempty"`
	WatchlistItems     []WatchlistObservation        `json:"watchlist_items,omitempty"`
}

// Validate checks required fields on ValidatedBatch before committing.
func (b ValidatedBatch) Validate() error {
	if strings.TrimSpace(b.SyncRunID) == "" {
		return errors.New("batch sync_run_id is required")
	}
	if !b.Capability.Valid() {
		return fmt.Errorf("invalid batch capability %q", b.Capability)
	}
	if !b.Status.Valid() {
		return fmt.Errorf("invalid batch status %q", b.Status)
	}
	if b.StartedAt.IsZero() {
		return errors.New("batch started_at is required")
	}
	if b.FinishedAt.IsZero() {
		return errors.New("batch finished_at is required")
	}
	if b.HealthState != "" {
		switch b.HealthState {
		case "unknown", "healthy", "degraded", "auth_required", "circuit_open", "error":
		default:
			return fmt.Errorf("invalid health_state %q", b.HealthState)
		}
	}
	return nil
}

// CommitSummary summarizes the results of a fenced SyncSink.Commit call.
type CommitSummary struct {
	SyncRunID           string `json:"sync_run_id"`
	ConnectionID        string `json:"connection_id"`
	LeaseToken          int64  `json:"lease_token"`
	Status              string `json:"status"`
	ProfilesUpserted    int    `json:"profiles_upserted"`
	RecordsStaged       int    `json:"records_staged"`
	SnapshotsInserted   int    `json:"snapshots_inserted"`
	WatchlistUpserted   int    `json:"watchlist_upserted"`
	WatchEventsInserted int    `json:"watch_events_inserted,omitempty"`
	WatchlistRemoved    int    `json:"watchlist_removed,omitempty"`
	WatchlistPending    int    `json:"watchlist_pending,omitempty"`
	LeaseReleased       bool   `json:"lease_released"`
}

// SyncSink decouples collector execution from database persistence:
// LocalDBSyncSink commits directly in-process via BEGIN IMMEDIATE;
// HTTPSyncSink posts to POST /api/internal/sync-results for split-host setups.
type SyncSink interface {
	Commit(ctx context.Context, fence LeaseFence, batch ValidatedBatch) (CommitSummary, error)
}
