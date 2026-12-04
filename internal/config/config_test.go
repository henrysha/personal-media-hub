package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func mapGetenv(env map[string]string) func(string) string {
	return func(key string) string {
		return env[key]
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(mapGetenv(nil), nil)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.AppHost != DefaultAppHost {
		t.Errorf("AppHost = %q, want %q", cfg.AppHost, DefaultAppHost)
	}
	if cfg.AppPort != DefaultAppPort {
		t.Errorf("AppPort = %d, want %d", cfg.AppPort, DefaultAppPort)
	}
	if cfg.ListenAddr() != "127.0.0.1:8080" {
		t.Errorf("ListenAddr() = %q, want %q", cfg.ListenAddr(), "127.0.0.1:8080")
	}
	if !cfg.IsLoopback() {
		t.Error("expected default host to be loopback")
	}
	if cfg.DataDir != DefaultDataDir {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, DefaultDataDir)
	}
	if cfg.DatabasePath != DefaultDatabasePath {
		t.Errorf("DatabasePath = %q, want %q", cfg.DatabasePath, DefaultDatabasePath)
	}
	if cfg.PosterCacheDir != DefaultPosterCacheDir {
		t.Errorf("PosterCacheDir = %q, want %q", cfg.PosterCacheDir, DefaultPosterCacheDir)
	}
	if cfg.BackupDir != DefaultBackupDir {
		t.Errorf("BackupDir = %q, want %q", cfg.BackupDir, DefaultBackupDir)
	}
	if !cfg.BackupScheduleEnabled || cfg.BackupJSONExportEnabled || cfg.BackupRetentionDays != 30 || cfg.BackupMaxCount != 30 {
		t.Fatal("unexpected backup schedule or retention defaults")
	}
	if cfg.LogLevel != DefaultLogLevel {
		t.Errorf("LogLevel = %q, want %q", cfg.LogLevel, DefaultLogLevel)
	}
	if cfg.DefaultRegion != DefaultRegion {
		t.Errorf("DefaultRegion = %q, want %q", cfg.DefaultRegion, DefaultRegion)
	}
	if cfg.DefaultLanguage != DefaultLanguage {
		t.Errorf("DefaultLanguage = %q, want %q", cfg.DefaultLanguage, DefaultLanguage)
	}
	if cfg.DefaultTimezone != DefaultTimezone {
		t.Errorf("DefaultTimezone = %q, want %q", cfg.DefaultTimezone, DefaultTimezone)
	}
	if cfg.BrowserRuntime != DefaultBrowserRuntime {
		t.Errorf("BrowserRuntime = %q, want %q", cfg.BrowserRuntime, DefaultBrowserRuntime)
	}
	if cfg.SyncEnabled {
		t.Error("SyncEnabled = true, want false")
	}
}

func TestLoadBackupOverrides(t *testing.T) {
	env := map[string]string{
		"BACKUP_SCHEDULE_ENABLED":    "false",
		"BACKUP_JSON_EXPORT_ENABLED": "true",
		"BACKUP_RETENTION_DAYS":      "14",
		"BACKUP_MAX_COUNT":           "0",
	}
	cfg, err := Load(mapGetenv(env), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BackupScheduleEnabled || !cfg.BackupJSONExportEnabled || cfg.BackupRetentionDays != 14 || cfg.BackupMaxCount != 0 {
		t.Fatal("backup schedule or retention override was ignored")
	}
	for key := range env {
		if _, err := Load(mapGetenv(map[string]string{key: "-1"}), nil); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("expected a validation error for %s, got %v", key, err)
		}
	}
}

