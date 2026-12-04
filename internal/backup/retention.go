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

// Retention caps both age and count independently for each format. Zero
// disables that limit. Pre-restore and regular SQLite snapshots share a limit.
type Retention struct {
	Days  int
	Count int
}

// Prune removes only managed, published files. Before deleting anything in a
// format, it verifies a keeper, even if that file is outside both limits.
func (r Retention) Prune(ctx context.Context, dir string, now time.Time) error {
	if r.Count <= 0 && r.Days <= 0 {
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
	for _, kind := range []SnapshotKind{KindSQLite, KindJSON} {
		var group []SnapshotInfo
		keep := 0
		for _, info := range snapshots {
			if info.Kind != kind {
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
			return fmt.Errorf("no valid %s backup found during retention pruning", kind)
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
