package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/henrysha/personal-media-hub/internal/auth"
	"github.com/henrysha/personal-media-hub/internal/backup"
	"github.com/henrysha/personal-media-hub/internal/config"
	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/importers"
	syncpkg "github.com/henrysha/personal-media-hub/internal/sync"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

const (
	APITitle   = "Personal Media Hub API"
	APIVersion = "0.2.0"
)

// ServerOptions configures the HTTP server, security middleware, and handlers.
type ServerOptions struct {
	SPAFS                 fs.FS
	DB                    *db.DB
	BackupDir             string
	Backups               *backup.Scheduler
	AppHost               string
	AppPort               int
	AppOrigin             string
	ExtraDevOrigins       []string
	TrustedProxies        []string
	AuthSecret            string
	HouseholdPasswordHash string
	SecureCookie              bool
	LoginRateLimiter          *auth.LoginRateLimiter
	PasswordChangeRateLimiter *auth.LoginRateLimiter
	PINRateLimiter            *auth.PINRateLimiter
	Argon2Params              *auth.Argon2Params

	// Catalog, TMDB, poster cache, and async season hydration options.
	TMDBReadToken           string
	TMDBAPIKey              string
	TMDBClient              *tmdb.Client
	PosterCacheDir          string
	PosterCache             *tmdb.PosterCache
	PosterPrefetcher        *tmdb.PosterPrefetcher
	SeasonHydrator          *tmdb.SeasonHydrator
	CatalogService          *tmdb.CatalogService
	DefaultRegion           string
	DefaultLanguage         string
	ColdEpisodeEnrichBudget time.Duration
	Now                     func() time.Time
	// DefaultTimezone is the IANA zone used to project watched_date and decide
	// whether an episode is released (settings.timezone overrides it).
	DefaultTimezone string

	// Phase 3 split-host sync ingest options.
	SyncIngestToken string
	SyncSink        syncpkg.SyncSink
	SyncRuntime     syncpkg.RuntimeFactory
	// SyncTrigger serves the HMAC-authenticated POST /api/internal/sync-trigger used by
	// `mediahub sync --once`. When nil the endpoint answers 503.
	SyncTrigger func(ctx context.Context, req syncpkg.OnceRequest) (syncpkg.OnceReport, error)
	// OnManualSync is called when a user starts POST /api/connections/{id}/sync so the
	// scheduler can reset that connection's retry backoff.
	OnManualSync func(connectionID string)
	// Context is the server lifecycle. Close cancels and drains HTTP-triggered
	// sync and backup operations.
	// Defaults to context.Background().
	Context context.Context
}

// Server holds the HTTP router, Huma OpenAPI 3.1 contract, auth, and catalog services.
type Server struct {
	router                chi.Router
	api                   huma.API
	db                    *db.DB
	backupDir             string
	backups               *backup.Scheduler
	sessions              *auth.SessionManager
	trustedProxies        *auth.TrustedProxyList
	loginLimiter          *auth.LoginRateLimiter
	passwordChangeLimiter *auth.LoginRateLimiter
	pinLimiter            *auth.PINRateLimiter
	householdPasswordHash string
	argon2Params          auth.Argon2Params
	posterCache           *tmdb.PosterCache
	posterPrefetcher      *tmdb.PosterPrefetcher
	ownsPosterPrefetcher  bool
	hydrator              *tmdb.SeasonHydrator
	ownsHydrator          bool
	catalog               *tmdb.CatalogService
	importers             *importers.Service
	now                   func() time.Time
	defaultRegion         string
	defaultTimezone       string
	syncIngestToken       string
	syncSink              syncpkg.SyncSink
	manualSync            syncpkg.ManualRunner
	syncTrigger           func(ctx context.Context, req syncpkg.OnceRequest) (syncpkg.OnceReport, error)
	onManualSync          func(connectionID string)
	// beforeAuthWrite is an optional test hook invoked after Argon2id work and
	// before the serialized SQLite write transaction in login/password-change.
	beforeAuthWrite func(op string)

	lifecycle        context.Context
	cancelLifecycle  context.CancelFunc
	operationMu      sync.Mutex
	operationsClosed bool
	operationWG      sync.WaitGroup
	syncAll          syncAllManager
	batchTitles      batchTitlesManager
	undoBatches      undoBatchManager
}

// HealthOutput is the response envelope for GET /api/health.
// Per Section 11 of the design doc, it exposes zero counts or personal metadata.
type HealthOutput struct {
	Body struct {
		Status string `json:"status" example:"ok" doc:"Service liveness status"`
	}
}

