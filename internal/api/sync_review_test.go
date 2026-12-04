package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	collect "github.com/henrysha/personal-media-hub/internal/sync"
)

func TestCollectorReviewQueueFromManualSync(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time { return now }
		opts.SyncRuntime = func(sqlc.Connection) collect.BrowserRuntime {
			return testBrowserRuntime(func(_ context.Context, _ string, in collect.CollectInput) (collect.CollectionResult, error) {
				rec := map[string]any{"title": "Catalog miss " + in.ProviderProfileKey + " " + string(in.Capability)}
				switch in.Capability {
				case collect.CapabilityHistory:
					rec["external_event_key"] = "fixture-event-" + in.ProviderProfileKey
					rec["watched_date"] = "2026-06-13"
				case collect.CapabilityWatchlist:
					rec["external_item_key"] = "fixture-item-" + in.ProviderProfileKey
				case collect.CapabilityProgress:
					rec["progress_seconds"] = 45
					rec["external_episode_id"] = "missed-episode"
				}
				payload, err := json.Marshal(rec)
				if err != nil {
					return collect.CollectionResult{}, err
				}
				return collect.CollectionResult{
					Status: collect.StatusComplete, Records: []json.RawMessage{payload}, ObservedAt: now.Add(-time.Minute),
					Assertion: collect.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com/browse"},
				}, nil
			})
		}
	})
	h := &libHarness{t: t, srv: srv}
	h.cookie, h.csrf = loginTestSession(t, srv, password)
	locked := h.profile("Alex", "2580")
	h.seedTitle("review-movie", "movie", "Canonical Movie", "", false)
	episodes := h.seedTitle("review-series", "tv", "Canonical Series", "", true, seedEp{season: 1, num: 1, air: "2026-06-01"})
	episodeID := episodes["1x1"]
	if episodeID == "" {
		t.Fatalf("missing test episode: %+v", episodes)
	}
	var conn ConnectionDTO
	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"netflix","adapter":"aside","enabled":true,"browser_profile_ref":"review-browser","enabled_capabilities":["history","watchlist","progress"]}`,
		http.StatusCreated, &conn)
	base := "/api/connections/" + conn.ID
	for _, name := range []string{"shared", "private"} {
		if _, err := srv.db.WriteQueries().UpsertProviderProfile(ctx, sqlc.UpsertProviderProfileParams{
			ID: name, ConnectionID: conn.ID, ExternalProfileKey: name, DisplayName: name,
			CreatedAt: now.Format(time.RFC3339), UpdatedAt: now.Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}
	h.must(http.MethodPatch, base+"/profiles/shared", `{"is_shared":true}`, http.StatusOK, nil)
	h.must(http.MethodPost, "/api/profiles/"+locked.ID+"/select", `{"pin":"2580"}`, http.StatusOK, nil)
	h.must(http.MethodPatch, base+"/profiles/private", fmt.Sprintf(`{"profile_id":%q}`, locked.ID), http.StatusOK, nil)

	// Resolving a later observation should also restore an older membership.
	fence, _, err := collect.NewLeaseManager(srv.db, srv.clock).Acquire(ctx, conn.ID, "fixture", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	baseline := now.Add(-2 * time.Hour)
	if _, err := srv.syncSink.Commit(ctx, fence, collect.ValidatedBatch{
		SyncRunID: "previous-observation", Capability: collect.CapabilityWatchlist, Status: collect.StatusComplete,
		StartedAt: baseline, FinishedAt: baseline, ReleaseLease: true, SnapshotProfileKey: "shared",
		Assertion:      &collect.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com/browse/my-list"},
		WatchlistItems: []collect.WatchlistObservation{{ExternalProfileKey: "shared", TitleID: "review-movie"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.db.WriteQueries().MarkProviderWatchlistItemRemoved(ctx, sqlc.MarkProviderWatchlistItemRemovedParams{
		ProviderProfileID: "shared", TitleID: "review-movie", LastSyncRunID: nullableIntegrationString("previous-observation"),
		RemovedAt: nullableIntegrationString(now.Add(-time.Hour).Format(time.RFC3339)),
	}); err != nil {
		t.Fatal(err)
	}
	var run ManualSyncOutput
	h.must(http.MethodPost, base+"/sync", "", http.StatusOK, &run.Body)
	if len(run.Body.Runs) != 6 {
		t.Fatalf("collector runs = %+v", run.Body)
	}
	var queue SyncReviewOutput
	const queuePath = "/api/sync/review"
	h.must(http.MethodGet, queuePath, "", http.StatusOK, &queue.Body)
	if len(queue.Body.Items) != 6 || queue.Body.LockedCount != 0 {
		t.Fatalf("opened queue = %+v", queue.Body)
	}
	paths := map[string]string{}
	for _, item := range queue.Body.Items {
		paths[item.ProviderProfile+"-"+item.Capability] = queuePath + "/" + item.ID + "/resolve"
		if item.RequiresEpisode != (item.Capability == "progress") {
			t.Fatalf("episode hint = %+v", item)
		}
	}

	other := h.newSession()
	response := other.do(http.MethodGet, queuePath, "")
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "Catalog miss private") {
		t.Fatalf("locked queue response = %d %s", response.Code, response.Body.String())
	}
	other.must(http.MethodGet, queuePath, "", http.StatusOK, &queue.Body)
	if len(queue.Body.Items) != 3 || queue.Body.LockedCount != 3 {
		t.Fatalf("locked queue = %+v", queue.Body)
	}
	movie := `{"title_id":"review-movie"}`
	other.must(http.MethodPost, paths["private-history"], movie, http.StatusForbidden, nil)
	other.must(http.MethodPost, paths["private-watchlist"], `{"skip":true}`, http.StatusForbidden, nil)

	other.must(http.MethodPost, paths["shared-history"], movie, http.StatusNoContent, nil)
	other.must(http.MethodPost, paths["shared-watchlist"], movie, http.StatusNoContent, nil)
	other.must(http.MethodPost, paths["shared-progress"], `{"title_id":"review-series"}`, http.StatusUnprocessableEntity, nil)
	other.must(http.MethodPost, paths["shared-progress"],
		fmt.Sprintf(`{"title_id":"review-series","episode_id":%q}`, episodeID), http.StatusNoContent, nil)
	h.must(http.MethodPost, paths["private-history"], movie, http.StatusNoContent, nil)
	h.must(http.MethodPost, paths["private-watchlist"], `{"skip":true}`, http.StatusNoContent, nil)
	h.must(http.MethodPost, paths["private-progress"], `{"skip":true}`, http.StatusNoContent, nil)
	h.must(http.MethodPost, paths["private-watchlist"], movie, http.StatusConflict, nil)
	h.must(http.MethodGet, queuePath, "", http.StatusOK, &queue.Body)
	if len(queue.Body.Items) != 0 || queue.Body.LockedCount != 0 {
		t.Fatalf("resolved queue = %+v", queue.Body)
	}
	for query, want := range map[string]int{
		`SELECT COUNT(*) FROM watch_events WHERE import_record_id IS NOT NULL`:                                                          2,
		`SELECT COUNT(*) FROM watch_events WHERE profile_id IS NULL`:                                                                    1,
		`SELECT COUNT(*) FROM provider_watchlist_items WHERE provider_profile_id = 'shared' AND removed_at IS NULL`:                     1,
		`SELECT COUNT(*) FROM playback_snapshots WHERE provider_profile_id = 'shared' AND profile_id IS NULL AND progress_seconds = 45`: 1,
		`SELECT COUNT(*) FROM import_records WHERE match_status = 'skipped' AND resolved_at IS NOT NULL`:                                2,
		`SELECT COUNT(*) FROM library_entries`:                                                                                          0,
	} {
		var count int
		if err := srv.db.Read().QueryRowContext(ctx, query).Scan(&count); err != nil || count != want {
			t.Errorf("%s = %d, %v, want %d", query, count, err, want)
		}
	}
}

func TestCollectorReviewRemembersMatchAcrossSyncs(t *testing.T) {
	for _, externalID := range []string{"synthetic-external-title", ""} {
		name := "provider ID"
		if externalID == "" {
			name = "provider-scoped alias"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
			eventKey := "first-view"
			srv, password := newTestServer(t, func(opts *ServerOptions) {
				opts.Now = func() time.Time { return now }
				opts.SyncRuntime = func(sqlc.Connection) collect.BrowserRuntime {
					return testBrowserRuntime(func(_ context.Context, _ string, _ collect.CollectInput) (collect.CollectionResult, error) {
						payload := fmt.Sprintf(`{"title":"Synthetic Provider Title","external_title_id":%q,"external_event_key":%q,"watched_date":"2026-06-13"}`, externalID, eventKey)
						return collect.CollectionResult{
							Status: collect.StatusComplete, Records: []json.RawMessage{json.RawMessage(payload)}, ObservedAt: now,
							ProviderProfile: &collect.ProviderProfileObservation{ExternalProfileKey: "fixture", DisplayName: "Fixture"},
							Assertion:       collect.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com"},
						}, nil
					})
				}
			})
			h := &libHarness{t: t, srv: srv}
			h.cookie, h.csrf = loginTestSession(t, srv, password)
			h.seedTitle("confirmed-title", "movie", "Synthetic Canonical Title", "", false)
			var conn ConnectionDTO
			h.must(http.MethodPost, "/api/connections",
				`{"provider_id":"netflix","adapter":"aside","enabled":true,"browser_profile_ref":"fixture","enabled_capabilities":["history"]}`,
				http.StatusCreated, &conn)
			path := "/api/connections/" + conn.ID + "/sync"
			const queuePath = "/api/sync/review"
			var queue SyncReviewOutput
			h.must(http.MethodPost, path, "", http.StatusOK, nil)
			now = now.Add(time.Minute)
			h.must(http.MethodPost, path, "", http.StatusOK, nil)
			h.must(http.MethodGet, queuePath, "", http.StatusOK, &queue.Body)
			if len(queue.Body.Items) != 1 {
				t.Fatalf("repeated unresolved observation created duplicate reviews: %+v", queue.Body)
			}
			h.must(http.MethodPost, queuePath+"/"+queue.Body.Items[0].ID+"/resolve",
				`{"title_id":"confirmed-title"}`, http.StatusNoContent, nil)
			eventKey = "second-view"
			now = now.Add(time.Minute)
			var run ManualSyncOutput
			h.must(http.MethodPost, path, "", http.StatusOK, &run.Body)
			h.must(http.MethodGet, queuePath, "", http.StatusOK, &queue.Body)
			if len(run.Body.Runs) != 1 || run.Body.Runs[0].Status != "complete" || len(queue.Body.Items) != 0 {
				t.Fatalf("confirmed mapping was not reused: run = %+v, queue = %+v", run.Body, queue.Body)
			}
			var count int
			err := srv.db.Read().QueryRowContext(t.Context(),
				"SELECT count(*) FROM watch_events WHERE title_id = 'confirmed-title'").Scan(&count)
			if err != nil || count != 2 {
				t.Fatalf("resolved viewing count = %d, err = %v", count, err)
			}
		})
	}
}

func TestCollectorReviewUsesVerifiedBatchProfileScope(t *testing.T) {
	h := newLibHarness(t)
	locked := h.profile("Private Viewer", "2580")
	h.seedTitle("scoped-review-title", "movie", "Matched Movie", "", false)
	connID, _ := seedSyncConnectionForAPI(t, h.srv, h.srv.clock())
	ctx := context.Background()
	q := h.srv.db.WriteQueries()
	if _, err := q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
		ID: connID, EnabledCapabilities: `["history"]`,
	}); err != nil {
		t.Fatal(err)
	}
	profile := seedReviewProviderProfile(t, h, connID, "private-scope")
	h.must(http.MethodPost, "/api/profiles/"+locked.ID+"/select", `{"pin":"2580"}`, http.StatusOK, nil)
	mapPath := "/api/connections/" + connID + "/profiles/" + profile.ID
	h.must(http.MethodPatch, mapPath, fmt.Sprintf(`{"profile_id":%q}`, locked.ID), http.StatusOK, nil)

	now := h.srv.clock()
	batch := collect.ValidatedBatch{
		SyncRunID: "scoped-review-run", SnapshotProfileKey: profile.ExternalProfileKey,
		Capability: collect.CapabilityHistory, Status: collect.StatusPartial, StartedAt: now, FinishedAt: now,
		Assertion: &collect.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com"},
		StagedRecords: []collect.StagedObservation{{
			SourceKey: "batch-scoped", MatchStatus: "needs_review",
			SanitizedPayloadJSON: json.RawMessage(`{"title":"Private Catalog Miss","external_event_key":"scoped-view","watched_date":"2026-06-13"}`),
		}},
	}
	if summary := commitReviewBatch(t, h, connID, batch); summary.RecordsStaged != 1 {
		t.Fatalf("scope was lost during staging: %+v", summary)
	}
	rows, err := h.srv.db.ReadQueries().ListImportRecordsBySyncRun(ctx, nullableIntegrationString(batch.SyncRunID))
	if err != nil || len(rows) != 1 || rows[0].ProviderProfileID.String != profile.ID || rows[0].TargetProfileID.String != locked.ID {
		t.Fatalf("batch-scoped review did not persist the verified profile: %+v, %v", rows, err)
	}
	id := rows[0].ID

	// Unverified scope must never create a review row.
	batch.SyncRunID = "unscoped-review-run"
	batch.SnapshotProfileKey = ""
	if summary := commitReviewBatch(t, h, connID, batch); summary.Status != "failed" || summary.RecordsStaged != 0 {
		t.Fatalf("unscoped review accepted: %+v", summary)
	}

	other := h.newSession()
	var queue SyncReviewOutput
	other.must(http.MethodGet, "/api/sync/review", "", http.StatusOK, &queue.Body)
	if len(queue.Body.Items) != 0 || queue.Body.LockedCount != 1 {
		t.Fatalf("private batch-scoped record was visible: %+v", queue.Body)
	}
	resolve := "/api/sync/review/" + id + "/resolve"
	request := `{"title_id":"scoped-review-title"}`
	other.must(http.MethodPost, resolve, request, http.StatusForbidden, nil)
	other.must(http.MethodPost, "/api/profiles/"+locked.ID+"/select", `{"pin":"2580"}`, http.StatusOK, nil)
	other.must(http.MethodGet, "/api/sync/review", "", http.StatusOK, &queue.Body)
	if len(queue.Body.Items) != 1 || queue.Body.Items[0].ID != id {
		t.Fatalf("unlocked queue omitted batch-scoped record: %+v", queue.Body)
	}
	other.must(http.MethodPost, resolve, request, http.StatusNoContent, nil)
	var count int
	if err := h.srv.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM watch_events
		WHERE import_record_id = ? AND provider_profile_id = ? AND profile_id = ?`, id, profile.ID, locked.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("resolved history record has wrong attribution: count %d, %v", count, err)
	}
}

