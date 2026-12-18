package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/history"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

// WatchEventDTO is one watch_events row with joined title/episode context.
type WatchEventDTO struct {
	ID              string `json:"id"`
	ProfileID       string `json:"profile_id"`
	TitleID         string `json:"title_id"`
	Title           string `json:"title"`
	Type            string `json:"type" enum:"movie,tv"`
	PosterURL       string `json:"poster_url,omitempty"`
	EpisodeID       string `json:"episode_id,omitempty"`
	SeasonNumber    *int64 `json:"season_number,omitempty"`
	EpisodeNumber   *int64 `json:"episode_number,omitempty"`
	EpisodeName     string `json:"episode_name,omitempty"`
	Source          string `json:"source" doc:"manual, correction, or an importer/collector source"`
	WatchedDate     string `json:"watched_date" doc:"Calendar date YYYY-MM-DD (always present)"`
	WatchedAt       string `json:"watched_at,omitempty" doc:"Exact UTC RFC3339 instant, present only for exact-time precision"`
	Precision       string `json:"precision" enum:"exact,date" doc:"exact when watched_at is known, date when only watched_date is known"`
	CompletionState string `json:"completion_state" enum:"completed,in_progress,started"`
	State           string `json:"state" enum:"active,superseded,voided" doc:"superseded rows were replaced by a correction; voided rows are retracted tombstones"`
	SupersededByID  string `json:"superseded_by_id,omitempty"`
	VoidedAt        string `json:"voided_at,omitempty"`
	CreatedAt       string `json:"created_at"`
}

type ListHistoryInput struct {
	ProfileID       string `path:"id" doc:"Profile ID (must be unlocked when PIN-protected)"`
	Limit           int    `query:"limit" minimum:"1" maximum:"200" default:"50" doc:"Page size"`
	Offset          int    `query:"offset" minimum:"0" default:"0" doc:"Page offset"`
	IncludeInactive bool   `query:"include_inactive" doc:"Also return voided and superseded rows"`
}

type ListHistoryOutput struct {
	Body struct {
		Items  []WatchEventDTO `json:"items"`
		Total  int64           `json:"total"`
		Limit  int             `json:"limit"`
		Offset int             `json:"offset"`
	}
}

type CreateHistoryInput struct {
	ProfileID string `path:"id" doc:"Profile ID"`
	Body      struct {
		TitleID     string `json:"title_id" minLength:"1" doc:"Local media_titles UUID"`
		EpisodeID   string `json:"episode_id,omitempty" doc:"Required for TV titles; must be empty for movies"`
		WatchedDate string `json:"watched_date,omitempty" pattern:"^\\d{4}-\\d{2}-\\d{2}$" doc:"Date-only viewing (YYYY-MM-DD), stored verbatim; defaults to today in the configured timezone"`
		WatchedAt   string `json:"watched_at,omitempty" format:"date-time" doc:"Exact RFC3339 instant; when set watched_date is projected in the configured timezone"`
	}
}

type CreateHistoryOutput struct {
	Body struct {
		Event   WatchEventDTO  `json:"event"`
		Library LibraryItemDTO `json:"library" doc:"Recomputed library state for the title"`
	}
}

type BatchHistoryInput struct {
	ProfileID string `path:"id" doc:"Profile ID"`
	Body      struct {
		TitleID      string   `json:"title_id" minLength:"1"`
		Scope        string   `json:"scope" enum:"selected,season,all_released,up_to_episode" doc:"selected: episode_ids; season: released episodes of season_number; all_released: every released regular episode; up_to_episode: released regular episodes from S1E1 through episode_id inclusive"`
		EpisodeIDs   []string `json:"episode_ids,omitempty" maxItems:"2000"`
		EpisodeID    string   `json:"episode_id,omitempty" doc:"Target regular-season episode ID for scope=up_to_episode"`
		SeasonNumber *int     `json:"season_number,omitempty" minimum:"0"`
		WatchedDate  string   `json:"watched_date,omitempty" pattern:"^\\d{4}-\\d{2}-\\d{2}$" doc:"Date-only viewing for all new events; defaults to today. Season, all_released, and up_to_episode include only episodes aired by this date."`
	}
}