func TestLoadEnvAndFlagOverrides(t *testing.T) {
	env := map[string]string{
		"APP_HOST":                "127.0.0.1",
		"APP_PORT":                "9090",
		"APP_ORIGIN":              "https://media.internal",
		"TRUSTED_PROXIES":         "127.0.0.1, 10.0.0.0/8",
		"DATABASE_PATH":           "/tmp/test.sqlite",
		"POSTER_CACHE_DIR":        "/tmp/posters",
		"BACKUP_DIR":              "/tmp/backups",
		"LOG_LEVEL":               "DEBUG",
		"AUTH_SECRET":             strings.Repeat("a", 32),
		"HOUSEHOLD_PASSWORD_HASH": "$argon2id$v=19$m=65536,t=3,p=2$salt$hash",
		"TMDB_READ_TOKEN":         "tmdb-token",
		"DEFAULT_REGION":          "KR",
		"DEFAULT_LANGUAGE":        "ko-KR",
		"DEFAULT_TIMEZONE":        "Asia/Seoul",
		"BROWSER_RUNTIME":         "aside",
		"ASIDE_CLI_PATH":          "/usr/local/bin/aside",
		"SYNC_ENABLED":            "true",
		"SYNC_INGEST_TOKEN":       "ingest-secret",
	}

	cfg, err := Load(mapGetenv(env), []string{"-port", "8181", "-log-level", "warn"})
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.AppPort != 8181 {
		t.Errorf("AppPort = %d, want 8181 (flag override)", cfg.AppPort)
	}
	if cfg.LogLevel != "warn" {
		t.Errorf("LogLevel = %q, want warn (flag override)", cfg.LogLevel)
	}
	if len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0] != "127.0.0.1" || cfg.TrustedProxies[1] != "10.0.0.0/8" {
		t.Errorf("TrustedProxies = %v, want [127.0.0.1 10.0.0.0/8]", cfg.TrustedProxies)
	}
	if !cfg.SyncEnabled {
		t.Error("SyncEnabled = false, want true")
	}
	if cfg.BrowserRuntime != "aside" {
		t.Errorf("BrowserRuntime = %q, want aside", cfg.BrowserRuntime)
	}
}

func TestLoadValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "non-numeric port",
			env:  map[string]string{"APP_PORT": "abc"},
		},
		{
			name: "out-of-range port",
			env:  map[string]string{"APP_PORT": "70000"},
		},
		{
			name: "invalid log level",
			env:  map[string]string{"LOG_LEVEL": "verbose"},
		},
		{
			name: "invalid browser runtime",
			env:  map[string]string{"BROWSER_RUNTIME": "selenium"},
		},
		{
			name: "invalid sync bool",
			env:  map[string]string{"SYNC_ENABLED": "maybe"},
		},
		{
			name: "invalid trusted proxy",
			env:  map[string]string{"TRUSTED_PROXIES": "not-an-ip"},
		},
		{
			name: "invalid origin with path",
			env:  map[string]string{"APP_ORIGIN": "https://media.internal/subpath"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(mapGetenv(tc.env), nil); err == nil {
				t.Errorf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestValidateServeNonLoopbackGuard(t *testing.T) {
	// Valid Argon2id PHC string with 16-byte salt and 32-byte key.
	const validHash = "$argon2id$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

	t.Run("loopback refused without auth credentials", func(t *testing.T) {
		cfg, err := Load(mapGetenv(nil), nil)
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if err := cfg.ValidateServe(); err == nil {
			t.Error("expected ValidateServe() to refuse loopback startup without AUTH_SECRET and HOUSEHOLD_PASSWORD_HASH")
		}
	})

	t.Run("loopback refused with invalid password hash", func(t *testing.T) {
		cfg, err := Load(mapGetenv(map[string]string{
			"AUTH_SECRET":             strings.Repeat("x", 32),
			"HOUSEHOLD_PASSWORD_HASH": "not-an-argon2id-hash",
		}), nil)
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if err := cfg.ValidateServe(); err == nil {
			t.Error("expected ValidateServe() to reject malformed HOUSEHOLD_PASSWORD_HASH")
		}
	})

	t.Run("loopback allowed when auth credentials are valid", func(t *testing.T) {
		cfg, err := Load(mapGetenv(map[string]string{
			"AUTH_SECRET":             strings.Repeat("x", 32),
			"HOUSEHOLD_PASSWORD_HASH": validHash,
		}), nil)
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if err := cfg.ValidateServe(); err != nil {
			t.Errorf("ValidateServe() unexpected error on loopback: %v", err)
		}
	})

	t.Run("non-loopback refused without required security config", func(t *testing.T) {
		cfg, err := Load(mapGetenv(map[string]string{
			"APP_HOST": "0.0.0.0",
		}), nil)
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if err := cfg.ValidateServe(); err == nil {
			t.Error("expected ValidateServe() to refuse 0.0.0.0 without security config")
		}
	})

	t.Run("non-loopback refused with http origin", func(t *testing.T) {
		cfg, err := Load(mapGetenv(map[string]string{
			"APP_HOST":                "0.0.0.0",
			"APP_ORIGIN":              "http://media.internal",
			"TRUSTED_PROXIES":         "127.0.0.1",
			"AUTH_SECRET":             strings.Repeat("x", 32),
			"HOUSEHOLD_PASSWORD_HASH": validHash,
		}), nil)
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if err := cfg.ValidateServe(); err == nil {
			t.Error("expected ValidateServe() to require https:// APP_ORIGIN for non-loopback bind")
		}
	})

	t.Run("non-loopback allowed when all security fields valid", func(t *testing.T) {
		cfg, err := Load(mapGetenv(map[string]string{
			"APP_HOST":                "0.0.0.0",
			"APP_ORIGIN":              "https://media.internal",
			"TRUSTED_PROXIES":         "127.0.0.1,100.64.0.0/10",
			"AUTH_SECRET":             strings.Repeat("x", 32),
			"HOUSEHOLD_PASSWORD_HASH": validHash,
		}), nil)
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if err := cfg.ValidateServe(); err != nil {
			t.Errorf("ValidateServe() unexpected error: %v", err)
		}
		if !cfg.UsesHTTPS() {
			t.Error("expected UsesHTTPS() = true for https:// APP_ORIGIN")
		}
	})
}

func TestDataDirFlagAndEnvDerivedPaths(t *testing.T) {
	t.Run("data-dir flag derives default storage paths", func(t *testing.T) {
		cfg, err := Load(mapGetenv(nil), []string{"-data-dir", "/custom/data"})
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if cfg.DataDir != "/custom/data" {
			t.Errorf("DataDir = %q, want /custom/data", cfg.DataDir)
		}
		if want := filepath.Join("/custom/data", "db", "media.sqlite"); cfg.DatabasePath != want {
			t.Errorf("DatabasePath = %q, want %q", cfg.DatabasePath, want)
		}
		if want := filepath.Join("/custom/data", "posters"); cfg.PosterCacheDir != want {
			t.Errorf("PosterCacheDir = %q, want %q", cfg.PosterCacheDir, want)
		}
		if want := filepath.Join("/custom/data", "backups"); cfg.BackupDir != want {
			t.Errorf("BackupDir = %q, want %q", cfg.BackupDir, want)
		}
	})

	t.Run("data-dir flag overrides DATA_DIR env for derived defaults", func(t *testing.T) {
		cfg, err := Load(
			mapGetenv(map[string]string{"DATA_DIR": "/env/data"}),
			[]string{"-data-dir", "/flag/data"},
		)
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if want := filepath.Join("/flag/data", "db", "media.sqlite"); cfg.DatabasePath != want {
			t.Errorf("DatabasePath = %q, want %q", cfg.DatabasePath, want)
		}
		if want := filepath.Join("/flag/data", "posters"); cfg.PosterCacheDir != want {
			t.Errorf("PosterCacheDir = %q, want %q", cfg.PosterCacheDir, want)
		}
		if want := filepath.Join("/flag/data", "backups"); cfg.BackupDir != want {
			t.Errorf("BackupDir = %q, want %q", cfg.BackupDir, want)
		}
	})

	t.Run("explicit env and flag path overrides win over data-dir", func(t *testing.T) {
		cfg, err := Load(
			mapGetenv(map[string]string{
				"DATABASE_PATH":    "/explicit/env.sqlite",
				"POSTER_CACHE_DIR": "/explicit/env-posters",
			}),
			[]string{"-data-dir", "/custom/data", "-backup-dir", "/explicit/flag-backups"},
		)
		if err != nil {
			t.Fatalf("Load() error: %v", err)
		}
		if cfg.DatabasePath != "/explicit/env.sqlite" {
			t.Errorf("DatabasePath = %q, want /explicit/env.sqlite", cfg.DatabasePath)
		}
		if cfg.PosterCacheDir != "/explicit/env-posters" {
			t.Errorf("PosterCacheDir = %q, want /explicit/env-posters", cfg.PosterCacheDir)
		}
		if cfg.BackupDir != "/explicit/flag-backups" {
			t.Errorf("BackupDir = %q, want /explicit/flag-backups", cfg.BackupDir)
		}
	})
}

func TestSyncScheduleEnabledIsOptIn(t *testing.T) {
	cfg, err := Load(func(k string) string {
		if k == "SYNC_ENABLED" {
			return "true"
		}
		return ""
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.SyncEnabled || cfg.SyncScheduleEnabled {
		t.Fatalf("SyncEnabled=%v SyncScheduleEnabled=%v, want true/false", cfg.SyncEnabled, cfg.SyncScheduleEnabled)
	}
	cfg, err = Load(func(k string) string {
		if k == "SYNC_SCHEDULE_ENABLED" {
			return "true"
		}
		return ""
	}, nil)
	if err != nil || !cfg.SyncScheduleEnabled {
		t.Fatalf("explicit opt-in: %+v err=%v", cfg.SyncScheduleEnabled, err)
	}
	if _, err := Load(func(k string) string {
		if k == "SYNC_SCHEDULE_ENABLED" {
			return "maybe"
		}
		return ""
	}, nil); err == nil {
		t.Fatal("invalid SYNC_SCHEDULE_ENABLED must be rejected")
	}
}
