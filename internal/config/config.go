package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/henrysha/personal-media-hub/internal/auth"
)

const (
	DefaultAppHost         = "127.0.0.1"
	DefaultAppPort         = 8080
	DefaultDataDir         = "./data"
	DefaultDatabasePath    = "./data/db/media.sqlite"
	DefaultPosterCacheDir  = "./data/posters"
	DefaultBackupDir       = "./data/backups"
	DefaultLogLevel        = "info"
	DefaultRegion          = "US"
	DefaultLanguage        = "en-US"
	DefaultTimezone        = "America/New_York"
	DefaultBrowserRuntime  = "disabled"
	MinAuthSecretByteCount = 32
)

// Config holds typed application configuration loaded from environment variables
// and optional CLI flags, matching .env.example.
type Config struct {
	// Network & explicit loopback bind (C2)
	AppHost        string
	AppPort        int
	AppOrigin      string
	TrustedProxies []string

	// Storage & logging
	DataDir                 string
	DatabasePath            string
	PosterCacheDir          string
	BackupDir               string
	LogLevel                string
	BackupScheduleEnabled   bool
	BackupJSONExportEnabled bool
	BackupRetentionDays     int
	BackupMaxCount          int

	// Phase 1 household authentication (C1)
	AuthSecret            string
	HouseholdPasswordHash string

	// Catalog & regional defaults
	TMDBReadToken   string
	TMDBAPIKey      string
	DefaultRegion   string
	DefaultLanguage string
	DefaultTimezone string

	// Optional browser collection & scheduler (Phase 3)
	BrowserRuntime       string
	AsideCLIPath         string
	PlaywrightRunnerPath string
	SyncEnabled          bool
	// SyncScheduleEnabled opts in to automatic background collection under `mediahub serve`.
	// Manual Sync now and `mediahub sync --once` only need SyncEnabled.
	SyncScheduleEnabled bool
	SyncIngestToken     string
}

// ListenAddr returns the explicit host:port bind address.
func (c Config) ListenAddr() string {
	return net.JoinHostPort(c.AppHost, strconv.Itoa(c.AppPort))
}

// IsLoopback reports whether AppHost parses as a loopback IP address (127.0.0.1, ::1, etc.).
func (c Config) IsLoopback() bool {
	ip := net.ParseIP(strings.TrimSpace(c.AppHost))
	return ip != nil && ip.IsLoopback()
}

// UsesHTTPS reports whether APP_ORIGIN is configured with an https:// scheme.
func (c Config) UsesHTTPS() bool {
	if c.AppOrigin == "" {
		return false
	}
	u, err := url.Parse(c.AppOrigin)
	return err == nil && strings.EqualFold(u.Scheme, "https")
}