type BatchHistoryOutput struct {
	Body struct {
		MarkedCount       int            `json:"marked_count" doc:"New watch events created"`
		AlreadyWatched    int            `json:"already_watched_count" doc:"Episodes skipped because an active completed event already exists"`
		SkippedUnreleased int            `json:"skipped_unreleased_count" doc:"Episodes skipped by season/all_released/up_to_episode because they had not aired by the viewing date"`
		CreatedEventIDs   []string       `json:"created_event_ids" doc:"IDs of newly created watch events (for one-click undo)"`
		UndoBatchID       string         `json:"undo_batch_id,omitempty" doc:"Server-side undo batch reference supporting atomic undo for batches of any size"`
		Library           LibraryItemDTO `json:"library"`
	}
}

type BatchVoidHistoryInput struct {
	ProfileID string `path:"id" doc:"Profile ID"`
	Body      struct {
		EventIDs    []string `json:"event_ids,omitempty" maxItems:"2000" doc:"Watch event IDs belonging to this profile to void (mutually exclusive with undo_batch_id and job_id)"`
		UndoBatchID string   `json:"undo_batch_id,omitempty" doc:"Server-side undo batch ID returned by POST /history/batch (supports >2000 events atomically)"`
		JobID       string   `json:"job_id,omitempty" doc:"Completed batch-titles job ID owned by this profile (supports >2000 events atomically)"`
	}
}

type BatchVoidHistoryOutput struct {
	Body struct {
		VoidedCount        int `json:"voided_count" doc:"Active watch events newly voided"`
		AlreadyVoidedCount int `json:"already_voided_count" doc:"Watch events that were already voided (idempotent)"`
	}
}

const (
	maxRetainedUndoBatchesPerProfile = 20
	maxRetainedUndoBatchesTotal      = 200
)

type undoBatchRecord struct {
	profileID string
	eventIDs  []string
}

type undoBatchManager struct {
	mu             sync.Mutex
	batches        map[string]*undoBatchRecord
	profileBatches map[string][]string
	globalOrder    []string
}

func (m *undoBatchManager) record(profileID string, eventIDs []string) string {
	if len(eventIDs) == 0 {
		return ""
	}
	id := uuid.NewString()
	copied := make([]string, len(eventIDs))
	copy(copied, eventIDs)

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.batches == nil {
		m.batches = make(map[string]*undoBatchRecord)
	}
	if m.profileBatches == nil {
		m.profileBatches = make(map[string][]string)
	}
	m.batches[id] = &undoBatchRecord{
		profileID: profileID,
		eventIDs:  copied,
	}
	m.profileBatches[profileID] = append(m.profileBatches[profileID], id)
	m.globalOrder = append(m.globalOrder, id)

	if ids := m.profileBatches[profileID]; len(ids) > maxRetainedUndoBatchesPerProfile {
		drop := ids[:len(ids)-maxRetainedUndoBatchesPerProfile]
		for _, oldID := range drop {
			delete(m.batches, oldID)
		}
		m.profileBatches[profileID] = ids[len(ids)-maxRetainedUndoBatchesPerProfile:]
	}
	if len(m.batches) > maxRetainedUndoBatchesTotal {
		nextGlobal := make([]string, 0, len(m.globalOrder))
		for _, gid := range m.globalOrder {
			rec, ok := m.batches[gid]
			if !ok {
				continue
			}
			if len(m.batches) > maxRetainedUndoBatchesTotal {
				delete(m.batches, gid)
				pIDs := m.profileBatches[rec.profileID]
				filtered := pIDs[:0]
				for _, pid := range pIDs {
					if pid != gid {
						filtered = append(filtered, pid)
					}
				}
				if len(filtered) == 0 {
					delete(m.profileBatches, rec.profileID)
				} else {
					m.profileBatches[rec.profileID] = filtered
				}
				continue
			}
			nextGlobal = append(nextGlobal, gid)
		}
		m.globalOrder = nextGlobal
	}
	return id
}

