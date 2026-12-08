package sync

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/history"
	"golang.org/x/text/unicode/norm"
)

var (
	ErrRuntimeUnavailable    = errors.New("browser runtime is unavailable for this connection")
	ErrConnectionDisabled    = errors.New("connection is disabled or has no enabled capabilities")
	ErrCircuitOpen           = errors.New("review or reset the connection circuit breaker before syncing")
	ErrBrowserProfileChanged = errors.New("the browser profile changed while sync was queued")
)

const primeVideoGenericProfilePlaceholderKey = "name:Profile, Settings, and Account"

func isPrimeVideoGenericProfilePlaceholder(providerID, key string) bool {
	return strings.TrimSpace(providerID) == "prime-video" &&
		strings.TrimSpace(key) == primeVideoGenericProfilePlaceholderKey
}

// RuntimeFactory selects the configured runtime and the connection's dedicated browser profile.
type RuntimeFactory func(connection sqlc.Connection) BrowserRuntime

// ManualRunner executes the enabled collection tasks serially under one fenced lease.
type ManualRunner struct {
	DB       *db.DB
	Sink     SyncSink
	Runtime  RuntimeFactory
	Now      func() time.Time
	Timezone string
}

func Capabilities(conn sqlc.Connection) ([]Capability, error) {
	caps := []Capability{}
	err := json.Unmarshal([]byte(conn.EnabledCapabilities), &caps)
	return caps, err
}

// Run collects every enabled capability of the connection.
func (r ManualRunner) Run(ctx context.Context, connectionID string) ([]CommitSummary, error) {
	return r.RunCapabilities(ctx, connectionID, nil)
}

