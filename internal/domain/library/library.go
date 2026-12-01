// Package library derives canonical local library state (Design Doc Sections
// 3.1, 3.2, and 5.1) from user-owned library_entries flags plus episode and
// watch-history facts. It is pure: no database or clock access.
package library

import (
	"errors"
	"fmt"
	"sort"
)

// Status is a canonical library status.
type Status string

const (
	// StatusNone means the title has no derived status (for example a
	// favorite-only entry that is neither in the watchlist nor watched).
	StatusNone        Status = ""
	StatusWantToWatch Status = "want_to_watch"
	StatusWatching    Status = "watching"
	StatusCaughtUp    Status = "caught_up"
	StatusCompleted   Status = "completed"
	StatusPaused      Status = "paused"
	StatusDropped     Status = "dropped"
)

// Tab names accepted by the library listing. Favorites and Dismissed are
// flag-based views; every other tab filters by derived Status.
const (
	TabAll         = "all"
	TabFavorites   = "favorites"
	TabDismissed   = "dismissed"
	TabWantToWatch = string(StatusWantToWatch)
	TabWatching    = string(StatusWatching)
	TabCaughtUp    = string(StatusCaughtUp)
	TabCompleted   = string(StatusCompleted)
	TabPaused      = string(StatusPaused)
	TabDropped     = string(StatusDropped)
)

// Tabs lists every valid tab value in display order.
var Tabs = []string{
	TabAll, TabWantToWatch, TabWatching, TabCaughtUp, TabCompleted,
	TabPaused, TabDropped, TabFavorites, TabDismissed,
}

// Overrides lists the valid status_override values.
var Overrides = []string{
	string(StatusWantToWatch), string(StatusWatching), string(StatusCaughtUp),
	string(StatusCompleted), string(StatusPaused), string(StatusDropped),
}

// Rating bounds.
const (
	MinRating = 1
	MaxRating = 10
)

var (
	ErrInvalidRating   = errors.New("rating must be between 1 and 10")
	ErrInvalidOverride = errors.New("invalid status_override")
	ErrInvalidTab      = errors.New("invalid library tab")
)

// ValidateRating checks an optional rating is within 1-10.
func ValidateRating(r *int) error {
	if r == nil {
		return nil
	}
	if *r < MinRating || *r > MaxRating {
		return ErrInvalidRating
	}
	return nil
}

// ValidateOverride checks an optional status_override value.
func ValidateOverride(o string) error {
	if o == "" {
		return nil
	}
	for _, v := range Overrides {
		if v == o {
			return nil
		}
	}
	return fmt.Errorf("%w: %q", ErrInvalidOverride, o)
}

// ValidateTab checks a tab value.
func ValidateTab(tab string) error {
	for _, v := range Tabs {
		if v == tab {
			return nil
		}
	}
	return fmt.Errorf("%w: %q", ErrInvalidTab, tab)
}

// Episode is one catalog episode with the viewer's watched state.
type Episode struct {
	ID            string
	SeasonNumber  int64
	EpisodeNumber int64
	Name          string
	// AirDate is YYYY-MM-DD, or empty when unknown.
	AirDate string
	// Watched is true when an active, completed watch event exists.
	Watched bool
}

// Released reports whether the episode has aired on or before today
// (YYYY-MM-DD in the configured local zone). Unknown air dates are unreleased.
func (e Episode) Released(today string) bool {
	return e.AirDate != "" && e.AirDate <= today
}

// Regular reports whether the episode is a regular (non-season-0) episode.
func (e Episode) Regular() bool {
	return e.SeasonNumber > 0
}

// Input holds everything required to derive one title's library state.
type Input struct {
	Type         string // "movie" or "tv"
	SeriesStatus string // normalized: returning, in_production, ended, canceled, ...
	// EpisodesHydrated is false while media_titles.episodes_fetched_at IS NULL.
	EpisodesHydrated bool
	Episodes         []Episode
	// MovieWatched is true when a movie has an active completed watch event.
	MovieWatched bool
	// AnyActivity is true when any active watch event exists (including
	// in-progress events and season-0 specials).
	AnyActivity bool

	Watchlist      bool
	Favorite       bool
	StatusOverride string
	Dismissed      bool

	// Today is the local calendar date (YYYY-MM-DD).
	Today string
	// IncludeSpecials counts season-0 episodes toward completion (default off).
	IncludeSpecials bool
}

// Progress summarizes episode counts. Specials (season 0) are excluded
// unless Input.IncludeSpecials is set.
type Progress struct {
	TotalEpisodes    int  `json:"total_episodes"`
	ReleasedEpisodes int  `json:"released_episodes"`
	WatchedEpisodes  int  `json:"watched_episodes"`
	MovieWatched     bool `json:"movie_watched"`
}