func (m *undoBatchManager) get(profileID, batchID string) ([]string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.batches[batchID]
	if !ok || rec.profileID != profileID {
		return nil, false
	}
	out := make([]string, len(rec.eventIDs))
	copy(out, rec.eventIDs)
	return out, true
}

type PatchHistoryInput struct {
	ID   string `path:"id" doc:"watch_events ID (must be active)"`
	Body struct {
		WatchedDate string `json:"watched_date,omitempty" pattern:"^\\d{4}-\\d{2}-\\d{2}$" doc:"Corrected date-only viewing"`
		WatchedAt   string `json:"watched_at,omitempty" format:"date-time" doc:"Corrected exact instant"`
	}
}

type PatchHistoryOutput struct {
	Body struct {
		Event        WatchEventDTO  `json:"event" doc:"The new append-only correction row"`
		SupersededID string         `json:"superseded_id" doc:"The original row, preserved with superseded_by_id set"`
		Library      LibraryItemDTO `json:"library"`
	}
}

type DeleteHistoryInput struct {
	ID string `path:"id" doc:"watch_events ID"`
}

func (s *Server) registerHistoryRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "list-history",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/history",
		Summary:     "List watch history",
		Description: "Paginated chronological watch events with exact-time vs date-only precision. Voided and superseded rows are excluded unless include_inactive=true.",
		Tags:        []string{"History"},
	}, s.handleListHistory)

	huma.Register(s.api, huma.Operation{
		OperationID:   "create-history-event",
		Method:        http.MethodPost,
		Path:          "/api/profiles/{id}/history",
		Summary:       "Record a manual watch event",
		Description:   "Records one movie or episode viewing inside a BEGIN IMMEDIATE transaction and returns the recomputed library state.",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"History"},
	}, s.handleCreateHistory)

	huma.Register(s.api, huma.Operation{
		OperationID: "batch-history-events",
		Method:      http.MethodPost,
		Path:        "/api/profiles/{id}/history/batch",
		Summary:     "Mark selected episodes, a season, all released episodes, or up to an episode watched",
		Description: "Single BEGIN IMMEDIATE transaction; idempotent: episodes that already have an active completed event are skipped. Season 0 specials are only marked when explicitly selected or requested as the season.",
		Tags:        []string{"History"},
	}, s.handleBatchHistory)

	huma.Register(s.api, huma.Operation{
		OperationID: "batch-void-history-events",
		Method:      http.MethodPost,
		Path:        "/api/profiles/{id}/history/batch-void",
		Summary:     "Void multiple watch events (append-only undo)",
		Description: "Atomically verifies profile ownership of every requested event ID inside a single BEGIN IMMEDIATE transaction before setting voided_at tombstones. Rejects missing or other-profile events with 404 and superseded events with 409; already-voided events are idempotent.",
		Tags:        []string{"History"},
	}, s.handleBatchVoidHistory)

	s.registerBatchTitlesRoutes()

	huma.Register(s.api, huma.Operation{
		OperationID: "correct-history-event",
		Method:      http.MethodPatch,
		Path:        "/api/history/{id}",
		Summary:     "Correct a watch event (append-only)",
		Description: "Inserts a replacement row with source=correction and sets superseded_by_id on the original, which is preserved. Voided or already-superseded rows are rejected with 409. Requires the owning profile to be unlocked.",
		Tags:        []string{"History"},
	}, s.handlePatchHistory)

	huma.Register(s.api, huma.Operation{
		OperationID:   "void-history-event",
		Method:        http.MethodDelete,
		Path:          "/api/history/{id}",
		Summary:       "Void a watch event",
		Description:   "Sets voided_at as a tombstone; the row is preserved so re-imports never resurrect it. Requires the owning profile to be unlocked.",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"History"},
	}, s.handleVoidHistory)
}

// historyRow is the common shape of ListHistoryPageRow and GetHistoryRowRow.
type historyRow = sqlc.ListHistoryPageRow

