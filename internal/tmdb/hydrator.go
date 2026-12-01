package tmdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

const (
	defaultHydratorWorkers      = 2
	defaultHydratorQueueSize    = 128
	defaultHydrationRetryBackoff = 30 * time.Second
	maxHydrationRetryBackoff    = 10 * time.Minute
)

type hydrationJob struct {
	titleID  string
	tmdbID   int64
	language string
}

type hydrationFailureState struct {
	consecutiveFailures int
	lastFailedAt        time.Time
	nextRetryAt         time.Time
}

// SeasonHydratorOptions configures the background TV season/episode hydrator.
type SeasonHydratorOptions struct {
	DB              *db.DB
	Client          *Client
	DefaultLanguage string
	Workers         int
	QueueSize       int
	RetryBackoff    time.Duration
	Logger          *slog.Logger
	Now             func() time.Time
	// OnComplete is an optional test hook invoked after each job finishes (with any error).
	OnComplete func(titleID string, err error)
}

// SeasonHydrator runs bounded background workers that fetch TV regular seasons
// (season_number > 0), upsert episodes, and atomically stamp media_titles.episodes_fetched_at
// inside a BEGIN IMMEDIATE transaction only after every regular season succeeds.
type SeasonHydrator struct {
	db              *db.DB
	client          *Client
	defaultLanguage string
	workers         int
	retryBackoff    time.Duration
	logger          *slog.Logger
	now             func() time.Time
	onComplete      func(titleID string, err error)

	queue chan hydrationJob

	mu       sync.Mutex
	active   map[string]struct{}              // queued or currently executing titleIDs
	failures map[string]hydrationFailureState // per-title failure & retry backoff state
	started  bool
	stopped  bool
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

// NewSeasonHydrator constructs a SeasonHydrator. Call Start(ctx) to begin processing
// and Stop() to cancel workers and wait for clean shutdown.
func NewSeasonHydrator(opts SeasonHydratorOptions) *SeasonHydrator {
	workers := opts.Workers
	if workers <= 0 {
		workers = defaultHydratorWorkers
	}
	queueSize := opts.QueueSize
	if queueSize <= 0 {
		queueSize = defaultHydratorQueueSize
	}
	retryBackoff := opts.RetryBackoff
	if retryBackoff <= 0 {
		retryBackoff = defaultHydrationRetryBackoff
	}
	lang := strings.TrimSpace(opts.DefaultLanguage)
	if lang == "" {
		lang = "en-US"
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &SeasonHydrator{
		db:              opts.DB,
		client:          opts.Client,
		defaultLanguage: lang,
		workers:         workers,
		retryBackoff:    retryBackoff,
		logger:          logger,
		now:             nowFn,
		onComplete:      opts.OnComplete,
		queue:           make(chan hydrationJob, queueSize),
		active:          make(map[string]struct{}),
		failures:        make(map[string]hydrationFailureState),
	}
}

// Start launches the bounded worker pool. Calling Start more than once is a no-op.
func (h *SeasonHydrator) Start(parent context.Context) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.started || h.stopped {
		h.mu.Unlock()
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	h.cancel = cancel
	h.started = true
	h.mu.Unlock()

	for i := 0; i < h.workers; i++ {
		h.wg.Add(1)
		go h.workerLoop(ctx)
	}
}

// Stop cancels all workers and blocks until every worker goroutine exits.
func (h *SeasonHydrator) Stop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.stopped {
		h.mu.Unlock()
		h.wg.Wait()
		return
	}
	h.stopped = true
	cancel := h.cancel
	h.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	h.wg.Wait()
}

// Enqueue queues a TV title for asynchronous season/episode hydration.
// Deduplicates by titleID, respects per-title failure backoff, and never blocks
// if the queue is full or stopped.
func (h *SeasonHydrator) Enqueue(titleID string, tmdbID int64, language string) bool {
	if h == nil || titleID == "" || tmdbID <= 0 || h.db == nil || !h.client.Configured() {
		return false
	}
	if language == "" {
		language = h.defaultLanguage
	}

	h.mu.Lock()
	if h.stopped || !h.started {
		h.mu.Unlock()
		return false
	}
	if _, exists := h.active[titleID]; exists {
		h.mu.Unlock()
		return false
	}
	if failState, failed := h.failures[titleID]; failed && h.now().Before(failState.nextRetryAt) {
		h.mu.Unlock()
		return false
	}

	select {
	case h.queue <- hydrationJob{titleID: titleID, tmdbID: tmdbID, language: language}:
		h.active[titleID] = struct{}{}
		h.mu.Unlock()
		return true
	default:
		h.mu.Unlock()
		return false
	}
}

// IsHydrating reports whether titleID is currently queued or being hydrated.
func (h *SeasonHydrator) IsHydrating(titleID string) bool {
	if h == nil || titleID == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.active[titleID]
	return ok
}

// FailureState reports whether the most recent hydration attempt for titleID
// failed and whether it is currently within its retry backoff window.
func (h *SeasonHydrator) FailureState(titleID string) (failed bool, inBackoff bool) {
	if h == nil || titleID == "" {
		return false, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state, ok := h.failures[titleID]
	if !ok {
		return false, false
	}
	return true, h.now().Before(state.nextRetryAt)
}

func (h *SeasonHydrator) backoffDuration(failures int) time.Duration {
	if failures <= 1 {
		return h.retryBackoff
	}
	d := h.retryBackoff
	for i := 1; i < failures && d < maxHydrationRetryBackoff; i++ {
		d *= 2
		if d > maxHydrationRetryBackoff {
			return maxHydrationRetryBackoff
		}
	}
	return d
}

func (h *SeasonHydrator) workerLoop(ctx context.Context) {
	defer h.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-h.queue:
			err := h.HydrateNow(ctx, job.titleID, job.tmdbID, job.language)
			h.mu.Lock()
			delete(h.active, job.titleID)
			if err == nil {
				delete(h.failures, job.titleID)
			} else if !errors.Is(err, context.Canceled) {
				now := h.now()
				prev := h.failures[job.titleID]
				count := prev.consecutiveFailures + 1
				h.failures[job.titleID] = hydrationFailureState{
					consecutiveFailures: count,
					lastFailedAt:        now,
					nextRetryAt:         now.Add(h.backoffDuration(count)),
				}
			}
			h.mu.Unlock()

			if err != nil && !errors.Is(err, context.Canceled) {
				h.logger.Warn("tv season hydration failed",
					"title_id", job.titleID,
					"tmdb_id", job.tmdbID,
					"error", err,
				)
			}
			if h.onComplete != nil {
				h.onComplete(job.titleID, err)
			}
		}
	}
}

