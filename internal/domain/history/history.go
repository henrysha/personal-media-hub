// Package history holds pure watch-history rules: date/instant precision,
// append-only correction semantics, and batch episode planning (Design Doc
// Section 5.1).
package history

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// Precision describes how exactly a viewing time is known.
type Precision string

const (
	// PrecisionExact means watched_at holds an observed UTC instant.
	PrecisionExact Precision = "exact"
	// PrecisionDate means only the calendar date (watched_date) is known.
	PrecisionDate Precision = "date"
)

// Row state values derived from superseded_by_id / voided_at.
const (
	StateActive     = "active"
	StateSuperseded = "superseded"
	StateVoided     = "voided"
)

// Sources.
const (
	SourceManual     = "manual"
	SourceCorrection = "correction"
)

// DateLayout is the watched_date layout.
const DateLayout = "2006-01-02"

var (
	ErrInvalidDate    = errors.New("watched_date must be YYYY-MM-DD")
	ErrFutureDate     = errors.New("watched date cannot be in the future")
	ErrInvalidTime    = errors.New("watched_at must be an RFC3339 timestamp")
	ErrNoCorrection   = errors.New("a correction needs watched_date or watched_at")
	ErrInvalidScope   = errors.New("invalid batch scope")
	ErrInvalidEpisode = errors.New("target episode not found")
	ErrSpecialEpisode = errors.New("up_to_episode cannot target season 0 specials")
)

// PrecisionOf returns the precision for a row.
func PrecisionOf(watchedAt string) Precision {
	if watchedAt != "" {
		return PrecisionExact
	}
	return PrecisionDate
}

// StateOf returns the row state.
func StateOf(supersededByID, voidedAt string) string {
	switch {
	case voidedAt != "":
		return StateVoided
	case supersededByID != "":
		return StateSuperseded
	default:
		return StateActive
	}
}

// Moment is a resolved viewing time.
type Moment struct {
	// Date is YYYY-MM-DD, always set.
	Date string
	// At is a UTC RFC3339 instant, empty for date-only precision.
	At string
}

// Resolve turns optional user input into a Moment.
//
// When rawAt is set, At is the UTC instant and Date is that instant projected
// into loc (the configured timezone); any supplied rawDate is ignored. When
// only rawDate is set it is stored verbatim as date-only. With neither, the
// date defaults to today (date-only). Dates after today are rejected.
func Resolve(rawDate, rawAt string, loc *time.Location, now time.Time) (Moment, error) {
	if loc == nil {
		loc = time.UTC
	}
	today := now.In(loc).Format(DateLayout)
	if rawAt != "" {
		t, err := time.Parse(time.RFC3339, rawAt)
		if err != nil {
			return Moment{}, ErrInvalidTime
		}
		date := t.In(loc).Format(DateLayout)
		if date > today {
			return Moment{}, ErrFutureDate
		}
		return Moment{Date: date, At: t.UTC().Format(time.RFC3339Nano)}, nil
	}
	if rawDate == "" {
		return Moment{Date: today}, nil
	}
	d, err := time.Parse(DateLayout, rawDate)
	if err != nil {
		return Moment{}, ErrInvalidDate
	}
	date := d.Format(DateLayout)
	if date > today {
		return Moment{}, ErrFutureDate
	}
	return Moment{Date: date}, nil
}

// ResolveCorrection requires at least one of rawDate/rawAt.
func ResolveCorrection(rawDate, rawAt string, loc *time.Location, now time.Time) (Moment, error) {
	if rawDate == "" && rawAt == "" {
		return Moment{}, ErrNoCorrection
	}
	return Resolve(rawDate, rawAt, loc, now)
}

// Batch scopes.
const (
	ScopeSelected    = "selected"
	ScopeSeason      = "season"
	ScopeAllReleased = "all_released"
	ScopeUpToEpisode = "up_to_episode"
)

// Episode is a catalog episode for batch planning.
type Episode struct {
	ID            string
	SeasonNumber  int64
	EpisodeNumber int64
	AirDate       string
	Watched       bool
}

func (e Episode) releasedBy(date string) bool {
	return e.AirDate != "" && e.AirDate <= date
}

// BatchRequest describes a batch marking request.
type BatchRequest struct {
	Scope           string
	EpisodeIDs      []string
	TargetEpisodeID string
	SeasonNumber    int64
	WatchedDate     string
}

// BatchPlan is the outcome of planning: episodes to insert events for, and
// counts of already-watched / unreleased episodes that were left alone.
type BatchPlan struct {
	ToMark            []Episode
	AlreadyWatched    int
	SkippedUnreleased int
}

// PlanBatch decides which episodes get new events. It is idempotent: episodes
// that already have an active completed event are never marked again.
//
//   - selected: exactly the requested ids (any air date; the user asserts it).
//   - season: episodes of the season released by WatchedDate (including season 0).
//   - all_released: regular (season > 0) episodes released by WatchedDate.
//   - up_to_episode: regular (season > 0) episodes ordered by (season, episode)
//     from S1E1 through TargetEpisodeID inclusive, released by WatchedDate.
func PlanBatch(eps []Episode, req BatchRequest) (BatchPlan, error) {
	var plan BatchPlan
	sorted := append([]Episode(nil), eps...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].SeasonNumber != sorted[j].SeasonNumber {
			return sorted[i].SeasonNumber < sorted[j].SeasonNumber
		}
		return sorted[i].EpisodeNumber < sorted[j].EpisodeNumber
	})

	var want map[string]struct{}
	var targetEp *Episode
	switch req.Scope {
	case ScopeSelected:
		want = make(map[string]struct{}, len(req.EpisodeIDs))
		for _, id := range req.EpisodeIDs {
			want[id] = struct{}{}
		}
	case ScopeSeason, ScopeAllReleased:
	case ScopeUpToEpisode:
		for i := range sorted {
			if sorted[i].ID == req.TargetEpisodeID {
				ep := sorted[i]
				targetEp = &ep
				break
			}
		}
		if targetEp == nil {
			return plan, ErrInvalidEpisode
		}
		if targetEp.SeasonNumber <= 0 {
			return plan, ErrSpecialEpisode
		}
	default:
		return plan, fmt.Errorf("%w: %q", ErrInvalidScope, req.Scope)
	}

	for _, e := range sorted {
		switch req.Scope {
		case ScopeSelected:
			if _, ok := want[e.ID]; !ok {
				continue
			}
		case ScopeSeason:
			if e.SeasonNumber != req.SeasonNumber {
				continue
			}
			if !e.releasedBy(req.WatchedDate) {
				plan.SkippedUnreleased++
				continue
			}
		case ScopeAllReleased:
			if e.SeasonNumber <= 0 {
				continue
			}
			if !e.releasedBy(req.WatchedDate) {
				plan.SkippedUnreleased++
				continue
			}
		case ScopeUpToEpisode:
			if e.SeasonNumber <= 0 {
				continue
			}
			if e.SeasonNumber > targetEp.SeasonNumber ||
				(e.SeasonNumber == targetEp.SeasonNumber && e.EpisodeNumber > targetEp.EpisodeNumber) {
				continue
			}
			if !e.releasedBy(req.WatchedDate) {
				plan.SkippedUnreleased++
				continue
			}
		}
		if e.Watched {
			plan.AlreadyWatched++
			continue
		}
		plan.ToMark = append(plan.ToMark, e)
	}
	return plan, nil
}