func eventDTO(r historyRow) WatchEventDTO {
	d := WatchEventDTO{
		ID:              r.ID,
		ProfileID:       nullStr(r.ProfileID),
		TitleID:         r.TitleID,
		Title:           r.TitleName,
		Type:            r.TitleType,
		EpisodeID:       nullStr(r.EpisodeID),
		EpisodeName:     nullStr(r.EpisodeName),
		Source:          r.Source,
		WatchedDate:     r.WatchedDate,
		WatchedAt:       nullStr(r.WatchedAt),
		Precision:       string(history.PrecisionOf(nullStr(r.WatchedAt))),
		CompletionState: r.CompletionState,
		State:           history.StateOf(nullStr(r.SupersededByID), nullStr(r.VoidedAt)),
		SupersededByID:  nullStr(r.SupersededByID),
		VoidedAt:        nullStr(r.VoidedAt),
		CreatedAt:       r.CreatedAt,
	}
	if r.PosterLocalPath.Valid && r.PosterLocalPath.String != "" {
		d.PosterURL = tmdb.PosterAPIURL(r.PosterLocalPath.String)
	}
	if r.SeasonNumber.Valid {
		v := r.SeasonNumber.Int64
		d.SeasonNumber = &v
	}
	if r.EpisodeNumber.Valid {
		v := r.EpisodeNumber.Int64
		d.EpisodeNumber = &v
	}
	return d
}

func historyError(err error) error {
	switch {
	case errors.Is(err, history.ErrInvalidDate), errors.Is(err, history.ErrFutureDate),
		errors.Is(err, history.ErrInvalidTime), errors.Is(err, history.ErrNoCorrection),
		errors.Is(err, history.ErrInvalidScope), errors.Is(err, history.ErrInvalidEpisode),
		errors.Is(err, history.ErrSpecialEpisode):
		return huma.Error400BadRequest(err.Error())
	default:
		return huma.Error500InternalServerError("history operation failed")
	}
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *Server) handleListHistory(ctx context.Context, in *ListHistoryInput) (*ListHistoryOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	q, closeSnapshot, err := s.trackingReadQueries(ctx)
	if err != nil {
		return nil, err
	}
	defer closeSnapshot()
	if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	pid := sql.NullString{String: in.ProfileID, Valid: true}
	total, err := q.CountHistory(ctx, sqlc.CountHistoryParams{ProfileID: pid, IncludeInactive: boolInt(in.IncludeInactive)})
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to count history")
	}
	rows, err := q.ListHistoryPage(ctx, sqlc.ListHistoryPageParams{
		ProfileID: pid, IncludeInactive: boolInt(in.IncludeInactive),
		PageLimit: int64(limit), PageOffset: int64(in.Offset),
	})
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list history")
	}
	out := &ListHistoryOutput{}
	out.Body.Items = make([]WatchEventDTO, 0, len(rows))
	for _, r := range rows {
		out.Body.Items = append(out.Body.Items, eventDTO(r))
	}
	out.Body.Total = total
	out.Body.Limit = limit
	out.Body.Offset = in.Offset
	return out, nil
}

// insertEvent writes one watch event and makes sure a library entry exists.
func (s *Server) insertEvent(ctx context.Context, q *sqlc.Queries, params sqlc.CreateWatchEventParams, m history.Moment, now string) (sqlc.WatchEvent, error) {
	if err := q.EnsureLibraryEntry(ctx, sqlc.EnsureLibraryEntryParams{
		ProfileID: params.ProfileID.String, TitleID: params.TitleID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		return sqlc.WatchEvent{}, huma.Error500InternalServerError("failed to ensure library entry")
	}
	params.ID = uuid.NewString()
	params.WatchedDate = m.Date
	params.WatchedAt = sql.NullString{String: m.At, Valid: m.At != ""}
	params.CreatedAt = now
	ev, err := q.CreateWatchEvent(ctx, params)
	if err != nil {
		return sqlc.WatchEvent{}, huma.Error500InternalServerError("failed to record watch event")
	}
	return ev, nil
}

func (s *Server) touchLibrary(ctx context.Context, q *sqlc.Queries, profileID, titleID, now string) error {
	if err := q.TouchLibraryEntry(ctx, sqlc.TouchLibraryEntryParams{UpdatedAt: now, ProfileID: profileID, TitleID: titleID}); err != nil {
		return huma.Error500InternalServerError("failed to update library entry")
	}
	return nil
}

func (s *Server) eventRowByID(ctx context.Context, q *sqlc.Queries, id string) (historyRow, error) {
	r, err := q.GetHistoryRow(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return historyRow{}, huma.Error404NotFound("watch event not found")
		}
		return historyRow{}, huma.Error500InternalServerError("failed to load watch event")
	}
	return historyRow(r), nil
}

