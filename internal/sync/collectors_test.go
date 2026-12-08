package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"golang.org/x/text/unicode/norm"
)

func TestStaticCollectorRegistryFiles(t *testing.T) {
	root := filepath.Join("..", "..", "collectors")
	expected := map[string][]Capability{
		"netflix":      {CapabilityHistory, CapabilityProgress, CapabilityWatchlist},
		"prime-video":  {CapabilityHistory, CapabilityWatchlist},
		"disney-plus":  {CapabilityProgress, CapabilityWatchlist},
		"hbo-max":      {CapabilityProgress, CapabilityWatchlist},
		"apple-tv":     {CapabilityProgress, CapabilityWatchlist},
		"rakuten-viki": {CapabilityProgress, CapabilityWatchlist},
	}
	n := 0
	for provider, capabilities := range expected {
		for _, capability := range capabilities {
			n++
			t.Run(provider+"/"+string(capability), func(t *testing.T) {
				id, ok := ResolveScriptID(provider, capability)
				if !ok {
					t.Fatal("missing allowlist entry")
				}
				rel, ok := LookupScriptRelPath(id)
				if !ok || !strings.HasPrefix(rel, provider+"/") {
					t.Fatalf("invalid allowlist path %q", rel)
				}
				path, err := verifyScriptFile(root, rel)
				if err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
					t.Fatalf("unsafe script mode: %v", info.Mode())
				}
			})
		}
	}
	if len(StaticCollectorRegistry) != n {
		t.Fatalf("got %d allowlist entries, expected %d", len(StaticCollectorRegistry), n)
	}
	for catalogID, adapterID := range map[string]string{"max": "hbo-max", "apple-tv-plus": "apple-tv"} {
		for _, capability := range []Capability{CapabilityWatchlist, CapabilityProgress} {
			if id, ok := ResolveScriptID(catalogID, capability); !ok || id != adapterID+":"+string(capability) {
				t.Fatalf("catalog provider %s did not resolve to the reviewed %s script: %q", catalogID, capability, id)
			}
		}
	}
}

func fixtureCollectorRuntime(t *testing.T) func(string) BrowserRuntime {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is required for the offline Aside fixture runner")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "web", "node_modules", "jsdom", "package.json")); err != nil {
		if os.IsNotExist(err) {
			t.Skip("run make web-install to enable the offline Aside fixture runner")
		}
		t.Fatal(err)
	}
	helper := filepath.Join(root, "web", "collectors", "fake-aside.mjs")
	binary := writeFakeScript(t, t.TempDir(), "fake-aside", fmt.Sprintf(
		"#!/usr/bin/env python3\nimport os, sys\nos.execv(%q, [%q, %q, *sys.argv[1:]])\n", node, node, helper), 0o755)
	return func(scenario string) BrowserRuntime {
		return NewHardenedBrowserRuntime(SubprocessRuntimeOptions{
			BinaryPath: binary, BrowserProfileRef: scenario, CollectorsDir: filepath.Join(root, "collectors"),
		})
	}
}

