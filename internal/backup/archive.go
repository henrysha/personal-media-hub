package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db"
)

const (
	SchemaVersion   = 1
	MaxRestoreBytes = 10 << 20
)

var ErrInvalidArchive = errors.New("invalid restore archive")

type Archive struct {
	SchemaVersion int                         `json:"schema_version" enum:"1"`
	ExportedAt    time.Time                   `json:"exported_at"`
	Tables        map[string][]map[string]any `json:"tables" doc:"Version 1 tables as arrays of rows keyed by column name, including optional browser sync tables"`
}

type archiveTable struct {
	name   string
	fields string
}

// Version 1 stores relational data in dependency order. Pre-Phase-3 v1
// archives lack the optional sync tables and nullable sync foreign keys. Restore
// fills those with empty arrays and NULLs. Sync-staged import_records reference
// a sync_runs row in the archive instead of an import_jobs row.
// Active lease owners and expirations are excluded. Restore clears active leases
// and retains the higher of the archived and local fencing counters for each
// restored connection. Commit receipts carry the original lease owner and stay
// local to the database that accepted the commit.
// Fields default to TEXT, with i/r for INTEGER/REAL and ? for nullable columns.
// Keep the allowlist explicit so migrations cannot silently export new columns.
var archiveTables = []archiveTable{
	{"profiles", "id name kind preferences_json created_at updated_at"},
	{"profile_members", "household_profile_id member_profile_id"},
	{"media_titles", "id type tmdb_id:i? title original_title original_language release_year:i? runtime_minutes:i? series_status? season_count:i? poster_local_path? metadata_json fetched_at episodes_fetched_at?"},
	{"media_title_aliases", "id:i title_id alias normalized_alias language_tag source"},
	{"episodes", "id title_id tmdb_episode_id:i? season_number:i episode_number:i name air_date? runtime_seconds:i?"},
	{"external_ids", "id namespace external_id entity_type title_id? episode_id? confidence:r"},
	{"library_entries", "profile_id title_id watchlist:i favorite:i status_override? rating:i? notes dismissed_at? created_at updated_at"},
	{"providers", "id display_name home_url account_url? is_active:i"},
	{"provider_tmdb_mappings", "provider_id region tmdb_provider_id:i tier_kind include_by_default:i"},
	{"subscriptions", "id name billing_interval interval_months:i started_on ended_on? next_renewal_on? status must_keep:i commitment_until? notes plan_tier created_at updated_at"},
	{"subscription_price_periods", "id subscription_id currency amount_minor:i reporting_fx_rate:r effective_from effective_to? created_at"},
	{"subscription_entitlements", "subscription_id provider_id plan_tier? cost_weight:r"},
	{"import_jobs", "id profile_id? format source_sha256 date_order? status counts_json error_message? created_at completed_at?"},
	{"connections", "id provider_id adapter enabled:i browser_profile_ref target_profile_name enabled_capabilities pending_removal_run_id? lease_token:i last_success_at? health_state health_detail created_at updated_at"},
	{"provider_profiles", "id connection_id external_profile_key display_name profile_id? is_kids:i is_shared:i created_at updated_at last_complete_watchlist_at? last_complete_watchlist_lease_token:i? last_complete_watchlist_commit_seq:i? superseded_by_profile_key?"},
	{"sync_runs", "id connection_id lease_token:i capability started_at finished_at? status checkpoint_cursor? counts_json warnings_json sanitized_error? commit_payload_sha256? proposed_removals_json commit_seq:i?"},
	{"playback_snapshots", "id profile_id? provider_profile_id? title_id episode_id? provider_id progress_seconds:i? duration_seconds:i? observed_at"},
	{"provider_watchlist_items", "id provider_profile_id title_id external_item_key? first_seen_at last_seen_at removed_at? last_sync_run_id?"},
	{"import_records", "id import_job_id? sync_run_id? provider_profile_id? target_profile_id? source_key sanitized_payload_json payload_sha256 match_status matched_title_id? matched_episode_id? created_at resolved_at?"},
	{"watch_events", "id profile_id? sync_run_id? provider_profile_id? title_id episode_id? provider_id? source external_event_key? watched_date watched_at? progress_seconds:i? completion_state superseded_by_id? voided_at? created_at import_record_id?"},
	{"settings", "key value_json updated_at"},
}