func (s *Server) handleCreateHistory(ctx context.Context, in *CreateHistoryInput) (*CreateHistoryOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	out := &CreateHistoryOutput{}
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
			return err
		}
		title, err := q.GetMediaTitle(ctx, in.Body.TitleID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error404NotFound("title not found")
			}
			return huma.Error500InternalServerError("failed to load title")
		}
		switch title.Type {
		case "tv":
			if in.Body.EpisodeID == "" {
				return huma.Error400BadRequest("episode_id is required for TV titles; use the batch endpoint to mark seasons")
			}
			ep, err := q.GetEpisode(ctx, in.Body.EpisodeID)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return huma.Error404NotFound("episode not found")
				}
				return huma.Error500InternalServerError("failed to load episode")
			}
			if ep.TitleID != title.ID {
				return huma.Error400BadRequest("episode does not belong to title")
			}
		default:
			if in.Body.EpisodeID != "" {
				return huma.Error400BadRequest("episode_id must be empty for movies")
			}
		}

		_, loc := s.localToday(ctx, q)
		now := s.clock()
		m, err := history.Resolve(in.Body.WatchedDate, in.Body.WatchedAt, loc, now)
		if err != nil {
			return historyError(err)
		}
		nowStr := now.UTC().Format(time.RFC3339)
		ev, err := s.insertEvent(ctx, q, sqlc.CreateWatchEventParams{
			ProfileID:       sql.NullString{String: in.ProfileID, Valid: true},
			TitleID:         title.ID,
			EpisodeID:       sql.NullString{String: in.Body.EpisodeID, Valid: in.Body.EpisodeID != ""},
			Source:          history.SourceManual,
			CompletionState: "completed",
		}, m, nowStr)
		if err != nil {
			return err
		}
		if err := s.touchLibrary(ctx, q, in.ProfileID, title.ID, nowStr); err != nil {
			return err
		}
		row, err := s.eventRowByID(ctx, q, ev.ID)
		if err != nil {
			return err
		}
		lib, err := s.libraryItemFor(ctx, q, in.ProfileID, title.ID)
		if err != nil {
			return err
		}
		out.Body.Event = eventDTO(row)
		out.Body.Library = lib
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) handleBatchHistory(ctx context.Context, in *BatchHistoryInput) (*BatchHistoryOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	out := &BatchHistoryOutput{}
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
			return err
		}
		title, err := q.GetMediaTitle(ctx, in.Body.TitleID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error404NotFound("title not found")
			}
			return huma.Error500InternalServerError("failed to load title")
		}
		if title.Type != "tv" {
			return huma.Error400BadRequest("batch marking applies to TV titles only")
		}
		scope := in.Body.Scope
		switch scope {
		case history.ScopeSelected:
			if len(in.Body.EpisodeIDs) == 0 {
				return huma.Error400BadRequest("episode_ids is required for scope=selected")
			}
		case history.ScopeSeason:
			if in.Body.SeasonNumber == nil {
				return huma.Error400BadRequest("season_number is required for scope=season")
			}
		case history.ScopeAllReleased:
		case history.ScopeUpToEpisode:
			if in.Body.EpisodeID == "" {
				return huma.Error400BadRequest("episode_id is required for scope=up_to_episode")
			}
		default:
			return huma.Error400BadRequest("invalid batch scope")
		}
		if scope != history.ScopeSelected && !title.EpisodesFetchedAt.Valid {
			return huma.Error409Conflict("episodes are not hydrated yet; try again once season hydration completes")
		}

		loc := s.location(ctx, q)
		now := s.clock()
		m, err := history.Resolve(in.Body.WatchedDate, "", loc, now)
		if err != nil {
			return historyError(err)
		}

		eps, err := q.ListEpisodesByTitle(ctx, title.ID)
		if err != nil {
			return huma.Error500InternalServerError("failed to load episodes")
		}
		pid := sql.NullString{String: in.ProfileID, Valid: true}
		active, err := q.ListActiveWatchEventsByProfileTitle(ctx, sqlc.ListActiveWatchEventsByProfileTitleParams{ProfileID: pid, TitleID: title.ID})
		if err != nil {
			return huma.Error500InternalServerError("failed to load watch events")
		}
		watched := map[string]struct{}{}
		for _, ev := range active {
			if ev.EpisodeID.Valid && ev.CompletionState == "completed" {
				watched[ev.EpisodeID.String] = struct{}{}
			}
		}

		known := make(map[string]struct{}, len(eps))
		seasonSeen := false
		domainEps := make([]history.Episode, 0, len(eps))
		for _, e := range eps {
			known[e.ID] = struct{}{}
			_, w := watched[e.ID]
			domainEps = append(domainEps, history.Episode{
				ID: e.ID, SeasonNumber: e.SeasonNumber, EpisodeNumber: e.EpisodeNumber,
				AirDate: nullStr(e.AirDate), Watched: w,
			})
			if in.Body.SeasonNumber != nil && e.SeasonNumber == int64(*in.Body.SeasonNumber) {
				seasonSeen = true
			}
		}
		if scope == history.ScopeSelected {
			for _, id := range in.Body.EpisodeIDs {
				if _, ok := known[id]; !ok {
					return huma.Error400BadRequest("episode " + id + " does not belong to title")
				}
			}
		}
		if scope == history.ScopeUpToEpisode {
			if _, ok := known[in.Body.EpisodeID]; !ok {
				return huma.Error400BadRequest("episode " + in.Body.EpisodeID + " does not belong to title")
			}
		}
		req := history.BatchRequest{
			Scope:           scope,
			EpisodeIDs:      in.Body.EpisodeIDs,
			TargetEpisodeID: in.Body.EpisodeID,
			WatchedDate:     m.Date,
		}
		if in.Body.SeasonNumber != nil {
			req.SeasonNumber = int64(*in.Body.SeasonNumber)
			if !seasonSeen {
				return huma.Error404NotFound("season not found")
			}
		}
		plan, err := history.PlanBatch(domainEps, req)
		if err != nil {
			return historyError(err)
		}

		nowStr := now.UTC().Format(time.RFC3339)
		if err := q.EnsureLibraryEntry(ctx, sqlc.EnsureLibraryEntryParams{
			ProfileID: in.ProfileID, TitleID: title.ID, CreatedAt: nowStr, UpdatedAt: nowStr,
		}); err != nil {
			return huma.Error500InternalServerError("failed to ensure library entry")
		}
		createdIDs := make([]string, 0, len(plan.ToMark))
		for _, e := range plan.ToMark {
			ev, err := s.insertEvent(ctx, q, sqlc.CreateWatchEventParams{
				ProfileID:       pid,
				TitleID:         title.ID,
				EpisodeID:       sql.NullString{String: e.ID, Valid: true},
				Source:          history.SourceManual,
				CompletionState: "completed",
			}, m, nowStr)
			if err != nil {
				return err
			}
			createdIDs = append(createdIDs, ev.ID)
		}
		if len(plan.ToMark) > 0 {
			if err := s.touchLibrary(ctx, q, in.ProfileID, title.ID, nowStr); err != nil {
				return err
			}
		}
		lib, err := s.libraryItemFor(ctx, q, in.ProfileID, title.ID)
		if err != nil {
			return err
		}
		out.Body.MarkedCount = len(plan.ToMark)
		out.Body.AlreadyWatched = plan.AlreadyWatched
		out.Body.SkippedUnreleased = plan.SkippedUnreleased
		out.Body.CreatedEventIDs = createdIDs
		out.Body.Library = lib
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out.Body.CreatedEventIDs) > 0 {
		out.Body.UndoBatchID = s.undoBatches.record(in.ProfileID, out.Body.CreatedEventIDs)
	}
	return out, nil
}

