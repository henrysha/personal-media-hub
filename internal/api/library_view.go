package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	_ "time/tzdata" // embedded zoneinfo so CGO_ENABLED=0 binaries resolve IANA zones

	"github.com/danielgtaylor/huma/v2"
	"github.com/henrysha/personal-media-hub/internal/config"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/library"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

// statusNoneDTO is the API spelling of library.StatusNone.
const statusNoneDTO = "none"

// LibraryProgressDTO summarizes watched progress. Season 0 specials are excluded.
type LibraryProgressDTO struct {
	TotalEpisodes    int  `json:"total_episodes" doc:"Regular (season > 0) episodes in the cached catalog"`
	ReleasedEpisodes int  `json:"released_episodes" doc:"Regular episodes with air_date on or before today in the configured local date"`
	WatchedEpisodes  int  `json:"watched_episodes" doc:"Released regular episodes with an active completed watch event"`
	MovieWatched     bool `json:"movie_watched" doc:"Movies only: an active completed watch event exists"`
}

// NextEpisodeDTO is the first released, unwatched regular episode.
type NextEpisodeDTO struct {
	EpisodeID     string `json:"episode_id"`
	SeasonNumber  int64  `json:"season_number"`
	EpisodeNumber int64  `json:"episode_number"`
	Name          string `json:"name"`
	AirDate       string `json:"air_date,omitempty"`
}

// LibraryItemDTO is one library entry with derived status and progress.
type LibraryItemDTO struct {
	TitleID           string             `json:"title_id"`
	Type              string             `json:"type" enum:"movie,tv"`
	Title             string             `json:"title"`
	ReleaseYear       *int64             `json:"release_year,omitempty"`
	SeriesStatus      string             `json:"series_status,omitempty"`
	PosterURL         string             `json:"poster_url,omitempty"`
	EpisodesHydrated  bool               `json:"episodes_hydrated" doc:"False while media_titles.episodes_fetched_at IS NULL; caught_up/completed are never derived then"`
	InWatchlist       bool               `json:"in_watchlist" doc:"Independent watchlist membership"`
	Favorite          bool               `json:"favorite"`
	StatusOverride    string             `json:"status_override,omitempty" doc:"Explicit user status; omitted when unset"`
	Rating            *int64             `json:"rating,omitempty" minimum:"1" maximum:"10"`
	Notes             string             `json:"notes"`
	DismissedAt       string             `json:"dismissed_at,omitempty"`
	Status            string             `json:"status" enum:"none,want_to_watch,watching,caught_up,completed,paused,dropped" doc:"Effective status: status_override when set, otherwise derived_status"`
	DerivedStatus     string             `json:"derived_status" enum:"none,want_to_watch,watching,caught_up,completed,paused,dropped" doc:"Status derived from watch history and episode catalog, ignoring status_override"`
	Progress          LibraryProgressDTO `json:"progress"`
	NextEpisode       *NextEpisodeDTO    `json:"next_episode,omitempty"`
	LastWatchedDate         string             `json:"last_watched_date,omitempty" doc:"Most recent active watched_date (YYYY-MM-DD)"`
	LastWatchedSeasonNumber *int64             `json:"last_watched_season_number,omitempty" doc:"Season number of the most recently watched regular (season > 0) episode"`
	AsOfDate                string             `json:"as_of_date,omitempty" doc:"Local calendar date (YYYY-MM-DD) in the configured household timezone used for release comparisons"`
	WatchedEpisodeIDs       []string           `json:"watched_episode_ids,omitempty" doc:"Episode IDs with an active completed watch event (single-entry responses only)"`
	CreatedAt         string             `json:"created_at"`
	UpdatedAt         string             `json:"updated_at"`
}

type derivedItem struct {
	row               sqlc.ListLibraryRowsByProfileRow
	res               library.Result
	episodes          []library.Episode
	lastWatched       string
	lastWatchedSeason *int64
	asOfDate          string
}