// NewServer builds the chi + Huma v2 HTTP router with Host, Auth/Session,
// Origin/CSRF, and CSP/security-header middleware, and mounts the embedded SPA
// fallback handler when opts.SPAFS is non-nil. Unknown /api/* routes always
// return a JSON error and are never masked by the SPA fallback.
func NewServer(opts ServerOptions) *Server {
	appHost := opts.AppHost
	if appHost == "" {
		appHost = config.DefaultAppHost
	}
	appPort := opts.AppPort
	if appPort == 0 {
		appPort = config.DefaultAppPort
	}

	trustedProxies, err := auth.ParseTrustedProxies(opts.TrustedProxies)
	if err != nil {
		trustedProxies = &auth.TrustedProxyList{}
	}

	loginLimiter := opts.LoginRateLimiter
	if loginLimiter == nil {
		loginLimiter = auth.NewLoginRateLimiter(0, 0, 0)
	}

	passwordChangeLimiter := opts.PasswordChangeRateLimiter
	if passwordChangeLimiter == nil {
		passwordChangeLimiter = auth.NewLoginRateLimiter(5, 20, 5*time.Minute)
	}

	pinLimiter := opts.PINRateLimiter
	if pinLimiter == nil {
		pinLimiter = auth.NewPINRateLimiter(0, 0, 0)
	}

	argonParams := auth.DefaultArgon2Params()
	if opts.Argon2Params != nil {
		argonParams = *opts.Argon2Params
	}

	var sessions *auth.SessionManager
	if opts.DB != nil && opts.AuthSecret != "" {
		sessions = auth.NewSessionManager(opts.DB, opts.AuthSecret, opts.SecureCookie)
	}

	tmdbClient := opts.TMDBClient
	if tmdbClient == nil && (opts.TMDBReadToken != "" || opts.TMDBAPIKey != "") {
		tmdbClient = tmdb.NewClient(tmdb.ClientOptions{
			ReadToken: opts.TMDBReadToken,
			APIKey:    opts.TMDBAPIKey,
			Now:       opts.Now,
		})
	}

	posterCache := opts.PosterCache
	if posterCache == nil && opts.PosterCacheDir != "" {
		posterCache = tmdb.NewPosterCache(opts.PosterCacheDir, tmdbClient, 0)
	}

	posterPrefetcher := opts.PosterPrefetcher
	ownsPosterPrefetcher := false
	if posterPrefetcher == nil && opts.DB != nil && posterCache != nil && tmdbClient != nil && tmdbClient.Configured() {
		posterPrefetcher = tmdb.NewPosterPrefetcher(tmdb.PosterPrefetcherOptions{
			DB:    opts.DB,
			Cache: posterCache,
		})
		posterPrefetcher.Start(context.Background())
		ownsPosterPrefetcher = true
	}

	hydrator := opts.SeasonHydrator
	ownsHydrator := false
	if hydrator == nil && opts.DB != nil && tmdbClient != nil && tmdbClient.Configured() {
		hydrator = tmdb.NewSeasonHydrator(tmdb.SeasonHydratorOptions{
			DB:              opts.DB,
			Client:          tmdbClient,
			DefaultLanguage: opts.DefaultLanguage,
			Now:             opts.Now,
		})
		hydrator.Start(context.Background())
		ownsHydrator = true
	}

	catalogSvc := opts.CatalogService
	if catalogSvc == nil && opts.DB != nil {
		catalogSvc = tmdb.NewCatalogService(tmdb.CatalogServiceOptions{
			DB:                      opts.DB,
			Client:                  tmdbClient,
			PosterCache:             posterCache,
			PosterPrefetcher:        posterPrefetcher,
			Hydrator:                hydrator,
			DefaultRegion:           opts.DefaultRegion,
			DefaultLanguage:         opts.DefaultLanguage,
			ColdEpisodeEnrichBudget: opts.ColdEpisodeEnrichBudget,
			Now:                     opts.Now,
		})
	}

	var importSvc *importers.Service
	if opts.DB != nil {
		importSvc = importers.NewService(importers.ServiceOptions{
			DB:              opts.DB,
			Hydrator:        hydrator,
			DefaultTimezone: opts.DefaultTimezone,
			DefaultLanguage: opts.DefaultLanguage,
			Now:             opts.Now,
		})
	}

	syncSink := opts.SyncSink
	if syncSink == nil && opts.DB != nil {
		syncSink = syncpkg.NewLocalDBSyncSink(opts.DB, opts.Now)
	}

	lifecycleParent := opts.Context
	if lifecycleParent == nil {
		lifecycleParent = context.Background()
	}
	lifecycle, cancelLifecycle := context.WithCancel(lifecycleParent)

	srv := &Server{
		lifecycle:             lifecycle,
		cancelLifecycle:       cancelLifecycle,
		db:                    opts.DB,
		backupDir:             opts.BackupDir,
		backups:               opts.Backups,
		sessions:              sessions,
		trustedProxies:        trustedProxies,
		loginLimiter:          loginLimiter,
		passwordChangeLimiter: passwordChangeLimiter,
		pinLimiter:            pinLimiter,
		householdPasswordHash: opts.HouseholdPasswordHash,
		argon2Params:          argonParams,
		posterCache:           posterCache,
		posterPrefetcher:      posterPrefetcher,
		ownsPosterPrefetcher:  ownsPosterPrefetcher,
		hydrator:              hydrator,
		ownsHydrator:          ownsHydrator,
		catalog:               catalogSvc,
		importers:             importSvc,
		now:                   opts.Now,
		defaultRegion:         opts.DefaultRegion,
		defaultTimezone:       opts.DefaultTimezone,
		syncIngestToken:       opts.SyncIngestToken,
		syncSink:              syncSink,
		syncTrigger:           opts.SyncTrigger,
		onManualSync:          opts.OnManualSync,
	}

	srv.manualSync = syncpkg.ManualRunner{DB: opts.DB, Sink: syncSink, Runtime: opts.SyncRuntime, Now: srv.clock, Timezone: opts.DefaultTimezone}

	devOrigins := opts.ExtraDevOrigins
	if len(devOrigins) == 0 {
		devOrigins = defaultDevOrigins()
	}

	secCfg := auth.SecurityConfig{
		AppHost:         appHost,
		AppPort:         appPort,
		AppOrigin:       opts.AppOrigin,
		ExtraDevOrigins: devOrigins,
		SessionManager:  sessions,
	}

	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(attachRequestContextMiddleware)
	r.Use(auth.SecurityHeadersMiddleware)
	r.Use(auth.HostAllowlistMiddleware(secCfg))
	r.Use(auth.APIAuthAndCSRFMiddleware(secCfg))
	r.Use(redactAuthErrorResponsesMiddleware)

	cfg := huma.DefaultConfig(APITitle, APIVersion)
	cfg.OpenAPIPath = "/api/openapi"
	cfg.DocsPath = "/api/docs"
	cfg.SchemasPath = "/api/schemas"
	cfg.CreateHooks = nil
	cfg.Transformers = nil
	cfg.Info.Description = "Private local-first Personal Media Hub REST API (OpenAPI 3.1)."

	humaAPI := humachi.New(r, cfg)
	srv.router = r
	srv.api = humaAPI
	if srv.backups == nil && srv.db != nil {
		srv.backups = backup.NewScheduler(lifecycle, srv.db, srv.snapshotsDirectory(), backup.ScheduleOptions{}, nil)
	}
	srv.registerRoutes()

	r.NotFound(newFallbackHandler(opts.SPAFS))

	return srv
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.router
}