func TestFixtureCollectorReconciliation(t *testing.T) {
	fixtureRuntime := fixtureCollectorRuntime(t)
	ctx := context.Background()
	database, connectionID, titleID := openSyncTestDB(t)
	dbWrite := database.Write()
	q := database.ReadQueries()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	if _, err := dbWrite.ExecContext(ctx,
		"UPDATE connections SET provider_id = 'prime-video', enabled_capabilities = '[\"watchlist\",\"history\"]' WHERE id = ?", connectionID,
	); err != nil {
		t.Fatal(err)
	}
	// One matching title and two unknown history titles exercise both commit and
	// staging. The same synthetic title appears in watchlist and viewing history.
	if err := database.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		_, err := q.UpsertExternalID(ctx, sqlc.UpsertExternalIDParams{
			Namespace: "prime-video", EntityType: "title", ExternalID: "B00SAMPLE01",
			TitleID: sql.NullString{String: titleID, Valid: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	scenario := "populated"
	runner := ManualRunner{
		DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return fixtureRuntime(scenario)
		},
	}
	run := func() []CommitSummary {
		t.Helper()
		summaries, err := runner.Run(ctx, connectionID)
		if err != nil {
			t.Fatal(err)
		}
		return summaries
	}
	first := run()
	if len(first) != 2 || first[0].Status != "partial" || first[0].WatchlistUpserted != 1 ||
		first[1].Status != "partial" || first[1].RecordsStaged != 2 || first[1].WatchEventsInserted != 1 {
		t.Fatalf("first collection did not stage, resolve, and reconcile: %+v", first)
	}
	now = now.Add(time.Minute)
	second := run()
	if len(second) != 2 || second[1].WatchEventsInserted != 0 || second[1].RecordsStaged != 0 || second[0].WatchlistRemoved != 0 {
		t.Fatalf("repeated collection was not idempotent: %+v", second)
	}
	var count int
	if err := database.Read().QueryRowContext(ctx, "SELECT count(*) FROM watch_events WHERE external_event_key IS NOT NULL").Scan(&count); err != nil || count != 1 {
		t.Fatalf("provider watch event count = %d, err = %v", count, err)
	}
	tests := []struct {
		scenario, status, health, warning string
		wantRuns                          int
	}{
		{"expired", "auth_required", "auth_required", "", 1},
		{"broken", "failed", "degraded", "provider_selectors_changed", 2},
		{"empty", "failed", "circuit_open", EmptyDOMWarning, 2},
	}
	for _, tc := range tests {
		t.Run(tc.scenario, func(t *testing.T) {
			scenario = tc.scenario
			now = now.Add(time.Minute)
			summaries := run()
			if len(summaries) != tc.wantRuns || summaries[0].Status != tc.status ||
				summaries[0].WatchlistRemoved != 0 || summaries[0].WatchlistPending != 0 {
				t.Fatalf("unsafe result: %+v", summaries)
			}
			connection, err := q.GetConnection(ctx, connectionID)
			if err != nil || connection.HealthState != tc.health {
				t.Fatalf("connection health = %q, err = %v", connection.HealthState, err)
			}
			if tc.warning != "" {
				if !strings.Contains(connection.HealthDetail, tc.warning) || !strings.Contains(connection.HealthDetail, "watchlist") {
					t.Fatalf("connection health_detail = %q, want capability and warning %q", connection.HealthDetail, tc.warning)
				}
				run, err := q.GetSyncRun(ctx, summaries[0].SyncRunID)
				if err != nil {
					t.Fatal(err)
				}
				var warnings []string
				if err := json.Unmarshal([]byte(run.WarningsJson), &warnings); err != nil || !slices.Contains(warnings, tc.warning) {
					t.Fatalf("warnings = %v, err = %v", warnings, err)
				}
			}
			if err := database.Read().QueryRowContext(ctx,
				"SELECT count(*) FROM provider_watchlist_items WHERE removed_at IS NULL").Scan(&count); err != nil || count != 1 {
				t.Fatalf("active watchlist count = %d, err = %v", count, err)
			}
		})
	}
}

func TestFixturePopulatedWatchlistsPreserveOmittedMemberships(t *testing.T) {
	fixtureRuntime := fixtureCollectorRuntime(t)
	for _, tc := range []struct{ provider, scenario, externalID string }{
		{"prime-video", "populated", "B00SAMPLE01"},
		{"max", "hbo-populated", "00000000-0000-4000-8000-000000000501"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			ctx := context.Background()
			database, connID, titleID := openSyncTestDB(t)
			now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
			stamp := now.Format(time.RFC3339)
			clock := func() time.Time { return now }
			if _, err := database.Write().ExecContext(ctx,
				"UPDATE connections SET provider_id = ?, enabled_capabilities = '[\"watchlist\"]' WHERE id = ?", tc.provider, connID,
			); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Write().ExecContext(ctx,
				"INSERT INTO media_titles (id, type, title, original_title, original_language, metadata_json, fetched_at) VALUES ('omitted', 'movie', 'Synthetic Omitted Film', 'Synthetic Omitted Film', 'en', '{}', ?)", stamp,
			); err != nil {
				t.Fatal(err)
			}
			if _, err := database.WriteQueries().UpsertExternalID(ctx, sqlc.UpsertExternalIDParams{
				ID: "mapping", Namespace: tc.provider, EntityType: "title", ExternalID: tc.externalID,
				TitleID: nullString(titleID), Confidence: 1,
			}); err != nil {
				t.Fatal(err)
			}
			const profileKey = "name:Profile A"
			sink := NewLocalDBSyncSink(database, clock)
			fence, _, err := NewLeaseManager(database, clock).Acquire(ctx, connID, "seed", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := sink.Commit(ctx, fence, ValidatedBatch{
				SyncRunID: "baseline", Capability: CapabilityWatchlist, Status: StatusPartial,
				StartedAt: now, FinishedAt: now, ReleaseLease: true, SnapshotProfileKey: profileKey,
				Assertion:        &PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com"},
				ProviderProfiles: []ProviderProfileObservation{{ExternalProfileKey: profileKey, DisplayName: "Profile A"}},
				WatchlistItems: []WatchlistObservation{
					{ExternalProfileKey: profileKey, TitleID: titleID},
					{ExternalProfileKey: profileKey, TitleID: "omitted"},
				},
			}); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			scenario := tc.scenario
			runner := ManualRunner{DB: database, Sink: sink, Now: clock,
				Runtime: func(sqlc.Connection) BrowserRuntime { return fixtureRuntime(scenario) }}
			runs, err := runner.Run(ctx, connID)
			if err != nil || len(runs) != 1 || runs[0].Status != "partial" || runs[0].WatchlistUpserted != 1 ||
				runs[0].WatchlistRemoved != 0 || runs[0].WatchlistPending != 0 {
				t.Fatalf("populated grid = %+v, err = %v", runs, err)
			}
			var count int
			if err := database.Read().QueryRowContext(ctx, "SELECT count(*) FROM provider_watchlist_items WHERE removed_at IS NULL").Scan(&count); err != nil || count != 2 {
				t.Fatalf("active membership count = %d, err = %v", count, err)
			}
			if tc.provider == "max" {
				now = now.Add(time.Minute)
				scenario = "hbo-empty"
				runs, err := runner.Run(ctx, connID)
				if err != nil || len(runs) != 1 || runs[0].Status != "partial" || runs[0].WatchlistRemoved != 0 {
					t.Fatalf("name-only profile used a verified empty grid to remove memberships: %+v, err = %v", runs, err)
				}
			}
		})
	}
}

func TestManualRunnerRequiresDurableProfileForHouseholdAttribution(t *testing.T) {
	for _, profileKey := range []string{"id:fixture-profile", "name:Fixture"} {
		t.Run(profileKey, func(t *testing.T) {
			ctx := t.Context()
			database, connID, titleID := openSyncTestDB(t)
			now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
			clock := func() time.Time { return now }
			stamp := now.Format(time.RFC3339)
			q := database.WriteQueries()
			if _, err := q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
				ID: connID, EnabledCapabilities: `["history","watchlist"]`,
			}); err != nil {
				t.Fatal(err)
			}
			const localID = "household-profile"
			if _, err := q.CreateProfile(ctx, sqlc.CreateProfileParams{
				ID: localID, Name: "Household Member", Kind: "individual",
				PreferencesJson: "{}", CreatedAt: stamp, UpdatedAt: stamp,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
				ID: "provider-profile", ConnectionID: connID, ExternalProfileKey: profileKey,
				DisplayName: "Fixture", ProfileID: nullString(localID), CreatedAt: stamp, UpdatedAt: stamp,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := q.UpsertProviderWatchlistItem(ctx, sqlc.UpsertProviderWatchlistItemParams{
				ID: "prior-membership", ProviderProfileID: "provider-profile", TitleID: titleID,
				FirstSeenAt: stamp, LastSeenAt: stamp,
			}); err != nil {
				t.Fatal(err)
			}
			runner := ManualRunner{DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
				Runtime: func(sqlc.Connection) BrowserRuntime {
					return browserRuntimeFunc(func(_ context.Context, _ string, input CollectInput) (CollectionResult, error) {
						result := CollectionResult{
							Status: StatusComplete, ObservedAt: now, Records: []json.RawMessage{},
							ProviderProfile: &ProviderProfileObservation{ExternalProfileKey: profileKey, DisplayName: "Fixture"},
							Assertion:       PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com/browse"},
						}
						if input.Capability == CapabilityWatchlist {
							result.Assertion.EmptyStateSentinelSeen = true
						} else {
							result.Records = append(result.Records, json.RawMessage(fmt.Sprintf(
								`{"title_id":%q,"external_event_key":"sample-event","watched_date":"2026-12-02"}`, titleID)))
						}
						return result, nil
					})
				},
			}
			runs, err := runner.Run(ctx, connID)
			if err != nil || len(runs) != 2 || runs[0].WatchEventsInserted != 1 {
				t.Fatalf("runs = %+v, err = %v", runs, err)
			}
			var assigned sql.NullString
			if err := database.Read().QueryRowContext(ctx,
				"SELECT profile_id FROM watch_events WHERE external_event_key = 'sample-event'").Scan(&assigned); err != nil {
				t.Fatal(err)
			}
			if IsNameOnlyProfileKey(profileKey) {
				if assigned.Valid || runs[1].Status != "partial" || runs[1].WatchlistRemoved != 0 || runs[1].WatchlistPending != 0 {
					t.Fatalf("name-only profile affected household data: %+v, runs = %+v", assigned, runs)
				}
				inbox, err := q.ListUnmappedEvents(ctx, sqlc.ListUnmappedEventsParams{Limit: 10})
				if err != nil || len(inbox) != 1 {
					t.Fatalf("unmapped inbox = %+v, err = %v", inbox, err)
				}
				items, err := q.ListProfileProviderWatchlist(ctx, nullString(localID))
				if err != nil || len(items) != 0 {
					t.Fatalf("name-only watchlist leaked into household: %+v, err = %v", items, err)
				}
			} else if assigned != nullString(localID) || runs[1].Status != "complete" || runs[1].WatchlistRemoved != 1 {
				t.Fatalf("durable profile did not reconcile normally: %+v, runs = %+v", assigned, runs)
			}
		})
	}
}

func TestManualRunnerRefreshesPendingProgressReview(t *testing.T) {
	ctx := t.Context()
	database, connID, _ := openSyncTestDB(t)
	if _, err := database.WriteQueries().SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["progress"]`,
	}); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now := base
	clock := func() time.Time { return now }
	var progress int64
	var observedAt time.Time
	runner := ManualRunner{DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return browserRuntimeFunc(func(_ context.Context, _ string, _ CollectInput) (CollectionResult, error) {
				return CollectionResult{
					Status: StatusComplete, ObservedAt: observedAt,
					ProviderProfile: &ProviderProfileObservation{ExternalProfileKey: "name:Fixture", DisplayName: "Fixture"},
					Assertion:       PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com/browse"},
					Records: []json.RawMessage{json.RawMessage(fmt.Sprintf(
						`{"title":"Synthetic Series","external_episode_id":"episode-fixture","progress_seconds":%d}`, progress))},
				}, nil
			})
		},
	}
	var originalID string
	var latest time.Time
	for i, reading := range []struct {
		seconds int64
		minute  time.Duration
	}{
		{30, 1}, {70, 2}, {70, 3}, {40, 2},
	} {
		now = now.Add(time.Minute)
		progress, observedAt = reading.seconds, base.Add(reading.minute*time.Minute)
		runs, err := runner.Run(ctx, connID)
		if err != nil || len(runs) != 1 || runs[0].Status != "partial" {
			t.Fatalf("run %d = %+v, err = %v", i, runs, err)
		}
		rows, err := database.ReadQueries().ListPendingProgressReviews(ctx, connID)
		if err != nil || len(rows) != 1 {
			t.Fatalf("pending rows = %+v, err = %v", rows, err)
		}
		if i == 0 {
			originalID = rows[0].ID
		}
		if i < 3 {
			latest = observedAt
		}
		var payload collectorRecord
		if err := json.Unmarshal([]byte(rows[0].SanitizedPayloadJson), &payload); err != nil {
			t.Fatal(err)
		}
		wantProgress := progress
		if i == 3 {
			wantProgress = 70
		}
		if rows[0].ID != originalID || payload.ProgressSeconds == nil || *payload.ProgressSeconds != wantProgress ||
			payload.ObservedAt != latest.Format(time.RFC3339Nano) {
			t.Fatalf("run %d did not retain the latest progress on the original review: %+v", i, rows[0])
		}
	}
}

func TestManualRunnerIsolatesCapabilityFailuresAndSurfacesHealthDetail(t *testing.T) {
	ctx := t.Context()
	database, connID, titleID := openSyncTestDB(t)
	if _, err := database.WriteQueries().SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["progress","watchlist"]`,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	runner := ManualRunner{
		DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return browserRuntimeFunc(func(_ context.Context, _ string, input CollectInput) (CollectionResult, error) {
				if input.Capability == CapabilityProgress {
					return CollectionResult{
						Status: StatusFailed, ObservedAt: now, Records: []json.RawMessage{},
						Warnings:  []string{"provider_profile_unverified"},
						Assertion: PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com/browse"},
					}, nil
				}
				return CollectionResult{
					Status: StatusPartial, ObservedAt: now,
					ProviderProfile: &ProviderProfileObservation{ExternalProfileKey: "id:profile-1", DisplayName: "Profile A"},
					Assertion:       PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com/browse/my-list"},
					Records:         []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"title_id":%q,"external_item_key":"90000001"}`, titleID))},
				}, nil
			})
		},
	}
	summaries, err := runner.Run(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 2 {
		t.Fatalf("expected both capabilities to run, got %d summaries: %+v", len(summaries), summaries)
	}
	if summaries[0].Status != string(StatusFailed) {
		t.Fatalf("first capability status = %q, want failed", summaries[0].Status)
	}
	if summaries[1].Status != string(StatusPartial) || summaries[1].WatchlistUpserted != 1 {
		t.Fatalf("second capability should still succeed and upsert watchlist: %+v", summaries[1])
	}
	conn, err := database.ReadQueries().GetConnection(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	if conn.HealthState != "degraded" {
		t.Fatalf("connection health_state = %q, want degraded", conn.HealthState)
	}
	if !strings.Contains(conn.HealthDetail, "progress") || !strings.Contains(conn.HealthDetail, "provider_profile_unverified") {
		t.Fatalf("connection health_detail = %q, want progress and provider_profile_unverified", conn.HealthDetail)
	}
}

func TestManualRunnerPreservesCircuitOpenAcrossSubsequentFailures(t *testing.T) {
	ctx := t.Context()
	database, connID, _ := openSyncTestDB(t)
	if _, err := database.WriteQueries().SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["watchlist","history"]`,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	runner := ManualRunner{
		DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return browserRuntimeFunc(func(_ context.Context, _ string, input CollectInput) (CollectionResult, error) {
				if input.Capability == CapabilityWatchlist {
					return CollectionResult{
						Status: StatusFailed, ObservedAt: now, Records: []json.RawMessage{},
						Warnings:  []string{EmptyDOMWarning},
						Assertion: PageAssertion{AuthenticatedMarkerSeen: true, EmptyStateSentinelSeen: false, ObservedURL: "https://www.netflix.com/browse/my-list"},
					}, nil
				}
				return CollectionResult{
					Status: StatusFailed, ObservedAt: now, Records: []json.RawMessage{},
					Warnings:  []string{"provider_selectors_changed"},
					Assertion: PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com/settings/viewed"},
				}, nil
			})
		},
	}
	summaries, err := runner.Run(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 2 || summaries[0].Status != string(StatusFailed) || summaries[1].Status != string(StatusFailed) {
		t.Fatalf("expected both failed runs to be recorded, got %+v", summaries)
	}
	conn, err := database.ReadQueries().GetConnection(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	if conn.HealthState != "circuit_open" {
		t.Fatalf("connection health_state = %q, want circuit_open preserved across subsequent failure", conn.HealthState)
	}
	if !strings.Contains(conn.HealthDetail, EmptyDOMWarning) {
		t.Fatalf("connection health_detail = %q, want %q preserved", conn.HealthDetail, EmptyDOMWarning)
	}
	secondRun, err := database.ReadQueries().GetSyncRun(ctx, summaries[1].SyncRunID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(secondRun.SanitizedError.String, "provider_selectors_changed") {
		t.Fatalf("second sync_run sanitized_error = %q, want provider_selectors_changed", secondRun.SanitizedError.String)
	}
}

func TestManualRunnerUpgradesLegacyNameProfileToDurableID(t *testing.T) {
	ctx := t.Context()
	database, connID, titleID := openSyncTestDB(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)
	clock := func() time.Time { return now }
	legacyKey := "name:" + norm.NFD.String("테스트 a")
	const displayName = "테스트 A"
	q := database.WriteQueries()
	if _, err := q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["progress"]`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
		ID: "legacy-profile", ConnectionID: connID, ExternalProfileKey: legacyKey,
		DisplayName: displayName, CreatedAt: stamp, UpdatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Mismatched display name must fail closed.
	mismatchRunner := ManualRunner{
		DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return browserRuntimeFunc(func(_ context.Context, _ string, _ CollectInput) (CollectionResult, error) {
				return CollectionResult{
					Status: StatusComplete, ObservedAt: now,
					ProviderProfile: &ProviderProfileObservation{ExternalProfileKey: "id:durable-001", DisplayName: "Profile B"},
					Assertion:       PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://tv.apple.com/"},
					Records:         []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"title_id":%q,"remaining_seconds":600}`, titleID))},
				}, nil
			})
		},
	}
	runs, err := mismatchRunner.Run(ctx, connID)
	if err != nil || len(runs) != 1 || runs[0].Status != string(StatusFailed) {
		t.Fatalf("mismatched legacy upgrade should fail closed: runs=%+v err=%v", runs, err)
	}

	// 2. A canonically equivalent display name with different case upgrades to the durable key.
	now = now.Add(time.Minute)
	var observedKeys []string
	upgradeRunner := ManualRunner{
		DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return browserRuntimeFunc(func(_ context.Context, _ string, input CollectInput) (CollectionResult, error) {
				observedKeys = append(observedKeys, input.ProviderProfileKey)
				return CollectionResult{
					Status: StatusComplete, ObservedAt: now,
					ProviderProfile: &ProviderProfileObservation{ExternalProfileKey: "id:durable-001", DisplayName: displayName},
					Assertion:       PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://tv.apple.com/"},
					Records:         []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"title_id":%q,"remaining_seconds":600}`, titleID))},
				}, nil
			})
		},
	}
	runs, err = upgradeRunner.Run(ctx, connID)
	if err != nil || len(runs) != 1 || runs[0].Status != string(StatusComplete) || runs[0].SnapshotsInserted != 1 {
		t.Fatalf("matching legacy upgrade failed: runs=%+v err=%v", runs, err)
	}
	profiles, err := database.ReadQueries().ListProviderProfilesByConnection(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	var upgraded, legacy *sqlc.ProviderProfile
	for i := range profiles {
		switch profiles[i].ExternalProfileKey {
		case "id:durable-001":
			upgraded = &profiles[i]
		case legacyKey:
			legacy = &profiles[i]
		}
	}
	if upgraded == nil || upgraded.DisplayName != displayName || upgraded.ProfileID.Valid {
		t.Fatalf("expected unmapped upgraded durable profile, got %+v", upgraded)
	}
	if legacy == nil || !legacy.SupersededByProfileKey.Valid || legacy.SupersededByProfileKey.String != "id:durable-001" {
		t.Fatalf("expected the legacy profile to be retired, got %+v", legacy)
	}

	// 3. Subsequent sync runs only once using the durable id: key (retired legacy name: key is excluded),
	// even if the durable profile's display name is later renamed.
	now = now.Add(time.Minute)
	if _, err := database.Write().ExecContext(ctx,
		"UPDATE provider_profiles SET display_name = 'Profile A Renamed' WHERE connection_id = ? AND external_profile_key = 'id:durable-001'",
		connID,
	); err != nil {
		t.Fatal(err)
	}
	observedKeys = nil
	runs, err = upgradeRunner.Run(ctx, connID)
	if err != nil || len(runs) != 1 || runs[0].Status != string(StatusComplete) {
		t.Fatalf("subsequent sync after durable rename should still run once: runs=%+v err=%v", runs, err)
	}
	if len(observedKeys) != 1 || observedKeys[0] != "id:durable-001" {
		t.Fatalf("subsequent sync after durable rename collected unexpected profile keys: %v", observedKeys)
	}
}

func TestManualRunnerDoesNotSuppressUnupgradedLegacyProfileByNameCollision(t *testing.T) {
	ctx := t.Context()
	database, connID, titleID := openSyncTestDB(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)
	clock := func() time.Time { return now }
	q := database.WriteQueries()
	if _, err := q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["progress"]`,
	}); err != nil {
		t.Fatal(err)
	}
	// Seed both an un-upgraded legacy name:Profile A row and an unrelated durable id: row
	// that happens to share the same display name.
	if _, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
		ID: "legacy-profile", ConnectionID: connID, ExternalProfileKey: "name:Profile A",
		DisplayName: "Profile A", CreatedAt: stamp, UpdatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
		ID: "unrelated-durable", ConnectionID: connID, ExternalProfileKey: "id:unrelated-002",
		DisplayName: "Profile A", CreatedAt: stamp, UpdatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}

	var observedKeys []string
	runner := ManualRunner{
		DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return browserRuntimeFunc(func(_ context.Context, _ string, input CollectInput) (CollectionResult, error) {
				observedKeys = append(observedKeys, input.ProviderProfileKey)
				return CollectionResult{
					Status: StatusComplete, ObservedAt: now,
					ProviderProfile: &ProviderProfileObservation{ExternalProfileKey: input.ProviderProfileKey, DisplayName: "Profile A"},
					Assertion:       PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://tv.apple.com/"},
					Records:         []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"title_id":%q,"remaining_seconds":600}`, titleID))},
				}, nil
			})
		},
	}
	runs, err := runner.Run(ctx, connID)
	if err != nil || len(runs) != 2 {
		t.Fatalf("unrelated durable profile must not suppress un-upgraded legacy profile: runs=%+v err=%v", runs, err)
	}
	if !slices.Contains(observedKeys, "name:Profile A") || !slices.Contains(observedKeys, "id:unrelated-002") {
		t.Fatalf("expected both legacy and unrelated durable keys to be collected, got %v", observedKeys)
	}
}

func TestSinkIgnoresForgedOrUnverifiedLegacyProfileRetirement(t *testing.T) {
	ctx := t.Context()
	database, connID, _ := openSyncTestDB(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)
	clock := func() time.Time { return now }
	q := database.WriteQueries()
	if _, err := q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["progress"]`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
		ID: "legacy-profile", ConnectionID: connID, ExternalProfileKey: "name:Profile A",
		DisplayName: "Profile A", CreatedAt: stamp, UpdatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}

	sink := NewLocalDBSyncSink(database, clock)
	leases := NewLeaseManager(database, clock)
	fence, _, err := leases.Acquire(ctx, connID, "worker-forged-test", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = leases.Release(ctx, fence) }()

	// 1. Forged retirement with mismatched display name must NOT retire name:Profile A.
	if _, err := sink.Commit(ctx, fence, ValidatedBatch{
		SyncRunID: "forged-mismatch", Capability: CapabilityProgress, Status: StatusPartial,
		StartedAt: now, FinishedAt: now,
		Assertion:               &PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://tv.apple.com/"},
		SnapshotProfileKey:      "id:durable-other",
		RetiredLegacyProfileKey: "name:Profile A",
		ProviderProfiles:        []ProviderProfileObservation{{ExternalProfileKey: "id:durable-other", DisplayName: "Profile B"}},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Forged retirement with non-durable target key must NOT retire name:Profile A.
	now = now.Add(time.Minute)
	if _, err := sink.Commit(ctx, fence, ValidatedBatch{
		SyncRunID: "forged-nondurable", Capability: CapabilityProgress, Status: StatusPartial,
		StartedAt: now, FinishedAt: now,
		Assertion:               &PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://tv.apple.com/"},
		SnapshotProfileKey:      "name:Profile A",
		RetiredLegacyProfileKey: "name:Profile A",
		ProviderProfiles:        []ProviderProfileObservation{{ExternalProfileKey: "name:Profile A", DisplayName: "Profile A"}},
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Forged retirement on a failed batch must NOT retire name:Profile A.
	now = now.Add(time.Minute)
	if _, err := sink.Commit(ctx, fence, ValidatedBatch{
		SyncRunID: "forged-failed", Capability: CapabilityProgress, Status: StatusFailed,
		StartedAt: now, FinishedAt: now,
		SnapshotProfileKey:      "id:durable-001",
		RetiredLegacyProfileKey: "name:Profile A",
		Warnings:                []string{"provider_profile_unverified"},
	}); err != nil {
		t.Fatal(err)
	}

	profiles, err := database.ReadQueries().ListProviderProfilesByConnection(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	active := activeCollectionProfiles(profiles)
	foundLegacy := false
	for _, p := range active {
		if p.ExternalProfileKey == "name:Profile A" {
			foundLegacy = true
			if p.SupersededByProfileKey.Valid {
				t.Fatalf("legacy profile was unexpectedly retired: %+v", p)
			}
		}
	}
	if !foundLegacy {
		t.Fatalf("expected legacy profile name:Profile A to remain active, got %+v", active)
	}
}

func TestFixtureCollectorReconciliation_RakutenViki(t *testing.T) {
	fixtureRuntime := fixtureCollectorRuntime(t)
	ctx := context.Background()
	database, connectionID, titleID := openSyncTestDB(t)
	dbWrite := database.Write()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	if _, err := dbWrite.ExecContext(ctx,
		"UPDATE connections SET provider_id = 'rakuten-viki', enabled_capabilities = '[\"watchlist\",\"progress\"]' WHERE id = ?", connectionID,
	); err != nil {
		t.Fatal(err)
	}
	if err := database.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		_, err := q.UpsertExternalID(ctx, sqlc.UpsertExternalIDParams{
			Namespace: "rakuten-viki", EntityType: "title", ExternalID: "90001c",
			TitleID: sql.NullString{String: titleID, Valid: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	scenario := "viki-populated"
	runner := ManualRunner{
		DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return fixtureRuntime(scenario)
		},
	}

	// 1. Populated watchlist + progress sync reconciles matched title and stages unmatched title.
	first, err := runner.Run(ctx, connectionID)
	if err != nil {
		t.Fatalf("viki-populated Run: %v", err)
	}
	if len(first) != 2 {
		t.Fatalf("expected 2 capability runs (watchlist, progress), got %d: %+v", len(first), first)
	}
	if first[0].Status != "partial" || first[0].WatchlistUpserted != 1 || first[0].RecordsStaged != 1 {
		t.Fatalf("watchlist summary = %+v, want partial with 1 upserted and 1 staged", first[0])
	}
	if first[1].Status != "partial" && first[1].Status != "complete" {
		t.Fatalf("progress summary = %+v, want complete or partial", first[1])
	}

	// 2. Signed-out Rakuten Viki reports auth_required and transitions connection health to auth_required.
	scenario = "viki-expired"
	now = now.Add(time.Minute)
	second, err := runner.Run(ctx, connectionID)
	if err != nil {
		t.Fatalf("viki-expired Run: %v", err)
	}
	if len(second) != 1 || second[0].Status != "auth_required" {
		t.Fatalf("signed-out summaries = %+v, want 1 auth_required summary", second)
	}
	conn, err := database.ReadQueries().GetConnection(ctx, connectionID)
	if err != nil {
		t.Fatal(err)
	}
	if conn.HealthState != "auth_required" {
		t.Fatalf("connection health_state = %q, want auth_required", conn.HealthState)
	}
}

func TestManualRunnerRecoversPrimeVideoGenericPlaceholderProfile(t *testing.T) {
	ctx := t.Context()
	database, connID, titleID := openSyncTestDB(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)
	clock := func() time.Time { return now }
	q := database.WriteQueries()

	if _, err := database.Write().ExecContext(ctx,
		"UPDATE connections SET provider_id = 'prime-video', enabled_capabilities = '[\"history\",\"watchlist\"]' WHERE id = ?", connID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
		ID:                 "prime-placeholder",
		ConnectionID:       connID,
		ExternalProfileKey: primeVideoGenericProfilePlaceholderKey,
		DisplayName:        "Profile, Settings, and Account",
		CreatedAt:          stamp,
		UpdatedAt:          stamp,
	}); err != nil {
		t.Fatal(err)
	}
	// Seed a historical watchlist item referencing the placeholder row so we verify it is preserved.
	if _, err := database.Write().ExecContext(ctx, `
		INSERT INTO provider_watchlist_items (
			id, provider_profile_id, title_id, external_item_key, first_seen_at, last_seen_at
		) VALUES ('hist-wl-1', 'prime-placeholder', ?, 'B00HIST0001', ?, ?)`,
		titleID, stamp, stamp,
	); err != nil {
		t.Fatal(err)
	}

	var observedInputs []CollectInput
	runner := ManualRunner{
		DB: database, Sink: NewLocalDBSyncSink(database, clock), Now: clock,
		Runtime: func(sqlc.Connection) BrowserRuntime {
			return browserRuntimeFunc(func(_ context.Context, _ string, input CollectInput) (CollectionResult, error) {
				observedInputs = append(observedInputs, input)
				rec := json.RawMessage(`{"title":"Synthetic Unmapped Film","external_title_id":"B00NEW00001","external_event_key":"2026-12-01:amzn1.dv.gti.00000000-0000-4000-8000-000000000099:0","watched_date":"2026-12-01"}`)
				url := "https://www.amazon.com/gp/video/settings/watch-history"
				if input.Capability == CapabilityWatchlist {
					rec = json.RawMessage(`{"title":"Synthetic Unmapped Show","external_title_id":"B00NEW00002","external_item_key":"B00NEW00002"}`)
					url = "https://www.amazon.com/gp/video/mystuff/watchlist"
				}
				return CollectionResult{
					Status:          StatusPartial,
					ObservedAt:      now,
					ProviderProfile: &ProviderProfileObservation{ExternalProfileKey: "name:Profile A", DisplayName: "Profile A"},
					Assertion:       PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: url},
					Records:         []json.RawMessage{rec},
				}, nil
			})
		},
	}

	// 1. First sync runs untargeted for the placeholder, stages records, upserts the real unmapped profile,
	//    and retires the placeholder row while preserving historical references.
	first, err := runner.Run(ctx, connID)
	if err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if len(first) != 2 || first[0].Status != string(StatusPartial) || first[0].RecordsStaged != 1 ||
		first[1].Status != string(StatusPartial) || first[1].RecordsStaged != 1 {
		t.Fatalf("first sync summaries = %+v, want 2 partial runs with 1 staged record each", first)
	}
	if len(observedInputs) != 2 ||
		observedInputs[0].ProviderProfileKey != "" || observedInputs[0].ProfileName != "" ||
		observedInputs[1].ProviderProfileKey != "name:Profile A" || observedInputs[1].ProfileName != "Profile A" {
		t.Fatalf("first sync observed inputs = %+v, want untargeted history then name:Profile A watchlist", observedInputs)
	}

	profiles, err := database.ReadQueries().ListProviderProfilesByConnection(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	var placeholder, recovered *sqlc.ProviderProfile
	for i := range profiles {
		switch profiles[i].ExternalProfileKey {
		case primeVideoGenericProfilePlaceholderKey:
			placeholder = &profiles[i]
		case "name:Profile A":
			recovered = &profiles[i]
		}
	}
	if placeholder == nil || !placeholder.SupersededByProfileKey.Valid || placeholder.SupersededByProfileKey.String != "name:Profile A" {
		t.Fatalf("placeholder profile was not retired cleanly: %+v", placeholder)
	}
	if recovered == nil || recovered.DisplayName != "Profile A" || recovered.ProfileID.Valid {
		t.Fatalf("recovered profile should be unmapped Profile A, got %+v", recovered)
	}
	var histCount int
	if err := database.Read().QueryRowContext(ctx,
		"SELECT count(*) FROM provider_watchlist_items WHERE id = 'hist-wl-1' AND provider_profile_id = 'prime-placeholder'",
	).Scan(&histCount); err != nil || histCount != 1 {
		t.Fatalf("historical reference on placeholder row = %d, err = %v", histCount, err)
	}

	// 2. Second sync targets only the recovered profile once per capability (never re-collecting the placeholder).
	now = now.Add(time.Minute)
	observedInputs = nil
	second, err := runner.Run(ctx, connID)
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if len(second) != 2 || len(observedInputs) != 2 ||
		observedInputs[0].ProviderProfileKey != "name:Profile A" ||
		observedInputs[1].ProviderProfileKey != "name:Profile A" {
		t.Fatalf("second sync inputs = %+v, summaries = %+v", observedInputs, second)
	}
}

func TestSinkRejectsPlaceholderRetirementForOtherProvidersOrNonPlaceholderKeys(t *testing.T) {
	ctx := t.Context()
	database, connID, _ := openSyncTestDB(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339)
	clock := func() time.Time { return now }
	q := database.WriteQueries()

	// Seed a non-prime-video connection (default apple-tv) with the placeholder string,
	// plus a second non-placeholder name: row on a prime-video connection.
	if _, err := q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["progress"]`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
		ID: "other-provider-placeholder", ConnectionID: connID,
		ExternalProfileKey: primeVideoGenericProfilePlaceholderKey,
		DisplayName:        "Profile, Settings, and Account",
		CreatedAt:          stamp, UpdatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}

	sink := NewLocalDBSyncSink(database, clock)
	leases := NewLeaseManager(database, clock)
	fence, _, err := leases.Acquire(ctx, connID, "worker-neg-test", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = leases.Release(ctx, fence) }()

	// Attempt to retire the placeholder on a non-prime-video provider must be ignored.
	if _, err := sink.Commit(ctx, fence, ValidatedBatch{
		SyncRunID: "neg-other-provider", Capability: CapabilityProgress, Status: StatusPartial,
		StartedAt: now, FinishedAt: now,
		Assertion:               &PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://tv.apple.com/"},
		SnapshotProfileKey:      "name:Profile A",
		RetiredLegacyProfileKey: primeVideoGenericProfilePlaceholderKey,
		ProviderProfiles:        []ProviderProfileObservation{{ExternalProfileKey: "name:Profile A", DisplayName: "Profile A"}},
	}); err != nil {
		t.Fatal(err)
	}
	profiles, err := database.ReadQueries().ListProviderProfilesByConnection(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range profiles {
		if p.ExternalProfileKey == primeVideoGenericProfilePlaceholderKey && p.SupersededByProfileKey.Valid {
			t.Fatalf("non-prime-video provider must not retire placeholder key: %+v", p)
		}
	}

	// Switch connection to prime-video and verify a non-placeholder name: row still cannot retire to another name: row.
	if _, err := database.Write().ExecContext(ctx,
		"UPDATE connections SET provider_id = 'prime-video', enabled_capabilities = '[\"watchlist\"]' WHERE id = ?", connID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := q.UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
		ID: "prime-regular-name", ConnectionID: connID,
		ExternalProfileKey: "name:Profile B", DisplayName: "Profile B",
		CreatedAt: stamp, UpdatedAt: stamp,
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if _, err := sink.Commit(ctx, fence, ValidatedBatch{
		SyncRunID: "neg-non-placeholder", Capability: CapabilityWatchlist, Status: StatusPartial,
		StartedAt: now, FinishedAt: now,
		Assertion:               &PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.amazon.com/gp/video/mystuff/watchlist"},
		SnapshotProfileKey:      "name:Profile A",
		RetiredLegacyProfileKey: "name:Profile B",
		ProviderProfiles:        []ProviderProfileObservation{{ExternalProfileKey: "name:Profile A", DisplayName: "Profile A"}},
	}); err != nil {
		t.Fatal(err)
	}
	profiles, err = database.ReadQueries().ListProviderProfilesByConnection(ctx, connID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range profiles {
		if p.ExternalProfileKey == "name:Profile B" && p.SupersededByProfileKey.Valid {
			t.Fatalf("non-placeholder prime-video name: key must not be retired to another name: key: %+v", p)
		}
	}
}