// NextEpisode is the first released, unwatched regular episode.
type NextEpisode struct {
	EpisodeID     string
	SeasonNumber  int64
	EpisodeNumber int64
	Name          string
	AirDate       string
}

// Result is the derived library state.
type Result struct {
	// DerivedStatus ignores status_override and dismissal.
	DerivedStatus Status
	// Status is the effective status: status_override when set, otherwise DerivedStatus.
	Status   Status
	Progress Progress
	Next     *NextEpisode
	// Watchlist is independent of Status (Design Doc 5.1).
	Watchlist bool
	Favorite  bool
	Dismissed bool
}

func counted(e Episode, includeSpecials bool) bool {
	return e.Regular() || includeSpecials
}

// ComputeProgress counts episodes and finds the next unwatched released episode.
func ComputeProgress(in Input) (Progress, *NextEpisode) {
	var p Progress
	var eps []Episode
	for _, e := range in.Episodes {
		if !counted(e, in.IncludeSpecials) {
			continue
		}
		eps = append(eps, e)
	}
	sort.SliceStable(eps, func(i, j int) bool {
		if eps[i].SeasonNumber != eps[j].SeasonNumber {
			return eps[i].SeasonNumber < eps[j].SeasonNumber
		}
		return eps[i].EpisodeNumber < eps[j].EpisodeNumber
	})
	var next *NextEpisode
	for _, e := range eps {
		p.TotalEpisodes++
		if e.Released(in.Today) {
			p.ReleasedEpisodes++
			if e.Watched {
				p.WatchedEpisodes++
			} else if next == nil {
				next = &NextEpisode{
					EpisodeID: e.ID, SeasonNumber: e.SeasonNumber,
					EpisodeNumber: e.EpisodeNumber, Name: e.Name, AirDate: e.AirDate,
				}
			}
		}
	}
	p.MovieWatched = in.Type == "movie" && in.MovieWatched
	return p, next
}

func isEnded(seriesStatus string) bool {
	return seriesStatus == "ended" || seriesStatus == "canceled"
}

// Derive computes the canonical library state.
//
// Rules (Design Doc 5.1):
//   - watchlist membership is independent of completion status;
//   - season 0 specials are excluded from completion unless IncludeSpecials;
//   - caught_up/completed are never derived while episodes are unhydrated;
//   - caught_up: an ongoing series with every released regular episode watched;
//   - completed: an ended/canceled series with every regular episode released
//     and watched, or a movie with a completed watch event;
//   - an explicit status_override wins over the derived status.
func Derive(in Input) Result {
	prog, next := ComputeProgress(in)
	res := Result{
		Progress:  prog,
		Next:      next,
		Watchlist: in.Watchlist,
		Favorite:  in.Favorite,
		Dismissed: in.Dismissed,
	}

	res.DerivedStatus = deriveStatus(in, prog)
	res.Status = res.DerivedStatus
	if in.StatusOverride != "" {
		res.Status = Status(in.StatusOverride)
	}
	return res
}

func deriveStatus(in Input, prog Progress) Status {
	if in.Type == "movie" {
		switch {
		case in.MovieWatched:
			return StatusCompleted
		case in.AnyActivity:
			return StatusWatching
		case in.Watchlist:
			return StatusWantToWatch
		default:
			return StatusNone
		}
	}

	// Design Doc v0.2 §3.2: once episodes are hydrated, a viewer can be caught
	// up on an ongoing show while future episodes remain. Completion requires
	// the series to have ended and every regular episode to have aired and been
	// watched. WatchedEpisodes counts only released episodes.
	if in.EpisodesHydrated {
		if isEnded(in.SeriesStatus) {
			if prog.TotalEpisodes > 0 && prog.WatchedEpisodes == prog.TotalEpisodes {
				return StatusCompleted
			}
		} else if prog.ReleasedEpisodes > 0 && prog.WatchedEpisodes == prog.ReleasedEpisodes {
			return StatusCaughtUp
		}
	}
	if prog.WatchedEpisodes > 0 || in.AnyActivity {
		return StatusWatching
	}
	if in.Watchlist {
		return StatusWantToWatch
	}
	return StatusNone
}

// MatchesTab reports whether a derived result belongs on a library tab.
// Dismissed titles appear only on the dismissed tab (and "all" excludes them).
func MatchesTab(r Result, tab string) bool {
	switch tab {
	case TabDismissed:
		return r.Dismissed
	case TabFavorites:
		return r.Favorite && !r.Dismissed
	case TabAll:
		return !r.Dismissed
	default:
		return !r.Dismissed && string(r.Status) == tab
	}
}
