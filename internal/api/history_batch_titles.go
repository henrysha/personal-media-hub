package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/history"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

var errBatchAuthRevoked = errors.New("session or profile authorization revoked")

const (
	maxRetainedBatchTitleJobsPerProfile = 10
	maxRetainedBatchTitleJobsTotal      = 100
)

// BatchTitleTargetInput identifies a title either by local title_id or by (media_type, tmdb_id).
type BatchTitleTargetInput struct {
	TitleID   string `json:"title_id,omitempty" doc:"Local media_titles UUID (mutually exclusive with media_type + tmdb_id)"`
	MediaType string `json:"media_type,omitempty" enum:"movie,tv" doc:"TMDB media type (movie or tv) when targeting by tmdb_id"`
	TMDBID    *int64 `json:"tmdb_id,omitempty" minimum:"1" doc:"TMDB numeric ID when title is not yet persisted locally"`
}

type BatchTitlesInput struct {
	ProfileID string `path:"id" doc:"Profile ID"`
	Body      struct {
		Targets     []BatchTitleTargetInput `json:"targets" minItems:"1" maxItems:"100" doc:"Mixed list of local title IDs or TMDB references to mark watched"`
		WatchedDate string                  `json:"watched_date,omitempty" pattern:"^\\d{4}-\\d{2}-\\d{2}$" doc:"Date-only viewing (YYYY-MM-DD); defaults to today in the configured timezone"`
	}
}

type BatchTitlesJobInput struct {
	ProfileID string `path:"id" doc:"Profile ID"`
	JobID     string `path:"jobId" doc:"Batch titles job ID"`
}

type BatchTitlesStatusInput struct {
	ProfileID string `path:"id" doc:"Profile ID"`
}

type BatchTitleResultDTO struct {
	TargetKey            string `json:"target_key"`
	TitleID              string `json:"title_id,omitempty"`
	MediaType            string `json:"media_type,omitempty"`
	TMDBID               *int64 `json:"tmdb_id,omitempty"`
	Title                string `json:"title,omitempty"`
	Status               string `json:"status" enum:"marked,already_watched,failed"`
	MarkedEvents         int    `json:"marked_events"`
	AlreadyWatchedEvents int    `json:"already_watched_events,omitempty"`
	SkippedUnreleased    int    `json:"skipped_unreleased,omitempty"`
	Error                string `json:"error,omitempty"`
}

type BatchTitlesJobDTO struct {
	JobID                string                `json:"job_id"`
	ProfileID            string                `json:"profile_id"`
	Status               string                `json:"status" enum:"idle,running,completed"`
	WatchedDate          string                `json:"watched_date,omitempty"`
	StartedAt            string                `json:"started_at,omitempty"`
	FinishedAt           string                `json:"finished_at,omitempty"`
	Total                int                   `json:"total"`
	Completed            int                   `json:"completed"`
	MarkedTitles         int                   `json:"marked_titles"`
	AlreadyWatchedTitles int                   `json:"already_watched_titles"`
	FailedTitles         int                   `json:"failed_titles"`
	MarkedEvents         int                   `json:"marked_events"`
	CurrentTitle         string                `json:"current_title,omitempty"`
	CurrentPhase         string                `json:"current_phase,omitempty"`
	Error                string                `json:"error,omitempty"`
	Undone               bool                  `json:"undone,omitempty"`
	CreatedEventIDs      []string              `json:"created_event_ids"`
	Results              []BatchTitleResultDTO `json:"results"`
}

type BatchTitlesJobOutput struct {
	Body BatchTitlesJobDTO
}

type normalizedBatchTarget struct {
	Key       string
	TitleID   string
	MediaType string
	TMDBID    int64
}

type batchTitleJobRecord struct {
	profileID string
	status    BatchTitlesJobDTO
}

type batchTitlesManager struct {
	mu          sync.Mutex
	running     map[string]string               // profileID -> active jobID
	jobs        map[string]*batchTitleJobRecord // jobID -> record
	profileJobs map[string][]string             // profileID -> oldest-to-newest jobIDs
	globalOrder []string                        // oldest-to-newest jobIDs across all profiles
}

func (m *batchTitlesManager) initLocked() {
	if m.running == nil {
		m.running = make(map[string]string)
	}
	if m.jobs == nil {
		m.jobs = make(map[string]*batchTitleJobRecord)
	}
	if m.profileJobs == nil {
		m.profileJobs = make(map[string][]string)
	}
}

