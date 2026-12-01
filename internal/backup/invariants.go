package backup

import (
	"context"
	"database/sql"
	"errors"

	"github.com/henrysha/personal-media-hub/internal/domain/history"
	"github.com/henrysha/personal-media-hub/internal/domain/subscriptions"
)

func checkRestoreInvariants(ctx context.Context, tx *sql.Tx) error {
	var invalid bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM watch_events AS event
			JOIN episodes AS episode ON episode.id = event.episode_id
			WHERE episode.title_id IS NOT event.title_id
		)`).Scan(&invalid)
	if err != nil {
		return err
	}
	if invalid {
		return errors.New("watch_events episode_id must refer to an episode of the event's title")
	}

	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM watch_events AS event
			JOIN watch_events AS replacement ON replacement.id = event.superseded_by_id
			WHERE replacement.id = event.id OR replacement.source <> ?
				OR replacement.profile_id IS NOT event.profile_id
				OR replacement.title_id IS NOT event.title_id
				OR replacement.episode_id IS NOT event.episode_id
		)`, history.SourceCorrection).Scan(&invalid)
	if err != nil {
		return err
	}
	if invalid {
		return errors.New("watch_events superseded_by_id must refer to a distinct correction for the same profile, title, and episode")
	}
	if err := checkCorrectionCycles(ctx, tx); err != nil {
		return err
	}
	return checkPricePeriodOverlaps(ctx, tx)
}

func checkCorrectionCycles(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT id, superseded_by_id FROM watch_events WHERE superseded_by_id IS NOT NULL")
	if err != nil {
		return err
	}
	defer rows.Close()
	replacements := make(map[string]string)
	for rows.Next() {
		var id, replacement string
		if err := rows.Scan(&id, &replacement); err != nil {
			return err
		}
		replacements[id] = replacement
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Each event has at most one outgoing edge. Remember which traversal
	// visited each link so shared tails are checked only once.
	visitedBy := make(map[string]string, len(replacements))
	for start := range replacements {
		for id := start; ; {
			replacement, exists := replacements[id]
			if !exists {
				break
			}
			if first, seen := visitedBy[id]; seen {
				if first == start {
					return errors.New("watch_events superseded_by_id correction chain contains a cycle")
				}
				break
			}
			visitedBy[id] = start
			id = replacement
		}
	}
	return nil
}

func checkPricePeriodOverlaps(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT subscription_id, effective_from, COALESCE(effective_to, '')
		FROM subscription_price_periods
		ORDER BY subscription_id, effective_from
	`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var previousSubscription sql.NullString
	var previous subscriptions.PricePeriod
	for rows.Next() {
		var subscription string
		var period subscriptions.PricePeriod
		if err := rows.Scan(&subscription, &period.EffectiveFrom, &period.EffectiveTo); err != nil {
			return err
		}
		if previousSubscription.Valid && subscription == previousSubscription.String && subscriptions.PeriodsOverlap(previous, period) {
			return subscriptions.ErrOverlappingPricePeriod
		}
		previousSubscription = sql.NullString{String: subscription, Valid: true}
		previous = period
	}
	return rows.Err()
}
