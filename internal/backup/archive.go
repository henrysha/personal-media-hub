package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	Tables        map[string][]map[string]any `json:"tables" doc:"All 16 version 1 tables, each with an array of rows keyed by column name"`
}

type archiveTable struct {
	name   string
	fields string
}

// Version 1 stores the Phase 2 relational data in dependency order. Fields
// default to TEXT, with i/r for INTEGER/REAL and ? for nullable columns.
// Keep this allowlist fixed so new columns (including secrets) stay private
// and a schema migration cannot silently change the version 1 format.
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
	{"subscriptions", "id name billing_interval interval_months:i started_on ended_on? next_renewal_on? status must_keep:i commitment_until? notes created_at updated_at"},
	{"subscription_price_periods", "id subscription_id currency amount_minor:i reporting_fx_rate:r effective_from effective_to? created_at"},
	{"subscription_entitlements", "subscription_id provider_id plan_tier? cost_weight:r"},
	{"import_jobs", "id profile_id? format source_sha256 date_order? status counts_json error_message? created_at completed_at?"},
	{"import_records", "id import_job_id target_profile_id? source_key sanitized_payload_json payload_sha256 match_status matched_title_id? matched_episode_id? created_at resolved_at?"},
	{"watch_events", "id profile_id title_id episode_id? provider_id? source external_event_key? watched_date watched_at? progress_seconds:i? completion_state superseded_by_id? voided_at? created_at import_record_id?"},
	{"settings", "key value_json updated_at"},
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
	rows, err := tx.QueryContext(ctx, "SELECT "+names+" FROM "+table.name+" ORDER BY "+names)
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
	var info SnapshotInfo
	err := live.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if authorize != nil {
			if err := authorize(ctx, tx); err != nil {
				return err
			}
		}
		// The reserved write lock excludes other writers, including another
		// process, while the read connection snapshots the last committed state.
		var err error
		info, err = snapshot(ctx, live.Read(), dir, "", preRestorePrefix, nil)
		if err != nil {
			return fmt.Errorf("create pre-restore snapshot: %w", err)
		}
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
	})
	return info, err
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
	if len(archive.Tables) != len(archiveTables) {
		return Archive{}, errors.New("exactly 16 version 1 tables are required")
	}
	for _, table := range archiveTables {
		rows := archive.Tables[table.name]
		if rows == nil {
			return Archive{}, fmt.Errorf("table %s must be a JSON array", table.name)
		}
		fields := strings.Fields(table.fields)
		for i, row := range rows {
			if len(row) != len(fields) {
				return Archive{}, fmt.Errorf("%s row %d has incorrect columns", table.name, i+1)
			}
			for _, field := range fields {
				base, nullable := strings.CutSuffix(field, "?")
				column, kind, _ := strings.Cut(base, ":")
				value, exists := row[column]
				if exists && value == nil && nullable {
					continue
				}
				normalized, err := normalizeValue(value, kind)
				if err != nil {
					return Archive{}, fmt.Errorf("%s row %d has an invalid %s", table.name, i+1, column)
				}
				row[column] = normalized
			}
		}
	}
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
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+archiveTables[i].name); err != nil {
			return err
		}
	}
	for _, table := range archiveTables {
		if err := insertRows(ctx, tx, table, archive.Tables[table.name]); err != nil {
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