func (m *batchTitlesManager) pruneLocked(profileID string) {
	// Bound per-profile completed jobs (never evict a currently running job).
	if ids := m.profileJobs[profileID]; len(ids) > maxRetainedBatchTitleJobsPerProfile {
		keep := make([]string, 0, len(ids))
		toDrop := len(ids) - maxRetainedBatchTitleJobsPerProfile
		for _, id := range ids {
			if toDrop > 0 && m.running[profileID] != id {
				delete(m.jobs, id)
				toDrop--
				continue
			}
			keep = append(keep, id)
		}
		m.profileJobs[profileID] = keep
	}

	// Bound total retained jobs across all profiles.
	if len(m.jobs) > maxRetainedBatchTitleJobsTotal {
		nextGlobal := make([]string, 0, len(m.globalOrder))
		for _, id := range m.globalOrder {
			rec, exists := m.jobs[id]
			if !exists {
				continue
			}
			if len(m.jobs) > maxRetainedBatchTitleJobsTotal && m.running[rec.profileID] != id {
				delete(m.jobs, id)
				m.removeFromProfileLocked(rec.profileID, id)
				continue
			}
			nextGlobal = append(nextGlobal, id)
		}
		m.globalOrder = nextGlobal
	}
}

func (m *batchTitlesManager) removeFromProfileLocked(profileID, jobID string) {
	ids := m.profileJobs[profileID]
	if len(ids) == 0 {
		return
	}
	out := ids[:0]
	for _, id := range ids {
		if id != jobID {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		delete(m.profileJobs, profileID)
	} else {
		m.profileJobs[profileID] = out
	}
}

func cloneBatchTitlesJob(in BatchTitlesJobDTO) BatchTitlesJobDTO {
	out := in
	if len(in.CreatedEventIDs) == 0 {
		out.CreatedEventIDs = []string{}
	} else {
		out.CreatedEventIDs = make([]string, len(in.CreatedEventIDs))
		copy(out.CreatedEventIDs, in.CreatedEventIDs)
	}
	if len(in.Results) == 0 {
		out.Results = []BatchTitleResultDTO{}
	} else {
		out.Results = make([]BatchTitleResultDTO, len(in.Results))
		for i, res := range in.Results {
			cp := res
			if res.TMDBID != nil {
				v := *res.TMDBID
				cp.TMDBID = &v
			}
			out.Results[i] = cp
		}
	}
	return out
}

func (s *Server) registerBatchTitlesRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID:   "start-batch-titles-history",
		Method:        http.MethodPost,
		Path:          "/api/profiles/{id}/history/batch-titles",
		Summary:       "Start async bulk mark-as-watched job for multiple titles",
		Description:   "Accepts a mixed list of local title IDs and TMDB references, sequentially resolves metadata and hydrates unhydrated TV seasons, and idempotently marks movies and released regular TV episodes watched.",
		DefaultStatus: http.StatusAccepted,
		Tags:          []string{"History"},
	}, s.handleStartBatchTitles)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-batch-titles-status",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/history/batch-titles/status",
		Summary:     "Get latest bulk mark-as-watched job status for a profile",
		Description: "Returns the latest running or completed bulk mark-as-watched job for the profile, or an idle status if none exists.",
		Tags:        []string{"History"},
	}, s.handleGetBatchTitlesStatus)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-batch-titles-job",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/history/batch-titles/{jobId}",
		Summary:     "Get a specific bulk mark-as-watched job by ID",
		Description: "Returns progress and results for a specific bulk mark-as-watched job owned by the profile. Returns 404 if unknown or owned by another profile.",
		Tags:        []string{"History"},
	}, s.handleGetBatchTitlesJob)
}

