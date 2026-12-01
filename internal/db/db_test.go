package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

func openTestDB(t *testing.T) (*DB, string) {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	dbPath := filepath.Join(dataDir, "db", "media.sqlite")
	d, err := Open(context.Background(), Options{
		DataDir:      dataDir,
		DatabasePath: dbPath,
		AutoMigrate:  true,
	})
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Errorf("Close() error: %v", err)
		}
	})
	return d, dataDir
}

func TestDataDirAndDBFilePermissions(t *testing.T) {
	d, dataDir := openTestDB(t)

	// Force a write so WAL/SHM files exist on disk.
	ctx := context.Background()
	if err := d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		return q.UpsertSetting(ctx, sqlc.UpsertSettingParams{
			Key:       "region",
			ValueJson: `"US"`,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		})
	}); err != nil {
		t.Fatalf("UpsertSetting() error: %v", err)
	}

	dirs := append([]string{dataDir}, func() []string {
		out := make([]string, 0, len(DataSubdirs))
		for _, sub := range DataSubdirs {
			out = append(out, filepath.Join(dataDir, sub))
		}
		return out
	}()...)

	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", dir)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("dir %s perm = %04o, want 0700", dir, perm)
		}
	}

	info, err := os.Stat(d.Path())
	if err != nil {
		t.Fatalf("stat db file %s: %v", d.Path(), err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("db file %s perm = %04o, want 0600", d.Path(), perm)
	}

	// If WAL/SHM sidecar files exist, verify they were chmodded to 0600 on Open.
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := d.Path() + suffix
		if sInfo, err := os.Stat(sidecar); err == nil {
			if perm := sInfo.Mode().Perm(); perm != 0o600 {
				t.Errorf("sidecar %s perm = %04o, want 0600", sidecar, perm)
			}
		}
	}
}

func TestPerConnectionPragmasAndPoolConfig(t *testing.T) {
	d, _ := openTestDB(t)
	ctx := context.Background()

	if got := d.Write().Stats().MaxOpenConnections; got != 1 {
		t.Errorf("dbWrite MaxOpenConnections = %d, want 1", got)
	}
	if got, want := d.Read().Stats().MaxOpenConnections, ReadPoolSize(); got != want || got < 4 {
		t.Errorf("dbRead MaxOpenConnections = %d, want %d (>= 4)", got, want)
	}

	verifyConnPragmas := func(t *testing.T, label string, conn *sql.Conn) {
		t.Helper()
		var journalMode string
		if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
			t.Fatalf("%s PRAGMA journal_mode: %v", label, err)
		}
		if strings.ToLower(journalMode) != "wal" {
			t.Errorf("%s journal_mode = %q, want wal", label, journalMode)
		}

		var synchronous int
		if err := conn.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&synchronous); err != nil {
			t.Fatalf("%s PRAGMA synchronous: %v", label, err)
		}
		if synchronous != 1 { // 1 = NORMAL
			t.Errorf("%s synchronous = %d, want 1 (NORMAL)", label, synchronous)
		}

		var foreignKeys int
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
			t.Fatalf("%s PRAGMA foreign_keys: %v", label, err)
		}
		if foreignKeys != 1 {
			t.Errorf("%s foreign_keys = %d, want 1 (ON)", label, foreignKeys)
		}

		var busyTimeout int
		if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
			t.Fatalf("%s PRAGMA busy_timeout: %v", label, err)
		}
		if busyTimeout != 5000 {
			t.Errorf("%s busy_timeout = %d, want 5000", label, busyTimeout)
		}

		var tempStore int
		if err := conn.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&tempStore); err != nil {
			t.Fatalf("%s PRAGMA temp_store: %v", label, err)
		}
		if tempStore != 2 { // 2 = MEMORY
			t.Errorf("%s temp_store = %d, want 2 (MEMORY)", label, tempStore)
		}
	}

	writeConn, err := d.Write().Conn(ctx)
	if err != nil {
		t.Fatalf("dbWrite.Conn: %v", err)
	}
	verifyConnPragmas(t, "dbWrite", writeConn)
	_ = writeConn.Close()

	// Hold 4 concurrent connections open on dbRead so SQLite opens 4 distinct physical connections
	// and verify the connection hook applied all PRAGMAs on every single one.
	const numReadConns = 4
	conns := make([]*sql.Conn, 0, numReadConns)
	for i := range numReadConns {
		c, err := d.Read().Conn(ctx)
		if err != nil {
			t.Fatalf("dbRead.Conn[%d]: %v", i, err)
		}
		conns = append(conns, c)
		verifyConnPragmas(t, fmt.Sprintf("dbRead[%d]", i), c)
	}
	for _, c := range conns {
		_ = c.Close()
	}
}

