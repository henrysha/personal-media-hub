package sync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

var (
	// ErrConnectionNotFound indicates the target connection does not exist.
	ErrConnectionNotFound = errors.New("connection not found")
	// ErrLeaseHeld indicates an active lease on the connection or its browser profile.
	ErrLeaseHeld = errors.New("connection or browser profile lease is currently held")
	// ErrLeaseFenced indicates the presented lease_token is stale, expired, or superseded.
	ErrLeaseFenced = errors.New("lease token is stale, expired, or superseded")
)

// LeaseManager coordinates monotonic fenced SQLite leases on connections inside
// BEGIN IMMEDIATE transactions (Design Doc §8.1, H2).
type LeaseManager struct {
	db  *db.DB
	now func() time.Time
}

// NewLeaseManager creates a LeaseManager backed by database.
// If now is nil, time.Now is used.
func NewLeaseManager(database *db.DB, now func() time.Time) *LeaseManager {
	if now == nil {
		now = time.Now
	}
	return &LeaseManager{
		db:  database,
		now: now,
	}
}

func (m *LeaseManager) currentTime() time.Time {
	return m.now().UTC().Truncate(time.Second)
}

// Acquire atomically acquires (or takes over an expired) lease on connectionID,
// monotonically incrementing connections.lease_token inside BEGIN IMMEDIATE.
func (m *LeaseManager) Acquire(ctx context.Context, connectionID, owner string, ttl time.Duration) (LeaseFence, time.Time, error) {
	if m == nil || m.db == nil {
		return LeaseFence{}, time.Time{}, errors.New("lease manager database is nil")
	}
	connectionID = strings.TrimSpace(connectionID)
	owner = strings.TrimSpace(owner)
	if connectionID == "" {
		return LeaseFence{}, time.Time{}, errors.New("connection_id is required")
	}
	if owner == "" {
		return LeaseFence{}, time.Time{}, errors.New("lease_owner is required")
	}
	if ttl < time.Second {
		return LeaseFence{}, time.Time{}, errors.New("lease ttl must be >= 1s")
	}

	var fence LeaseFence
	var expiresAt time.Time
	err := m.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		now := m.currentTime()
		expiresAt = now.Add(ttl).Truncate(time.Second)
		nowStr := now.Format(time.RFC3339)
		expiresStr := expiresAt.Format(time.RFC3339)
		row, err := q.AcquireConnectionLease(ctx, sqlc.AcquireConnectionLeaseParams{
			LeaseOwner:     sql.NullString{String: owner, Valid: true},
			LeaseExpiresAt: sql.NullString{String: expiresStr, Valid: true},
			Now:            nowStr,
			ID:             connectionID,
		})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				if _, getErr := q.GetConnection(ctx, connectionID); errors.Is(getErr, sql.ErrNoRows) {
					return ErrConnectionNotFound
				} else if getErr != nil {
					return fmt.Errorf("check connection %s: %w", connectionID, getErr)
				}
				return ErrLeaseHeld
			}
			return fmt.Errorf("acquire connection lease %s: %w", connectionID, err)
		}
		fence = LeaseFence{
			ConnectionID: row.ID,
			LeaseOwner:   row.LeaseOwner.String,
			LeaseToken:   row.LeaseToken,
		}
		return nil
	})
	if err != nil {
		return LeaseFence{}, time.Time{}, err
	}
	return fence, expiresAt, nil
}

// Renew extends lease_expires_at for an active, matching LeaseFence inside BEGIN IMMEDIATE.
func (m *LeaseManager) Renew(ctx context.Context, fence LeaseFence, ttl time.Duration) (time.Time, error) {
	if m == nil || m.db == nil {
		return time.Time{}, errors.New("lease manager database is nil")
	}
	if err := fence.Validate(); err != nil {
		return time.Time{}, err
	}
	if ttl < time.Second {
		return time.Time{}, errors.New("lease ttl must be >= 1s")
	}

	var expiresAt time.Time
	err := m.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		now := m.currentTime()
		expiresAt = now.Add(ttl).Truncate(time.Second)
		nowStr := now.Format(time.RFC3339)
		expiresStr := expiresAt.Format(time.RFC3339)
		_, err := q.RenewConnectionLease(ctx, sqlc.RenewConnectionLeaseParams{
			LeaseExpiresAt: sql.NullString{String: expiresStr, Valid: true},
			Now:            nowStr,
			ID:             fence.ConnectionID,
			LeaseOwner:     sql.NullString{String: fence.LeaseOwner, Valid: true},
			LeaseToken:     fence.LeaseToken,
		})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				if _, getErr := q.GetConnection(ctx, fence.ConnectionID); errors.Is(getErr, sql.ErrNoRows) {
					return ErrConnectionNotFound
				} else if getErr != nil {
					return fmt.Errorf("check connection %s: %w", fence.ConnectionID, getErr)
				}
				return ErrLeaseFenced
			}
			return fmt.Errorf("renew connection lease %s: %w", fence.ConnectionID, err)
		}
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return expiresAt, nil
}

// Verify checks that fence is still the active, non-expired lease holder on its connection.
func (m *LeaseManager) Verify(ctx context.Context, fence LeaseFence) error {
	if m == nil || m.db == nil {
		return errors.New("lease manager database is nil")
	}
	if err := fence.Validate(); err != nil {
		return err
	}
	return m.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		nowStr := m.currentTime().Format(time.RFC3339)
		return verifyLeaseTx(ctx, q, fence, nowStr)
	})
}

// Release clears lease_owner and lease_expires_at while preserving the monotonic lease_token.
func (m *LeaseManager) Release(ctx context.Context, fence LeaseFence) error {
	if m == nil || m.db == nil {
		return errors.New("lease manager database is nil")
	}
	if err := fence.Validate(); err != nil {
		return err
	}
	return m.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		nowStr := m.currentTime().Format(time.RFC3339)
		affected, err := q.ReleaseConnectionLease(ctx, sqlc.ReleaseConnectionLeaseParams{
			Now:        nowStr,
			ID:         fence.ConnectionID,
			LeaseOwner: sql.NullString{String: fence.LeaseOwner, Valid: true},
			LeaseToken: fence.LeaseToken,
		})
		if err != nil {
			return fmt.Errorf("release connection lease %s: %w", fence.ConnectionID, err)
		}
		if affected == 0 {
			if _, getErr := q.GetConnection(ctx, fence.ConnectionID); errors.Is(getErr, sql.ErrNoRows) {
				return ErrConnectionNotFound
			} else if getErr != nil {
				return fmt.Errorf("check connection %s: %w", fence.ConnectionID, getErr)
			}
			return ErrLeaseFenced
		}
		return nil
	})
}

func verifyLeaseTx(ctx context.Context, q *sqlc.Queries, fence LeaseFence, nowStr string) error {
	_, err := q.VerifyConnectionLease(ctx, sqlc.VerifyConnectionLeaseParams{
		ID:         fence.ConnectionID,
		LeaseOwner: sql.NullString{String: fence.LeaseOwner, Valid: true},
		LeaseToken: fence.LeaseToken,
		Now:        sql.NullString{String: nowStr, Valid: true},
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if _, getErr := q.GetConnection(ctx, fence.ConnectionID); errors.Is(getErr, sql.ErrNoRows) {
				return ErrConnectionNotFound
			} else if getErr != nil {
				return fmt.Errorf("check connection %s: %w", fence.ConnectionID, getErr)
			}
			return ErrLeaseFenced
		}
		return fmt.Errorf("verify connection lease %s: %w", fence.ConnectionID, err)
	}
	return nil
}