// location resolves the configured timezone: settings.timezone first, then the
// server default, then UTC.
func (s *Server) location(ctx context.Context, q *sqlc.Queries) *time.Location {
	name := ""
	if q != nil {
		if row, err := q.GetSetting(ctx, "timezone"); err == nil {
			var v string
			if json.Unmarshal([]byte(row.ValueJson), &v) == nil {
				name = strings.TrimSpace(v)
			}
		}
	}
	if name == "" {
		name = s.defaultTimezone
	}
	if name == "" {
		name = config.DefaultTimezone
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.UTC
}

func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// localToday returns the local calendar date (YYYY-MM-DD) and its location.
func (s *Server) localToday(ctx context.Context, q *sqlc.Queries) (string, *time.Location) {
	loc := s.location(ctx, q)
	return s.clock().In(loc).Format("2006-01-02"), loc
}

func nullStr(n sql.NullString) string {
	if n.Valid {
		return n.String
	}
	return ""
}

// trackingReadQueries gives authorization, catalog, and progress reads a
// common WAL snapshot while concurrent writes continue on the writer pool.
func (s *Server) trackingReadQueries(ctx context.Context) (*sqlc.Queries, func(), error) {
	tx, err := s.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, huma.Error500InternalServerError("failed to open tracking snapshot")
	}
	return sqlc.New(tx), func() { _ = tx.Rollback() }, nil
}

// loadLibrary derives library state for every entry of a profile, or only for
// titleID when non-empty. It reads through q, so inside a write transaction it
// sees uncommitted changes.
func (s *Server) loadLibrary(ctx context.Context, q *sqlc.Queries, profileID, titleID, today string) ([]derivedItem, error) {
	var rows []sqlc.ListLibraryRowsByProfileRow
	episodesByTitle := map[string][]library.Episode{}
	eventsByTitle := map[string][]sqlc.WatchEvent{}

	if titleID != "" {
		row, err := q.GetLibraryRow(ctx, sqlc.GetLibraryRowParams{ProfileID: profileID, TitleID: titleID})
		if err != nil {
			return nil, err
		}
		rows = []sqlc.ListLibraryRowsByProfileRow{sqlc.ListLibraryRowsByProfileRow(row)}
		eps, err := q.ListEpisodesByTitle(ctx, titleID)
		if err != nil {
			return nil, err
		}
		for _, e := range eps {
			episodesByTitle[titleID] = append(episodesByTitle[titleID], library.Episode{
				ID: e.ID, SeasonNumber: e.SeasonNumber, EpisodeNumber: e.EpisodeNumber,
				Name: e.Name, AirDate: nullStr(e.AirDate),
			})
		}
		evs, err := q.ListActiveWatchEventsByProfileTitle(ctx, sqlc.ListActiveWatchEventsByProfileTitleParams{
			ProfileID: sql.NullString{String: profileID, Valid: true}, TitleID: titleID,
		})
		if err != nil {
			return nil, err
		}
		eventsByTitle[titleID] = evs
	} else {
		var err error
		rows, err = q.ListLibraryRowsByProfile(ctx, profileID)
		if err != nil {
			return nil, err
		}
		eps, err := q.ListEpisodesForProfileLibrary(ctx, profileID)
		if err != nil {
			return nil, err
		}
		for _, e := range eps {
			episodesByTitle[e.TitleID] = append(episodesByTitle[e.TitleID], library.Episode{
				ID: e.ID, SeasonNumber: e.SeasonNumber, EpisodeNumber: e.EpisodeNumber,
				Name: e.Name, AirDate: nullStr(e.AirDate),
			})
		}
		evs, err := q.ListActiveWatchEventsByProfile(ctx, sql.NullString{String: profileID, Valid: true})
		if err != nil {
			return nil, err
		}
		for _, ev := range evs {
			eventsByTitle[ev.TitleID] = append(eventsByTitle[ev.TitleID], ev)
		}
	}

	out := make([]derivedItem, 0, len(rows))
	for _, row := range rows {
		out = append(out, deriveItem(row, episodesByTitle[row.TitleID], eventsByTitle[row.TitleID], today))
	}
	return out, nil
}