func TestConcurrentWALReadersAndBeginImmediateWriters(t *testing.T) {
	d, _ := openTestDB(t)
	ctx := context.Background()

	const (
		numWriters      = 4
		writesPerWriter = 30
		numReaders      = 8
	)

	stopReaders := make(chan struct{})
	errCh := make(chan error, numWriters+numReaders)

	var readerWG sync.WaitGroup
	for r := range numReaders {
		readerWG.Add(1)
		go func(readerID int) {
			defer readerWG.Done()
			q := d.ReadQueries()
			for {
				select {
				case <-stopReaders:
					return
				default:
					if _, err := q.ListSettings(ctx); err != nil {
						errCh <- fmt.Errorf("reader %d ListSettings: %w", readerID, err)
						return
					}
				}
			}
		}(r)
	}

	var writerWG sync.WaitGroup
	for w := range numWriters {
		writerWG.Add(1)
		go func(writerID int) {
			defer writerWG.Done()
			for i := range writesPerWriter {
				key := fmt.Sprintf("w%d_k%d", writerID, i)
				err := d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
					return q.UpsertSetting(ctx, sqlc.UpsertSettingParams{
						Key:       key,
						ValueJson: fmt.Sprintf(`{"writer":%d,"seq":%d}`, writerID, i),
						UpdatedAt: time.Now().UTC().Format(time.RFC3339),
					})
				})
				if err != nil {
					errCh <- fmt.Errorf("writer %d seq %d: %w", writerID, i, err)
					return
				}
			}
		}(w)
	}

	writerWG.Wait()
	close(stopReaders)
	readerWG.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("concurrent WAL error (expected zero SQLITE_BUSY or other errors): %v", err)
	}

	settings, err := d.ReadQueries().ListSettings(ctx)
	if err != nil {
		t.Fatalf("ListSettings() error: %v", err)
	}
	wantCount := numWriters * writesPerWriter
	if len(settings) != wantCount {
		t.Errorf("settings count = %d, want %d", len(settings), wantCount)
	}
}

