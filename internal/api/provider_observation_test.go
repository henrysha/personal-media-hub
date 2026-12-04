package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/library"
	collect "github.com/henrysha/personal-media-hub/internal/sync"
)

func TestProviderObservationAssignmentsAndPromotion(t *testing.T) {
	h := newLibHarness(t)
	ctx := context.Background()
	locked := h.profile("Alex", "2580")
	otherProfile := h.profile("Sam", "")
	for _, id := range []string{"held-title", "dismissed-title", "remote-title", "unrelated-title"} {
		h.seedTitle(id, "movie", id, "", false)
	}
	base := "/api/profiles/" + locked.ID
	var conn ConnectionDTO
	h.must(http.MethodPost, "/api/connections", `{"provider_id":"netflix","adapter":"aside","enabled":true,"enabled_capabilities":["history","watchlist"]}`, http.StatusCreated, &conn)
	connection := "/api/connections/" + conn.ID
	h.must(http.MethodPost, connection+"/sync", "", http.StatusServiceUnavailable, nil)
	h.must(http.MethodPost, "/api/connections/missing/sync", "", http.StatusNotFound, nil)
	var all ConnectionsOutput
	h.must(http.MethodGet, "/api/connections", "", http.StatusOK, &all.Body)
	if len(all.Body.Connections) != 1 || len(all.Body.Connections[0].EnabledCapabilities) != 2 {
		t.Fatalf("unexpected connection config: %+v", all.Body.Connections)
	}

	now := h.srv.clock()
	sink := collect.NewLocalDBSyncSink(h.srv.db, h.srv.clock)
	leases := collect.NewLeaseManager(h.srv.db, h.srv.clock)
	commit := func(id string, profiles []collect.ProviderProfileObservation, events []collect.WatchEventObservation, watchlist []collect.WatchlistObservation) collect.CommitSummary {
		t.Helper()
		fence, _, err := leases.Acquire(ctx, conn.ID, "fixture-worker", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		capability := collect.CapabilityHistory
		if len(watchlist) > 0 {
			capability = collect.CapabilityWatchlist
		}
		summary, err := sink.Commit(ctx, fence, collect.ValidatedBatch{
			SyncRunID: id, Capability: capability, Status: collect.StatusComplete, ReleaseLease: true,
			StartedAt: now, FinishedAt: now, Assertion: &collect.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com"},
			ProviderProfiles: profiles, WatchEvents: events, WatchlistItems: watchlist,
		})
		if err != nil {
			t.Fatal(err)
		}
		return summary
	}
	events := []collect.WatchEventObservation{
		{ExternalProfileKey: "lounge", ExternalEventKey: "first", TitleID: "held-title", WatchedDate: "2026-06-12"},
		{ExternalProfileKey: "lounge", ExternalEventKey: "dismiss", TitleID: "dismissed-title", WatchedDate: "2026-06-13"},
	}
	profiles := []collect.ProviderProfileObservation{{ExternalProfileKey: "lounge", DisplayName: "Lounge"}}
	if summary := commit("history-initial", profiles, events, nil); summary.WatchEventsInserted != 2 {
		t.Fatalf("initial events: %+v", summary)
	}
	var providerProfiles ConnectionProfilesOutput
	h.must(http.MethodGet, connection+"/profiles", "", http.StatusOK, &providerProfiles.Body)
	if len(providerProfiles.Body.Profiles) != 1 {
		t.Fatalf("profiles = %+v", providerProfiles.Body)
	}
	providerProfile := connection + "/profiles/" + providerProfiles.Body.Profiles[0].ID
	target := fmt.Sprintf(`{"profile_id":%q}`, locked.ID)
	h.must(http.MethodPatch, providerProfile, target, http.StatusForbidden, nil)
	h.must(http.MethodPatch, providerProfile, `{"is_shared":true}`, http.StatusOK, nil)
	events = append(events, collect.WatchEventObservation{
		ExternalProfileKey: "lounge", ExternalEventKey: "shared", TitleID: "remote-title", WatchedDate: "2026-06-14",
	})
	if summary := commit("history-shared", nil, events, nil); summary.WatchEventsInserted != 1 {
		t.Fatalf("shared events: %+v", summary)
	}

	var inbox ListUnmappedHistoryOutput
	h.must(http.MethodGet, "/api/history/unmapped", "", http.StatusOK, &inbox.Body)
	if len(inbox.Body.Items) != 3 {
		t.Fatalf("inbox = %+v", inbox.Body)
	}
	eventID := make(map[string]string)
	for _, item := range inbox.Body.Items {
		eventID[item.Title] = item.ID
	}
	assign := "/api/history/unmapped/" + eventID["held-title"] + "/assign"
	h.must(http.MethodPost, assign, target, http.StatusForbidden, nil)
	h.must(http.MethodPost, base+"/select", `{"pin":"2580"}`, http.StatusOK, nil)
	h.must(http.MethodPut, base+"/library/held-title", `{"in_watchlist":true}`, http.StatusOK, nil)
	assertLibrary := func(status library.Status, watchCount int) {
		t.Helper()
		signals, err := h.srv.loadMemberSignals(ctx, h.srv.db.ReadQueries(), locked.ID, "2026-06-15")
		if err != nil || len(signals) != 1 || signals["held-title"].Status != status || signals["held-title"].WatchCount != watchCount {
			t.Fatalf("recommendation signal = %+v, %v", signals, err)
		}
	}
	var history ListHistoryOutput
	h.must(http.MethodGet, base+"/history", "", http.StatusOK, &history.Body)
	if history.Body.Total != 0 {
		t.Fatalf("profile history included unmapped viewings: %+v", history.Body)
	}
	assertLibrary(library.StatusWantToWatch, 0)
	h.must(http.MethodPost, assign, target, http.StatusNoContent, nil)
	h.must(http.MethodPost, "/api/history/unmapped/"+eventID["dismissed-title"]+"/assign",
		`{"dismiss":true}`, http.StatusNoContent, nil)
	h.must(http.MethodGet, base+"/history", "", http.StatusOK, &history.Body)
	if history.Body.Total != 1 || history.Body.Items[0].ID != eventID["held-title"] {
		t.Fatalf("assigned history = %+v", history.Body)
	}
	assertLibrary(library.StatusCompleted, 1)
	h.must(http.MethodPatch, providerProfile, target, http.StatusOK, nil)
	if summary := commit("history-retry-after-mapping", nil, events, nil); summary.WatchEventsInserted != 0 {
		t.Fatalf("repeated sync resurrected or duplicated an event: %+v", summary)
	}
	h.must(http.MethodGet, "/api/history/unmapped", "", http.StatusOK, &inbox.Body)
	if len(inbox.Body.Items) != 1 || inbox.Body.Items[0].ID != eventID["remote-title"] {
		t.Fatalf("assignment or tombstone changed on retry: %+v", inbox.Body)
	}

	commit("watchlist", nil, nil, []collect.WatchlistObservation{{ExternalProfileKey: "lounge", TitleID: "remote-title"}})
	h.must(http.MethodGet, base+"/library/remote-title", "", http.StatusNotFound, nil)
	h.must(http.MethodPut, base+"/library/unrelated-title", `{"favorite":true,"notes":"keep"}`, http.StatusOK, nil)
	var watchlist ProviderWatchlistOutput
	path := base + "/provider-watchlist"
	h.must(http.MethodGet, path, "", http.StatusOK, &watchlist.Body)
	if len(watchlist.Body.Items) != 1 || watchlist.Body.Items[0].InWatchlist {
		t.Fatalf("unexpected provider watchlist: %+v", watchlist.Body)
	}
	promote := "/" + watchlist.Body.Items[0].ID + "/promote"
	lockedSession := h.newSession()
	lockedSession.must(http.MethodGet, path, "", http.StatusForbidden, nil)
	lockedSession.must(http.MethodPost, path+promote, "", http.StatusForbidden, nil)
	h.must(http.MethodPost, "/api/profiles/"+otherProfile.ID+"/provider-watchlist"+promote, "", http.StatusNotFound, nil)
	h.must(http.MethodPost, path+promote, "", http.StatusNoContent, nil)
	h.must(http.MethodPost, path+promote, "", http.StatusNoContent, nil)
	var item LibraryItemDTO
	h.must(http.MethodGet, base+"/library/remote-title", "", http.StatusOK, &item)
	if !item.InWatchlist {
		t.Fatalf("promoted title absent from canonical watchlist: %+v", item)
	}
	h.must(http.MethodGet, base+"/library/unrelated-title", "", http.StatusOK, &item)
	if !item.Favorite || item.Notes != "keep" {
		t.Fatalf("promotion mutated unrelated title: %+v", item)
	}
}

type testBrowserRuntime func(context.Context, string, collect.CollectInput) (collect.CollectionResult, error)

func (runtime testBrowserRuntime) Run(ctx context.Context, id string, input collect.CollectInput) (collect.CollectionResult, error) {
	return runtime(ctx, id, input)
}

func TestManualSyncAndConfirmRemoval(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	var records []json.RawMessage
	status := collect.StatusComplete
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time { return now }
		opts.SyncRuntime = func(conn sqlc.Connection) collect.BrowserRuntime {
			if conn.BrowserProfileRef != "dedicated" {
				return nil
			}
			return testBrowserRuntime(func(_ context.Context, script string, input collect.CollectInput) (collect.CollectionResult, error) {
				if script != "netflix:watchlist" || input.Capability != collect.CapabilityWatchlist {
					t.Fatalf("unexpected manual collection request: %s %+v", script, input)
				}
				return collect.CollectionResult{
					Status: status, Records: records, ObservedAt: now,
					Assertion:       collect.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://www.netflix.com/browse/my-list"},
					ProviderProfile: &collect.ProviderProfileObservation{ExternalProfileKey: "main", DisplayName: "Main"},
				}, nil
			})
		}
	})
	h := &libHarness{t: t, srv: srv}
	h.cookie, h.csrf = loginTestSession(t, srv, password)
	profile := h.profile("Alex", "2580")
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("movie-%d", i)
		h.seedTitle(id, "movie", id, "", false)
		records = append(records, json.RawMessage(fmt.Sprintf(`{"title_id":%q}`, id)))
	}
	var conn ConnectionDTO
	h.must(http.MethodPost, "/api/connections",
		`{"provider_id":"netflix","adapter":"aside","enabled":true,"browser_profile_ref":"dedicated","enabled_capabilities":["watchlist"]}`,
		http.StatusCreated, &conn)
	path := "/api/connections/" + conn.ID
	var sync ManualSyncOutput
	h.must(http.MethodPost, path+"/sync", "", http.StatusOK, &sync.Body)
	if len(sync.Body.Runs) != 1 || sync.Body.Runs[0].Counts["watchlist_upserted"] != 6 {
		t.Fatalf("first sync result = %+v", sync.Body)
	}
	var profiles ConnectionProfilesOutput
	h.must(http.MethodGet, path+"/profiles", "", http.StatusOK, &profiles.Body)
	h.must(http.MethodPost, "/api/profiles/"+profile.ID+"/select", `{"pin":"2580"}`, http.StatusOK, nil)
	h.must(http.MethodPatch, path+"/profiles/"+profiles.Body.Profiles[0].ID, fmt.Sprintf(`{"profile_id":%q}`, profile.ID), http.StatusOK, nil)
	records = records[:2]
	h.must(http.MethodPost, path+"/sync", "", http.StatusOK, &sync.Body)
	run := sync.Body.Runs[0]
	if run.Status != "partial" || !run.RemovalPending || run.Counts["watchlist_pending"] != 4 {
		t.Fatalf("proposal run = %+v", run)
	}
	h.must(http.MethodPost, path+"/sync", "", http.StatusConflict, nil)
	var details SyncRunDTO
	h.must(http.MethodGet, "/api/sync-runs/"+run.ID, "", http.StatusOK, &details)
	if len(details.Warnings) != 1 || details.Warnings[0] != collect.MassDropWarning {
		t.Fatalf("proposal diagnostics = %+v", details)
	}
	if len(details.ProposedRemovals) != 4 || details.ProposedRemovals[0].Title != "movie-2" ||
		details.ProposedRemovals[0].ProviderProfile != "Main" || details.ProposedRemovals[0].Type != "movie" || details.LockedRemovalCount != 0 {
		t.Fatalf("unlocked preview = %+v", details)
	}
	h.must(http.MethodPatch, path, `{"circuit_action":"confirm","run_id":"outdated-proposal"}`, http.StatusConflict, nil)
	confirm := fmt.Sprintf(`{"circuit_action":"confirm","run_id":%q}`, run.ID)
	lockedSession := h.newSession()
	lockedSession.must(http.MethodGet, "/api/sync-runs/"+run.ID, "", http.StatusOK, &details)
	if len(details.ProposedRemovals) != 0 || details.LockedRemovalCount != 4 {
		t.Fatalf("locked preview exposed titles or profiles: %+v", details)
	}
	lockedSession.must(http.MethodPatch, path, confirm, http.StatusForbidden, nil)
	h.must(http.MethodPatch, path, confirm, http.StatusOK, &conn)
	if conn.PendingRemovalRunID != "" || conn.HealthState != "unknown" {
		t.Fatalf("confirmed connection = %+v", conn)
	}
	var list ProviderWatchlistOutput
	h.must(http.MethodGet, "/api/profiles/"+profile.ID+"/provider-watchlist", "", http.StatusOK, &list.Body)
	if len(list.Body.Items) != 2 {
		t.Fatalf("watchlist after confirmation = %+v", list.Body)
	}

	for _, observation := range []struct {
		records []json.RawMessage
		status  collect.CollectionStatus
		health  string
		result  string
	}{
		{[]json.RawMessage{json.RawMessage("null")}, collect.StatusComplete, "degraded", "failed"},
		{[]json.RawMessage{}, collect.StatusAuthRequired, "auth_required", "auth_required"},
	} {
		records, status = observation.records, observation.status
		h.must(http.MethodPost, path+"/sync", "", http.StatusOK, &sync.Body)
		if sync.Body.Runs[0].Status != observation.result || sync.Body.Runs[0].Counts["watchlist_removed"] != 0 {
			t.Fatalf("failure sync result = %+v", sync.Body)
		}
		row, err := srv.db.ReadQueries().GetConnection(context.Background(), conn.ID)
		if err != nil || row.HealthState != observation.health {
			t.Fatalf("connection health = %q, %v, want %q", row.HealthState, err, observation.health)
		}
		h.must(http.MethodGet, "/api/profiles/"+profile.ID+"/provider-watchlist", "", http.StatusOK, &list.Body)
		if len(list.Body.Items) != 2 {
			t.Fatalf("failure changed active watchlist: %+v", list.Body)
		}
	}
	h.must(http.MethodPatch, path, `{"enabled":false}`, http.StatusOK, nil)
	h.must(http.MethodPost, path+"/sync", "", http.StatusConflict, nil)
}