func compareTimestampStrings(a, b string) int {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == b {
		return 0
	}
	if a == "" {
		return -1
	}
	if b == "" {
		return 1
	}
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	if errA == nil && errB == nil {
		if ta.After(tb) {
			return 1
		}
		if ta.Before(tb) {
			return -1
		}
		return 0
	}
	na := strings.TrimRight(a, "Z")
	nb := strings.TrimRight(b, "Z")
	if na > nb {
		return 1
	}
	if na < nb {
		return -1
	}
	return 0
}

func isMoreRecentEpisodeEvent(a sqlc.WatchEvent, epA library.Episode, b sqlc.WatchEvent, epB library.Episode) bool {
	if a.WatchedDate != b.WatchedDate {
		return a.WatchedDate > b.WatchedDate
	}
	if cmp := compareTimestampStrings(nullStr(a.WatchedAt), nullStr(b.WatchedAt)); cmp != 0 {
		return cmp > 0
	}
	if cmp := compareTimestampStrings(a.CreatedAt, b.CreatedAt); cmp != 0 {
		return cmp > 0
	}
	if epA.SeasonNumber != epB.SeasonNumber {
		return epA.SeasonNumber > epB.SeasonNumber
	}
	if epA.EpisodeNumber != epB.EpisodeNumber {
		return epA.EpisodeNumber > epB.EpisodeNumber
	}
	return a.ID > b.ID
}

func deriveItem(row sqlc.ListLibraryRowsByProfileRow, eps []library.Episode, events []sqlc.WatchEvent, today string) derivedItem {
	epByID := make(map[string]library.Episode, len(eps))
	for _, e := range eps {
		epByID[e.ID] = e
	}

	watched := map[string]struct{}{}
	movieWatched := false
	last := ""
	var latestRegularEv *sqlc.WatchEvent
	var latestRegularEp library.Episode

	for i := range events {
		ev := events[i]
		if ev.WatchedDate > last {
			last = ev.WatchedDate
		}
		if ev.CompletionState != "completed" {
			continue
		}
		if ev.EpisodeID.Valid {
			watched[ev.EpisodeID.String] = struct{}{}
			if ep, ok := epByID[ev.EpisodeID.String]; ok && ep.Regular() {
				if latestRegularEv == nil || isMoreRecentEpisodeEvent(ev, ep, *latestRegularEv, latestRegularEp) {
					evCopy := ev
					latestRegularEv = &evCopy
					latestRegularEp = ep
				}
			}
		} else {
			movieWatched = true
		}
	}
	var lastWatchedSeason *int64
	if latestRegularEv != nil {
		s := latestRegularEp.SeasonNumber
		lastWatchedSeason = &s
	}
	marked := make([]library.Episode, len(eps))
	for i, e := range eps {
		_, e.Watched = watched[e.ID]
		marked[i] = e
	}
	res := library.Derive(library.Input{
		Type:             row.TitleType,
		SeriesStatus:     nullStr(row.SeriesStatus),
		EpisodesHydrated: row.EpisodesFetchedAt.Valid && row.EpisodesFetchedAt.String != "",
		Episodes:         marked,
		MovieWatched:     movieWatched,
		AnyActivity:      len(events) > 0,
		Watchlist:        row.Watchlist == 1,
		Favorite:         row.Favorite == 1,
		StatusOverride:   nullStr(row.StatusOverride),
		Dismissed:        row.DismissedAt.Valid && row.DismissedAt.String != "",
		Today:            today,
	})
	return derivedItem{
		row:               row,
		res:               res,
		episodes:          marked,
		lastWatched:       last,
		lastWatchedSeason: lastWatchedSeason,
		asOfDate:          today,
	}
}