func TestPhase1MigrationsAll13TablesAndForeignKeyCheck(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	dbPath := filepath.Join(dataDir, "db", "media.sqlite")

	// Open without AutoMigrate first so we explicitly test sequential migration from an empty DB.
	d, err := Open(ctx, Options{
		DataDir:      dataDir,
		DatabasePath: dbPath,
		AutoMigrate:  false,
	})
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	if err := d.Migrate(ctx); err != nil {
		t.Fatalf("first Migrate() error: %v", err)
	}
	applied1, err := d.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations() error: %v", err)
	}
	if len(applied1) < 2 {
		t.Fatalf("expected >= 2 applied migrations, got %v", applied1)
	}

	// Re-running Migrate must be idempotent.
	if err := d.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate() (idempotency) error: %v", err)
	}
	applied2, err := d.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations() after rerun error: %v", err)
	}
	if len(applied2) != len(applied1) {
		t.Fatalf("applied migrations changed on rerun: %v -> %v", applied1, applied2)
	}

	// Verify all 13 Phase 1 relational tables exist.
	phase1Tables := []string{
		"sessions",
		"profiles",
		"profile_members",
		"media_titles",
		"media_title_aliases",
		"episodes",
		"external_ids",
		"library_entries",
		"providers",
		"provider_tmdb_mappings",
		"availability",
		"watch_events",
		"settings",
	}
	for _, tbl := range phase1Tables {
		var name string
		err := d.Read().QueryRowContext(
			ctx,
			`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`,
			tbl,
		).Scan(&name)
		if err != nil {
			t.Errorf("expected Phase 1 table %q to exist: %v", tbl, err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	expires := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)

	// Populate sample rows across all 13 Phase 1 tables.
	err = d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		// 1. profiles (individual + household)
		if _, err := q.CreateProfile(ctx, sqlc.CreateProfileParams{
			ID:              "prof_alice",
			Name:            "Alice",
			Kind:            "individual",
			PreferencesJson: `{"languages":["en","ko"]}`,
			CreatedAt:       now,
			UpdatedAt:       now,
		}); err != nil {
			return fmt.Errorf("CreateProfile alice: %w", err)
		}
		if _, err := q.CreateProfile(ctx, sqlc.CreateProfileParams{
			ID:              "prof_house",
			Name:            "Household",
			Kind:            "household",
			PreferencesJson: `{}`,
			CreatedAt:       now,
			UpdatedAt:       now,
		}); err != nil {
			return fmt.Errorf("CreateProfile household: %w", err)
		}

		// 2. profile_members
		if err := q.AddProfileMember(ctx, sqlc.AddProfileMemberParams{
			HouseholdProfileID: "prof_house",
			MemberProfileID:    "prof_alice",
		}); err != nil {
			return fmt.Errorf("AddProfileMember: %w", err)
		}

		// 3. sessions
		if _, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
			ID:                   "sess_1",
			TokenHash:            "sha256_dummy_token_hash",
			ActiveProfileID:      sql.NullString{String: "prof_alice", Valid: true},
			UnlockedProfilesJson: `["prof_alice"]`,
			CreatedAt:            now,
			LastSeenAt:           now,
			ExpiresAt:            expires,
			UserAgent:            "test-agent",
			IpAddr:               "127.0.0.1",
		}); err != nil {
			return fmt.Errorf("CreateSession: %w", err)
		}

		// 4. media_titles
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID:                "title_squid_game",
			Type:              "tv",
			TmdbID:            sql.NullInt64{Int64: 93405, Valid: true},
			Title:             "Squid Game",
			OriginalTitle:     "오징어 게임",
			OriginalLanguage:  "ko",
			ReleaseYear:       sql.NullInt64{Int64: 2021, Valid: true},
			RuntimeMinutes:    sql.NullInt64{Int64: 54, Valid: true},
			SeriesStatus:      sql.NullString{String: "returning", Valid: true},
			SeasonCount:       sql.NullInt64{Int64: 2, Valid: true},
			MetadataJson:      `{"genres":["Drama","Mystery"]}`,
			FetchedAt:         now,
			EpisodesFetchedAt: sql.NullString{String: now, Valid: true},
		}); err != nil {
			return fmt.Errorf("UpsertMediaTitle: %w", err)
		}

		// 5. media_title_aliases
		if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
			TitleID:         "title_squid_game",
			Alias:           "오징어 게임",
			NormalizedAlias: NormalizeAlias("오징어 게임"),
			LanguageTag:     "ko",
			Source:          "tmdb",
		}); err != nil {
			return fmt.Errorf("UpsertMediaTitleAlias: %w", err)
		}

		// 6. episodes
		if _, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
			ID:             "ep_sg_s1e1",
			TitleID:        "title_squid_game",
			TmdbEpisodeID:  sql.NullInt64{Int64: 1922715, Valid: true},
			SeasonNumber:   1,
			EpisodeNumber:  1,
			Name:           "Red Light, Green Light",
			AirDate:        sql.NullString{String: "2021-09-17", Valid: true},
			RuntimeSeconds: sql.NullInt64{Int64: 3600, Valid: true},
		}); err != nil {
			return fmt.Errorf("UpsertEpisode: %w", err)
		}

		// 7. external_ids (both title and episode)
		if _, err := q.UpsertExternalID(ctx, sqlc.UpsertExternalIDParams{
			ID:         "ext_imdb_title",
			Namespace:  "imdb",
			ExternalID: "tt10919420",
			EntityType: "title",
			TitleID:    sql.NullString{String: "title_squid_game", Valid: true},
			Confidence: 1.0,
		}); err != nil {
			return fmt.Errorf("UpsertExternalID title: %w", err)
		}
		if _, err := q.UpsertExternalID(ctx, sqlc.UpsertExternalIDParams{
			ID:         "ext_netflix_ep",
			Namespace:  "netflix",
			ExternalID: "81262746",
			EntityType: "episode",
			EpisodeID:  sql.NullString{String: "ep_sg_s1e1", Valid: true},
			Confidence: 0.95,
		}); err != nil {
			return fmt.Errorf("UpsertExternalID episode: %w", err)
		}

		// 8. library_entries
		if _, err := q.UpsertLibraryEntry(ctx, sqlc.UpsertLibraryEntryParams{
			ProfileID:      "prof_alice",
			TitleID:        "title_squid_game",
			Watchlist:      1,
			Favorite:       1,
			StatusOverride: sql.NullString{String: "watching", Valid: true},
			Rating:         sql.NullInt64{Int64: 9, Valid: true},
			Notes:          "Great thriller",
			CreatedAt:      now,
			UpdatedAt:      now,
		}); err != nil {
			return fmt.Errorf("UpsertLibraryEntry: %w", err)
		}

		// 9. providers
		if _, err := q.UpsertProvider(ctx, sqlc.UpsertProviderParams{
			ID:          "netflix",
			DisplayName: "Netflix",
			HomeUrl:     "https://www.netflix.com",
			AccountUrl:  sql.NullString{String: "https://www.netflix.com/account", Valid: true},
			IsActive:    1,
		}); err != nil {
			return fmt.Errorf("UpsertProvider: %w", err)
		}

		// 10. provider_tmdb_mappings
		if _, err := q.UpsertProviderTMDBMapping(ctx, sqlc.UpsertProviderTMDBMappingParams{
			ProviderID:       "netflix",
			Region:           "US",
			TmdbProviderID:   8,
			TierKind:         "standard",
			IncludeByDefault: 1,
		}); err != nil {
			return fmt.Errorf("UpsertProviderTMDBMapping: %w", err)
		}

		// 11. availability
		if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
			ID:             "avail_sg_nf_us",
			TitleID:        "title_squid_game",
			ProviderID:     "netflix",
			TmdbProviderID: 8,
			Region:         "US",
			OfferType:      "flatrate",
			SourceLink:     sql.NullString{String: "https://www.themoviedb.org/tv/93405/watch", Valid: true},
			ObservedAt:     now,
			ExpiresAt:      expires,
		}); err != nil {
			return fmt.Errorf("UpsertAvailability: %w", err)
		}

		// 12. watch_events (original + append-only correction with superseded_by_id + voided row)
		if _, err := q.CreateWatchEvent(ctx, sqlc.CreateWatchEventParams{
			ID:               "we_1",
			ProfileID:        sql.NullString{String: "prof_alice", Valid: true},
			TitleID:          "title_squid_game",
			EpisodeID:        sql.NullString{String: "ep_sg_s1e1", Valid: true},
			ProviderID:       sql.NullString{String: "netflix", Valid: true},
			Source:           "netflix_csv",
			ExternalEventKey: sql.NullString{String: "nf_row_1", Valid: true},
			WatchedDate:      "2026-11-20",
			CompletionState:  "completed",
			CreatedAt:        now,
		}); err != nil {
			return fmt.Errorf("CreateWatchEvent original: %w", err)
		}
		if _, err := q.CreateWatchEvent(ctx, sqlc.CreateWatchEventParams{
			ID:              "we_2_correction",
			ProfileID:       sql.NullString{String: "prof_alice", Valid: true},
			TitleID:         "title_squid_game",
			EpisodeID:       sql.NullString{String: "ep_sg_s1e1", Valid: true},
			ProviderID:      sql.NullString{String: "netflix", Valid: true},
			Source:          "correction",
			WatchedDate:     "2026-11-21",
			WatchedAt:       sql.NullString{String: now, Valid: true},
			ProgressSeconds: sql.NullInt64{Int64: 3600, Valid: true},
			CompletionState: "completed",
			CreatedAt:       now,
		}); err != nil {
			return fmt.Errorf("CreateWatchEvent correction: %w", err)
		}
		if err := q.SupersedeWatchEvent(ctx, sqlc.SupersedeWatchEventParams{
			SupersededByID: sql.NullString{String: "we_2_correction", Valid: true},
			ID:             "we_1",
		}); err != nil {
			return fmt.Errorf("SupersedeWatchEvent: %w", err)
		}
		if _, err := q.CreateWatchEvent(ctx, sqlc.CreateWatchEventParams{
			ID:              "we_3_voided",
			ProfileID:       sql.NullString{String: "prof_alice", Valid: true},
			TitleID:         "title_squid_game",
			Source:          "manual",
			WatchedDate:     "2026-11-22",
			CompletionState: "completed",
			VoidedAt:        sql.NullString{String: now, Valid: true},
			CreatedAt:       now,
		}); err != nil {
			return fmt.Errorf("CreateWatchEvent voided: %w", err)
		}

		// 13. settings
		if err := q.UpsertSetting(ctx, sqlc.UpsertSettingParams{
			Key:       "timezone",
			ValueJson: `"America/New_York"`,
			UpdatedAt: now,
		}); err != nil {
			return fmt.Errorf("UpsertSetting: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("populate all 13 tables: %v", err)
	}

	// Verify active watch events exclude superseded and voided rows.
	activeEvents, err := d.ReadQueries().ListActiveWatchEventsByProfile(ctx, sql.NullString{String: "prof_alice", Valid: true})
	if err != nil {
		t.Fatalf("ListActiveWatchEventsByProfile: %v", err)
	}
	if len(activeEvents) != 1 || activeEvents[0].ID != "we_2_correction" {
		t.Errorf("active watch events = %+v, want only we_2_correction", activeEvents)
	}

	// Verify PRAGMA foreign_key_check returns zero violations.
	rows, err := d.Read().QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("PRAGMA foreign_key_check: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var tbl string
		var rowid sql.NullInt64
		var parent string
		var fkid int
		_ = rows.Scan(&tbl, &rowid, &parent, &fkid)
		t.Errorf("foreign_key_check violation: table=%s rowid=%v parent=%s fkid=%d", tbl, rowid, parent, fkid)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("foreign_key_check rows.Err: %v", err)
	}

	// Verify scoped partial unique index prevents duplicate external_event_key even if original is superseded.
	dupErr := d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		_, err := q.CreateWatchEvent(ctx, sqlc.CreateWatchEventParams{
			ID:               "we_dup",
			ProfileID:        sql.NullString{String: "prof_alice", Valid: true},
			TitleID:          "title_squid_game",
			ProviderID:       sql.NullString{String: "netflix", Valid: true},
			Source:           "netflix_csv",
			ExternalEventKey: sql.NullString{String: "nf_row_1", Valid: true},
			WatchedDate:      "2026-11-20",
			CompletionState:  "completed",
			CreatedAt:        now,
		})
		return err
	})
	if dupErr == nil {
		t.Error("expected duplicate external_event_key insert to fail unique index")
	}

	// Verify HTTPS-only CHECK constraint on providers.home_url.
	badURLErr := d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		_, err := q.UpsertProvider(ctx, sqlc.UpsertProviderParams{
			ID:          "bad_provider",
			DisplayName: "Bad",
			HomeUrl:     "javascript:alert(1)",
			IsActive:    1,
		})
		return err
	})
	if badURLErr == nil {
		t.Error("expected non-https provider home_url to fail CHECK constraint")
	}
}

