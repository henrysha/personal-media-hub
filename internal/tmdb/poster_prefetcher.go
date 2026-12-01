package tmdb

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

const (
	defaultPosterWorkers   = 2
	defaultPosterQueueSize = 128
)

type posterPrefetchJob struct {
	titleID    string
	mediaType  string
	tmdbID     int64
	posterPath string
}

// PosterPrefetcherOptions configures the bounded background poster prefetcher.
type PosterPrefetcherOptions struct {
	DB         *db.DB
	Cache      *PosterCache
	Workers    int
	QueueSize  int
	Logger     *slog.Logger
	OnComplete func(titleID string, filename string, err error)
}

// PosterPrefetcher downloads uncached w342 posters off the search critical path
// using a bounded, deduplicated worker pool with clean graceful shutdown.
type PosterPrefetcher struct {
	db         *db.DB
	cache      *PosterCache
	workers    int
	logger     *slog.Logger
	onComplete func(titleID string, filename string, err error)

	queue chan posterPrefetchJob

	mu      sync.Mutex
	active  map[string]struct{}
	started bool
	stopped bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// NewPosterPrefetcher creates a PosterPrefetcher. Call Start(ctx) to start
// workers and Stop() to cancel and drain them cleanly.
func NewPosterPrefetcher(opts PosterPrefetcherOptions) *PosterPrefetcher {
	workers := opts.Workers
	if workers <= 0 {
		workers = defaultPosterWorkers
	}
	queueSize := opts.QueueSize
	if queueSize <= 0 {
		queueSize = defaultPosterQueueSize
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &PosterPrefetcher{
		db:         opts.DB,
		cache:      opts.Cache,
		workers:    workers,
		logger:     logger,
		onComplete: opts.OnComplete,
		queue:      make(chan posterPrefetchJob, queueSize),
		active:     make(map[string]struct{}),
	}
}

// Start launches the bounded worker goroutines. Idempotent.
func (p *PosterPrefetcher) Start(parent context.Context) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.started || p.stopped {
		p.mu.Unlock()
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	p.cancel = cancel
	p.started = true
	p.mu.Unlock()

	for i := 0; i < p.workers; i++ {
		p.wg.Add(1)
		go p.workerLoop(ctx)
	}
}

// Stop cancels all workers and waits for them to exit cleanly.
func (p *PosterPrefetcher) Stop() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		p.wg.Wait()
		return
	}
	p.stopped = true
	cancel := p.cancel
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	p.wg.Wait()
}

// Enqueue queues an uncached poster download for background prefetching.
// Deduplicates by titleID and never blocks if the queue is full or stopped.
func (p *PosterPrefetcher) Enqueue(titleID, mediaType string, tmdbID int64, posterPath string) bool {
	if p == nil || titleID == "" || posterPath == "" || tmdbID <= 0 || p.cache == nil || p.db == nil {
		return false
	}

	p.mu.Lock()
	if p.stopped || !p.started {
		p.mu.Unlock()
		return false
	}
	if _, exists := p.active[titleID]; exists {
		p.mu.Unlock()
		return false
	}

	select {
	case p.queue <- posterPrefetchJob{
		titleID:    titleID,
		mediaType:  mediaType,
		tmdbID:     tmdbID,
		posterPath: posterPath,
	}:
		p.active[titleID] = struct{}{}
		p.mu.Unlock()
		return true
	default:
		p.mu.Unlock()
		return false
	}
}

// IsPending reports whether a poster prefetch job is currently queued or in-flight for titleID.
func (p *PosterPrefetcher) IsPending(titleID string) bool {
	if p == nil || titleID == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.active[titleID]
	return ok
}

func (p *PosterPrefetcher) workerLoop(ctx context.Context) {
	defer p.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-p.queue:
			fname, err := p.cache.EnsureCached(ctx, job.mediaType, job.tmdbID, job.posterPath)
			if err == nil && fname != "" {
				err = p.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
					return q.UpdateMediaTitlePosterPath(ctx, sqlc.UpdateMediaTitlePosterPathParams{
						PosterLocalPath: sql.NullString{String: fname, Valid: true},
						ID:              job.titleID,
					})
				})
			}

			p.mu.Lock()
			delete(p.active, job.titleID)
			p.mu.Unlock()

			if err != nil && !errors.Is(err, context.Canceled) {
				p.logger.Debug("background poster prefetch failed",
					"title_id", job.titleID,
					"tmdb_id", job.tmdbID,
					"error", err,
				)
			}
			if p.onComplete != nil {
				p.onComplete(job.titleID, fname, err)
			}
		}
	}
}