func normalizeBatchTitleTargets(raw []BatchTitleTargetInput) ([]normalizedBatchTarget, error) {
	if len(raw) == 0 {
		return nil, huma.Error400BadRequest("targets must contain at least one item")
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]normalizedBatchTarget, 0, len(raw))
	for i, item := range raw {
		titleID := strings.TrimSpace(item.TitleID)
		mediaType := strings.TrimSpace(item.MediaType)
		hasLocal := titleID != ""
		hasTMDB := mediaType != "" || item.TMDBID != nil

		if hasLocal && hasTMDB {
			return nil, huma.Error400BadRequest(fmt.Sprintf("target[%d] must specify either title_id or (media_type, tmdb_id), not both", i))
		}
		if !hasLocal && !hasTMDB {
			return nil, huma.Error400BadRequest(fmt.Sprintf("target[%d] must specify title_id or (media_type, tmdb_id)", i))
		}

		var t normalizedBatchTarget
		if hasLocal {
			t = normalizedBatchTarget{
				Key:     "title:" + titleID,
				TitleID: titleID,
			}
		} else {
			if mediaType != "movie" && mediaType != "tv" {
				return nil, huma.Error400BadRequest(fmt.Sprintf("target[%d] media_type must be movie or tv", i))
			}
			if item.TMDBID == nil || *item.TMDBID <= 0 {
				return nil, huma.Error400BadRequest(fmt.Sprintf("target[%d] tmdb_id must be a positive integer", i))
			}
			t = normalizedBatchTarget{
				Key:       fmt.Sprintf("tmdb:%s:%d", mediaType, *item.TMDBID),
				MediaType: mediaType,
				TMDBID:    *item.TMDBID,
			}
		}
		if _, dup := seen[t.Key]; dup {
			continue
		}
		seen[t.Key] = struct{}{}
		out = append(out, t)
	}
	return out, nil
}