// Load parses configuration from getenv (typically os.Getenv) and optional CLI flags.
// CLI flags take precedence over environment variables, which take precedence over defaults.
func Load(getenv func(string) string, args []string) (Config, error) {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}

	rawDataDir := strings.TrimSpace(getenv("DATA_DIR"))
	dataDirExplicit := rawDataDir != ""
	dbPathExplicit := strings.TrimSpace(getenv("DATABASE_PATH")) != ""
	posterDirExplicit := strings.TrimSpace(getenv("POSTER_CACHE_DIR")) != ""
	backupDirExplicit := strings.TrimSpace(getenv("BACKUP_DIR")) != ""

	cfg := Config{
		AppHost:               envOrDefault(getenv, "APP_HOST", DefaultAppHost),
		AppPort:               DefaultAppPort,
		AppOrigin:             strings.TrimSpace(getenv("APP_ORIGIN")),
		TrustedProxies:        parseCSV(getenv("TRUSTED_PROXIES")),
		DataDir:               envOrDefault(getenv, "DATA_DIR", DefaultDataDir),
		DatabasePath:          envOrDefault(getenv, "DATABASE_PATH", DefaultDatabasePath),
		PosterCacheDir:        envOrDefault(getenv, "POSTER_CACHE_DIR", DefaultPosterCacheDir),
		BackupDir:             envOrDefault(getenv, "BACKUP_DIR", DefaultBackupDir),
		BackupScheduleEnabled: true,
		BackupRetentionDays:   30,
		BackupMaxCount:        30,
		LogLevel:              strings.ToLower(envOrDefault(getenv, "LOG_LEVEL", DefaultLogLevel)),
		AuthSecret:            getenv("AUTH_SECRET"),
		HouseholdPasswordHash: getenv("HOUSEHOLD_PASSWORD_HASH"),
		TMDBReadToken:         getenv("TMDB_READ_TOKEN"),
		TMDBAPIKey:            getenv("TMDB_API_KEY"),
		DefaultRegion:         envOrDefault(getenv, "DEFAULT_REGION", DefaultRegion),
		DefaultLanguage:       envOrDefault(getenv, "DEFAULT_LANGUAGE", DefaultLanguage),
		DefaultTimezone:       envOrDefault(getenv, "DEFAULT_TIMEZONE", DefaultTimezone),
		BrowserRuntime:        strings.ToLower(envOrDefault(getenv, "BROWSER_RUNTIME", DefaultBrowserRuntime)),
		AsideCLIPath:          strings.TrimSpace(getenv("ASIDE_CLI_PATH")),
		PlaywrightRunnerPath:  strings.TrimSpace(getenv("PLAYWRIGHT_RUNNER_PATH")),
		SyncIngestToken:       getenv("SYNC_INGEST_TOKEN"),
	}

	for _, setting := range []struct {
		key string
		dst *bool
	}{
		{"BACKUP_SCHEDULE_ENABLED", &cfg.BackupScheduleEnabled},
		{"BACKUP_JSON_EXPORT_ENABLED", &cfg.BackupJSONExportEnabled},
	} {
		if raw := strings.TrimSpace(getenv(setting.key)); raw != "" {
			value, err := strconv.ParseBool(raw)
			if err != nil {
				return Config{}, fmt.Errorf("invalid %s: expected a boolean", setting.key)
			}
			*setting.dst = value
		}
	}
	for _, setting := range []struct {
		key string
		dst *int
	}{
		{"BACKUP_RETENTION_DAYS", &cfg.BackupRetentionDays},
		{"BACKUP_MAX_COUNT", &cfg.BackupMaxCount},
	} {
		if raw := strings.TrimSpace(getenv(setting.key)); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || value < 0 {
				return Config{}, fmt.Errorf("invalid %s: expected a nonnegative integer", setting.key)
			}
			*setting.dst = int(value)
		}
	}

	if rawPort := strings.TrimSpace(getenv("APP_PORT")); rawPort != "" {
		port, err := strconv.Atoi(rawPort)
		if err != nil {
			return Config{}, fmt.Errorf("invalid APP_PORT %q: %w", rawPort, err)
		}
		cfg.AppPort = port
	}

	if rawSync := strings.TrimSpace(getenv("SYNC_ENABLED")); rawSync != "" {
		enabled, err := strconv.ParseBool(rawSync)
		if err != nil {
			return Config{}, fmt.Errorf("invalid SYNC_ENABLED %q: %w", rawSync, err)
		}
		cfg.SyncEnabled = enabled
	}
	if rawSchedule := strings.TrimSpace(getenv("SYNC_SCHEDULE_ENABLED")); rawSchedule != "" {
		enabled, err := strconv.ParseBool(rawSchedule)
		if err != nil {
			return Config{}, fmt.Errorf("invalid SYNC_SCHEDULE_ENABLED %q: %w", rawSchedule, err)
		}
		cfg.SyncScheduleEnabled = enabled
	}

	if len(args) > 0 {
		fs := flag.NewFlagSet("mediahub", flag.ContinueOnError)
		fs.SetOutput(io.Discard)

		var trustedProxiesFlag string
		trustedProxiesSet := false

		fs.StringVar(&cfg.AppHost, "host", cfg.AppHost, "HTTP bind host (default 127.0.0.1)")
		fs.IntVar(&cfg.AppPort, "port", cfg.AppPort, "HTTP bind port (default 8080)")
		fs.StringVar(&cfg.AppOrigin, "origin", cfg.AppOrigin, "Explicit external origin (https://...)")
		fs.Func("trusted-proxies", "Comma-separated trusted reverse-proxy IPs/CIDRs", func(v string) error {
			trustedProxiesFlag = v
			trustedProxiesSet = true
			return nil
		})
		fs.Func("data-dir", "Root directory for mutable runtime state (default ./data)", func(v string) error {
			cfg.DataDir = strings.TrimSpace(v)
			dataDirExplicit = true
			return nil
		})
		fs.Func("database-path", "SQLite database path", func(v string) error {
			cfg.DatabasePath = strings.TrimSpace(v)
			dbPathExplicit = true
			return nil
		})
		fs.Func("poster-cache-dir", "Local poster cache directory", func(v string) error {
			cfg.PosterCacheDir = strings.TrimSpace(v)
			posterDirExplicit = true
			return nil
		})
		fs.Func("backup-dir", "Backup directory", func(v string) error {
			cfg.BackupDir = strings.TrimSpace(v)
			backupDirExplicit = true
			return nil
		})
		fs.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Log level (debug, info, warn, error)")

		if err := fs.Parse(args); err != nil {
			return Config{}, err
		}
		if trustedProxiesSet {
			cfg.TrustedProxies = parseCSV(trustedProxiesFlag)
		}
		cfg.LogLevel = strings.ToLower(strings.TrimSpace(cfg.LogLevel))
		cfg.AppOrigin = strings.TrimSpace(cfg.AppOrigin)
	}

	// Derive implicit default storage paths from final DataDir after both env
	// and CLI flag precedence have been resolved.
	if dataDirExplicit && cfg.DataDir != "" {
		if !dbPathExplicit {
			cfg.DatabasePath = filepath.Join(cfg.DataDir, "db", "media.sqlite")
		}
		if !posterDirExplicit {
			cfg.PosterCacheDir = filepath.Join(cfg.DataDir, "posters")
		}
		if !backupDirExplicit {
			cfg.BackupDir = filepath.Join(cfg.DataDir, "backups")
		}
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// Validate checks syntactic and domain validity of all configured fields.
func (c Config) Validate() error {
	if strings.TrimSpace(c.AppHost) == "" {
		return errors.New("APP_HOST must not be empty")
	}
	if c.AppPort < 1 || c.AppPort > 65535 {
		return fmt.Errorf("APP_PORT must be between 1 and 65535, got %d", c.AppPort)
	}

	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("LOG_LEVEL must be one of debug, info, warn, error; got %q", c.LogLevel)
	}

	switch c.BrowserRuntime {
	case "disabled", "aside", "playwright":
	default:
		return fmt.Errorf("BROWSER_RUNTIME must be one of disabled, aside, playwright; got %q", c.BrowserRuntime)
	}

	if c.AppOrigin != "" {
		if err := validateOrigin(c.AppOrigin, false); err != nil {
			return fmt.Errorf("invalid APP_ORIGIN: %w", err)
		}
	}

	for _, entry := range c.TrustedProxies {
		if err := validateIPOrCIDR(entry); err != nil {
			return fmt.Errorf("invalid TRUSTED_PROXIES entry %q: %w", entry, err)
		}
	}

	return nil
}