// loadOwnedEvent loads an event, enforces its owning profile's PIN lock,
// and returns the row. Events without a profile (unmapped provider activity)
// are never reachable through this API.
func (s *Server) loadOwnedEvent(ctx context.Context, q *sqlc.Queries, id string) (historyRow, error) {
	row, err := s.eventRowByID(ctx, q, id)
	if err != nil {
		return historyRow{}, err
	}
	if !row.ProfileID.Valid {
		return historyRow{}, huma.Error404NotFound("watch event not found")
	}
	if _, err := s.authorizeProfile(ctx, q, row.ProfileID.String); err != nil {
		return historyRow{}, err
	}
	return row, nil
}

func (s *Server) handlePatchHistory(ctx context.Context, in *PatchHistoryInput) (*PatchHistoryOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	out := &PatchHistoryOutput{}
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		orig, err := s.loadOwnedEvent(ctx, q, in.ID)
		if err != nil {
			return err
		}
		switch history.StateOf(nullStr(orig.SupersededByID), nullStr(orig.VoidedAt)) {
		case history.StateVoided:
			return huma.Error409Conflict("watch event is voided and cannot be corrected")
		case history.StateSuperseded:
			return huma.Error409Conflict("watch event was already superseded by a correction; correct the replacement row instead")
		}

		_, loc := s.localToday(ctx, q)
		now := s.clock()
		m, err := history.ResolveCorrection(in.Body.WatchedDate, in.Body.WatchedAt, loc, now)
		if err != nil {
			return historyError(err)
		}
		nowStr := now.UTC().Format(time.RFC3339)
		profileID := orig.ProfileID.String

		// The provider identifies where the viewing happened. The import key
		// stays on the original row so future imports continue to deduplicate.
		corr, err := s.insertEvent(ctx, q, sqlc.CreateWatchEventParams{
			ProfileID:       orig.ProfileID,
			TitleID:         orig.TitleID,
			EpisodeID:       orig.EpisodeID,
			ProviderID:      orig.ProviderID,
			Source:          history.SourceCorrection,
			ProgressSeconds: orig.ProgressSeconds,
			CompletionState: orig.CompletionState,
		}, m, nowStr)
		if err != nil {
			return err
		}
		if err := q.SupersedeWatchEvent(ctx, sqlc.SupersedeWatchEventParams{
			SupersededByID: sql.NullString{String: corr.ID, Valid: true}, ID: orig.ID,
		}); err != nil {
			return huma.Error500InternalServerError("failed to supersede original watch event")
		}
		if err := s.touchLibrary(ctx, q, profileID, orig.TitleID, nowStr); err != nil {
			return err
		}
		row, err := s.eventRowByID(ctx, q, corr.ID)
		if err != nil {
			return err
		}
		lib, err := s.libraryItemFor(ctx, q, profileID, orig.TitleID)
		if err != nil {
			return err
		}
		out.Body.Event = eventDTO(row)
		out.Body.SupersededID = orig.ID
		out.Body.Library = lib
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) handleVoidHistory(ctx context.Context, in *DeleteHistoryInput) (*struct{}, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		row, err := s.loadOwnedEvent(ctx, q, in.ID)
		if err != nil {
			return err
		}
		switch history.StateOf(nullStr(row.SupersededByID), nullStr(row.VoidedAt)) {
		case history.StateVoided:
			return nil // idempotent: tombstone already present
		case history.StateSuperseded:
			return huma.Error409Conflict("watch event was superseded by a correction; void the replacement row instead")
		}
		nowStr := s.clock().UTC().Format(time.RFC3339)
		if err := q.VoidWatchEvent(ctx, sqlc.VoidWatchEventParams{
			VoidedAt: sql.NullString{String: nowStr, Valid: true}, ID: row.ID,
		}); err != nil {
			return huma.Error500InternalServerError("failed to void watch event")
		}
		return s.touchLibrary(ctx, q, row.ProfileID.String, row.TitleID, nowStr)
	})
	if err != nil {
		return nil, err
	}
	return nil, nil
}

