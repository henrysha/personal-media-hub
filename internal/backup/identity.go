package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

const (
	instanceIDKey   = "backup_instance_id"
	instanceIDBytes = 16
)

func validInstanceID(id string) bool {
	if len(id) != hex.EncodedLen(instanceIDBytes) || id != strings.ToLower(id) {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func readInstanceID(ctx context.Context, q *sqlc.Queries) (string, error) {
	row, err := q.GetSetting(ctx, instanceIDKey)
	if err != nil {
		return "", err
	}
	var id string
	if err := json.Unmarshal([]byte(row.ValueJson), &id); err != nil || !validInstanceID(id) {
		return "", errors.New("invalid local backup instance ID")
	}
	return id, nil
}

// instanceID initializes the identifier once under BEGIN IMMEDIATE. The
// second lookup makes simultaneous daemons and CLI commands use the same ID.
func instanceID(ctx context.Context, live *db.DB) (string, error) {
	id, err := readInstanceID(ctx, live.ReadQueries())
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	err = live.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		q := sqlc.New(tx)
		var err error
		id, err = readInstanceID(ctx, q)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var randomID [instanceIDBytes]byte
		rand.Read(randomID[:])
		id = hex.EncodeToString(randomID[:])
		return q.UpsertSetting(ctx, sqlc.UpsertSettingParams{
			Key: instanceIDKey, ValueJson: `"` + id + `"`, UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		})
	})
	return id, err
}