// ValidateServe enforces the fail-closed startup guard (C1, C2):
//  1. Every serve invocation requires AUTH_SECRET (>= 32 bytes) and a valid
//     Argon2id PHC HOUSEHOLD_PASSWORD_HASH.
//  2. Non-loopback bindings additionally require APP_ORIGIN (https://...) and
//     TRUSTED_PROXIES (valid IP/CIDR entries).
func (c Config) ValidateServe() error {
	if err := c.Validate(); err != nil {
		return err
	}

	var missingAuth []string
	if len(c.AuthSecret) < MinAuthSecretByteCount {
		missingAuth = append(missingAuth, fmt.Sprintf("AUTH_SECRET (>= %d bytes)", MinAuthSecretByteCount))
	}
	if strings.TrimSpace(c.HouseholdPasswordHash) == "" {
		missingAuth = append(missingAuth, "HOUSEHOLD_PASSWORD_HASH (Argon2id PHC hash)")
	} else if err := auth.ValidatePHCHash(c.HouseholdPasswordHash); err != nil {
		return fmt.Errorf("invalid HOUSEHOLD_PASSWORD_HASH: %w", err)
	}

	if c.IsLoopback() {
		if len(missingAuth) > 0 {
			return fmt.Errorf(
				"refusing to start server without required household authentication configuration: %s",
				strings.Join(missingAuth, ", "),
			)
		}
		return nil
	}

	missing := append([]string(nil), missingAuth...)
	if c.AppOrigin == "" {
		missing = append(missing, "APP_ORIGIN (https://...)")
	} else if err := validateOrigin(c.AppOrigin, true); err != nil {
		return fmt.Errorf("refusing non-loopback bind on %s: invalid APP_ORIGIN: %w", c.AppHost, err)
	}
	if len(c.TrustedProxies) == 0 {
		missing = append(missing, "TRUSTED_PROXIES")
	}

	if len(missing) > 0 {
		return fmt.Errorf(
			"refusing non-loopback bind on %s without required security configuration: %s",
			c.AppHost,
			strings.Join(missing, ", "),
		)
	}

	return nil
}

func validateOrigin(raw string, requireHTTPS bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if requireHTTPS && u.Scheme != "https" {
		return errors.New("must use https scheme")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("scheme must be http or https")
	}
	if u.Host == "" {
		return errors.New("host must not be empty")
	}
	if u.Path != "" && u.Path != "/" {
		return errors.New("origin must not include a path")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("origin must not include query or fragment")
	}
	return nil
}

func validateIPOrCIDR(raw string) error {
	if _, err := netip.ParseAddr(raw); err == nil {
		return nil
	}
	if _, err := netip.ParsePrefix(raw); err == nil {
		return nil
	}
	return errors.New("must be a valid IP address or CIDR prefix")
}

func envOrDefault(getenv func(string) string, key, fallback string) string {
	if val := strings.TrimSpace(getenv(key)); val != "" {
		return val
	}
	return fallback
}

func parseCSV(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