func (s *Server) handleStartBatchTitles(ctx context.Context, in *BatchTitlesInput) (*BatchTitlesJobOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	sess, ok := auth.SessionFromContext(ctx)
	if !ok || sess == nil || sess.ID == "" {
		return nil, huma.Error401Unauthorized("authentication required")
	}

	q, closeSnapshot, err := s.trackingReadQueries(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.authorizeProfile(ctx, q, in.ProfileID); err != nil {
		closeSnapshot()
		return nil, err
	}
	loc := s.location(ctx, q)
	closeSnapshot()

	now := s.clock()
	moment, err := history.Resolve(in.Body.WatchedDate, "", loc, now)
	if err != nil {
		return nil, historyError(err)
	}

	targets, err := normalizeBatchTitleTargets(in.Body.Targets)
	if err != nil {
		return nil, err
	}

	jobID := uuid.NewString()
	nowStr := now.UTC().Format(time.RFC3339)

	s.batchTitles.mu.Lock()
	s.batchTitles.initLocked()
	if activeID := s.batchTitles.running[in.ProfileID]; activeID != "" {
		s.batchTitles.mu.Unlock()
		return nil, huma.Error409Conflict("a bulk mark-as-watched job is already running for this profile")
	}
	s.batchTitles.running[in.ProfileID] = jobID
	s.batchTitles.mu.Unlock()

	releaseOnErr := true
	defer func() {
		if releaseOnErr {
			s.batchTitles.mu.Lock()
			if s.batchTitles.running[in.ProfileID] == jobID {
				delete(s.batchTitles.running, in.ProfileID)
			}
			s.batchTitles.mu.Unlock()
		}
	}()

	opCtx, done := s.beginOperation(s.lifecycle)
	if opCtx.Err() != nil {
		done()
		return nil, huma.Error503ServiceUnavailable("server is shutting down")
	}

	initial := BatchTitlesJobDTO{
		JobID:           jobID,
		ProfileID:       in.ProfileID,
		Status:          "running",
		WatchedDate:     moment.Date,
		StartedAt:       nowStr,
		Total:           len(targets),
		Completed:       0,
		CurrentPhase:    "resolving",
		CreatedEventIDs: []string{},
		Results:         []BatchTitleResultDTO{},
	}

	s.batchTitles.mu.Lock()
	s.batchTitles.jobs[jobID] = &batchTitleJobRecord{
		profileID: in.ProfileID,
		status:    initial,
	}
	s.batchTitles.profileJobs[in.ProfileID] = append(s.batchTitles.profileJobs[in.ProfileID], jobID)
	s.batchTitles.globalOrder = append(s.batchTitles.globalOrder, jobID)
	s.batchTitles.pruneLocked(in.ProfileID)
	snapshot := cloneBatchTitlesJob(initial)
	s.batchTitles.mu.Unlock()
	releaseOnErr = false

	go s.runBatchTitlesJob(opCtx, done, jobID, sess.ID, in.ProfileID, targets, moment)

	return &BatchTitlesJobOutput{Body: snapshot}, nil
}

func (s *Server) batchTitlesEventIDsForUndo(profileID, jobID string) ([]string, error) {
	s.batchTitles.mu.Lock()
	defer s.batchTitles.mu.Unlock()
	rec, ok := s.batchTitles.jobs[jobID]
	if !ok || rec.profileID != profileID {
		return nil, huma.Error404NotFound("bulk mark-as-watched job not found")
	}
	if rec.status.Status == "running" {
		return nil, huma.Error409Conflict("cannot undo a bulk mark-as-watched job while it is still running")
	}
	out := make([]string, len(rec.status.CreatedEventIDs))
	copy(out, rec.status.CreatedEventIDs)
	return out, nil
}

func (s *Server) markBatchTitlesUndone(profileID, jobID string) {
	s.batchTitles.mu.Lock()
	defer s.batchTitles.mu.Unlock()
	if rec, ok := s.batchTitles.jobs[jobID]; ok && rec.profileID == profileID {
		rec.status.Undone = true
	}
}

// revalidateBatchSessionTx verifies inside a DB read/write transaction that the
// originating session still exists and is unexpired, that the target profile
// still exists, and (when PIN-protected) that the session still holds a matching
// PIN unlock grant for the profile's current pin_hash.
func (s *Server) revalidateBatchSessionTx(ctx context.Context, q *sqlc.Queries, sessionID, profileID string) error {
	if sessionID == "" {
		return errBatchAuthRevoked
	}
	sessionRow, err := q.GetSessionByID(ctx, sessionID)
	if err != nil {
		return errBatchAuthRevoked
	}
	expiresAt, err := time.Parse(time.RFC3339, sessionRow.ExpiresAt)
	if err != nil || !expiresAt.After(s.clock().UTC()) {
		return errBatchAuthRevoked
	}
	profile, err := q.GetProfile(ctx, profileID)
	if err != nil {
		return errBatchAuthRevoked
	}
	if profile.PinHash.Valid && profile.PinHash.String != "" {
		grants := auth.ParseUnlockedGrants(sessionRow.UnlockedProfilesJson)
		if !auth.HasMatchingPINGrant(grants, profile.ID, profile.PinHash.String) {
			return errBatchAuthRevoked
		}
	}
	return nil
}

func (s *Server) handleGetBatchTitlesJob(ctx context.Context, in *BatchTitlesJobInput) (*BatchTitlesJobOutput, error) {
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

	s.batchTitles.mu.Lock()
	defer s.batchTitles.mu.Unlock()
	rec, ok := s.batchTitles.jobs[in.JobID]
	if !ok || rec.profileID != in.ProfileID {
		return nil, huma.Error404NotFound("bulk mark-as-watched job not found")
	}
	return &BatchTitlesJobOutput{Body: cloneBatchTitlesJob(rec.status)}, nil
}

func (s *Server) handleGetBatchTitlesStatus(ctx context.Context, in *BatchTitlesStatusInput) (*BatchTitlesJobOutput, error) {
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

	s.batchTitles.mu.Lock()
	defer s.batchTitles.mu.Unlock()
	ids := s.batchTitles.profileJobs[in.ProfileID]
	if len(ids) == 0 {
		return &BatchTitlesJobOutput{
			Body: BatchTitlesJobDTO{
				ProfileID:       in.ProfileID,
				Status:          "idle",
				CreatedEventIDs: []string{},
				Results:         []BatchTitleResultDTO{},
			},
		}, nil
	}
	latestID := ids[len(ids)-1]
	rec, ok := s.batchTitles.jobs[latestID]
	if !ok || rec.profileID != in.ProfileID {
		return &BatchTitlesJobOutput{
			Body: BatchTitlesJobDTO{
				ProfileID:       in.ProfileID,
				Status:          "idle",
				CreatedEventIDs: []string{},
				Results:         []BatchTitleResultDTO{},
			},
		}, nil
	}
	return &BatchTitlesJobOutput{Body: cloneBatchTitlesJob(rec.status)}, nil
}

func (s *Server) updateBatchTitleProgress(jobID, currentTitle, currentPhase string) {
	s.batchTitles.mu.Lock()
	if rec, ok := s.batchTitles.jobs[jobID]; ok {
		rec.status.CurrentTitle = currentTitle
		rec.status.CurrentPhase = currentPhase
	}
	s.batchTitles.mu.Unlock()
}

func (s *Server) recordBatchTitleResult(jobID string, res BatchTitleResultDTO, createdIDs []string) {
	s.batchTitles.mu.Lock()
	if rec, ok := s.batchTitles.jobs[jobID]; ok {
		rec.status.Results = append(rec.status.Results, res)
		rec.status.Completed++
		rec.status.MarkedEvents += res.MarkedEvents
		if len(createdIDs) > 0 {
			rec.status.CreatedEventIDs = append(rec.status.CreatedEventIDs, createdIDs...)
		}
		switch res.Status {
		case "marked":
			rec.status.MarkedTitles++
		case "already_watched":
			rec.status.AlreadyWatchedTitles++
		default:
			rec.status.FailedTitles++
		}
	}
	s.batchTitles.mu.Unlock()
}

func (s *Server) runBatchTitlesJob(
	ctx context.Context,
	done func(),
	jobID string,
	sessionID string,
	profileID string,
	targets []normalizedBatchTarget,
	moment history.Moment,
) {
	defer done()
	defer func() {
		s.batchTitles.mu.Lock()
		if rec, ok := s.batchTitles.jobs[jobID]; ok {
			rec.status.Status = "completed"
			rec.status.FinishedAt = s.clock().UTC().Format(time.RFC3339)
			rec.status.CurrentTitle = ""
			rec.status.CurrentPhase = ""
		}
		if s.batchTitles.running[profileID] == jobID {
			delete(s.batchTitles.running, profileID)
		}
		s.batchTitles.mu.Unlock()
	}()

	for _, target := range targets {
		if ctx.Err() != nil {
			return
		}
		// Fast-fail before network/hydration if session or PIN grant was already revoked.
		if err := s.revalidateBatchSessionTx(ctx, s.db.ReadQueries(), sessionID, profileID); err != nil {
			s.abortBatchJobAuthRevoked(jobID, target)
			return
		}
		res, createdIDs, authRevoked := s.executeSingleBatchTitle(ctx, jobID, sessionID, profileID, target, moment)
		s.recordBatchTitleResult(jobID, res, createdIDs)
		if authRevoked {
			s.batchTitles.mu.Lock()
			if rec, ok := s.batchTitles.jobs[jobID]; ok {
				rec.status.Error = "session or profile authorization revoked; remaining titles stopped"
			}
			s.batchTitles.mu.Unlock()
			return
		}
	}
}

func (s *Server) abortBatchJobAuthRevoked(jobID string, target normalizedBatchTarget) {
	res := BatchTitleResultDTO{
		TargetKey: target.Key,
		TitleID:   target.TitleID,
		MediaType: target.MediaType,
		Status:    "failed",
		Error:     "session or profile authorization revoked",
	}
	if target.TMDBID > 0 {
		id := target.TMDBID
		res.TMDBID = &id
	}
	s.recordBatchTitleResult(jobID, res, nil)
	s.batchTitles.mu.Lock()
	if rec, ok := s.batchTitles.jobs[jobID]; ok {
		rec.status.Error = "session or profile authorization revoked; remaining titles stopped"
	}
	s.batchTitles.mu.Unlock()
}

func (s *Server) executeSingleBatchTitle(
	ctx context.Context,
	jobID string,
	sessionID string,
	profileID string,
	target normalizedBatchTarget,
	moment history.Moment,
) (BatchTitleResultDTO, []string, bool) {
	res := BatchTitleResultDTO{
		TargetKey: target.Key,
		TitleID:   target.TitleID,
		MediaType: target.MediaType,
	}
	if target.TMDBID > 0 {
		id := target.TMDBID
		res.TMDBID = &id
	}

	s.updateBatchTitleProgress(jobID, target.TitleID, "resolving")

	title, err := s.resolveBatchTitle(ctx, target)
	if err != nil {
		res.Status = "failed"
		res.Error = sanitizeBatchTitleError(err)
		return res, nil, false
	}

	res.TitleID = title.ID
	res.MediaType = title.Type
	res.Title = title.Title
	if title.TmdbID.Valid && title.TmdbID.Int64 > 0 {
		id := title.TmdbID.Int64
		res.TMDBID = &id
	}

	if title.Type == "movie" {
		s.updateBatchTitleProgress(jobID, title.Title, "marking")
		return s.markBatchMovie(ctx, sessionID, profileID, title, moment, res)
	}

	if title.Type != "tv" {
		res.Status = "failed"
		res.Error = "unsupported title type"
		return res, nil, false
	}

	// TV show: hydrate episodes sequentially if not yet hydrated.
	if !title.EpisodesFetchedAt.Valid {
		s.updateBatchTitleProgress(jobID, title.Title, "hydrating")
		if s.hydrator == nil {
			res.Status = "failed"
			res.Error = "episode hydration unavailable (TMDB not configured)"
			return res, nil, false
		}
		if !title.TmdbID.Valid || title.TmdbID.Int64 <= 0 {
			res.Status = "failed"
			res.Error = "missing TMDB ID for episode hydration"
			return res, nil, false
		}
		if err := s.hydrator.HydrateNow(ctx, title.ID, title.TmdbID.Int64, ""); err != nil {
			res.Status = "failed"
			res.Error = sanitizeBatchTitleError(err)
			return res, nil, false
		}
		// Re-check episodes_fetched_at to preserve fail-closed hydration guard.
		refreshed, err := s.db.ReadQueries().GetMediaTitle(ctx, title.ID)
		if err != nil || !refreshed.EpisodesFetchedAt.Valid {
			res.Status = "failed"
			res.Error = "episode hydration did not complete"
			return res, nil, false
		}
		title = refreshed
	}

	s.updateBatchTitleProgress(jobID, title.Title, "marking")
	return s.markBatchTV(ctx, sessionID, profileID, title, moment, res)
}

func (s *Server) resolveBatchTitle(ctx context.Context, target normalizedBatchTarget) (sqlc.MediaTitle, error) {
	if target.TitleID != "" {
		title, err := s.db.ReadQueries().GetMediaTitle(ctx, target.TitleID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return sqlc.MediaTitle{}, errors.New("title not found")
			}
			return sqlc.MediaTitle{}, err
		}
		return title, nil
	}

	if s.catalog != nil {
		return s.catalog.EnsureTitleByTMDB(ctx, target.MediaType, target.TMDBID)
	}

	title, err := s.db.ReadQueries().GetMediaTitleByTMDB(ctx, sqlc.GetMediaTitleByTMDBParams{
		Type:   target.MediaType,
		TmdbID: sql.NullInt64{Int64: target.TMDBID, Valid: true},
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sqlc.MediaTitle{}, tmdb.ErrNotConfigured
		}
		return sqlc.MediaTitle{}, err
	}
	return title, nil
}