func (s *Server) handleBatchVoidHistory(ctx context.Context, in *BatchVoidHistoryInput) (*BatchVoidHistoryOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	undoBatchID := strings.TrimSpace(in.Body.UndoBatchID)
	jobID := strings.TrimSpace(in.Body.JobID)
	hasEventIDs := len(in.Body.EventIDs) > 0
	hasUndoBatch := undoBatchID != ""
	hasJobID := jobID != ""

	sourceCount := 0
	if hasEventIDs {
		sourceCount++
	}
	if hasUndoBatch {
		sourceCount++
	}
	if hasJobID {
		sourceCount++
	}
	if sourceCount != 1 {
		return nil, huma.Error400BadRequest("provide exactly one of event_ids, undo_batch_id, or job_id")
	}

	var rawIDs []string
	if hasEventIDs {
		rawIDs = in.Body.EventIDs
	}

	out := &BatchVoidHistoryOutput{}
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
			return err
		}

		// Resolve server-side batch/job references after profile authorization so
		// PIN-locked profiles cannot probe batch/job existence.
		if hasUndoBatch {
			ids, ok := s.undoBatches.get(in.ProfileID, undoBatchID)
			if !ok {
				return huma.Error404NotFound("undo batch not found")
			}
			rawIDs = ids
		} else if hasJobID {
			ids, err := s.batchTitlesEventIDsForUndo(in.ProfileID, jobID)
			if err != nil {
				return err
			}
			rawIDs = ids
		}

		// Deduplicate requested event IDs preserving order and rejecting empty strings.
		seen := make(map[string]struct{}, len(rawIDs))
		uniqueIDs := make([]string, 0, len(rawIDs))
		for _, id := range rawIDs {
			if id == "" {
				return huma.Error400BadRequest("event_ids cannot contain empty strings")
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			uniqueIDs = append(uniqueIDs, id)
		}

		// Pass 1: validate every requested event before voiding anything so
		// cross-profile probing or partial voids can never happen.
		toVoid := make([]sqlc.WatchEvent, 0, len(uniqueIDs))
		affectedTitles := make(map[string]struct{})
		alreadyVoided := 0

		for _, id := range uniqueIDs {
			row, err := q.GetWatchEvent(ctx, id)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return huma.Error404NotFound("watch event not found")
				}
				return huma.Error500InternalServerError("failed to load watch event")
			}
			if !row.ProfileID.Valid || row.ProfileID.String != in.ProfileID {
				return huma.Error404NotFound("watch event not found")
			}
			switch history.StateOf(nullStr(row.SupersededByID), nullStr(row.VoidedAt)) {
			case history.StateVoided:
				alreadyVoided++
			case history.StateSuperseded:
				return huma.Error409Conflict("watch event was superseded by a correction; void the replacement row instead")
			default:
				toVoid = append(toVoid, row)
				affectedTitles[row.TitleID] = struct{}{}
			}
		}

		// Pass 2: apply append-only voided_at tombstones and touch affected library entries.
		nowStr := s.clock().UTC().Format(time.RFC3339)
		for _, row := range toVoid {
			if err := q.VoidWatchEvent(ctx, sqlc.VoidWatchEventParams{
				VoidedAt: sql.NullString{String: nowStr, Valid: true},
				ID:       row.ID,
			}); err != nil {
				return huma.Error500InternalServerError("failed to void watch event")
			}
		}
		for titleID := range affectedTitles {
			if err := s.touchLibrary(ctx, q, in.ProfileID, titleID, nowStr); err != nil {
				return err
			}
		}

		out.Body.VoidedCount = len(toVoid)
		out.Body.AlreadyVoidedCount = alreadyVoided
		return nil
	})
	if err != nil {
		return nil, err
	}
	if hasJobID {
		s.markBatchTitlesUndone(in.ProfileID, jobID)
	}
	return out, nil
}
