package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/henrysha/personal-media-hub/internal/backup"
)

func TestBackupExportRestoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	source := newLibHarness(t)
	member := source.profile("Alex", "")
	var household ProfileDTO
	source.must("POST", "/api/profiles", `{"name":"Family","kind":"household","member_profile_ids":["`+member.ID+`"]}`, 201, &household)
	seedArchiveData(t, source, member.ID)

	var manual backup.SnapshotInfo
	source.must("POST", "/api/backups", "", 201, &manual)
	var list struct {
		Snapshots []backup.SnapshotInfo `json:"snapshots"`
	}
	source.must("GET", "/api/backups", "", 200, &list)
	if len(list.Snapshots) != 1 || list.Snapshots[0].Filename != manual.Filename || manual.SHA256 == "" {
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
	if err := json.Unmarshal(exported.Body.Bytes(), &archive); err != nil || len(archive.Tables) != 16 {
		t.Fatalf("export tables = %d, error %v", len(archive.Tables), err)
	}
	for name, rows := range archive.Tables {
		if string(rows) == "[]" {
			t.Errorf("fixture did not populate %s", name)
		}
	}
	for _, excluded := range []string{`"sessions"`, `"pin_hash"`, `"token_hash"`, `"availability"`, testAuthSecret, source.cookie.Value} {
		if strings.Contains(exported.Body.String(), excluded) {
			t.Errorf("export contains excluded value %q", excluded)
		}
	}
	if !bytes.Contains(archive.Tables["subscription_price_periods"], []byte("9007199254740993")) {
		t.Fatal("amount_minor lost integer precision")
	}

	dest := newLibHarness(t)
	var output RestoreOutput
	dest.must("POST", "/api/restore", exported.Body.String(), 200, &output)
	snapshot := output.PreRestoreBackup
	if !strings.HasPrefix(snapshot.Filename, "pre-restore-") || snapshot.SHA256 == "" {
		t.Fatalf("unexpected pre-restore backup metadata: %+v", snapshot)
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
	var sessions int
	if err := dest.srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM sessions").Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("destination sessions: count %d, error %v", sessions, err)
	}
	var orphanCount int
	if err := dest.srv.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&orphanCount); err != nil || orphanCount != 0 {
		t.Fatalf("post-restore foreign_key_check rows = %d, error %v", orphanCount, err)
	}
	for _, terms := range []string{"Squid Game", "오징어 게임"} {
		result := dest.do("GET", "/api/search?local_only=true&q="+url.QueryEscape(terms), "")
		if result.Code != 200 || !strings.Contains(result.Body.String(), "7bd0d067-0073-41f7-a82b-326ecd2e1203") {
			t.Fatalf("post-restore search %q: %d %s", terms, result.Code, result.Body)
		}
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
			{`INSERT INTO watch_events (id,profile_id,title_id,episode_id,provider_id,source,watched_date,watched_at,created_at,voided_at,import_record_id) VALUES ('b',?,?,?,'netflix','import','2026-03-03',?,?,?,'r')`, []any{profile, title, episode, stamp, stamp, stamp}},
			{`INSERT INTO watch_events (id,profile_id,title_id,source,watched_date,created_at,superseded_by_id) VALUES ('a',?,?,'manual','2026-03-02',?,'b')`, []any{profile, title, stamp}},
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
	h.srv.backupDir = filepath.Join(t.TempDir(), "blocked-directory")
	if err := os.WriteFile(h.srv.backupDir, nil, 0o600); err != nil {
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