// HydrateNow fetches TV details and all regular seasons (season_number > 0) for
// a TV series and atomically upserts episodes + stamps episodes_fetched_at in
// a single BEGIN IMMEDIATE transaction. If any regular season fails to fetch,
// episodes_fetched_at is NOT stamped.
func (h *SeasonHydrator) HydrateNow(ctx context.Context, titleID string, tmdbID int64, language string) error {
	if h == nil || h.db == nil || !h.client.Configured() {
		return ErrNotConfigured
	}
	if language == "" {
		language = h.defaultLanguage
	}

	tv, err := h.client.GetTVDetails(ctx, tmdbID, language)
	if err != nil {
		return fmt.Errorf("fetch tv details for hydration: %w", err)
	}

	// Collect regular seasons (season_number > 0, excluding season 0 specials per Design Doc 5.1/6.1).
	regularSeasons := make([]int, 0, len(tv.Seasons))
	for _, s := range tv.Seasons {
		if s.SeasonNumber > 0 {
			regularSeasons = append(regularSeasons, s.SeasonNumber)
		}
	}

	// Fetch every regular season BEFORE opening the write transaction.
	// If any season fails, return immediately so episodes_fetched_at stays NULL.
	allEpisodes := make([]TVEpisode, 0, len(regularSeasons)*10)
	for _, seasonNum := range regularSeasons {
		season, err := h.client.GetTVSeason(ctx, tmdbID, seasonNum, language)
		if err != nil {
			return fmt.Errorf("fetch tv season %d: %w", seasonNum, err)
		}
		for _, ep := range season.Episodes {
			if ep.SeasonNumber <= 0 {
				ep.SeasonNumber = seasonNum
			}
			allEpisodes = append(allEpisodes, ep)
		}
	}

	fetchedAt := h.now().UTC().Format(time.RFC3339)
	seriesStatus := normalizeSeriesStatus(tv.Status)
	seasonCount := int64(tv.NumberOfSeasons)
	if seasonCount == 0 && len(regularSeasons) > 0 {
		seasonCount = int64(len(regularSeasons))
	}

	return h.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		// Ensure the title still exists before upserting episodes.
		existingTitle, err := q.GetMediaTitle(ctx, titleID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}

		for _, ep := range allEpisodes {
			var tmdbEpID sql.NullInt64
			if ep.ID > 0 {
				tmdbEpID = sql.NullInt64{Int64: ep.ID, Valid: true}
			}
			var airDate sql.NullString
			if strings.TrimSpace(ep.AirDate) != "" {
				airDate = sql.NullString{String: strings.TrimSpace(ep.AirDate), Valid: true}
			}
			var runtimeSec sql.NullInt64
			if ep.Runtime != nil && *ep.Runtime > 0 {
				runtimeSec = sql.NullInt64{Int64: int64(*ep.Runtime) * 60, Valid: true}
			}
			if _, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
				ID:             uuid.NewString(),
				TitleID:        titleID,
				TmdbEpisodeID:  tmdbEpID,
				SeasonNumber:   int64(ep.SeasonNumber),
				EpisodeNumber:  int64(ep.EpisodeNumber),
				Name:           ep.Name,
				AirDate:        airDate,
				RuntimeSeconds: runtimeSec,
			}); err != nil {
				return fmt.Errorf("upsert episode S%02dE%02d: %w", ep.SeasonNumber, ep.EpisodeNumber, err)
			}
		}

		var statusNull sql.NullString
		if seriesStatus != "" {
			statusNull = sql.NullString{String: seriesStatus, Valid: true}
		}
		var seasonCountNull sql.NullInt64
		if seasonCount > 0 {
			seasonCountNull = sql.NullInt64{Int64: seasonCount, Valid: true}
		}

		// Clear EpisodesNeedsRefresh and record observed EpisodeCount atomically
		// alongside stamping episodes_fetched_at.
		meta := parseTitleMetadata(existingTitle.MetadataJson)
		meta.EpisodesNeedsRefresh = false
		if tv.NumberOfEpisodes > 0 {
			meta.EpisodeCount = tv.NumberOfEpisodes
		} else if len(allEpisodes) > 0 {
			meta.EpisodeCount = len(allEpisodes)
		}

		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID:                existingTitle.ID,
			Type:              existingTitle.Type,
			TmdbID:            existingTitle.TmdbID,
			Title:             existingTitle.Title,
			OriginalTitle:     existingTitle.OriginalTitle,
			OriginalLanguage:  existingTitle.OriginalLanguage,
			ReleaseYear:       existingTitle.ReleaseYear,
			RuntimeMinutes:    existingTitle.RuntimeMinutes,
			SeriesStatus:      statusNull,
			SeasonCount:       seasonCountNull,
			PosterLocalPath:   existingTitle.PosterLocalPath,
			MetadataJson:      marshalTitleMetadata(meta),
			FetchedAt:         existingTitle.FetchedAt,
			EpisodesFetchedAt: sql.NullString{String: fetchedAt, Valid: true},
		}); err != nil {
			return fmt.Errorf("stamp episodes_fetched_at: %w", err)
		}

		return nil
	})
}

// normalizeSeriesStatus maps TMDB TV status strings to canonical lowercase statuses.
func normalizeSeriesStatus(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "ended":
		return "ended"
	case "canceled", "cancelled":
		return "canceled"
	case "returning series":
		return "returning"
	case "in production":
		return "in_production"
	case "planned":
		return "planned"
	case "pilot":
		return "pilot"
	default:
		return s
	}
}
