package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/backup"
	"github.com/henrysha/personal-media-hub/internal/db"
)

const testValidHash = "$argon2id$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func testEnv(m map[string]string) func(string) string {
	return func(k string) string {
		return m[k]
	}
}

func TestCLIBackupAndRestore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	livePath := filepath.Join(dir, "db", "media.sqlite")
	live, err := db.Open(ctx, db.Options{DataDir: dir, DatabasePath: livePath, AutoMigrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if _, err := live.Write().ExecContext(ctx, `
		INSERT INTO settings VALUES ('timezone', '"Asia/Seoul"', '2026-01-01T00:00:00Z');
		INSERT INTO subscriptions (id, name, billing_interval, interval_months, started_on, status, created_at, updated_at)
		VALUES ('synthetic-sub', 'Synthetic Subscription', 'monthly', 1, '2026-01-01', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
	`); err != nil {
		t.Fatal(err)
	}
	archive, err := backup.Export(ctx, live.Read(), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "archive.json")
	if err := os.WriteFile(archivePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	archive.Tables["providers"] = slices.DeleteFunc(archive.Tables["providers"], func(row map[string]any) bool {
		return row["id"] == "rakuten-viki"
	})
	archive.Tables["provider_tmdb_mappings"] = slices.DeleteFunc(archive.Tables["provider_tmdb_mappings"], func(row map[string]any) bool {
		return row["provider_id"] == "rakuten-viki"
	})
	delete(archive.Tables["subscriptions"][0], "plan_tier")
	legacyRaw, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	legacyArchivePath := filepath.Join(t.TempDir(), "archive-pre-0013.json")
	if err := os.WriteFile(legacyArchivePath, legacyRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	runCLI := func(dataDir string, wantCode int, args ...string) string {
		t.Helper()
		var out, errs bytes.Buffer
		code := run(ctx, args, testEnv(map[string]string{"DATA_DIR": dataDir}), nil, nil, &out, &errs)
		if code != wantCode {
			t.Fatalf("%v: exit %d, want %d. stdout %q, stderr %q", args, code, wantCode, &out, &errs)
		}
		return out.String()
	}
	const readBackupID = "SELECT json_extract(value_json, '$') FROM settings WHERE key = 'backup_instance_id'"
	output := runCLI(dir, 0, "backup")
	var backupID string
	if err := live.Read().QueryRowContext(ctx, readBackupID).Scan(&backupID); err != nil || backupID == "" ||
		!strings.Contains(output, "-"+backupID+".sqlite") || !strings.Contains(output, "bytes, SHA-256") {
		t.Fatalf("unexpected managed backup CLI output: %s, error %v", output, err)
	}
	outPath := filepath.Join(t.TempDir(), "manual backup.sqlite")
	if output := runCLI(dir, 0, "backup", "--out", outPath); !strings.Contains(output, outPath) {
		t.Fatalf("explicit backup CLI output: %s", output)
	}
	stat, err := os.Stat(outPath)
	if err != nil || stat.Mode().Perm() != 0o600 {
		t.Fatalf("custom snapshot mode: %v, error %v", stat, err)
	}
	runCLI(dir, 1, "backup", "--out", outPath)
	if _, err := live.Write().ExecContext(ctx, `UPDATE settings SET value_json = '"UTC"' WHERE key = 'timezone'`); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ target, archive string }{{dir, archivePath}, {t.TempDir(), legacyArchivePath}} {
		output := runCLI(tc.target, 0, "restore", tc.archive)
		if !strings.Contains(output, "pre-restore-") || !strings.Contains(output, "bytes, SHA-256") {
			t.Fatalf("unexpected restore CLI output: %s", output)
		}
		read, err := db.OpenReadOnly(ctx, filepath.Join(tc.target, "db", "media.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		var zone string
		err = read.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key = 'timezone'").Scan(&zone)
		if err != nil || zone != `"Asia/Seoul"` {
			t.Fatalf("CLI restore zone = %q, error %v", zone, err)
		}
		var mapped int
		err = read.QueryRowContext(ctx, `
			SELECT count(*) FROM providers p JOIN provider_tmdb_mappings m ON p.id = m.provider_id
			WHERE p.id = 'rakuten-viki' AND p.is_active = 1 AND m.region = 'US'
				AND m.tmdb_provider_id = 344 AND m.tier_kind = 'standard' AND m.include_by_default = 1
		`).Scan(&mapped)
		if err != nil || mapped != 1 {
			t.Fatalf("CLI restore canonical Rakuten Viki mappings = %d, error %v", mapped, err)
		}
		var tier string
		err = read.QueryRowContext(ctx, "SELECT plan_tier FROM subscriptions WHERE id = 'synthetic-sub'").Scan(&tier)
		if err != nil || tier != "paid" {
			t.Fatalf("CLI restore plan tier = %q, error %v", tier, err)
		}
		var restoredID string
		err = read.QueryRowContext(ctx, readBackupID).Scan(&restoredID)
		_ = read.Close()
		if err != nil || restoredID == "" || (restoredID == backupID) != (tc.target == dir) || !strings.Contains(output, "-"+restoredID+".sqlite") {
			t.Fatalf("CLI restore used the wrong backup identity: %s, error %v", output, err)
		}
	}
}

func TestCLISubcommandDispatch(t *testing.T) {
	spaFS := fstest.MapFS{
		"index.html": {Data: []byte("<html>ok</html>")},
	}

	tests := []struct {
		name           string
		args           []string
		stdin          string
		wantCode       int
		wantStdoutPart string
		wantStderrPart string
	}{
		{
			name:           "no args prints usage",
			args:           nil,
			wantCode:       2,
			wantStderrPart: "Usage: mediahub",
		},
		{
			name:           "unknown command",
			args:           []string{"bogus"},
			wantCode:       2,
			wantStderrPart: `unknown subcommand "bogus"`,
		},
		{
			name:           "help",
			args:           []string{"help"},
			wantCode:       0,
			wantStdoutPart: "Usage: mediahub",
		},
		{
			name:           "hash-password from stdin produces argon2id PHC hash",
			args:           []string{"hash-password"},
			stdin:          "my-secure-household-pass\n",
			wantCode:       0,
			wantStdoutPart: "$argon2id$v=19$m=65536,t=3,p=2$",
		},
		{
			name:           "hash-password rejects short password",
			args:           []string{"hash-password"},
			stdin:          "short\n",
			wantCode:       1,
			wantStderrPart: "at least 8 characters",
		},
		{
			name:           "backup help",
			args:           []string{"backup", "--help"},
			wantCode:       0,
			wantStderrPart: "Output SQLite snapshot path",
		},
		{
			name:           "restore requires an archive path",
			args:           []string{"restore"},
			wantCode:       2,
			wantStderrPart: "Usage: mediahub restore",
		},
		{
			name:           "sync --once is disabled by default",
			args:           []string{"sync", "--once"},
			wantCode:       0,
			wantStdoutPart: "browser collection is disabled",
		},
		{
			name:           "openapi emits 3.1 spec",
			args:           []string{"openapi"},
			wantCode:       0,
			wantStdoutPart: `"/api/health"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tc.args, testEnv(nil), spaFS, strings.NewReader(tc.stdin), &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantStdoutPart != "" && !strings.Contains(stdout.String(), tc.wantStdoutPart) {
				t.Errorf("stdout = %q, want substring %q", stdout.String(), tc.wantStdoutPart)
			}
			if tc.wantStderrPart != "" && !strings.Contains(stderr.String(), tc.wantStderrPart) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), tc.wantStderrPart)
			}
			if tc.name == "hash-password from stdin produces argon2id PHC hash" {
				hash := strings.TrimSpace(stdout.String())
				ok, err := auth.VerifyPassword("my-secure-household-pass", hash)
				if err != nil || !ok {
					t.Errorf("VerifyPassword() = (%v, %v), want (true, nil)", ok, err)
				}
			}
		})
	}
}

func TestServeFailClosedStartupGuard(t *testing.T) {
	spaFS := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}

	t.Run("refuses loopback without auth credentials", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(
			context.Background(),
			[]string{"serve"},
			testEnv(nil),
			spaFS,
			nil,
			&stdout,
			&stderr,
		)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "AUTH_SECRET") {
			t.Errorf("stderr = %q, want AUTH_SECRET refusal message", stderr.String())
		}
	})

	t.Run("refuses non-loopback without security config", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(
			context.Background(),
			[]string{"serve", "-host", "0.0.0.0"},
			testEnv(nil),
			spaFS,
			nil,
			&stdout,
			&stderr,
		)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "refusing non-loopback bind") {
			t.Errorf("stderr = %q, want non-loopback refusal message", stderr.String())
		}
	})

	t.Run("allows validated non-loopback config", func(t *testing.T) {
		dataDir := filepath.Join(t.TempDir(), "data")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var stdout, stderr bytes.Buffer
		done := make(chan int, 1)
		go func() {
			done <- run(
				ctx,
				[]string{"serve", "-host", "0.0.0.0", "-port", "18090"},
				testEnv(map[string]string{
					"DATA_DIR":                dataDir,
					"APP_ORIGIN":              "https://media.internal",
					"TRUSTED_PROXIES":         "127.0.0.1,100.64.0.0/10",
					"AUTH_SECRET":             strings.Repeat("x", 32),
					"HOUSEHOLD_PASSWORD_HASH": testValidHash,
				}),
				spaFS,
				nil,
				&stdout,
				&stderr,
			)
		}()

		client := &http.Client{Timeout: time.Second}
		var resp *http.Response
		var err error
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:18090/api/health", nil)
			req.Host = "media.internal"
			resp, err = client.Do(req)
			if err == nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if err != nil {
			cancel()
			<-done
			t.Fatalf("GET /api/health failed: %v (stderr=%q)", err, stderr.String())
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /api/health status = %d, want 200", resp.StatusCode)
		}

		cancel()
		if code := <-done; code != 0 {
			t.Fatalf("serve exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
	})
}

func TestOpenAPISubcommandProducesValidJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"openapi"}, testEnv(nil), nil, nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}

	var spec struct {
		OpenAPI string `json:"openapi"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &spec); err != nil {
		t.Fatalf("invalid JSON from openapi subcommand: %v", err)
	}
	if !strings.HasPrefix(spec.OpenAPI, "3.1.") {
		t.Errorf("openapi = %q, want 3.1.x", spec.OpenAPI)
	}
}

func TestServeInitializesDBAndShutsDownCleanly(t *testing.T) {
	spaFS := fstest.MapFS{"index.html": {Data: []byte("<html>ok</html>")}}
	dataDir := filepath.Join(t.TempDir(), "data")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- run(
			ctx,
			[]string{"serve", "-host", "127.0.0.1", "-port", "18089"},
			testEnv(map[string]string{
				"DATA_DIR":                dataDir,
				"AUTH_SECRET":             strings.Repeat("s", 32),
				"HOUSEHOLD_PASSWORD_HASH": testValidHash,
			}),
			spaFS,
			nil,
			&stdout,
			&stderr,
		)
	}()

	var resp *http.Response
	var err error
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err = http.Get("http://127.0.0.1:18089/api/health")
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		cancel()
		<-done
		t.Fatalf("GET /api/health failed: %v (stderr=%q)", err, stderr.String())
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /api/health status = %d, want 200", resp.StatusCode)
	}

	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("serve exit code = %d, want 0 (stderr=%q)", code, stderr.String())
	}

	dbPath := filepath.Join(dataDir, "db", "media.sqlite")
	if _, err := os.Stat(dbPath); err != nil {
		t.Errorf("expected database file %s to exist: %v", dbPath, err)
	}
}

func TestCLIResetPassword(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "db", "media.sqlite")

	// 1. Fails cleanly if database does not exist yet.
	var out, errs bytes.Buffer
	if code := run(ctx, []string{"reset-password"}, testEnv(map[string]string{"DATA_DIR": dataDir}), nil, nil, &out, &errs); code != 1 {
		t.Fatalf("reset-password on missing DB exit = %d, want 1", code)
	}

	// 2. Seed a database with a household_password_hash override and another setting.
	live, err := db.Open(ctx, db.Options{DataDir: dataDir, DatabasePath: dbPath, AutoMigrate: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.Write().ExecContext(ctx, `
		INSERT INTO settings (key, value_json, updated_at) VALUES
			(?, ?, '2026-12-07T00:00:00Z'),
			('timezone', '"America/New_York"', '2026-12-07T00:00:00Z');
	`, auth.HouseholdPasswordHashSettingKey, `"`+testValidHash+`"`); err != nil {
		t.Fatal(err)
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}

	// 3. Refuses to run while another process holds the daemon lock.
	releaseLock, err := acquireDaemonLock(dbPath)
	if err != nil {
		t.Fatalf("acquireDaemonLock: %v", err)
	}
	out.Reset()
	errs.Reset()
	if code := run(ctx, []string{"reset-password"}, testEnv(map[string]string{"DATA_DIR": dataDir}), nil, nil, &out, &errs); code != 1 {
		releaseLock()
		t.Fatalf("reset-password while daemon lock held exit = %d, want 1 (stderr=%q)", code, errs.String())
	}
	releaseLock()

	// 4. Clears the DB override while preserving other settings.
	out.Reset()
	errs.Reset()
	if code := run(ctx, []string{"reset-password"}, testEnv(map[string]string{"DATA_DIR": dataDir}), nil, nil, &out, &errs); code != 0 {
		t.Fatalf("reset-password exit = %d, want 0 (stderr=%q)", code, errs.String())
	}
	if !strings.Contains(out.String(), "cleared") {
		t.Fatalf("unexpected stdout: %q", out.String())
	}

	readDB, err := db.OpenReadOnly(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer readDB.Close()

	var count int
	if err := readDB.QueryRowContext(ctx, "SELECT count(*) FROM settings WHERE key = ?", auth.HouseholdPasswordHashSettingKey).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("household_password_hash rows = %d, want 0", count)
	}

	var tz string
	if err := readDB.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE key = 'timezone'").Scan(&tz); err != nil || tz != `"America/New_York"` {
		t.Fatalf("timezone setting = %q (err=%v), want America/New_York", tz, err)
	}

	// 5. Running again when no override exists succeeds idempotently.
	out.Reset()
	errs.Reset()
	if code := run(ctx, []string{"reset-password"}, testEnv(map[string]string{"DATA_DIR": dataDir}), nil, nil, &out, &errs); code != 0 {
		t.Fatalf("second reset-password exit = %d, want 0 (stderr=%q)", code, errs.String())
	}

	// 6. A SQLite snapshot taken after reset-password must compact away any
	// freed pages containing the old Argon2id hash string.
	snapPath := filepath.Join(t.TempDir(), "post-reset-snapshot.sqlite")
	out.Reset()
	errs.Reset()
	if code := run(ctx, []string{"backup", "--out", snapPath}, testEnv(map[string]string{"DATA_DIR": dataDir}), nil, nil, &out, &errs); code != 0 {
		t.Fatalf("backup after reset-password exit = %d, want 0 (stderr=%q)", code, errs.String())
	}
	rawSnap, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read post-reset snapshot: %v", err)
	}
	if bytes.Contains(rawSnap, []byte(testValidHash)) {
		t.Fatalf("post-reset SQLite snapshot raw bytes still contain old household password hash")
	}
	if bytes.Contains(rawSnap, []byte(auth.HouseholdPasswordHashSettingKey)) {
		t.Fatalf("post-reset SQLite snapshot raw bytes still contain %q", auth.HouseholdPasswordHashSettingKey)
	}
}
