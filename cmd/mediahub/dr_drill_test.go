package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/api"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/backup"
	"github.com/henrysha/personal-media-hub/internal/db"
)

func TestDisasterRecoveryDrill(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	sourceDir := filepath.Join(t.TempDir(), "data")
	source := openDrillDB(t, sourceDir)
	if _, err := source.Write().ExecContext(ctx, "PRAGMA wal_autocheckpoint = 0"); err != nil {
		t.Fatal(err)
	}
	// Pin the empty database so the fixture cannot be checkpointed out of
	// the WAL. A raw copy of the live main file would miss these rows.
	oldRead, err := source.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer oldRead.Rollback()
	var count int
	if err := oldRead.QueryRowContext(ctx, "SELECT count(*) FROM profiles").Scan(&count); err != nil || count != 0 {
		t.Fatalf("source database is not empty: %d profiles, %v", count, err)
	}

	fixture, err := os.ReadFile("../../testdata/backup/dr-drill.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := source.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, string(fixture))
		return err
	}); err != nil {
		t.Fatalf("populate household fixture: %v", err)
	}

	// Read expected values directly from SQLite, independently of the
	// archive allowlist and JSON serialization used by the restore paths.
	tables := []string{
		"profiles", "profile_members", "media_titles", "media_title_aliases", "episodes",
		"external_ids", "library_entries", "providers", "provider_tmdb_mappings",
		"subscriptions", "subscription_price_periods", "subscription_entitlements",
		"import_jobs", "connections", "provider_profiles", "sync_runs", "playback_snapshots",
		"provider_watchlist_items", "import_records", "watch_events", "settings",
	}
	expected := make(map[string][]string, len(tables))
	for _, table := range tables {
		expected[table] = drillRows(t, source.Read(), table)
		if len(expected[table]) == 0 {
			t.Fatalf("drill fixture left %s empty", table)
		}
	}

	var walWriter *sql.Tx
	defer func() {
		if walWriter != nil {
			_ = walWriter.Rollback()
		}
	}()
	snapshot, err := backup.Snapshot(ctx, source.Read(), source.Path(), filepath.Join(sourceDir, "backups"), "", func(ctx context.Context, view *sql.Tx) error {
		var zone string
		if err := view.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key = 'timezone'").Scan(&zone); err != nil {
			return err
		}
		// Commit on a separate connection while the snapshot's WAL view is
		// open. This change must be visible in the live DB and absent in the copy.
		if _, err := source.Write().ExecContext(ctx, `UPDATE settings SET value_json = '"UTC"' WHERE key = 'timezone'`); err != nil {
			return err
		}
		// Hold a second write transaction open during the actual backup steps.
		var err error
		walWriter, err = source.BeginImmediate(ctx)
		if err != nil {
			return err
		}
		_, err = walWriter.ExecContext(ctx, `UPDATE settings SET value_json = '"Asia/Seoul"' WHERE key = 'timezone'`)
		return err
	})
	if err != nil {
		t.Fatalf("online backup under WAL traffic: %v", err)
	}
	if rows := drillRows(t, source.Read(), "settings"); slices.Equal(rows, expected["settings"]) {
		t.Fatal("the concurrent WAL commit did not change the live database")
	}
	if err := walWriter.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Write().ExecContext(ctx, `UPDATE settings SET value_json = '"America/New_York"' WHERE key = 'timezone'`); err != nil {
		t.Fatal(err)
	}

	export := drillSession(t, source, sourceDir)("GET", "/api/export", nil)
	if export.Code != http.StatusOK {
		t.Fatalf("export = %d: %s", export.Code, export.Body)
	}
	var envelope struct {
		SchemaVersion int `json:"schema_version"`
	}
	bundle := export.Body.Bytes()
	if err := json.Unmarshal(bundle, &envelope); err != nil || envelope.SchemaVersion != backup.SchemaVersion {
		t.Fatalf("versioned JSON export: schema_version=%d, error=%v", envelope.SchemaVersion, err)
	}
	archivePath := filepath.Join(t.TempDir(), "mediahub-export.json")
	if err := os.WriteFile(archivePath, bundle, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, method := range []string{"SQLite", "HTTP_JSON", "CLI_JSON"} {
		t.Run(method, func(t *testing.T) {
			dataDir := filepath.Join(t.TempDir(), "data")
			switch method {
			case "SQLite":
				payload, err := os.ReadFile(snapshot.Path)
				if err != nil {
					t.Fatal(err)
				}
				dbPath := filepath.Join(dataDir, "db", "media.sqlite")
				if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dbPath, payload, 0o600); err != nil {
					t.Fatal(err)
				}
			case "CLI_JSON":
				var out, stderr bytes.Buffer
				code := run(ctx, []string{"restore", archivePath}, testEnv(map[string]string{"DATA_DIR": dataDir}), nil, nil, &out, &stderr)
				if code != 0 {
					t.Fatalf("mediahub restore exit %d: %s", code, &stderr)
				}
			}
			destination := openDrillDB(t, dataDir)
			if method == "HTTP_JSON" {
				restore := drillSession(t, destination, dataDir)("POST", "/api/restore", bundle)
				if restore.Code != http.StatusOK {
					t.Fatalf("restore = %d: %s", restore.Code, restore.Body)
				}
			}
			for _, table := range tables {
				if got, want := drillRows(t, destination.Read(), table), expected[table]; !slices.Equal(got, want) {
					t.Errorf("%s differs\nsource: %s\nrestored: %s", table, want, got)
				}
			}
			verifyDrillDB(t, destination.Read())
		})
	}
}