func TestCollectorReviewDoesNotOverrideNewerCompleteWatchlist(t *testing.T) {
	t.Run("later timestamp", func(t *testing.T) {
		testCollectorReviewDoesNotOverrideCompleteWatchlist(t, 3*time.Millisecond, false)
	})
	t.Run("equal timestamp and later lease", func(t *testing.T) {
		testCollectorReviewDoesNotOverrideCompleteWatchlist(t, 0, false)
	})
	t.Run("equal timestamp within one lease", func(t *testing.T) {
		testCollectorReviewDoesNotOverrideCompleteWatchlist(t, 0, true)
	})
}

func testCollectorReviewDoesNotOverrideCompleteWatchlist(t *testing.T, snapshotDelay time.Duration, sameLease bool) {
	t.Helper()
	h := newLibHarness(t)
	now := h.srv.clock()
	connID, _ := seedSyncConnectionForAPI(t, h.srv, now)
	source := seedReviewProviderProfile(t, h, connID, "source-profile")
	other := seedReviewProviderProfile(t, h, connID, "other-profile")
	h.seedTitle("omitted-title", "movie", "Omitted title", "", false)
	h.seedTitle("still-reviewable-title", "movie", "Still reviewable title", "", false)
	commit := func(batch collect.ValidatedBatch) collect.CommitSummary {
		return commitReviewBatch(t, h, connID, batch)
	}
	if sameLease {
		ctx := context.Background()
		leases := collect.NewLeaseManager(h.srv.db, h.srv.clock)
		fence, _, err := leases.Acquire(ctx, connID, "same-lease-fixture", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := leases.Release(ctx, fence); err != nil {
				t.Error(err)
			}
		})
		commit = func(batch collect.ValidatedBatch) collect.CommitSummary {
			summary, err := h.srv.syncSink.Commit(ctx, fence, batch)
			if err != nil {
				t.Fatal(err)
			}
			return summary
		}
	}

	batch := collect.ValidatedBatch{
		SyncRunID: "older-staged-watchlist", Capability: collect.CapabilityWatchlist,
		SnapshotProfileKey: source.ExternalProfileKey, Status: collect.StatusPartial,
		StartedAt: now, FinishedAt: now,
		Assertion: &collect.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com"},
		StagedRecords: []collect.StagedObservation{
			{SourceKey: "omitted", MatchStatus: "needs_review", SanitizedPayloadJSON: json.RawMessage(`{"title":"Older omitted film"}`)},
			{SourceKey: "still-reviewable", MatchStatus: "needs_review", SanitizedPayloadJSON: json.RawMessage(`{"title":"Still reviewable film"}`)},
			{SourceKey: "included", MatchStatus: "needs_review", SanitizedPayloadJSON: json.RawMessage(`{"title":"Included film"}`)},
		},
	}
	emptyAssertion := &collect.PageAssertion{
		AuthenticatedMarkerSeen: true, EmptyStateSentinelSeen: true, ObservedURL: "https://www.netflix.com",
	}
	earlier := batch
	earlier.SyncRunID = "earlier-complete-source-profile"
	earlier.Status = collect.StatusComplete
	earlier.StagedRecords = nil
	earlier.Assertion = emptyAssertion
	if summary := commit(earlier); summary.Status != "complete" {
		t.Fatalf("earlier same-time snapshot was not authoritative: %+v", summary)
	}

	if summary := commit(batch); summary.RecordsStaged != 3 {
		t.Fatalf("staged watchlist batch: %+v", summary)
	}
	rows, err := h.srv.db.ReadQueries().ListImportRecordsBySyncRun(context.Background(), nullableIntegrationString(batch.SyncRunID))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, row := range rows {
		ids[row.SourceKey] = row.ID
	}
	resolve := func(sourceKey, title string) {
		t.Helper()
		h.must(http.MethodPost, "/api/sync/review/"+ids[sourceKey]+"/resolve", fmt.Sprintf(`{"title_id":%q}`, title), http.StatusNoContent, nil)
	}
	active := func(title string) bool {
		t.Helper()
		items, err := h.srv.db.ReadQueries().ListActiveProviderWatchlistItems(context.Background(), source.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.TitleID == title {
				return true
			}
		}
		return false
	}

	newer := batch
	newer.StagedRecords = nil
	newer.Assertion = emptyAssertion
	newer.FinishedAt = now.Add(time.Millisecond)
	newer.SyncRunID = "complete-other-profile"
	newer.SnapshotProfileKey = other.ExternalProfileKey
	newer.Status = collect.StatusComplete
	commit(newer)
	newer.FinishedAt = now.Add(2 * time.Millisecond)
	newer.SyncRunID = "partial-source-profile"
	newer.SnapshotProfileKey = source.ExternalProfileKey
	newer.Status = collect.StatusPartial
	commit(newer)

	resolve("still-reviewable", "still-reviewable-title")
	if !active("still-reviewable-title") {
		t.Fatal("unrelated complete and same-profile partial snapshots blocked materialization")
	}

	newer.FinishedAt = now.Add(snapshotDelay)
	newer.SyncRunID = "complete-source-profile"
	newer.Status = collect.StatusComplete
	newer.WatchlistItems = []collect.WatchlistObservation{{ExternalProfileKey: source.ExternalProfileKey, TitleID: "still-reviewable-title"}}
	if summary := commit(newer); summary.Status != "complete" {
		t.Fatalf("same-profile snapshot was not authoritative: %+v", summary)
	}
	resolve("omitted", "omitted-title")
	if active("omitted-title") {
		t.Fatal("older review reactivated a title omitted by the newer complete snapshot")
	}
	resolve("included", "still-reviewable-title")
	if !active("still-reviewable-title") {
		t.Fatal("older review changed a title included in the newer snapshot")
	}
	if record, err := h.srv.db.ReadQueries().GetSyncReviewRecord(context.Background(), ids["omitted"]); err != nil ||
		record.MatchStatus != "matched" || record.MatchedTitleID.String != "omitted-title" {
		t.Fatalf("omitted record did not get resolved: %+v, %v", record, err)
	}
}

func seedReviewProviderProfile(t *testing.T, h *libHarness, connID, key string) sqlc.ProviderProfile {
	t.Helper()
	stamp := h.srv.clock().UTC().Format(time.RFC3339)
	profile, err := h.srv.db.WriteQueries().UpsertProviderProfile(context.Background(), sqlc.UpsertProviderProfileParams{
		ID: key, ConnectionID: connID, ExternalProfileKey: key, DisplayName: key, CreatedAt: stamp, UpdatedAt: stamp,
	})
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func commitReviewBatch(t *testing.T, h *libHarness, connID string, batch collect.ValidatedBatch) collect.CommitSummary {
	t.Helper()
	ctx := context.Background()
	fence, _, err := collect.NewLeaseManager(h.srv.db, h.srv.clock).Acquire(ctx, connID, "fixture", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	batch.ReleaseLease = true
	summary, err := h.srv.syncSink.Commit(ctx, fence, batch)
	if err != nil {
		t.Fatal(err)
	}
	return summary
}