// Close gracefully stops any server-owned background workers (such as TV season hydration and poster prefetching).
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.operationMu.Lock()
	s.operationsClosed = true
	s.operationMu.Unlock()
	if s.cancelLifecycle != nil {
		s.cancelLifecycle()
	}
	s.operationWG.Wait()
	if s.ownsPosterPrefetcher && s.posterPrefetcher != nil {
		s.posterPrefetcher.Stop()
	}
	if s.ownsHydrator && s.hydrator != nil {
		s.hydrator.Stop()
	}
}

// beginOperation registers work so Close can cancel and drain it. Call the
// returned function after the operation and its cleanup finish.
func (s *Server) beginOperation(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	s.operationMu.Lock()
	if s.operationsClosed || s.lifecycle == nil || s.lifecycle.Err() != nil {
		s.operationMu.Unlock()
		cancel()
		return ctx, func() {}
	}
	s.operationWG.Add(1)
	s.operationMu.Unlock()
	stop := context.AfterFunc(s.lifecycle, cancel)
	return ctx, func() {
		stop()
		cancel()
		s.operationWG.Done()
	}
}

// OpenAPIJSON marshals the Huma OpenAPI 3.1 specification as indented JSON.
func (s *Server) OpenAPIJSON() ([]byte, error) {
	return json.MarshalIndent(s.api.OpenAPI(), "", "  ")
}

// OpenAPISpec returns the OpenAPI 3.1 JSON specification without needing a live listener.
func OpenAPISpec() ([]byte, error) {
	return NewServer(ServerOptions{}).OpenAPIJSON()
}

func (s *Server) registerRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "get-health",
		Method:      http.MethodGet,
		Path:        "/api/health",
		Summary:     "Health check",
		Description: "Unauthenticated liveness probe returning minimal status with zero personal metadata.",
		Tags:        []string{"System"},
	}, func(_ context.Context, _ *struct{}) (*HealthOutput, error) {
		resp := &HealthOutput{}
		resp.Body.Status = "ok"
		return resp, nil
	})

	s.registerAuthRoutes()
	s.registerProfileRoutes()
	s.registerCatalogRoutes()
	s.registerDiscoverRoutes()
	s.registerLibraryRoutes()
	s.registerHistoryRoutes()
	s.registerRecommendationRoutes()
	s.registerSubscriptionRoutes()
	s.registerImportRoutes()
	s.registerBackupRoutes()
	s.registerPosterRoutes()
	s.registerSyncIngestRoutes()
	s.registerConnectionRoutes()
	s.registerProviderObservationRoutes()
	s.registerSyncReviewRoutes()
}