func TestExistingParentDirModePreservedAndRelativeDBPath(t *testing.T) {
	ctx := context.Background()

	t.Run("existing custom parent dir keeps its permissions", func(t *testing.T) {
		sharedDir := filepath.Join(t.TempDir(), "shared")
		if err := os.Mkdir(sharedDir, 0o755); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		if err := os.Chmod(sharedDir, 0o755); err != nil {
			t.Fatalf("Chmod: %v", err)
		}

		dbPath := filepath.Join(sharedDir, "custom.sqlite")
		d, err := Open(ctx, Options{
			DatabasePath: dbPath,
			AutoMigrate:  true,
		})
		if err != nil {
			t.Fatalf("Open() error: %v", err)
		}
		defer func() { _ = d.Close() }()

		dirInfo, err := os.Stat(sharedDir)
		if err != nil {
			t.Fatalf("Stat(%s): %v", sharedDir, err)
		}
		if perm := dirInfo.Mode().Perm(); perm != 0o755 {
			t.Errorf("existing parent dir perm = %04o, want 0755 (unchanged)", perm)
		}

		fileInfo, err := os.Stat(dbPath)
		if err != nil {
			t.Fatalf("Stat(%s): %v", dbPath, err)
		}
		if perm := fileInfo.Mode().Perm(); perm != 0o600 {
			t.Errorf("db file perm = %04o, want 0600", perm)
		}
	})

	t.Run("plain relative DB filename preserves cwd permissions", func(t *testing.T) {
		workDir := filepath.Join(t.TempDir(), "cwd")
		if err := os.Mkdir(workDir, 0o755); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		if err := os.Chmod(workDir, 0o755); err != nil {
			t.Fatalf("Chmod: %v", err)
		}
		t.Chdir(workDir)

		d, err := Open(ctx, Options{
			DatabasePath: "local.sqlite",
			AutoMigrate:  true,
		})
		if err != nil {
			t.Fatalf("Open(local.sqlite) error: %v", err)
		}
		defer func() { _ = d.Close() }()

		cwdInfo, err := os.Stat(workDir)
		if err != nil {
			t.Fatalf("Stat(%s): %v", workDir, err)
		}
		if perm := cwdInfo.Mode().Perm(); perm != 0o755 {
			t.Errorf("cwd perm = %04o, want 0755 (unchanged)", perm)
		}

		fileInfo, err := os.Stat(filepath.Join(workDir, "local.sqlite"))
		if err != nil {
			t.Fatalf("Stat(local.sqlite): %v", err)
		}
		if perm := fileInfo.Mode().Perm(); perm != 0o600 {
			t.Errorf("relative db file perm = %04o, want 0600", perm)
		}
	})

	t.Run("unsuitable parent path returns clear error", func(t *testing.T) {
		filePath := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		_, err := Open(ctx, Options{
			DatabasePath: filepath.Join(filePath, "media.sqlite"),
		})
		if err == nil {
			t.Fatal("expected error when database parent path is a regular file")
		}
		if !strings.Contains(err.Error(), "not a directory") {
			t.Errorf("error = %q, want substring %q", err.Error(), "not a directory")
		}
	})
}