var optionalSyncTables = map[string]bool{
	"connections": true, "provider_profiles": true, "sync_runs": true,
	"playback_snapshots": true, "provider_watchlist_items": true,
}

func isLocalOnlySettingKey(key string) bool {
	return key == instanceIDKey || key == auth.HouseholdPasswordHashSettingKey
}

func (t archiveTable) columns() []string {
	fields := strings.Fields(t.fields)
	for i, field := range fields {
		fields[i], _, _ = strings.Cut(strings.TrimSuffix(field, "?"), ":")
	}
	return fields
}

// Export reads every table and checks access within one WAL read transaction.
func Export(ctx context.Context, source *sql.DB, authorize Authorize) (Archive, error) {
	tx, err := source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Archive{}, err
	}
	defer tx.Rollback()
	if authorize != nil {
		if err := authorize(ctx, tx); err != nil {
			return Archive{}, err
		}
	}
	result := Archive{
		SchemaVersion: SchemaVersion, ExportedAt: time.Now().UTC(),
		Tables: make(map[string][]map[string]any, len(archiveTables)),
	}
	for _, table := range archiveTables {
		rows, err := exportTable(ctx, tx, table)
		if err != nil {
			return Archive{}, fmt.Errorf("export %s: %w", table.name, err)
		}
		result.Tables[table.name] = rows
	}
	return result, nil
}

func exportTable(ctx context.Context, tx *sql.Tx, table archiveTable) ([]map[string]any, error) {
	columns := table.columns()
	names := strings.Join(columns, ", ")
	query := "SELECT " + names + " FROM " + table.name
	var args []any
	if table.name == "settings" {
		query += " WHERE key NOT IN (?, ?)"
		args = append(args, instanceIDKey, auth.HouseholdPasswordHashSettingKey)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY "+names, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []map[string]any{}
	values := make([]any, len(columns))
	targets := make([]any, len(columns))
	for i := range values {
		targets[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(columns))
		for i, column := range columns {
			row[column] = values[i]
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

type PreparedRestore struct {
	archive Archive
}

// PrepareRestore validates the archive in an isolated SQLite database.
func PrepareRestore(ctx context.Context, payload []byte) (*PreparedRestore, error) {
	archive, err := decodeArchive(payload)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
	}
	if err := clearAvailabilityFreshness(archive); err != nil {
		return nil, err
	}
	if err := validateArchive(ctx, archive); err != nil {
		return nil, err
	}
	return &PreparedRestore{archive: archive}, nil
}

func clearAvailabilityFreshness(archive Archive) error {
	for _, title := range archive.Tables["media_titles"] {
		var metadata map[string]json.RawMessage
		if err := json.Unmarshal([]byte(title["metadata_json"].(string)), &metadata); err != nil {
			continue
		}
		changed := false
		for key := range metadata {
			if strings.EqualFold(key, "availability_refreshed_at") {
				delete(metadata, key)
				changed = true
			}
		}
		if !changed {
			continue
		}
		// The archive omits the offer rows. Drop their refresh markers while
		// preserving the other metadata fields, including unknown ones.
		updated, err := json.Marshal(metadata)
		if err != nil {
			return fmt.Errorf("clear availability freshness: %w", err)
		}
		title["metadata_json"] = string(updated)
	}
	return nil
}

// Apply locks out competing writers until authorization, backup and replacement
// have finished.
func (p *PreparedRestore) Apply(ctx context.Context, live *db.DB, dir string, authorize Authorize) (SnapshotInfo, error) {
	scope, err := instanceID(ctx, live)
	if err != nil {
		return SnapshotInfo{}, err
	}
	var info SnapshotInfo
	err = live.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if authorize != nil {
			if err := authorize(ctx, tx); err != nil {
				return err
			}
		}
		// The reserved write lock excludes other writers, including another
		// process, while the read connection snapshots the last committed state.
		var err error
		info, err = snapshotAt(ctx, live.Read(), dir, "", scope, rollbackSeries, nil, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("create pre-restore snapshot: %w", err)
		}
		return p.replaceInTx(ctx, tx)
	})
	return info, err
}

// ApplyOffline secures a pre-restore rollback snapshot of an existing database
// before running pending schema migrations, then restores the archive rows.
func (p *PreparedRestore) ApplyOffline(ctx context.Context, live *db.DB, dir string) (SnapshotInfo, error) {
	scope, err := instanceID(ctx, live)
	if err != nil {
		return SnapshotInfo{}, err
	}
	var info SnapshotInfo
	if err := live.WithWriteTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
		var err error
		info, err = snapshotAt(ctx, live.Read(), dir, "", scope, rollbackSeries, nil, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("create pre-restore snapshot: %w", err)
		}
		return nil
	}); err != nil {
		return SnapshotInfo{}, err
	}
	if err := live.Migrate(ctx); err != nil {
		return SnapshotInfo{}, fmt.Errorf("migrate database before restore: %w", err)
	}
	err = live.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return p.replaceInTx(ctx, tx)
	})
	return info, err
}