// RunCapabilities collects only the listed capabilities (all enabled ones when
// only is empty). Requested capabilities that are not enabled on the connection
// yield ErrCapabilityDisabled. Every run, scheduled or manual, passes through the
// process-wide browser-profile gate so runs sharing a browser_profile_ref serialize.
func (r ManualRunner) RunCapabilities(ctx context.Context, connectionID string, only []Capability) ([]CommitSummary, error) {
	if r.DB == nil {
		return nil, ErrRuntimeUnavailable
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	q := r.DB.ReadQueries()
	conn, err := q.GetConnection(ctx, connectionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrConnectionNotFound
	}
	if err != nil {
		return nil, err
	}
	if _, _, err := r.ready(conn); err != nil {
		return nil, err
	}
	browserKey := strings.TrimSpace(conn.BrowserProfileRef)
	release, err := acquireBrowserProfile(ctx, browserKey)
	if err != nil {
		return nil, err
	}
	defer release()
	leases := NewLeaseManager(r.DB, r.Now)
	const ttl = DefaultSubprocessTimeout + 30*time.Second
	fence, _, err := leases.Acquire(ctx, conn.ID, uuid.NewString(), ttl)
	if err != nil {
		return nil, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = leases.Release(cleanup, fence)
	}()

	// Re-read after acquiring the lease so concurrent configuration changes
	// that committed before the lease are reflected in this run.
	conn, err = q.GetConnection(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(conn.BrowserProfileRef) != browserKey {
		return nil, ErrBrowserProfileChanged
	}
	runtime, caps, err := r.ready(conn)
	if err != nil {
		return nil, err
	}
	if len(only) > 0 {
		filtered := make([]Capability, 0, len(only))
		for _, c := range caps {
			if slices.Contains(only, c) {
				filtered = append(filtered, c)
			}
		}
		if len(filtered) == 0 {
			return nil, ErrCapabilityDisabled
		}
		caps = filtered
	}
	targetProfileName := norm.NFC.String(strings.TrimSpace(conn.TargetProfileName))
	profiles, err := q.ListProviderProfilesByConnection(ctx, conn.ID)
	if err != nil {
		return nil, err
	}
	profiles = selectCollectionProfiles(activeCollectionProfiles(profiles), targetProfileName)
	if len(profiles) == 0 {
		profiles = append(profiles, sqlc.ProviderProfile{})
	}

	var summaries []CommitSummary
	var failureDetails []string
	circuitOpened := false
	for _, capability := range caps {
		script, allowed := ResolveScriptID(conn.ProviderID, capability)
		if !allowed {
			return summaries, ErrRuntimeUnavailable
		}
		timeoutMs := DefaultScriptTimeoutMs
		if script == "netflix:history" {
			// Allow extra time for profile selection and Show More pagination.
			timeoutMs = DefaultSubprocessTimeout.Milliseconds()
		}
		for _, profile := range profiles {
			key := profile.ExternalProfileKey
			collectKey := key
			collectName := profile.DisplayName
			if isPrimeVideoGenericProfilePlaceholder(conn.ProviderID, key) {
				collectKey = ""
				collectName = ""
			}
			if _, err := leases.Renew(ctx, fence, ttl); err != nil {
				return summaries, fmt.Errorf("renew lease before %s collection: %w", capability, err)
			}
			started := r.Now()
			collectCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
			result, runErr := runtime.Run(collectCtx, script, CollectInput{
				Capability: capability, ProviderProfileKey: collectKey, ProfileName: collectName,
				TargetProfileName: targetProfileName, MaxItems: 500, TimeoutMs: timeoutMs,
			})
			if runErr == nil {
				runErr = collectCtx.Err()
			}
			cancel()
			batch := ValidatedBatch{
				SyncRunID: uuid.NewString(), Capability: capability, SnapshotProfileKey: key,
				StartedAt: started, FinishedAt: r.Now(), Status: result.Status,
			}
			if runErr != nil {
				failBatch(&batch, "degraded", "collector_failed", fmt.Sprintf("%s collector failed (collector_failed): execution failed or returned invalid output.", capability))
			} else if err := result.Validate(); err != nil {
				failBatch(&batch, "degraded", "invalid_snapshot", fmt.Sprintf("%s collector failed (invalid_snapshot): collector returned an invalid snapshot.", capability))
			} else if err := r.normalize(ctx, q, conn, result, &batch); err != nil {
				failBatch(&batch, "degraded", "invalid_observations", fmt.Sprintf("%s collector failed (invalid_observations): collector records could not be normalized.", capability))
			}
			if batch.Status == StatusFailed {
				detail := batch.HealthDetail
				if detail == "" {
					detail = failedHealthDetail(capability, batch.Warnings)
					batch.HealthDetail = detail
					batch.SanitizedError = detail
				}
				if !slices.Contains(failureDetails, detail) {
					failureDetails = append(failureDetails, detail)
				}
				if batch.HealthState == "circuit_open" {
					circuitOpened = true
				} else if len(failureDetails) > 1 {
					batch.HealthDetail = strings.Join(failureDetails, "; ")
				}
			} else if len(failureDetails) > 0 && batch.Status != StatusAuthRequired && !circuitOpened {
				batch.HealthState = "degraded"
				batch.HealthDetail = strings.Join(failureDetails, "; ")
			}
			// Give the write transaction a fresh lease after collection and
			// normalization. An expired or superseded fence still cannot commit.
			if _, err := leases.Renew(ctx, fence, ttl); err != nil {
				return summaries, fmt.Errorf("renew lease before %s commit: %w", capability, err)
			}
			summary, err := r.Sink.Commit(ctx, fence, batch)
			if err != nil {
				return summaries, fmt.Errorf("commit %s: %w", capability, err)
			}
			summaries = append(summaries, summary)
			if summary.Status == string(StatusAuthRequired) || summary.WatchlistPending > 0 {
				return summaries, nil
			}
			if (key == "" || IsNameOnlyProfileKey(key)) && summary.ProfilesUpserted > 0 {
				if refreshed, err := q.ListProviderProfilesByConnection(ctx, conn.ID); err == nil {
					if active := selectCollectionProfiles(activeCollectionProfiles(refreshed), targetProfileName); len(active) > 0 {
						profiles = active
					}
				}
			}
		}
	}
	return summaries, nil
}

func activeCollectionProfiles(profiles []sqlc.ProviderProfile) []sqlc.ProviderProfile {
	active := make([]sqlc.ProviderProfile, 0, len(profiles))
	for _, p := range profiles {
		if p.SupersededByProfileKey.Valid && strings.TrimSpace(p.SupersededByProfileKey.String) != "" {
			continue
		}
		active = append(active, p)
	}
	return active
}

func sameNormalizedProfileName(a, b string) bool {
	na := norm.NFC.String(strings.TrimSpace(a))
	nb := norm.NFC.String(strings.TrimSpace(b))
	// Match the Unicode simple folding used by the collectors' /iu comparison.
	return na != "" && nb != "" && strings.EqualFold(na, nb)
}

func selectCollectionProfiles(profiles []sqlc.ProviderProfile, targetProfileName string) []sqlc.ProviderProfile {
	if targetProfileName == "" {
		return profiles
	}
	matched := make([]sqlc.ProviderProfile, 0, len(profiles))
	for _, p := range profiles {
		if sameNormalizedProfileName(p.DisplayName, targetProfileName) {
			matched = append(matched, p)
		}
	}
	return matched
}

func (r ManualRunner) ready(conn sqlc.Connection) (BrowserRuntime, []Capability, error) {
	caps, err := Capabilities(conn)
	if err != nil {
		return nil, nil, err
	}
	if conn.Enabled == 0 || len(caps) == 0 {
		return nil, nil, ErrConnectionDisabled
	}
	if conn.HealthState == "circuit_open" || conn.PendingRemovalRunID.Valid {
		return nil, nil, ErrCircuitOpen
	}
	if r.Runtime != nil && r.Sink != nil {
		if runtime := r.Runtime(conn); runtime != nil {
			return runtime, caps, nil
		}
	}
	return nil, nil, ErrRuntimeUnavailable
}

// collectorRecord contains normalized fields that are safe to stage for review.
type collectorRecord struct {
	ExternalProfileKey string   `json:"external_profile_key,omitempty"`
	ExternalItemKey    string   `json:"external_item_key,omitempty"`
	ExternalEventKey   string   `json:"external_event_key,omitempty"`
	ExternalTitleID    string   `json:"external_title_id,omitempty"`
	ExternalEpisodeID  string   `json:"external_episode_id,omitempty"`
	TitleID            string   `json:"title_id,omitempty"`
	EpisodeID          string   `json:"episode_id,omitempty"`
	Title              string   `json:"title,omitempty"`
	WatchedDate        string   `json:"watched_date,omitempty"`
	WatchedAt          string   `json:"watched_at,omitempty"`
	CompletionState    string   `json:"completion_state,omitempty"`
	ProgressSeconds    *int64   `json:"progress_seconds,omitempty"`
	DurationSeconds    *int64   `json:"duration_seconds,omitempty"`
	RemainingSeconds   *int64   `json:"remaining_seconds,omitempty"`
	ProgressPercent    *float64 `json:"progress_percent,omitempty"`
	SeasonNumber       *int64   `json:"season_number,omitempty"`
	EpisodeNumber      *int64   `json:"episode_number,omitempty"`
	ObservedAt         string   `json:"observed_at,omitempty"`
}

func (rec collectorRecord) supports(capability Capability) bool {
	if (rec.SeasonNumber == nil) != (rec.EpisodeNumber == nil) ||
		(rec.SeasonNumber != nil && (*rec.SeasonNumber < 0 || *rec.EpisodeNumber < 1)) ||
		negative(rec.RemainingSeconds) ||
		(rec.ProgressPercent != nil && (*rec.ProgressPercent < 0 || *rec.ProgressPercent > 100)) {
		return false
	}
	return allowsCollectorFields(capability,
		rec.ExternalEventKey != "" || rec.WatchedDate != "" || rec.WatchedAt != "" || rec.CompletionState != "",
		rec.ProgressSeconds != nil || rec.DurationSeconds != nil || rec.RemainingSeconds != nil || rec.ProgressPercent != nil,
		rec.ObservedAt != "", rec.ExternalItemKey != "", rec.hasEpisode())
}

func (rec collectorRecord) hasEpisode() bool {
	return rec.EpisodeID != "" || rec.ExternalEpisodeID != "" || rec.EpisodeNumber != nil
}

func allowsCollectorFields(capability Capability, hasHistory, hasPlayback, hasObservedAt, hasItemKey, hasEpisode bool) bool {
	switch capability {
	case CapabilityHistory:
		return !hasObservedAt && !hasItemKey
	case CapabilityProgress:
		return !hasHistory && !hasItemKey
	case CapabilityWatchlist:
		return !hasHistory && !hasPlayback && !hasObservedAt && !hasEpisode
	default:
		return !hasHistory && !hasPlayback && !hasObservedAt && !hasItemKey && !hasEpisode
	}
}

func (r ManualRunner) normalize(ctx context.Context, q *sqlc.Queries, conn sqlc.Connection, result CollectionResult, batch *ValidatedBatch) error {
	batch.Assertion = &result.Assertion
	if result.Status == StatusFailed && len(result.Records) == 0 && result.Assertion.AuthenticatedMarkerSeen && !result.Assertion.EmptyStateSentinelSeen {
		if slices.Contains(result.Warnings, EmptyDOMWarning) {
			failBatch(batch, "circuit_open", EmptyDOMWarning, failedHealthDetail(batch.Capability, []string{EmptyDOMWarning}))
			return nil
		}
	}
	batch.Warnings = append(batch.Warnings, result.Warnings...)
	if result.Status != StatusComplete && result.Status != StatusPartial {
		return nil
	}

	profile := result.ProviderProfile
	if strings.TrimSpace(conn.TargetProfileName) != "" &&
		(profile == nil || !sameNormalizedProfileName(profile.DisplayName, conn.TargetProfileName)) {
		const reason = "profile_identity_mismatch"
		failBatch(batch, "degraded", reason, failedHealthDetail(batch.Capability, []string{reason}))
		return nil
	}
	if profile != nil {
		key := strings.TrimSpace(profile.ExternalProfileKey)
		expected := strings.TrimSpace(batch.SnapshotProfileKey)
		legacyUpgrade := IsNameOnlyProfileKey(expected) && strings.HasPrefix(key, "id:") &&
			sameNormalizedProfileName(profile.DisplayName, strings.TrimPrefix(expected, "name:"))
		primePlaceholderUpgrade := isPrimeVideoGenericProfilePlaceholder(conn.ProviderID, expected) &&
			!isPrimeVideoGenericProfilePlaceholder(conn.ProviderID, key) &&
			strings.TrimSpace(profile.DisplayName) != "" &&
			strings.TrimSpace(profile.DisplayName) != strings.TrimPrefix(primeVideoGenericProfilePlaceholderKey, "name:")
		if key == "" || (expected != "" && expected != key && !legacyUpgrade && !primePlaceholderUpgrade) {
			return errors.New("collector returned a different profile")
		}
		batch.SnapshotProfileKey = key
		batch.RetiredLegacyProfileKey = ""
		if legacyUpgrade || primePlaceholderUpgrade {
			batch.RetiredLegacyProfileKey = expected
		}
		batch.ProviderProfiles = append(batch.ProviderProfiles, *profile)
	}

	for i, raw := range result.Records {
		var rec *collectorRecord
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&rec); err != nil || rec == nil || decoder.Decode(new(any)) != io.EOF || !rec.supports(batch.Capability) {
			return fmt.Errorf("record %d is invalid", i)
		}
		if strings.TrimSpace(rec.ExternalProfileKey) == "" {
			rec.ExternalProfileKey = batch.SnapshotProfileKey
		}
		if rec.ExternalProfileKey == "" || (batch.SnapshotProfileKey != "" && rec.ExternalProfileKey != batch.SnapshotProfileKey) {
			return fmt.Errorf("record %d has no verified provider profile", i)
		}
		if batch.SnapshotProfileKey == "" {
			batch.SnapshotProfileKey = rec.ExternalProfileKey
			batch.ProviderProfiles = append(batch.ProviderProfiles, ProviderProfileObservation{ExternalProfileKey: rec.ExternalProfileKey})
		}
		if batch.Capability == CapabilityHistory {
			if strings.TrimSpace(rec.ExternalEventKey) == "" {
				return fmt.Errorf("record %d has no stable event key", i)
			}
			moment, err := history.ResolveCorrection(rec.WatchedDate, rec.WatchedAt, r.location(ctx, q), r.Now())
			if err != nil {
				return err
			}
			rec.WatchedDate, rec.WatchedAt = moment.Date, moment.At
		}
		if batch.Capability == CapabilityProgress {
			rec.ObservedAt = result.ObservedAt.UTC().Format(time.RFC3339Nano)
		}
		if err := rec.resolve(ctx, q, conn.ProviderID); err != nil {
			return err
		}
		if rec.TitleID == "" || (rec.hasEpisode() && rec.EpisodeID == "") {
			if strings.TrimSpace(rec.Title) == "" && rec.ExternalTitleID == "" && rec.ExternalEpisodeID == "" {
				return fmt.Errorf("record %d has no title identity", i)
			}
			payload, err := json.Marshal(rec)
			if err != nil {
				return err
			}
			batch.StagedRecords = append(batch.StagedRecords, StagedObservation{
				SourceKey: fmt.Sprintf("record-%d", i+1), ExternalProfileKey: rec.ExternalProfileKey,
				SanitizedPayloadJSON: payload, MatchStatus: "needs_review",
			})
			batch.Status = StatusPartial
			continue
		}
		switch batch.Capability {
		case CapabilityWatchlist:
			batch.WatchlistItems = append(batch.WatchlistItems, WatchlistObservation{
				ExternalProfileKey: rec.ExternalProfileKey, TitleID: rec.TitleID, ExternalItemKey: rec.ExternalItemKey,
			})
		case CapabilityProgress:
			batch.PlaybackSnapshots = append(batch.PlaybackSnapshots, PlaybackSnapshotObservation{
				ExternalProfileKey: rec.ExternalProfileKey, TitleID: rec.TitleID, EpisodeID: rec.EpisodeID,
				ProgressSeconds: rec.ProgressSeconds, DurationSeconds: rec.DurationSeconds, ObservedAt: result.ObservedAt,
			})
		case CapabilityHistory:
			batch.WatchEvents = append(batch.WatchEvents, WatchEventObservation{
				ExternalProfileKey: rec.ExternalProfileKey, ExternalEventKey: rec.ExternalEventKey,
				TitleID: rec.TitleID, EpisodeID: rec.EpisodeID, WatchedDate: rec.WatchedDate, WatchedAt: rec.WatchedAt,
				ProgressSeconds: rec.ProgressSeconds, CompletionState: rec.CompletionState,
			})
		}
	}
	if result.NextCursor != "" && batch.Capability == CapabilityWatchlist && len(result.Records) > 0 {
		batch.Status = StatusPartial
		batch.Warnings = append(batch.Warnings, "incomplete_watchlist_snapshot")
	}
	if len(batch.StagedRecords) > 0 {
		batch.Warnings = append(batch.Warnings, "unresolved_catalog_matches")
	}
	batch.CheckpointCursor = result.NextCursor
	return nil
}

func (rec *collectorRecord) resolve(ctx context.Context, q *sqlc.Queries, provider string) error {
	if rec.EpisodeID == "" && rec.ExternalEpisodeID != "" {
		id, err := q.GetExternalID(ctx, sqlc.GetExternalIDParams{Namespace: provider, EntityType: "episode", ExternalID: rec.ExternalEpisodeID})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		rec.EpisodeID = id.EpisodeID.String
	}
	if rec.TitleID == "" && rec.EpisodeID != "" {
		episode, err := q.GetEpisode(ctx, rec.EpisodeID)
		if err != nil {
			return err
		}
		rec.TitleID = episode.TitleID
	}
	if lookup := rec.titleLookup(provider); rec.TitleID == "" && lookup.ExternalID != "" {
		id, err := q.GetExternalID(ctx, lookup)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		rec.TitleID = id.TitleID.String
	}
	if rec.TitleID == "" && rec.Title != "" {
		titles, err := q.FindCollectorTitleByAlias(ctx, db.NormalizeAlias(rec.Title))
		if err != nil {
			return err
		}
		if len(titles) == 1 {
			rec.TitleID = titles[0]
		}
	}
	if rec.TitleID != "" && rec.EpisodeID == "" && rec.SeasonNumber != nil {
		episodes, err := q.ListEpisodesByTitle(ctx, rec.TitleID)
		if err != nil {
			return err
		}
		for _, episode := range episodes {
			if episode.SeasonNumber == *rec.SeasonNumber && episode.EpisodeNumber == *rec.EpisodeNumber {
				rec.EpisodeID = episode.ID
				break
			}
		}
	}
	return nil
}

func (rec collectorRecord) titleLookup(provider string) sqlc.GetExternalIDParams {
	externalID := strings.TrimSpace(rec.ExternalTitleID)
	if externalID == "" {
		provider += ":alias"
		externalID = db.NormalizeAlias(rec.Title)
	}
	return sqlc.GetExternalIDParams{Namespace: provider, EntityType: "title", ExternalID: externalID}
}

func (r ManualRunner) location(ctx context.Context, q *sqlc.Queries) *time.Location {
	name := r.Timezone
	if setting, err := q.GetSetting(ctx, "timezone"); err == nil {
		var saved string
		if json.Unmarshal([]byte(setting.ValueJson), &saved) == nil {
			name = saved
		}
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}
