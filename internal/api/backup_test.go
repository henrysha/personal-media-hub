package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/backup"
	syncpkg "github.com/henrysha/personal-media-hub/internal/sync"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

var syncArchiveTableNames = []string{
	"connections", "provider_profiles", "sync_runs", "playback_snapshots", "provider_watchlist_items",
}

func TestBackupExportRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	source := newLibHarness(t)
	member := source.profile("Alex", "")
	var household ProfileDTO
	source.must("POST", "/api/profiles", `{"name":"Family","kind":"household","member_profile_ids":["`+member.ID+`"]}`, 201, &household)
	seedArchiveData(t, source, member.ID)

	// Use the pre-Phase-3 v1 shape with populated import_records and watch_events.
	legacy, err := backup.Export(ctx, source.srv.db.Read(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range syncArchiveTableNames {
		delete(legacy.Tables, table)
	}
	for _, table := range []string{"import_records", "watch_events"} {
		for _, row := range legacy.Tables[table] {
			delete(row, "provider_profile_id")
			delete(row, "sync_run_id")
		}
	}
	legacyJSON, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	connID, titleID := seedSyncConnectionForAPI(t, source.srv, now)
	leases := syncpkg.NewLeaseManager(source.srv.db, clock)
	fence, _, err := leases.Acquire(ctx, connID, "archive-test-worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	const runID = "archive-sync-run"
	sink := syncpkg.NewLocalDBSyncSink(source.srv.db, clock)
	if _, err := sink.Commit(ctx, fence, syncpkg.ValidatedBatch{
		SyncRunID: "archive-complete-watchlist", Capability: syncpkg.CapabilityWatchlist,
		StartedAt: now, FinishedAt: now, Status: syncpkg.StatusComplete, SnapshotProfileKey: "main",
		Assertion: &syncpkg.PageAssertion{
			AuthenticatedMarkerSeen: true, EmptyStateSentinelSeen: true, ObservedURL: "https://example.com/list",
		},
		ProviderProfiles: []syncpkg.ProviderProfileObservation{{ExternalProfileKey: "main"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Commit(ctx, fence, syncpkg.ValidatedBatch{
		SyncRunID: runID, Capability: syncpkg.CapabilityWatchlist,
		StartedAt: now, FinishedAt: now, Status: syncpkg.StatusComplete,
		Assertion:        &syncpkg.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com/list"},
		ProviderProfiles: []syncpkg.ProviderProfileObservation{{ExternalProfileKey: "main"}},
		StagedRecords:    []syncpkg.StagedObservation{{SourceKey: "item", ExternalProfileKey: "main", SanitizedPayloadJSON: json.RawMessage(`{"item":true}`)}},
		WatchlistItems:   []syncpkg.WatchlistObservation{{ExternalProfileKey: "main", TitleID: titleID}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Commit(ctx, fence, syncpkg.ValidatedBatch{
		SyncRunID: "archive-progress-run", Capability: syncpkg.CapabilityProgress,
		StartedAt: now, FinishedAt: now, Status: syncpkg.StatusComplete,
		Assertion:         &syncpkg.PageAssertion{AuthenticatedMarkerSeen: true, ObservedURL: "https://example.com/progress"},
		PlaybackSnapshots: []syncpkg.PlaybackSnapshotObservation{{ExternalProfileKey: "main", TitleID: titleID}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := source.srv.db.Write().ExecContext(ctx, `
		INSERT INTO watch_events (id, provider_profile_id, title_id, provider_id, import_record_id, sync_run_id, source, watched_date, created_at)
		SELECT 'sync-event', provider_profile_id, ?, 'netflix', id, sync_run_id, 'sync', '2026-12-03', created_at
		FROM import_records WHERE sync_run_id = ?`, titleID, runID); err != nil {
		t.Fatal(err)
	}
	if err := source.srv.db.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE provider_profiles SET is_shared = 1 WHERE connection_id = ?", connID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE sync_runs SET status = 'partial', proposed_removals_json = (
				SELECT json_group_array(json_object('id', id, 'previous_run_id', last_sync_run_id))
				FROM provider_watchlist_items WHERE last_sync_run_id = ?
			) WHERE id = ?`, runID, runID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			UPDATE connections SET enabled_capabilities = '["watchlist"]', pending_removal_run_id = ?,
				health_state = 'circuit_open' WHERE id = ?`, runID, connID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var manual backup.SnapshotInfo
	const readBackupID = "SELECT json_extract(value_json, '$') FROM settings WHERE key = 'backup_instance_id'"
	var sourceBackupID string
	if err := source.srv.db.Read().QueryRowContext(ctx, readBackupID).Scan(&sourceBackupID); err != nil || sourceBackupID == "" {
		t.Fatalf("read source backup identity: %v", err)
	}
	source.must("POST", "/api/backups", "", 201, &manual)
	if !strings.HasSuffix(manual.Filename, "-"+sourceBackupID+".sqlite") {
		t.Fatalf("manual snapshot used the wrong backup identity: %s", manual.Filename)
	}
	var list struct {
		backup.ScheduleStatus
		Snapshots []backup.SnapshotInfo `json:"snapshots"`
	}
	response := source.do("GET", "/api/backups", "")
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil || response.Code != 200 ||
		response.Header().Get("Cache-Control") != "no-store" || strings.Contains(response.Body.String(), source.srv.snapshotsDirectory()) {
		t.Fatalf("backup list status %d, headers %v, body %s, error %v", response.Code, response.Header(), response.Body, err)
	}
	if len(list.Snapshots) != 1 || list.Snapshots[0].Filename != manual.Filename || list.Snapshots[0].Kind != backup.KindSQLite ||
		manual.SHA256 == "" || list.LastStatus != "ok" || list.LastBackupAt == nil || !list.LastBackupAt.Equal(manual.CreatedAt) {
		t.Fatalf("unexpected snapshot metadata: %+v and %+v", manual, list.Snapshots)
	}

	exported := source.do("GET", "/api/export", "")
	if exported.Code != 200 || exported.Header().Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(exported.Header().Get("Content-Disposition"), "attachment;") ||
		exported.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("invalid export response: status %d, headers %v", exported.Code, exported.Header())
	}
	var archive struct {
		Tables map[string]json.RawMessage `json:"tables"`
	}
	if err := json.Unmarshal(exported.Body.Bytes(), &archive); err != nil || len(archive.Tables) != 21 {
		t.Fatalf("export tables = %d, error %v", len(archive.Tables), err)
	}
	for name, rows := range archive.Tables {
		if string(rows) == "[]" {
			t.Errorf("fixture did not populate %s", name)
		}
	}
	for _, excluded := range []string{`"sessions"`, `"pin_hash"`, `"token_hash"`, `"availability"`, `"lease_owner"`, `"lease_expires_at"`, fence.LeaseOwner, testAuthSecret, source.cookie.Value, "backup_instance_id", sourceBackupID} {
		if strings.Contains(exported.Body.String(), excluded) {
			t.Errorf("export contains excluded value %q", excluded)
		}
	}
	if !bytes.Contains(archive.Tables["provider_profiles"], []byte(`"last_complete_watchlist_at":"2026-12-03T12:00:00Z"`)) ||
		!bytes.Contains(archive.Tables["provider_profiles"], []byte(`"last_complete_watchlist_lease_token":1`)) ||
		!bytes.Contains(archive.Tables["provider_profiles"], []byte(`"last_complete_watchlist_commit_seq":1`)) {
		t.Fatal("archive omitted the authoritative watchlist ordering")
	}
	if !bytes.Contains(archive.Tables["subscription_price_periods"], []byte("9007199254740993")) {
		t.Fatal("amount_minor lost integer precision")
	}

	dest := newLibHarness(t)
	var destinationBackupID string
	if err := dest.srv.db.Read().QueryRowContext(ctx, readBackupID).Scan(&destinationBackupID); err != nil || destinationBackupID == "" || destinationBackupID == sourceBackupID {
		t.Fatalf("read unique destination backup identity: %v", err)
	}
	var output RestoreOutput
	dest.must("POST", "/api/restore", exported.Body.String(), 200, &output)
	snapshot := output.PreRestoreBackup
	if !strings.HasPrefix(snapshot.Filename, "pre-restore-") || !strings.HasSuffix(snapshot.Filename, "-"+destinationBackupID+".sqlite") || snapshot.SHA256 == "" {
		t.Fatalf("unexpected pre-restore backup metadata: %+v", snapshot)
	}
	var restoredBackupID string
	if err := dest.srv.db.Read().QueryRowContext(ctx, readBackupID).Scan(&restoredBackupID); err != nil || restoredBackupID != destinationBackupID {
		t.Fatalf("HTTP restore changed the destination backup identity: %v", err)
	}
	path := filepath.Join(dest.srv.snapshotsDirectory(), snapshot.Filename)
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 || st.Size() != snapshot.SizeBytes {
		t.Fatalf("pre-restore snapshot file = %v, error %v", st, err)
	}
	previous, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	var count int
	if err := previous.QueryRowContext(ctx, "SELECT count(*) FROM profiles").Scan(&count); err != nil || count != 0 {
		t.Fatalf("pre-restore snapshot already includes restored profiles: %d, error %v", count, err)
	}

	var restored struct {
		Tables map[string]json.RawMessage `json:"tables"`
	}
	dest.must("GET", "/api/export", "", 200, &restored)
	for table, rows := range archive.Tables {
		if !bytes.Equal(rows, restored.Tables[table]) {
			t.Errorf("round-trip %s differs\nsource: %s\nrestore: %s", table, rows, restored.Tables[table])
		}
	}
	var lastSequence int64
	if err := dest.srv.db.Read().QueryRowContext(ctx, "SELECT last_value FROM sync_commit_sequence").Scan(&lastSequence); err != nil || lastSequence != 3 {
		t.Fatalf("restored sync sequence = %d, %v, want 3", lastSequence, err)
	}
	var sessions int
	if err := dest.srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM sessions").Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("destination sessions: count %d, error %v", sessions, err)
	}
	var orphanCount int
	if err := dest.srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&orphanCount); err != nil || orphanCount != 0 {
		t.Fatalf("post-restore foreign_key_check rows = %d, error %v", orphanCount, err)
	}
	conn, err := dest.srv.db.ReadQueries().GetConnection(ctx, connID)
	if err != nil || conn.LeaseOwner.Valid || conn.LeaseExpiresAt.Valid || conn.LeaseToken != fence.LeaseToken ||
		conn.PendingRemovalRunID.String != runID || conn.EnabledCapabilities != `["watchlist"]` {
		t.Fatalf("restored connection lease state = %+v, err = %v", conn, err)
	}
	for _, terms := range []string{"Squid Game", "오징어 게임"} {
		result := dest.do("GET", "/api/search?local_only=true&q="+url.QueryEscape(terms), "")
		if result.Code != 200 || !strings.Contains(result.Body.String(), "7bd0d067-0073-41f7-a82b-326ecd2e1203") {
			t.Fatalf("post-restore search %q: %d %s", terms, result.Code, result.Body)
		}
	}

	// Restore the older v1 shape over a DB that already has sync rows.
	dest.must("POST", "/api/restore", string(legacyJSON), 200, &output)
	if err := dest.srv.db.Read().QueryRowContext(ctx, "SELECT last_value FROM sync_commit_sequence").Scan(&lastSequence); err != nil || lastSequence != 3 {
		t.Fatalf("in-place restore rewound sync sequence to %d, %v", lastSequence, err)
	}
	for _, table := range syncArchiveTableNames {
		if err := dest.srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("legacy restore %s count = %d, err = %v, want 0", table, count, err)
		}
	}
	if err := dest.srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM import_records WHERE import_job_id = 'j'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("legacy restore file-import records = %d, err = %v, want 1", count, err)
	}
	if err := dest.srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&orphanCount); err != nil || orphanCount != 0 {
		t.Fatalf("legacy restore foreign_key_check rows = %d, err = %v", orphanCount, err)
	}
}

func seedArchiveData(t *testing.T, h *libHarness, profile string) {
	t.Helper()
	ctx := context.Background()
	const title = "7bd0d067-0073-41f7-a82b-326ecd2e1203"
	const episode = "7bd0d067-0073-41f7-a82b-326ecd2e1204"
	const stamp = "2026-03-03T08:09:10.123456789Z"
	if err := h.srv.db.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, entry := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO media_titles (id,type,title,original_title,original_language,fetched_at) VALUES (?,'tv','Squid Game','오징어 게임','ko',?)`, []any{title, stamp}},
			{`INSERT INTO media_title_aliases (id,title_id,alias,normalized_alias) VALUES (41,?,'Squid Game','squid game'),(82,?,'오징어 게임','오징어 게임')`, []any{title, title}},
			{`INSERT INTO episodes (id,title_id,season_number,episode_number) VALUES (?,?,1,1)`, []any{episode, title}},
			{`INSERT INTO external_ids (id,namespace,external_id,entity_type,episode_id,confidence) VALUES ('x','fixture','x1','episode',?,0.9)`, []any{episode}},
			{`INSERT INTO library_entries (profile_id,title_id,watchlist,created_at,updated_at) VALUES (?,?,1,?,?)`, []any{profile, title, stamp, stamp}},
			{`INSERT INTO provider_tmdb_mappings VALUES ('netflix','KR',881,'standard',1)`, nil},
			{`INSERT INTO availability (id,title_id,provider_id,tmdb_provider_id,region,offer_type,observed_at,expires_at) VALUES ('transient',?,'netflix',8,'US','flatrate',?,?)`, []any{title, stamp, stamp}},
			{`INSERT INTO subscriptions (id,name,billing_interval,started_on,must_keep,created_at,updated_at) VALUES ('s','Family plan','monthly','2025-01-01',1,?,?)`, []any{stamp, stamp}},
			{`INSERT INTO subscription_price_periods VALUES ('old','s','USD',800,1.24,'2025-01-01','2026-03-02',?), ('new','s','USD',9007199254740993,1.34,'2026-03-03',NULL,?)`, []any{stamp, stamp}},
			{`INSERT INTO subscription_entitlements VALUES ('s','netflix','standard',1.5)`, nil},
			{`INSERT INTO import_jobs (id,profile_id,format,source_sha256,date_order,status,created_at,completed_at) VALUES ('j',?,'netflix_csv_gdpr','fixture','YMD','completed',?,?)`, []any{profile, stamp, stamp}},
			{`INSERT INTO import_records (id,import_job_id,target_profile_id,source_key,payload_sha256,match_status,matched_title_id,matched_episode_id,created_at,resolved_at) VALUES ('r','j',?,'source','sha','matched',?,?,?,?)`, []any{profile, title, episode, stamp, stamp}},
			{`INSERT INTO watch_events (id,profile_id,title_id,episode_id,provider_id,source,watched_date,watched_at,created_at,voided_at) VALUES ('b',?,?,?,'netflix','correction','2026-03-03',?,?,?)`, []any{profile, title, episode, stamp, stamp, stamp}},
			{`INSERT INTO watch_events (id,profile_id,title_id,episode_id,provider_id,source,watched_date,created_at,superseded_by_id,import_record_id) VALUES ('a',?,?,?,'netflix','import','2026-03-02',?,'b','r')`, []any{profile, title, episode, stamp}},
			{`INSERT INTO settings VALUES ('timezone','"America/New_York"',?)`, []any{stamp}},
		} {
			if _, err := tx.ExecContext(ctx, entry.query, entry.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreRefreshesAvailabilityOnFirstOnlineLookup(t *testing.T) {
	const titleID = "restored-movie"
	const metadata = `{
		"availability_refreshed_at":{"US":"2026-06-15T11:00:00Z","KR":"2026-06-15T10:00:00Z"},
		"details_fetched":true,
		"metadata_refreshed_at":"2026-06-15T11:00:00Z",
		"overview":"Restored overview",
		"future_field":{"large_integer":9007199254740993}
	}`
	ctx := context.Background()
	source := newLibHarness(t)
	if _, err := source.srv.db.Write().ExecContext(ctx, `
		INSERT INTO media_titles (id, type, tmdb_id, title, fetched_at, metadata_json)
		VALUES (?, 'movie', 12345, 'Restored Movie', '2026-06-15T11:00:00Z', ?)`, titleID, metadata); err != nil {
		t.Fatal(err)
	}
	if _, err := source.srv.db.Write().ExecContext(ctx, `
		INSERT INTO availability (id,title_id,provider_id,tmdb_provider_id,region,offer_type,observed_at,expires_at)
		VALUES ('cached-offer',?,'netflix',8,'US','flatrate','2026-06-15T11:00:00Z','2026-06-16T11:00:00Z')
	`, titleID); err != nil {
		t.Fatal(err)
	}
	exported := source.do("GET", "/api/export", "")
	if exported.Code != 200 {
		t.Fatalf("export: %d %s", exported.Code, exported.Body)
	}

	var providerCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/3/movie/12345/watch/providers" {
			t.Errorf("unexpected TMDB request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		providerCalls.Add(1)
		_, _ = w.Write([]byte(`{"results":{"US":{"flatrate":[{"provider_id":8,"provider_name":"Netflix"}]}}}`))
	}))
	defer upstream.Close()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time { return now }
		opts.TMDBClient = tmdb.NewClient(tmdb.ClientOptions{ReadToken: "test-token", BaseURL: upstream.URL})
	})
	cookie, csrf := loginTestSession(t, srv, password)
	dest := &libHarness{t: t, srv: srv, cookie: cookie, csrf: csrf}
	dest.must("POST", "/api/restore", exported.Body.String(), 200, nil)
	var offers int
	if err := srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM availability").Scan(&offers); err != nil || offers != 0 {
		t.Fatalf("expected an empty restored offer cache, got %d offers: %v", offers, err)
	}

	title, err := srv.db.ReadQueries().GetMediaTitle(ctx, titleID)
	if err != nil {
		t.Fatal(err)
	}
	var original, restored map[string]json.RawMessage
	if err := json.Unmarshal([]byte(metadata), &original); err != nil {
		t.Fatal(err)
	}
	delete(original, "availability_refreshed_at")
	if err := json.Unmarshal([]byte(title.MetadataJson), &restored); err != nil {
		t.Fatal(err)
	}
	if len(original) != len(restored) {
		t.Fatalf("unexpected restored metadata: %s", title.MetadataJson)
	}
	for key, value := range original {
		if !bytes.Equal(value, restored[key]) {
			t.Errorf("restore changed metadata field %s from %s to %s", key, value, restored[key])
		}
	}
	var detail tmdb.TitleDetail
	dest.must("GET", "/api/titles/"+titleID+"?region=US", "", 200, &detail)
	if providerCalls.Load() != 1 || len(detail.Availability) != 1 || detail.Availability[0].ProviderID != "netflix" {
		t.Fatalf("post-restore lookup made %d provider calls and returned %+v", providerCalls.Load(), detail.Availability)
	}
	if detail.AvailabilityRefreshedAt == nil || *detail.AvailabilityRefreshedAt != now.Format(time.RFC3339) {
		t.Fatalf("post-restore availability freshness: %+v", detail)
	}
}

func TestRestoreRejectsCrossRowInconsistencies(t *testing.T) {
	ctx := context.Background()
	dest := newLibHarness(t)
	profile := dest.profile("Preserved profile", "")
	seedArchiveData(t, dest, profile.ID)
	dest.must("POST", "/api/profiles/"+profile.ID+"/select", "{}", 200, nil)
	type tablesOnly struct {
		Tables json.RawMessage `json:"tables"`
	}
	var before tablesOnly
	dest.must("GET", "/api/export", "", 200, &before)

	cases := []struct {
		name, mutation, detail string
	}{
		{"episode belongs to a different title", `
			INSERT INTO media_titles (id,type,title,fetched_at) VALUES ('other','tv','Other','2026-01-01T00:00:00Z');
			UPDATE episodes SET title_id = 'other';
		`, "episode_id must refer to an episode of the event's title"},
		{"replacement is not a correction", "UPDATE watch_events SET source = 'manual' WHERE id = 'b'", "distinct correction"},
		{"replacement belongs to a different viewing", "UPDATE watch_events SET episode_id = NULL WHERE id = 'a'", "same profile, title, and episode"},
		{"self-referencing correction", "UPDATE watch_events SET superseded_by_id = 'b' WHERE id = 'b'", "distinct correction"},
		{"correction cycle", "UPDATE watch_events SET source = 'correction' WHERE id = 'a'; UPDATE watch_events SET superseded_by_id = 'a' WHERE id = 'b'", "correction chain contains a cycle"},
		{"overlapping price dates", "UPDATE subscription_price_periods SET effective_to = '2026-03-03' WHERE id = 'old'", "price periods must not overlap"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := newLibHarness(t)
			member := source.profile("Invalid archive profile", "")
			seedArchiveData(t, source, member.ID)
			if _, err := source.srv.db.Write().ExecContext(ctx, tc.mutation); err != nil {
				t.Fatal(err)
			}
			var foreignKeyFailures int
			err := source.srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&foreignKeyFailures)
			if err != nil || foreignKeyFailures != 0 {
				t.Fatalf("test requires valid foreign keys, got %d failures: %v", foreignKeyFailures, err)
			}
			exported := source.do("GET", "/api/export", "")
			if exported.Code != 200 {
				t.Fatalf("export: %d %s", exported.Code, exported.Body)
			}
			rejected := dest.do("POST", "/api/restore", exported.Body.String())
			if rejected.Code != 400 || !strings.Contains(rejected.Body.String(), tc.detail) {
				t.Fatalf("restore: %d %s, want 400 with %q", rejected.Code, rejected.Body, tc.detail)
			}
			var after tablesOnly
			dest.must("GET", "/api/export", "", 200, &after)
			if !bytes.Equal(before.Tables, after.Tables) {
				t.Error("restore rejection changed the live household tables")
			}
			var activeProfile string
			err = dest.srv.db.Read().QueryRowContext(ctx, "SELECT active_profile_id FROM sessions").Scan(&activeProfile)
			if err != nil || activeProfile != profile.ID {
				t.Errorf("restore rejection changed the session's active profile: %q, error %v", activeProfile, err)
			}
			var offers int
			err = dest.srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM availability").Scan(&offers)
			if err != nil || offers != 1 {
				t.Errorf("restore rejection changed transient availability: %d offers, error %v", offers, err)
			}
			snapshots, err := backup.List(dest.srv.snapshotsDirectory())
			if err != nil || len(snapshots) != 0 {
				t.Errorf("restore rejection reached the live backup step: %v, error %v", snapshots, err)
			}
		})
	}
}

func TestRestoreRejectsInvalidPayloadsAndFailedBackup(t *testing.T) {
	h := newLibHarness(t)
	h.profile("Before restore", "")
	exported := h.do("GET", "/api/export", "")
	if exported.Code != 200 {
		t.Fatalf("export: %d %s", exported.Code, exported.Body.String())
	}
	valid := exported.Body.String()
	for _, route := range []struct {
		path string
		body string
	}{{"/api/backups", ""}, {"/api/restore", valid}} {
		for _, origin := range []string{"http://127.0.0.1:8080", "https://example.invalid"} {
			req := newLocalRequest("POST", route.path, route.body)
			req.AddCookie(h.cookie)
			req.Header.Set("Origin", origin)
			if origin != "http://127.0.0.1:8080" {
				req.Header.Set("X-CSRF-Token", h.csrf)
			}
			rec := httptest.NewRecorder()
			h.srv.Handler().ServeHTTP(rec, req)
			if rec.Code != 403 {
				t.Fatalf("unguarded mutation %s: status %d, body %s", route.path, rec.Code, rec.Body)
			}
		}
	}
	cases := []struct {
		name string
		body string
	}{
		{"truncated", valid[:len(valid)-1]},
		{"version", strings.Replace(valid, `"schema_version":1`, `"schema_version":2`, 1)},
		{"missing table", strings.Replace(valid, `"settings":[]`, `"invalid":[]`, 1)},
		{"missing field", strings.Replace(valid, `"name":"Before restore",`, "", 1)},
		{"invalid foreign key", strings.Replace(valid, `"profile_members":[]`, `"profile_members":[{"household_profile_id":"missing","member_profile_id":"also-missing"}]`, 1)},
		{"trailing JSON", valid + "{}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.must("POST", "/api/restore", tc.body, 400, nil)
		})
	}
	oversized := valid + strings.Repeat(" ", backup.MaxRestoreBytes)
	h.must("POST", "/api/restore", oversized, 413, nil)
	req := newLocalRequest("POST", "/api/restore", oversized)
	req.ContentLength = -1
	req.AddCookie(h.cookie)
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("X-CSRF-Token", h.csrf)
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 413 {
		t.Fatalf("oversized stream: status %d, body %s", rec.Code, rec.Body)
	}
	snapshots, err := backup.List(h.srv.snapshotsDirectory())
	if err != nil || len(snapshots) != 0 {
		t.Fatalf("invalid requests created snapshots: %v, error %v", snapshots, err)
	}
	dir := h.srv.snapshotsDirectory()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.must("POST", "/api/restore", strings.Replace(valid, "Before restore", "After restore", 1), 500, nil)
	get := h.do("GET", "/api/profiles", "")
	if !strings.Contains(get.Body.String(), "Before restore") || strings.Contains(get.Body.String(), "After restore") {
		t.Fatalf("failed restore modified profiles: %s", get.Body)
	}
}

func TestHouseholdBackupRequiresEveryProtectedProfileUnlocked(t *testing.T) {
	h := newLibHarness(t)
	a := h.profile("Alex", "1234")
	b := h.profile("Blair", "5678")
	unlock := func(profile ProfileDTO, pin string) {
		h.must("POST", "/api/profiles/"+profile.ID+"/select", `{"pin":"`+pin+`"}`, 200, nil)
	}
	for _, profile := range []ProfileDTO{a, b} {
		h.must("GET", "/api/export", "", 403, nil)
		h.must("POST", "/api/restore", "{}", 403, nil)
		h.must("POST", "/api/backups", "", 403, nil)
		if profile.ID == a.ID {
			unlock(a, "1234")
		} else {
			unlock(b, "5678")
		}
	}
	exported := h.do("GET", "/api/export", "")
	if exported.Code != 200 || strings.Contains(exported.Body.String(), "argon2") || strings.Contains(exported.Body.String(), "pin_hash") {
		t.Fatalf("unexpected PIN-gated export: %d %s", exported.Code, exported.Body)
	}
	lockedSession := h.newSession()
	lockedSession.must("POST", "/api/restore", exported.Body.String(), 403, nil)
	// A restore with a different identity under Blair's ID clears stale
	// session grants and selection, while keeping the local PIN in place.
	changed := strings.Replace(exported.Body.String(), `"Blair"`, `"New Blair"`, 1)
	h.must("POST", "/api/restore", changed, 200, nil)
	var session SessionResponseBody
	h.must("GET", "/api/auth/session", "", 200, &session)
	if session.ActiveProfileID != nil || len(session.UnlockedProfileIDs) != 1 || session.UnlockedProfileIDs[0] != a.ID {
		t.Fatalf("session retained stale profile state: %+v", session)
	}
	h.must("GET", "/api/export", "", 403, nil)
	unlock(b, "5678")
	h.must("GET", "/api/export", "", 200, nil)
}
