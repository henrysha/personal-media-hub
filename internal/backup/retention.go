package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Retention caps age and count independently for routine SQLite snapshots,
// pre-restore rollback copies, and JSON exports. Zero disables that limit.
type Retention struct {
	Days  int
	Count int
}

// prune removes only published files scoped to this database. Before deleting
// anything in a series, it verifies a keeper, even outside both limits.
func (r Retention) prune(ctx context.Context, dir, scope string, now time.Time) error {
	if scope == "" || (r.Count <= 0 && r.Days <= 0) {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	snapshots, err := List(dir)
	if err != nil {
		return err
	}
	cutoff := now.UTC().AddDate(0, 0, -r.Days)
	for _, series := range []backupSeries{routineSeries, rollbackSeries, exportSeries} {
		var group []SnapshotInfo
		keep := 0
		for _, info := range snapshots {
			if info.series != series || info.scope != scope {
				continue
			}
			if (r.Count <= 0 || len(group) < r.Count) && (r.Days <= 0 || !info.CreatedAt.Before(cutoff)) {
				keep++
			}
			group = append(group, info)
		}
		if len(group) <= max(1, keep) {
			continue
		}
		keeper := slices.IndexFunc(group, func(info SnapshotInfo) bool {
			return ctx.Err() == nil && validBackup(ctx, dir, info)
		})
		if err := ctx.Err(); err != nil {
			return err
		}
		if keeper < 0 {
			return fmt.Errorf("no valid backup in the %q series", series)
		}
		// If every file in the preferred set failed validation, give the
		// oldest slot to the verified fallback instead.
		if keeper >= keep && keep > 0 {
			keep--
		}
		for i, info := range group[keep:] {
			if err := ctx.Err(); err != nil {
				return err
			}
			if keep+i != keeper {
				if err := root.Remove(info.Filename); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
		}
	}
	return nil
}

func validBackup(ctx context.Context, dir string, info SnapshotInfo) bool {
	path, err := filepath.Abs(filepath.Join(dir, info.Filename))
	if err != nil {
		return false
	}
	if info.Kind == KindJSON {
		payload, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		_, err = PrepareRestore(ctx, payload)
		return err == nil
	}
	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro&immutable=1"}).String()
	database, err := sql.Open("sqlite", uri)
	if err != nil {
		return false
	}
	defer database.Close()
	var version string
	err = database.QueryRowContext(ctx, "SELECT version FROM schema_migrations LIMIT 1").Scan(&version)
	return err == nil && checkIntegrity(ctx, database) == nil
}