func statusDTO(st library.Status) string {
	if st == library.StatusNone {
		return statusNoneDTO
	}
	return string(st)
}

func (d derivedItem) dto() LibraryItemDTO {
	r := d.row
	item := LibraryItemDTO{
		TitleID:          r.TitleID,
		Type:             r.TitleType,
		Title:            r.TitleName,
		SeriesStatus:     nullStr(r.SeriesStatus),
		EpisodesHydrated: r.EpisodesFetchedAt.Valid && r.EpisodesFetchedAt.String != "",
		InWatchlist:      r.Watchlist == 1,
		Favorite:         r.Favorite == 1,
		StatusOverride:   nullStr(r.StatusOverride),
		Notes:            r.Notes,
		DismissedAt:      nullStr(r.DismissedAt),
		Status:           statusDTO(d.res.Status),
		DerivedStatus:    statusDTO(d.res.DerivedStatus),
		Progress: LibraryProgressDTO{
			TotalEpisodes:    d.res.Progress.TotalEpisodes,
			ReleasedEpisodes: d.res.Progress.ReleasedEpisodes,
			WatchedEpisodes:  d.res.Progress.WatchedEpisodes,
			MovieWatched:     d.res.Progress.MovieWatched,
		},
		LastWatchedDate:         d.lastWatched,
		LastWatchedSeasonNumber: d.lastWatchedSeason,
		AsOfDate:                d.asOfDate,
		CreatedAt:               r.CreatedAt,
		UpdatedAt:               r.UpdatedAt,
	}
	if r.ReleaseYear.Valid {
		v := r.ReleaseYear.Int64
		item.ReleaseYear = &v
	}
	if r.Rating.Valid {
		v := r.Rating.Int64
		item.Rating = &v
	}
	if r.PosterLocalPath.Valid && r.PosterLocalPath.String != "" {
		item.PosterURL = tmdb.PosterAPIURL(r.PosterLocalPath.String)
	}
	if n := d.res.Next; n != nil {
		item.NextEpisode = &NextEpisodeDTO{
			EpisodeID: n.EpisodeID, SeasonNumber: n.SeasonNumber,
			EpisodeNumber: n.EpisodeNumber, Name: n.Name, AirDate: n.AirDate,
		}
	}
	return item
}

// libraryItemFor loads one title's derived library item through q.
func (s *Server) libraryItemFor(ctx context.Context, q *sqlc.Queries, profileID, titleID string) (LibraryItemDTO, error) {
	today, _ := s.localToday(ctx, q)
	items, err := s.loadLibrary(ctx, q, profileID, titleID, today)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return LibraryItemDTO{}, huma.Error404NotFound("title is not in this profile's library")
		}
		return LibraryItemDTO{}, huma.Error500InternalServerError("failed to derive library state")
	}
	dto := items[0].dto()
	dto.WatchedEpisodeIDs = []string{}
	for _, e := range items[0].episodes {
		if e.Watched {
			dto.WatchedEpisodeIDs = append(dto.WatchedEpisodeIDs, e.ID)
		}
	}
	return dto, nil
}

// authorizeProfile loads a profile and enforces server-side PIN protection.
// It returns 404 for unknown profiles and 403 when the profile is PIN-locked
// in the caller's session.
func (s *Server) authorizeProfile(ctx context.Context, q *sqlc.Queries, profileID string) (sqlc.Profile, error) {
	p, err := q.GetProfile(ctx, profileID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sqlc.Profile{}, huma.Error404NotFound("profile not found")
		}
		return sqlc.Profile{}, huma.Error500InternalServerError("failed to load profile")
	}
	if err := s.RequireProfileUnlocked(ctx, p); err != nil {
		return sqlc.Profile{}, err
	}
	return p, nil
}
