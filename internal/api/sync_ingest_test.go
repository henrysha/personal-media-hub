package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	syncpkg "github.com/henrysha/personal-media-hub/internal/sync"
)

func seedSyncConnectionForAPI(t *testing.T, srv *Server, now time.Time) (string, string) {
	t.Helper()
	ctx := context.Background()
	nowStr := now.UTC().Format(time.RFC3339)
	const connID = "conn_api_netflix"
	const titleID = "title_api_squid"

	if err := srv.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		_, err := q.CreateConnection(ctx, sqlc.CreateConnectionParams{
			ID:                connID,
			ProviderID:        "netflix",
			Adapter:           "remote_push",
			Enabled:           1,
			BrowserProfileRef: "mac-aside",
			LeaseToken:        0,
			HealthState:       "unknown",
			CreatedAt:         nowStr,
			UpdatedAt:         nowStr,
		})
		if err == nil {
			_, err = q.SetConnectionCapabilities(ctx, sqlc.SetConnectionCapabilitiesParams{
				ID: connID, EnabledCapabilities: `["watchlist","progress"]`,
			})
		}
		return err
	}); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	if _, err := srv.db.Write().ExecContext(ctx,
		`INSERT INTO media_titles (id, type, title, original_title, original_language, metadata_json, fetched_at) VALUES (?, 'tv', 'Squid Game', '오징어 게임', 'ko', '{}', ?)`,
		titleID, nowStr,
	); err != nil {
		t.Fatalf("seed media_title: %v", err)
	}
	return connID, titleID
}

