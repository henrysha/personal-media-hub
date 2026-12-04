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