func (s *Server) markBatchMovie(
	ctx context.Context,
	sessionID string,
	profileID string,
	title sqlc.MediaTitle,
	moment history.Moment,
	res BatchTitleResultDTO,
) (BatchTitleResultDTO, []string, bool) {
	var createdIDs []string
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if err := s.revalidateBatchSessionTx(ctx, q, sessionID, profileID); err != nil {
			return err
		}
		pid := sql.NullString{String: profileID, Valid: true}
		active, err := q.ListActiveWatchEventsByProfileTitle(ctx, sqlc.ListActiveWatchEventsByProfileTitleParams{
			ProfileID: pid,
			TitleID:   title.ID,
		})
		if err != nil {
			return err
		}
		for _, ev := range active {
			if ev.CompletionState == "completed" {
				res.Status = "already_watched"
				res.AlreadyWatchedEvents = 1
				return nil
			}
		}

		nowStr := s.clock().UTC().Format(time.RFC3339)
		ev, err := s.insertEvent(ctx, q, sqlc.CreateWatchEventParams{
			ProfileID:       pid,
			TitleID:         title.ID,
			Source:          history.SourceManual,
			CompletionState: "completed",
		}, moment, nowStr)
		if err != nil {
			return err
		}
		if err := s.touchLibrary(ctx, q, profileID, title.ID, nowStr); err != nil {
			return err
		}
		createdIDs = []string{ev.ID}
		res.Status = "marked"
		res.MarkedEvents = 1
		return nil
	})
	if err != nil {
		res.Status = "failed"
		res.Error = sanitizeBatchTitleError(err)
		return res, nil, errors.Is(err, errBatchAuthRevoked)
	}
	return res, createdIDs, false
}