func TestInternalSyncResults_HMACAuthMatrixAndHTTPSyncSink(t *testing.T) {
	const ingestToken = "test-sync-ingest-token-with-sufficient-entropy-1234"
	currentTime := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	clock := func() time.Time { return currentTime }

	t.Run("unconfigured SYNC_INGEST_TOKEN returns 401", func(t *testing.T) {
		srv, _ := newTestServer(t, func(opts *ServerOptions) {
			opts.SyncIngestToken = ""
			opts.Now = clock
		})
		req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncResultsPath, `{}`)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	srv, _ := newTestServer(t, func(opts *ServerOptions) {
		opts.SyncIngestToken = ingestToken
		opts.Now = clock
	})
	connID, titleID := seedSyncConnectionForAPI(t, srv, currentTime)

	leases := syncpkg.NewLeaseManager(srv.db, clock)
	fenceA, _, err := leases.Acquire(context.Background(), connID, "mac-worker-1", 60*time.Second)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	makePayload := func(fence syncpkg.LeaseFence) []byte {
		b, err := json.Marshal(syncpkg.SyncIngestRequest{
			Fence: fence,
			Batch: syncpkg.ValidatedBatch{
				SyncRunID:    "api-run",
				Capability:   syncpkg.CapabilityWatchlist,
				StartedAt:    currentTime.Add(-10 * time.Second),
				FinishedAt:   currentTime,
				Status:       syncpkg.StatusComplete,
				Assertion:    &syncpkg.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com/list"},
				ReleaseLease: true,
				ProviderProfiles: []syncpkg.ProviderProfileObservation{
					{ExternalProfileKey: "main", DisplayName: "Main"},
				},
				StagedRecords: []syncpkg.StagedObservation{
					{SourceKey: "item-1", ExternalProfileKey: "main", SanitizedPayloadJSON: json.RawMessage(`{"title":"Squid Game"}`)},
				},
				WatchlistItems: []syncpkg.WatchlistObservation{
					{ExternalProfileKey: "main", TitleID: titleID, ExternalItemKey: "81040344"},
				},
			},
		})
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		return b
	}

	t.Run("missing signature returns 401", func(t *testing.T) {
		req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncResultsPath, string(makePayload(fenceA)))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("bad signature returns 401", func(t *testing.T) {
		body := makePayload(fenceA)
		ts, _, _ := syncpkg.SignSyncRequest(ingestToken, currentTime, http.MethodPost, syncpkg.InternalSyncResultsPath, body)
		req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncResultsPath, string(body))
		req.Header.Set(syncpkg.HeaderSyncTimestamp, ts)
		req.Header.Set(syncpkg.HeaderSyncSignature, "sha256="+strings.Repeat("0", 64))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("expired timestamp returns 401", func(t *testing.T) {
		body := makePayload(fenceA)
		oldTS := currentTime.Add(-10 * time.Minute)
		ts, sig, _ := syncpkg.SignSyncRequest(ingestToken, oldTS, http.MethodPost, syncpkg.InternalSyncResultsPath, body)
		req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncResultsPath, string(body))
		req.Header.Set(syncpkg.HeaderSyncTimestamp, ts)
		req.Header.Set(syncpkg.HeaderSyncSignature, sig)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("DNS rebinding Host header still blocked with 403", func(t *testing.T) {
		body := makePayload(fenceA)
		ts, sig, _ := syncpkg.SignSyncRequest(ingestToken, currentTime, http.MethodPost, syncpkg.InternalSyncResultsPath, body)
		req := httptest.NewRequest(http.MethodPost, syncpkg.InternalSyncResultsPath, bytes.NewReader(body))
		req.Host = "evil.example:8080"
		req.Header.Set(syncpkg.HeaderSyncTimestamp, ts)
		req.Header.Set(syncpkg.HeaderSyncSignature, sig)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
	})

	t.Run("GET method is not exempt from session auth", func(t *testing.T) {
		req := newLocalRequest(http.MethodGet, syncpkg.InternalSyncResultsPath, "")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("signed disabled and mixed capabilities are rejected without writes", func(t *testing.T) {
		ctx := context.Background()
		before, err := srv.db.ReadQueries().GetConnection(ctx, connID)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			capability syncpkg.Capability
			status     int
		}{
			{syncpkg.CapabilityHistory, http.StatusConflict},
			{syncpkg.CapabilityProgress, http.StatusUnprocessableEntity},
		} {
			var payload syncpkg.SyncIngestRequest
			if err := json.Unmarshal(makePayload(fenceA), &payload); err != nil {
				t.Fatal(err)
			}
			payload.Batch.Capability = tc.capability
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			ts, sig, err := syncpkg.SignSyncRequest(ingestToken, currentTime, http.MethodPost, syncpkg.InternalSyncResultsPath, body)
			if err != nil {
				t.Fatal(err)
			}
			req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncResultsPath, string(body))
			req.Header.Set(syncpkg.HeaderSyncTimestamp, ts)
			req.Header.Set(syncpkg.HeaderSyncSignature, sig)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("%s: status %d want %d (%s)", tc.capability, rec.Code, tc.status, rec.Body.String())
			}
		}
		var written int
		if err := srv.db.Read().QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM sync_runs) + (SELECT COUNT(*) FROM import_records) +
			(SELECT COUNT(*) FROM provider_profiles) + (SELECT COUNT(*) FROM provider_watchlist_items)`).Scan(&written); err != nil || written != 0 {
			t.Fatalf("rejected writes: %d, %v", written, err)
		}
		if after, err := srv.db.ReadQueries().GetConnection(ctx, connID); err != nil || after != before {
			t.Fatalf("rejected batches changed connection: %+v, %v", after, err)
		}
	})

	t.Run("HTTPSyncSink retries and sleep/wake fencing", func(t *testing.T) {
		dropSuccess := false
		errResponseLost := errors.New("sync commit response lost")
		// Use a custom RoundTripper that routes directly to srv.Handler() with Host=127.0.0.1:8080.
		httpClient := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				req.Host = "127.0.0.1:8080"
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				if dropSuccess && rec.Code == http.StatusOK {
					dropSuccess = false
					return nil, errResponseLost
				}
				return rec.Result(), nil
			}),
		}

		httpSink, err := syncpkg.NewHTTPSyncSink(syncpkg.HTTPSyncSinkOptions{
			EndpointURL: "http://127.0.0.1:8080",
			IngestToken: ingestToken,
			HTTPClient:  httpClient,
			Now:         clock,
		})
		if err != nil {
			t.Fatalf("NewHTTPSyncSink: %v", err)
		}

		// Simulate sleep/wake: clock advances past fenceA TTL, worker-2 acquires token=2.
		currentTime = currentTime.Add(120 * time.Second)
		fenceB, _, err := leases.Acquire(context.Background(), connID, "mac-worker-2", 60*time.Second)
		if err != nil {
			t.Fatalf("Acquire worker-2: %v", err)
		}
		if fenceB.LeaseToken != 2 {
			t.Fatalf("fenceB.LeaseToken = %d, want 2", fenceB.LeaseToken)
		}

		batch := syncpkg.ValidatedBatch{
			SyncRunID:    "api-run",
			Capability:   syncpkg.CapabilityWatchlist,
			StartedAt:    currentTime.Add(-5 * time.Second),
			FinishedAt:   currentTime,
			Status:       syncpkg.StatusComplete,
			Assertion:    &syncpkg.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com/list"},
			ReleaseLease: true,
			ProviderProfiles: []syncpkg.ProviderProfileObservation{
				{ExternalProfileKey: "main", DisplayName: "Main"},
			},
			StagedRecords: []syncpkg.StagedObservation{
				{SourceKey: "item-1", ExternalProfileKey: "main", SanitizedPayloadJSON: json.RawMessage(`{"title":"Squid Game"}`)},
			},
			WatchlistItems: []syncpkg.WatchlistObservation{
				{ExternalProfileKey: "main", TitleID: titleID, ExternalItemKey: "81040344"},
			},
		}

		// Stale fenceA -> 409 Conflict / ErrLeaseFenced + zero writes.
		if _, err := httpSink.Commit(context.Background(), fenceA, batch); !errors.Is(err, syncpkg.ErrLeaseFenced) {
			t.Fatalf("stale HTTPSyncSink.Commit err = %v, want ErrLeaseFenced", err)
		}
		var runCount int
		if err := srv.db.Read().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM sync_runs`).Scan(&runCount); err != nil {
			t.Fatal(err)
		}
		if runCount != 0 {
			t.Fatalf("expected 0 sync_runs after stale HTTPSyncSink commit, got %d", runCount)
		}

		// Drop the first successful response after the server commits and releases.
		dropSuccess = true
		if _, err := httpSink.Commit(context.Background(), fenceB, batch); !errors.Is(err, errResponseLost) {
			t.Fatalf("first HTTPSyncSink commit error = %v, want %v", err, errResponseLost)
		}
		currentTime = currentTime.Add(2 * time.Minute)
		summary, err := httpSink.Commit(context.Background(), fenceB, batch)
		if err != nil {
			t.Fatalf("HTTPSyncSink retry after release: %v", err)
		}
		if summary.SyncRunID != batch.SyncRunID || summary.LeaseToken != 2 || !summary.LeaseReleased || summary.WatchlistUpserted != 1 ||
			summary.RecordsStaged != 1 || summary.SnapshotsInserted != 0 {
			t.Fatalf("unexpected summary: %+v", summary)
		}
		newRun := batch
		newRun.SyncRunID = "api-run-after-release"
		changedBatch := batch
		changedBatch.Status = syncpkg.StatusPartial
		wrongOwner := fenceB
		wrongOwner.LeaseOwner = fenceA.LeaseOwner
		for _, tc := range []struct {
			name  string
			fence syncpkg.LeaseFence
			batch syncpkg.ValidatedBatch
		}{
			{"new run", fenceB, newRun},
			{"changed payload", fenceB, changedBatch},
			{"mismatched owner", wrongOwner, batch},
			{"stale token", fenceA, batch},
		} {
			got, err := httpSink.Commit(context.Background(), tc.fence, tc.batch)
			if !errors.Is(err, syncpkg.ErrLeaseFenced) || got != (syncpkg.CommitSummary{}) {
				t.Errorf("%s: HTTPSyncSink.Commit = %+v, %v, want no summary and ErrLeaseFenced", tc.name, got, err)
			}
		}
		newFence, _, err := leases.Acquire(context.Background(), connID, fenceB.LeaseOwner, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := httpSink.Commit(context.Background(), newFence, batch); !errors.Is(err, syncpkg.ErrSyncRunConflict) {
			t.Fatalf("same run with new active fence err = %v, want ErrSyncRunConflict", err)
		}
		for _, table := range []string{"sync_runs", "import_records", "provider_watchlist_items"} {
			var count int
			if err := srv.db.Read().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil || count != 1 {
				t.Fatalf("%s count after retry = %d, err = %v, want 1", table, count, err)
			}
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestInternalSyncResults_RejectsLegacyRetirementOverHTTP(t *testing.T) {
	const ingestToken = "test-sync-ingest-token-with-sufficient-entropy-1234"
	currentTime := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	clock := func() time.Time { return currentTime }

	srv, _ := newTestServer(t, func(opts *ServerOptions) {
		opts.SyncIngestToken = ingestToken
		opts.Now = clock
	})
	connID, _ := seedSyncConnectionForAPI(t, srv, currentTime)
	stamp := currentTime.Format(time.RFC3339)
	if _, err := srv.db.Write().ExecContext(context.Background(), `
		INSERT INTO provider_profiles (id, connection_id, external_profile_key, display_name, is_kids, is_shared, created_at, updated_at)
		VALUES ('pp-legacy', ?, 'name:Profile A', 'Profile A', 0, 0, ?, ?)
	`, connID, stamp, stamp); err != nil {
		t.Fatal(err)
	}

	leases := syncpkg.NewLeaseManager(srv.db, clock)
	fence, _, err := leases.Acquire(context.Background(), connID, "remote-worker", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// 1. An HTTP ingest payload attempting to pass retired_legacy_profile_key must be rejected (400).
	forgedBody, err := json.Marshal(map[string]any{
		"fence": fence,
		"batch": map[string]any{
			"sync_run_id":                "http-forged-retire",
			"capability":                 "watchlist",
			"started_at":                 currentTime.Add(-time.Second),
			"finished_at":                currentTime,
			"status":                     "partial",
			"snapshot_profile_key":       "id:durable-001",
			"retired_legacy_profile_key": "name:Profile A",
			"assertion": map[string]any{
				"authenticated_marker_seen": true,
				"observed_url":              "https://tv.apple.com/",
			},
			"provider_profiles": []map[string]any{
				{"external_profile_key": "id:durable-001", "display_name": "Profile A"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := newLocalRequest(http.MethodPost, syncpkg.InternalSyncResultsPath, string(forgedBody))
	ts, sig, err := syncpkg.SignSyncRequest(ingestToken, currentTime, http.MethodPost, syncpkg.InternalSyncResultsPath, forgedBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(syncpkg.HeaderSyncTimestamp, ts)
	req.Header.Set(syncpkg.HeaderSyncSignature, sig)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("forged retired_legacy_profile_key status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// 2. A valid HTTP ingest payload upserting a same-name durable profile must still leave name:Profile A un-retired.
	validBody, err := json.Marshal(syncpkg.SyncIngestRequest{
		Fence: fence,
		Batch: syncpkg.ValidatedBatch{
			SyncRunID:          "http-valid-same-name",
			Capability:         syncpkg.CapabilityWatchlist,
			StartedAt:          currentTime.Add(-time.Second),
			FinishedAt:         currentTime,
			Status:             syncpkg.StatusPartial,
			SnapshotProfileKey: "id:durable-001",
			Assertion:          &syncpkg.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://tv.apple.com/"},
			ProviderProfiles:   []syncpkg.ProviderProfileObservation{{ExternalProfileKey: "id:durable-001", DisplayName: "Profile A"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req2 := newLocalRequest(http.MethodPost, syncpkg.InternalSyncResultsPath, string(validBody))
	ts2, sig2, err := syncpkg.SignSyncRequest(ingestToken, currentTime, http.MethodPost, syncpkg.InternalSyncResultsPath, validBody)
	if err != nil {
		t.Fatal(err)
	}
	req2.Header.Set(syncpkg.HeaderSyncTimestamp, ts2)
	req2.Header.Set(syncpkg.HeaderSyncSignature, sig2)
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("valid HTTP ingest status = %d, want 200 (body=%s)", rec2.Code, rec2.Body.String())
	}

	var superseded sql.NullString
	if err := srv.db.Read().QueryRowContext(context.Background(),
		"SELECT superseded_by_profile_key FROM provider_profiles WHERE id = 'pp-legacy'",
	).Scan(&superseded); err != nil {
		t.Fatal(err)
	}
	if superseded.Valid {
		t.Fatalf("HTTP ingest unexpectedly retired legacy profile: %+v", superseded)
	}
}