func (p *PreparedRestore) replaceInTx(ctx context.Context, tx *sql.Tx) error {
	profiles, err := existingProfiles(ctx, tx)
	if err != nil {
		return err
	}
	sessions, err := existingSessions(ctx, tx)
	if err != nil {
		return err
	}
	if err := replaceTables(ctx, tx, p.archive, profiles); err != nil {
		return err
	}
	return reconcileSessions(ctx, tx, p.archive, profiles, sessions)
}

func decodeArchive(payload []byte) (Archive, error) {
	if !utf8.Valid(payload) {
		return Archive{}, errors.New("archive must be UTF-8 JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	var archive Archive
	if err := decoder.Decode(&archive); err != nil {
		return Archive{}, errors.New("expected a versioned JSON archive")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Archive{}, errors.New("expected exactly one JSON archive")
	}
	if archive.SchemaVersion != SchemaVersion {
		return Archive{}, errors.New("unsupported schema_version")
	}
	if archive.ExportedAt.IsZero() {
		return Archive{}, errors.New("exported_at is required")
	}
	knownTables := 0
	for _, table := range archiveTables {
		rows, exists := archive.Tables[table.name]
		if !exists && optionalSyncTables[table.name] {
			continue
		}
		if rows == nil {
			return Archive{}, fmt.Errorf("table %s must be a JSON array", table.name)
		}
		knownTables++
		fields := strings.Fields(table.fields)
		for i, row := range rows {
			originalColumns := len(row)
			knownColumns := 0
			for _, field := range fields {
				base, nullable := strings.CutSuffix(field, "?")
				column, kind, _ := strings.Cut(base, ":")
				value, exists := row[column]
				if exists {
					knownColumns++
				} else if (table.name == "import_records" || table.name == "watch_events") &&
					(column == "provider_profile_id" || column == "sync_run_id") {
					row[column] = nil
					continue
				}
				if !exists {
					switch column {
					case "enabled_capabilities", "proposed_removals_json":
						row[column] = "[]"
						continue
					case "is_shared":
						row[column] = int64(0)
						continue
					case "plan_tier":
						if table.name == "subscriptions" {
							row[column] = "paid"
							continue
						}
					case "target_profile_name":
						if table.name == "connections" {
							row[column] = ""
							continue
						}
					case "pending_removal_run_id", "last_complete_watchlist_at", "last_complete_watchlist_lease_token",
						"last_complete_watchlist_commit_seq", "commit_seq", "superseded_by_profile_key":
						row[column] = nil
						continue
					}
				}
				if exists && value == nil && nullable {
					continue
				}
				normalized, err := normalizeValue(value, kind)
				if err != nil {
					return Archive{}, fmt.Errorf("%s row %d has an invalid %s", table.name, i+1, column)
				}
				row[column] = normalized
			}
			if knownColumns != originalColumns {
				return Archive{}, fmt.Errorf("%s row %d has incorrect columns", table.name, i+1)
			}
		}
	}
	if knownTables != len(archive.Tables) {
		return Archive{}, errors.New("archive contains unknown tables")
	}
	// The archive cannot supply local-only settings (installation identity or credentials).
	archive.Tables["settings"] = slices.DeleteFunc(archive.Tables["settings"], func(row map[string]any) bool {
		key, _ := row["key"].(string)
		return isLocalOnlySettingKey(key)
	})
	for i, row := range archive.Tables["providers"] {
		for _, column := range []string{"home_url", "account_url"} {
			if value, ok := row[column].(string); ok {
				if _, err := auth.ValidateHTTPSURL(value); err != nil {
					return Archive{}, fmt.Errorf("providers row %d has an invalid %s", i+1, column)
				}
			}
		}
	}
	return archive, nil
}

func normalizeValue(value any, kind string) (any, error) {
	if kind == "" {
		if text, ok := value.(string); ok {
			return text, nil
		}
	}
	if number, ok := value.(json.Number); ok {
		switch kind {
		case "i":
			return number.Int64()
		case "r":
			return number.Float64()
		}
	}
	return nil, errors.New("unexpected JSON value type")
}

func validateArchive(ctx context.Context, archive Archive) error {
	staging, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer staging.Close()
	staging.SetMaxOpenConns(1)
	if _, err := staging.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		return err
	}
	migrations, err := db.EmbeddedMigrations()
	if err != nil {
		return err
	}
	tx, err := staging.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, migration := range migrations {
		if _, err := tx.ExecContext(ctx, migration.SQL); err != nil {
			return err
		}
	}
	err = replaceTables(ctx, tx, archive, nil)
	if err == nil {
		err = checkRestoreInvariants(ctx, tx)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", ErrInvalidArchive, err)
	}
	return nil
}

type localProfile struct {
	name      string
	kind      string
	createdAt string
	pinHash   sql.NullString
}

func existingProfiles(ctx context.Context, tx *sql.Tx) (map[string]localProfile, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, name, kind, created_at, pin_hash FROM profiles")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := make(map[string]localProfile)
	for rows.Next() {
		var id string
		var profile localProfile
		if err := rows.Scan(&id, &profile.name, &profile.kind, &profile.createdAt, &profile.pinHash); err != nil {
			return nil, err
		}
		profiles[id] = profile
	}
	return profiles, rows.Err()
}

type localSession struct {
	id     string
	active sql.NullString
	grants string
}

func existingSessions(ctx context.Context, tx *sql.Tx) ([]localSession, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, active_profile_id, unlocked_profiles_json FROM sessions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []localSession
	for rows.Next() {
		var session localSession
		if err := rows.Scan(&session.id, &session.active, &session.grants); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

func reconcileSessions(ctx context.Context, tx *sql.Tx, archive Archive, profiles map[string]localProfile, sessions []localSession) error {
	unchanged := make(map[string]localProfile)
	for _, row := range archive.Tables["profiles"] {
		id := row["id"].(string)
		profile, exists := profiles[id]
		if exists && profile.name == row["name"] && profile.kind == row["kind"] && profile.createdAt == row["created_at"] {
			unchanged[id] = profile
		}
	}
	for _, session := range sessions {
		grants := auth.ParseUnlockedGrants(session.grants)
		for id := range grants {
			profile, exists := unchanged[id]
			if !exists || profile.pinHash.String == "" || !auth.HasMatchingPINGrant(grants, id, profile.pinHash.String) {
				delete(grants, id)
			}
		}
		var active sql.NullString
		if profile, ok := unchanged[session.active.String]; ok && session.active.Valid &&
			auth.HasMatchingPINGrant(grants, session.active.String, profile.pinHash.String) {
			active = session.active
		}
		rawGrants, err := json.Marshal(grants)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE sessions SET active_profile_id = ?, unlocked_profiles_json = ? WHERE id = ?", active, string(rawGrants), session.id); err != nil {
			return err
		}
	}
	return checkForeignKeys(ctx, tx)
}

func replaceTables(ctx context.Context, tx *sql.Tx, archive Archive, profiles map[string]localProfile) error {
	connectionTokens, err := readConnectionTokens(ctx, tx)
	if err != nil {
		return err
	}
	// Deferred checks allow correction links to point to events later in the
	// archive. SQLite still enforces constraints when we check and commit.
	for _, stmt := range []string{
		"PRAGMA defer_foreign_keys = ON",
		"DELETE FROM availability",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	for i := len(archiveTables) - 1; i >= 0; i-- {
		table := archiveTables[i].name
		query := "DELETE FROM " + table
		var args []any
		if table == "settings" {
			query += " WHERE key NOT IN (?, ?)"
			args = append(args, instanceIDKey, auth.HouseholdPasswordHashSettingKey)
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	for _, table := range archiveTables {
		if err := insertRows(ctx, tx, table, archive.Tables[table.name]); err != nil {
			return err
		}
	}
	// Pre-0013 archives omit these seeds. The US mapping serves both TV and
	// movies. Keep archived customizations when the seed keys already exist.
	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO providers (id, display_name, home_url, account_url, is_active) VALUES
			('rakuten-viki', 'Rakuten Viki', 'https://www.viki.com', 'https://www.viki.com/user-account-settings', 1);
		INSERT OR IGNORE INTO provider_tmdb_mappings (provider_id, region, tmdb_provider_id, tier_kind, include_by_default) VALUES
			('rakuten-viki', 'US', 344, 'standard', 1);
	`); err != nil {
		return fmt.Errorf("restore provider seeds: %w", err)
	}
	for id, token := range connectionTokens {
		if _, err := tx.ExecContext(ctx, "UPDATE connections SET lease_token = ? WHERE id = ? AND lease_token < ?", token, id, token); err != nil {
			return err
		}
	}
	// Restore in place keeps local PINs for matching profile IDs. The archive
	// carries no credentials and cannot set or overwrite any PIN.
	for id, profile := range profiles {
		if !profile.pinHash.Valid {
			continue
		}
		if _, err := tx.ExecContext(ctx, "UPDATE profiles SET pin_hash = ? WHERE id = ?", profile.pinHash, id); err != nil {
			return err
		}
	}
	if err := checkForeignKeys(ctx, tx); err != nil {
		return err
	}
	for _, stmt := range []string{
		"INSERT INTO media_search_fts(media_search_fts) VALUES ('rebuild')",
		"INSERT INTO media_search_fts(media_search_fts, rank) VALUES ('integrity-check', 1)",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("restore search index: %w", err)
		}
	}
	return nil
}

func readConnectionTokens(ctx context.Context, tx *sql.Tx) (map[string]int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, lease_token FROM connections")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := make(map[string]int64)
	for rows.Next() {
		var id string
		var token int64
		if err := rows.Scan(&id, &token); err != nil {
			return nil, err
		}
		tokens[id] = token
	}
	return tokens, rows.Err()
}

func insertRows(ctx context.Context, tx *sql.Tx, table archiveTable, rows []map[string]any) error {
	columns := table.columns()
	params := strings.TrimSuffix(strings.Repeat("?, ", len(columns)), ", ")
	query := "INSERT INTO " + table.name + " (" + strings.Join(columns, ", ") + ") VALUES (" + params + ")"
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return fmt.Errorf("prepare insert into %s: %w", table.name, err)
	}
	defer stmt.Close()
	values := make([]any, len(columns))
	for i, row := range rows {
		for j, column := range columns {
			values[j] = row[column]
		}
		if _, err := stmt.ExecContext(ctx, values...); err != nil {
			return fmt.Errorf("%s row %d violates database constraints: %w", table.name, i+1, err)
		}
	}
	return nil
}

func checkForeignKeys(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) error {
	rows, err := q.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var table, parent string
		var rowID sql.NullInt64
		var fkID int
		if err := rows.Scan(&table, &rowID, &parent, &fkID); err != nil {
			return err
		}
		return fmt.Errorf("foreign key check failed: %s references %s", table, parent)
	}
	return rows.Err()
}