func (s *Server) markBatchTV(
	ctx context.Context,
	sessionID string,
	profileID string,
	title sqlc.MediaTitle,
	moment history.Moment,
	res BatchTitleResultDTO,
) (BatchTitleResultDTO, []string, bool) {
	var createdIDs []string
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if err := s.revalidateBatchSessionTx(ctx, q, sessionID, profileID); err != nil {
			return err
		}
		eps, err := q.ListEpisodesByTitle(ctx, title.ID)
		if err != nil {
			return err
		}
		pid := sql.NullString{String: profileID, Valid: true}
		active, err := q.ListActiveWatchEventsByProfileTitle(ctx, sqlc.ListActiveWatchEventsByProfileTitleParams{
			ProfileID: pid,
			TitleID:   title.ID,
		})
		if err != nil {
			return err
		}
		watched := make(map[string]struct{}, len(active))
		for _, ev := range active {
			if ev.EpisodeID.Valid && ev.CompletionState == "completed" {
				watched[ev.EpisodeID.String] = struct{}{}
			}
		}

		domainEps := make([]history.Episode, 0, len(eps))
		for _, e := range eps {
			_, w := watched[e.ID]
			domainEps = append(domainEps, history.Episode{
				ID:            e.ID,
				SeasonNumber:  e.SeasonNumber,
				EpisodeNumber: e.EpisodeNumber,
				AirDate:       nullStr(e.AirDate),
				Watched:       w,
			})
		}

		plan, err := history.PlanBatch(domainEps, history.BatchRequest{
			Scope:       history.ScopeAllReleased,
			WatchedDate: moment.Date,
		})
		if err != nil {
			return err
		}

		nowStr := s.clock().UTC().Format(time.RFC3339)
		if len(plan.ToMark) > 0 {
			if err := q.EnsureLibraryEntry(ctx, sqlc.EnsureLibraryEntryParams{
				ProfileID: profileID,
				TitleID:   title.ID,
				CreatedAt: nowStr,
				UpdatedAt: nowStr,
			}); err != nil {
				return err
			}
			createdIDs = make([]string, 0, len(plan.ToMark))
			for _, e := range plan.ToMark {
				ev, err := s.insertEvent(ctx, q, sqlc.CreateWatchEventParams{
					ProfileID:       pid,
					TitleID:         title.ID,
					EpisodeID:       sql.NullString{String: e.ID, Valid: true},
					Source:          history.SourceManual,
					CompletionState: "completed",
				}, moment, nowStr)
				if err != nil {
					return err
				}
				createdIDs = append(createdIDs, ev.ID)
			}
			if err := s.touchLibrary(ctx, q, profileID, title.ID, nowStr); err != nil {
				return err
			}
			res.Status = "marked"
			res.MarkedEvents = len(plan.ToMark)
			res.AlreadyWatchedEvents = plan.AlreadyWatched
			res.SkippedUnreleased = plan.SkippedUnreleased
			return nil
		}

		res.AlreadyWatchedEvents = plan.AlreadyWatched
		res.SkippedUnreleased = plan.SkippedUnreleased
		if plan.AlreadyWatched > 0 {
			res.Status = "already_watched"
			return nil
		}
		res.Status = "failed"
		res.Error = "no released episodes available for this date"
		return nil
	})
	if err != nil {
		res.Status = "failed"
		res.Error = sanitizeBatchTitleError(err)
		return res, nil, errors.Is(err, errBatchAuthRevoked)
	}
	return res, createdIDs, false
}

func sanitizeBatchTitleError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errBatchAuthRevoked):
		return "session or profile authorization revoked"
	case errors.Is(err, context.Canceled):
		return "operation canceled"
	case errors.Is(err, tmdb.ErrNotConfigured):
		return "TMDB API is not configured"
	case strings.Contains(err.Error(), "title not found"):
		return "title not found"
	case strings.Contains(err.Error(), "fetch tv season"), strings.Contains(err.Error(), "fetch tv details"):
		return "failed to hydrate TV episodes from TMDB"
	case strings.Contains(err.Error(), "tmdb"):
		return "TMDB lookup failed"
	default:
		return "failed to mark title watched"
	}
}