func openDrillDB(t *testing.T, dataDir string) *db.DB {
	t.Helper()
	database, err := db.Open(t.Context(), db.Options{
		DataDir: dataDir, DatabasePath: filepath.Join(dataDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func drillSession(t *testing.T, database *db.DB, dataDir string) func(string, string, []byte) *httptest.ResponseRecorder {
	t.Helper()
	params := auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}
	hash, err := auth.HashPasswordWithParams("dr-drill-password", params)
	if err != nil {
		t.Fatal(err)
	}
	server := api.NewServer(api.ServerOptions{
		DB: database, BackupDir: filepath.Join(dataDir, "backups"),
		AuthSecret: "dr-drill-local-test-secret-at-least-32-bytes", HouseholdPasswordHash: hash, Argon2Params: &params,
	})
	t.Cleanup(server.Close)
	var cookie *http.Cookie
	var csrf string
	request := func(method, path string, payload []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, bytes.NewReader(payload))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		return rec
	}
	signedIn := request("POST", "/api/auth/login", []byte(`{"password":"dr-drill-password"}`))
	cookies := signedIn.Result().Cookies()
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(signedIn.Body.Bytes(), &session); signedIn.Code != http.StatusOK || err != nil || len(cookies) == 0 || session.CSRF == "" {
		t.Fatalf("drill login = %d: %s", signedIn.Code, signedIn.Body)
	}
	cookie, csrf = cookies[0], session.CSRF
	return request
}

func drillRows(t *testing.T, database *sql.DB, table string) []string {
	t.Helper()
	query := "SELECT * FROM " + table
	if table == "settings" {
		query += " WHERE key <> 'backup_instance_id'"
	}
	rows, err := database.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	values, dest := make([]any, len(columns)), make([]any, len(columns))
	for i := range dest {
		dest[i] = &values[i]
	}
	var result []string
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, string(data))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(result)
	return result
}

func verifyDrillDB(t *testing.T, database *sql.DB) {
	t.Helper()
	ctx := t.Context()
	var integrity string
	if err := database.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Errorf("integrity_check = %q, %v", integrity, err)
	}
	if violations := drillRows(t, database, "pragma_foreign_key_check"); len(violations) != 0 {
		t.Errorf("foreign_key_check found violations: %v", violations)
	}
	var sequence int
	if err := database.QueryRowContext(ctx, "SELECT last_value FROM sync_commit_sequence").Scan(&sequence); err != nil || sequence != 2 {
		t.Errorf("sync commit sequence = %d, %v, want 2", sequence, err)
	}
	for _, terms := range []string{"Squid Game", "오징어 게임"} {
		var id string
		err := database.QueryRowContext(ctx, `
			SELECT a.title_id FROM media_search_fts
			JOIN media_title_aliases AS a ON a.id = media_search_fts.rowid
			WHERE media_search_fts MATCH ?`, `"`+terms+`"`).Scan(&id)
		if err != nil || id != "7bd0d067-0073-41f7-a82b-000000000004" {
			t.Errorf("FTS5 search for %q = %q, %v", terms, id, err)
		}
	}
}

