package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Migration describes a single embedded SQL migration file.
type Migration struct {
	Version string
	SQL     string
}

// EmbeddedMigrations returns all embedded SQL migrations sorted lexicographically by filename.
func EmbeddedMigrations() ([]Migration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations directory: %w", err)
	}

	var names []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	migrations := make([]Migration, 0, len(names))
	for _, name := range names {
		data, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		migrations = append(migrations, Migration{
			Version: name,
			SQL:     string(data),
		})
	}
	return migrations, nil
}

// Migrate applies all unapplied embedded SQL migrations sequentially on dbWrite.
// Each migration checks whether its version is already recorded, executes its DDL,
// and records its version atomically inside the same BEGIN IMMEDIATE transaction.
// Calling Migrate repeatedly or concurrently on an up-to-date database is a safe no-op.
func (d *DB) Migrate(ctx context.Context) error {
	migrations, err := EmbeddedMigrations()
	if err != nil {
		return err
	}

	const createMigrationsTable = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version TEXT PRIMARY KEY,
	applied_at TEXT NOT NULL
);`

	if err := d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, createMigrationsTable)
		return err
	}); err != nil {
		return fmt.Errorf("ensure schema_migrations table: %w", err)
	}

	for _, m := range migrations {
		err := d.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			var existing int
			err := tx.QueryRowContext(
				ctx,
				`SELECT 1 FROM schema_migrations WHERE version = ?`,
				m.Version,
			).Scan(&existing)
			if err == nil {
				// Already applied by an earlier run or concurrent startup.
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("check migration %s: %w", m.Version, err)
			}

			if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
				return fmt.Errorf("exec migration %s: %w", m.Version, err)
			}
			now := time.Now().UTC().Format(time.RFC3339)
			if _, err := tx.ExecContext(
				ctx,
				`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
				m.Version,
				now,
			); err != nil {
				return fmt.Errorf("record migration %s: %w", m.Version, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// AppliedMigrations returns the sorted list of migration versions recorded in schema_migrations.
func (d *DB) AppliedMigrations(ctx context.Context) ([]string, error) {
	rows, err := d.write.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version ASC`)
	if err != nil {
		return nil, fmt.Errorf("query applied migrations: %w", err)
	}
	defer rows.Close()

	var versions []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("scan migration version: %w", err)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate migration versions: %w", err)
	}
	return versions, nil
}