func TestReadPoolEnforcesReadOnlyAcrossConnections(t *testing.T) {
	d, _ := openTestDB(t)
	ctx := context.Background()

	// Seed a row through dbWrite so dbRead has data to read.
	if err := d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		return q.UpsertSetting(ctx, sqlc.UpsertSettingParams{
			Key:       "readonly_check",
			ValueJson: `"ok"`,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		})
	}); err != nil {
		t.Fatalf("seed setting via dbWrite: %v", err)
	}

	const numConns = 4
	conns := make([]*sql.Conn, 0, numConns)
	for i := range numConns {
		c, err := d.Read().Conn(ctx)
		if err != nil {
			t.Fatalf("dbRead.Conn[%d]: %v", i, err)
		}
		conns = append(conns, c)

		var queryOnly int
		if err := c.QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly); err != nil {
			t.Fatalf("dbRead[%d] PRAGMA query_only: %v", i, err)
		}
		if queryOnly != 1 {
			t.Errorf("dbRead[%d] query_only = %d, want 1", i, queryOnly)
		}

		var val string
		if err := c.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key = 'readonly_check'`).Scan(&val); err != nil {
			t.Fatalf("dbRead[%d] SELECT failed: %v", i, err)
		}
		if val != `"ok"` {
			t.Errorf("dbRead[%d] SELECT = %q, want %q", i, val, `"ok"`)
		}

		if _, err := c.ExecContext(
			ctx,
			`INSERT INTO settings (key, value_json, updated_at) VALUES (?, ?, ?)`,
			fmt.Sprintf("illegal_write_%d", i),
			`"nope"`,
			time.Now().UTC().Format(time.RFC3339),
		); err == nil {
			t.Errorf("dbRead[%d] INSERT unexpectedly succeeded; expected read-only error", i)
		}

		if _, err := c.ExecContext(ctx, `CREATE TABLE illegal_ddl (id TEXT PRIMARY KEY)`); err == nil {
			t.Errorf("dbRead[%d] CREATE TABLE unexpectedly succeeded; expected read-only error", i)
		}
	}
	for _, c := range conns {
		_ = c.Close()
	}
}

func TestConcurrentMigrateIsSafe(t *testing.T) {
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	dbPath := filepath.Join(dataDir, "db", "media.sqlite")

	d, err := Open(ctx, Options{
		DataDir:      dataDir,
		DatabasePath: dbPath,
		AutoMigrate:  false,
	})
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	const workers = 6
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := d.Migrate(ctx); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("concurrent Migrate() failed: %v", err)
	}

	applied, err := d.AppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("AppliedMigrations(): %v", err)
	}
	embedded, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("EmbeddedMigrations(): %v", err)
	}
	if len(applied) != len(embedded) {
		t.Errorf("applied migrations = %d, want %d", len(applied), len(embedded))
	}
}