func TestOfflineCLIRestoreIntoPre0012Database(t *testing.T) {
	ctx := t.Context()

	// 1. Create a current-schema source DB with a superseded legacy profile and export a JSON archive.
	srcDir := t.TempDir()
	src, err := db.Open(ctx, db.Options{
		DataDir: srcDir, DatabasePath: filepath.Join(srcDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	const now = "2026-12-07T18:00:00Z"
	if _, err := src.Write().ExecContext(ctx, `
		INSERT INTO connections (id, provider_id, adapter, enabled, browser_profile_ref, enabled_capabilities, health_state, health_detail, created_at, updated_at)
		VALUES ('conn-1', 'apple-tv-plus', 'aside', 1, 'profile-ref', '["progress"]', 'healthy', '', ?, ?);
		INSERT INTO provider_profiles (id, connection_id, external_profile_key, display_name, is_kids, is_shared, created_at, updated_at, superseded_by_profile_key)
		VALUES
			('pp-legacy',  'conn-1', 'name:Profile A', 'Profile A', 0, 0, ?, ?, 'id:durable-001'),
			('pp-durable', 'conn-1', 'id:durable-001', 'Profile A', 0, 0, ?, ?, NULL);
	`, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	archive, err := backup.Export(ctx, src.Read(), nil)
	if err != nil {
		t.Fatal(err)
	}
	src.Close()
	archiveBytes, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "current-export.json")
	if err := os.WriteFile(archivePath, archiveBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Create an existing destination DB rolled back to pre-0012 schema (without superseded_by_profile_key)
	// containing a distinct pre-restore setting sentinel.
	dstDataDir := filepath.Join(t.TempDir(), "data")
	dstPath := filepath.Join(dstDataDir, "db", "media.sqlite")
	dst, err := db.Open(ctx, db.Options{DataDir: dstDataDir, DatabasePath: dstPath, AutoMigrate: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Write().ExecContext(ctx, `
		ALTER TABLE provider_profiles DROP COLUMN superseded_by_profile_key;
		DELETE FROM schema_migrations WHERE version = '0012_provider_profile_supersession.sql';
		INSERT OR REPLACE INTO settings (key, value_json, updated_at) VALUES ('timezone', '"Pacific/Honolulu"', ?);
	`, now); err != nil {
		t.Fatal(err)
	}
	dst.Close()

	// 3. Run offline CLI restore against the existing pre-0012 DB.
	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"restore", archivePath}, testEnv(map[string]string{
		"DATA_DIR": dstDataDir,
	}), testSPA, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("offline CLI restore into pre-0012 DB failed (code=%d): stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// 4. Verify the restored DB was migrated and contains the restored supersession column value.
	restored, err := db.Open(ctx, db.Options{DataDir: dstDataDir, DatabasePath: dstPath, AutoMigrate: false})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var gotSuperseded sql.NullString
	if err := restored.Read().QueryRowContext(ctx,
		"SELECT superseded_by_profile_key FROM provider_profiles WHERE id = 'pp-legacy'",
	).Scan(&gotSuperseded); err != nil {
		t.Fatal(err)
	}
	if !gotSuperseded.Valid || gotSuperseded.String != "id:durable-001" {
		t.Fatalf("restored superseded_by_profile_key = %+v, want id:durable-001", gotSuperseded)
	}

	// 5. Verify the pre-restore rollback snapshot preserved the untouched pre-0012 database.
	snapshots, err := backup.List(filepath.Join(dstDataDir, "backups"))
	if err != nil || len(snapshots) != 1 {
		t.Fatalf("rollback snapshots = %+v, err = %v, want 1", snapshots, err)
	}
	rollbackPath := filepath.Join(dstDataDir, "backups", snapshots[0].Filename)
	rollback, err := db.Open(ctx, db.Options{DataDir: t.TempDir(), DatabasePath: rollbackPath, AutoMigrate: false})
	if err != nil {
		t.Fatal(err)
	}
	defer rollback.Close()
	rollbackDB := rollback.Read()
	var migCount int
	if err := rollbackDB.QueryRowContext(ctx,
		"SELECT count(*) FROM schema_migrations WHERE version = '0012_provider_profile_supersession.sql'",
	).Scan(&migCount); err != nil || migCount != 0 {
		t.Fatalf("rollback snapshot should preserve pre-0012 schema: migCount=%d err=%v", migCount, err)
	}
	var tz string
	if err := rollbackDB.QueryRowContext(ctx,
		"SELECT value_json FROM settings WHERE key = 'timezone'",
	).Scan(&tz); err != nil || tz != `"Pacific/Honolulu"` {
		t.Fatalf("rollback snapshot timezone = %q, err = %v, want Pacific/Honolulu", tz, err)
	}
}

func TestOfflineCLIRestoreRejectsWhenDaemonLockHeld(t *testing.T) {
	ctx := t.Context()

	srcDir := t.TempDir()
	src, err := db.Open(ctx, db.Options{
		DataDir: srcDir, DatabasePath: filepath.Join(srcDir, "db", "media.sqlite"), AutoMigrate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := backup.Export(ctx, src.Read(), nil)
	if err != nil {
		t.Fatal(err)
	}
	src.Close()
	archiveBytes, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "export.json")
	if err := os.WriteFile(archivePath, archiveBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	dstDataDir := filepath.Join(t.TempDir(), "data")
	dstPath := filepath.Join(dstDataDir, "db", "media.sqlite")
	dst, err := db.Open(ctx, db.Options{DataDir: dstDataDir, DatabasePath: dstPath, AutoMigrate: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Write().ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value_json, updated_at) VALUES ('timezone', '"Asia/Tokyo"', '2026-12-07T18:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	dst.Close()

	// Hold the daemon process lock to simulate an active daemon or concurrent offline restore.
	releaseLock, err := acquireDaemonLock(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseLock()

	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"restore", archivePath}, testEnv(map[string]string{
		"DATA_DIR": dstDataDir,
	}), testSPA, nil, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected offline restore to fail when daemon lock is held, stdout=%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "database lock") {
		t.Fatalf("stderr = %q, want clear lock-contention error", stderr.String())
	}

	// Verify no stale rollback snapshot was created and the destination DB was untouched.
	snapshots, err := backup.List(filepath.Join(dstDataDir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshots) != 0 {
		t.Fatalf("expected 0 rollback snapshots on lock contention, got %d", len(snapshots))
	}
	checkDB, err := db.Open(ctx, db.Options{DataDir: dstDataDir, DatabasePath: dstPath, AutoMigrate: false})
	if err != nil {
		t.Fatal(err)
	}
	defer checkDB.Close()
	var tz string
	if err := checkDB.Read().QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key = 'timezone'").Scan(&tz); err != nil || tz != `"Asia/Tokyo"` {
		t.Fatalf("destination DB was modified under lock contention: tz=%q err=%v", tz, err)
	}
}
