package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

func TestBatchHistoryUpToEpisode(t *testing.T) {
	h := newLibHarness(t)
	prof := h.profile("Henry", "")

	// Seed a hydrated show with season 0 special, S1E1-2, S2E1-3 (S2E3 unreleased).
	eps := h.seedTitle("show-1", "tv", "Severance", "returning", true,
		seedEp{0, 1, "2022-01-01"},
		seedEp{1, 1, "2022-02-18"},
		seedEp{1, 2, "2022-02-25"},
		seedEp{2, 1, "2026-06-01"},
		seedEp{2, 2, "2026-06-15"},
		seedEp{2, 3, "2026-06-22"},
	)

	// Seed an unhydrated show with episodes_fetched_at IS NULL.
	unhydEps := h.seedTitle("show-unhyd", "tv", "Unhydrated Show", "returning", false,
		seedEp{1, 1, "2025-01-01"},
	)

	// 1. Unhydrated show is rejected with 409 Conflict.
	rec := h.do(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch",
		fmt.Sprintf(`{"title_id":"show-unhyd","scope":"up_to_episode","episode_id":%q}`, unhydEps["1x1"]))
	if rec.Code != http.StatusConflict {
		t.Fatalf("unhydrated up_to_episode status = %d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}

	// 2. Season 0 special target is rejected with 400 Bad Request.
	rec = h.do(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch",
		fmt.Sprintf(`{"title_id":"show-1","scope":"up_to_episode","episode_id":%q}`, eps["0x1"]))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("season 0 up_to_episode status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// 3. Future watched_date is rejected with 400.
	rec = h.do(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch",
		fmt.Sprintf(`{"title_id":"show-1","scope":"up_to_episode","episode_id":%q,"watched_date":"2026-06-20"}`, eps["2x1"]))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("future watched_date status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}

	// 4. Mark up to S2E1 with custom watched_date=2026-06-10: marks S1E1, S1E2, S2E1 (3 events, skips S0E1, leaves S2E2/S2E3 untouched).
	var out struct {
		MarkedCount       int            `json:"marked_count"`
		AlreadyWatched    int            `json:"already_watched_count"`
		SkippedUnreleased int            `json:"skipped_unreleased_count"`
		CreatedEventIDs   []string       `json:"created_event_ids"`
		Library           LibraryItemDTO `json:"library"`
	}
	h.must(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch",
		fmt.Sprintf(`{"title_id":"show-1","scope":"up_to_episode","episode_id":%q,"watched_date":"2026-06-10"}`, eps["2x1"]),
		http.StatusOK, &out)
	if out.MarkedCount != 3 || out.AlreadyWatched != 0 || out.SkippedUnreleased != 0 {
		t.Fatalf("unexpected counts: %+v", out)
	}
	if len(out.CreatedEventIDs) != 3 {
		t.Fatalf("len(created_event_ids) = %d, want 3", len(out.CreatedEventIDs))
	}
	if out.Library.Progress.WatchedEpisodes != 3 {
		t.Fatalf("watched_episodes = %d, want 3", out.Library.Progress.WatchedEpisodes)
	}

	// 5. Repeat same up_to_episode: idempotent, 0 marked, created_event_ids is non-nil [].
	rec = h.do(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch",
		fmt.Sprintf(`{"title_id":"show-1","scope":"up_to_episode","episode_id":%q}`, eps["2x1"]))
	if rec.Code != http.StatusOK {
		t.Fatalf("repeat status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"created_event_ids":[]`) {
		t.Fatalf("expected non-nil empty created_event_ids array, got: %s", rec.Body.String())
	}

	// 6. Mark up to S2E3 (unreleased on 2026-06-15): marks S2E2, skips S2E3 as unreleased, skips S1E1..S2E1 as already watched.
	var out2 struct {
		MarkedCount       int      `json:"marked_count"`
		AlreadyWatched    int      `json:"already_watched_count"`
		SkippedUnreleased int      `json:"skipped_unreleased_count"`
		CreatedEventIDs   []string `json:"created_event_ids"`
	}
	h.must(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch",
		fmt.Sprintf(`{"title_id":"show-1","scope":"up_to_episode","episode_id":%q}`, eps["2x3"]),
		http.StatusOK, &out2)
	if out2.MarkedCount != 1 || out2.AlreadyWatched != 3 || out2.SkippedUnreleased != 1 || len(out2.CreatedEventIDs) != 1 {
		t.Fatalf("unexpected counts for S2E3 target: %+v", out2)
	}
}

func TestBatchVoidHistory(t *testing.T) {
	h := newLibHarness(t)
	p1 := h.profile("Alice", "")
	p2 := h.profile("Bob", "")

	eps := h.seedTitle("show-void", "tv", "Andor", "ended", true,
		seedEp{1, 1, "2022-09-21"},
		seedEp{1, 2, "2022-09-21"},
	)

	// Mark both episodes watched for Alice via batch.
	var batchOut struct {
		CreatedEventIDs []string `json:"created_event_ids"`
	}
	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch",
		`{"title_id":"show-void","scope":"all_released"}`, http.StatusOK, &batchOut)
	if len(batchOut.CreatedEventIDs) != 2 {
		t.Fatalf("expected 2 created events, got %v", batchOut.CreatedEventIDs)
	}

	// Mark S1E1 watched for Bob.
	var bobCreate struct {
		Event WatchEventDTO `json:"event"`
	}
	h.must(http.MethodPost, "/api/profiles/"+p2.ID+"/history",
		fmt.Sprintf(`{"title_id":"show-void","episode_id":%q}`, eps["1x1"]), http.StatusCreated, &bobCreate)

	// 1. Cross-profile rejection: mixing Alice's event + Bob's event on Alice's endpoint returns 404 with ZERO partial voids.
	rec := h.do(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-void",
		fmt.Sprintf(`{"event_ids":[%q,%q]}`, batchOut.CreatedEventIDs[0], bobCreate.Event.ID))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-profile batch-void status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}
	// Verify Alice's event was NOT voided.
	ev0, err := h.srv.db.ReadQueries().GetWatchEvent(context.Background(), batchOut.CreatedEventIDs[0])
	if err != nil || ev0.VoidedAt.Valid {
		t.Fatalf("Alice's event should remain active after rejected cross-profile batch-void: err=%v voided=%v", err, ev0.VoidedAt)
	}

	// 2. Missing event ID returns 404 with ZERO partial voids.
	rec = h.do(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-void",
		fmt.Sprintf(`{"event_ids":[%q,"non-existent-id"]}`, batchOut.CreatedEventIDs[0]))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing event batch-void status = %d, want 404", rec.Code)
	}
	ev0, _ = h.srv.db.ReadQueries().GetWatchEvent(context.Background(), batchOut.CreatedEventIDs[0])
	if ev0.VoidedAt.Valid {
		t.Fatal("Alice's event should remain active after rejected missing-id batch-void")
	}

	// 3. Superseded event returns 409 with ZERO partial voids.
	var patchOut struct {
		Event WatchEventDTO `json:"event"`
	}
	h.must(http.MethodPatch, "/api/history/"+batchOut.CreatedEventIDs[0],
		`{"watched_date":"2026-06-01"}`, http.StatusOK, &patchOut)
	rec = h.do(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-void",
		fmt.Sprintf(`{"event_ids":[%q,%q]}`, batchOut.CreatedEventIDs[1], batchOut.CreatedEventIDs[0]))
	if rec.Code != http.StatusConflict {
		t.Fatalf("superseded batch-void status = %d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}
	ev1, _ := h.srv.db.ReadQueries().GetWatchEvent(context.Background(), batchOut.CreatedEventIDs[1])
	if ev1.VoidedAt.Valid {
		t.Fatal("active event should not be voided when another event in batch is superseded")
	}

	// 4. Valid batch-void on the replacement row + second episode voids both with append-only tombstones and recomputes library status.
	var voidOut struct {
		VoidedCount        int `json:"voided_count"`
		AlreadyVoidedCount int `json:"already_voided_count"`
	}
	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-void",
		fmt.Sprintf(`{"event_ids":[%q,%q]}`, patchOut.Event.ID, batchOut.CreatedEventIDs[1]),
		http.StatusOK, &voidOut)
	if voidOut.VoidedCount != 2 || voidOut.AlreadyVoidedCount != 0 {
		t.Fatalf("voidOut = %+v, want 2/0", voidOut)
	}

	// Rows still exist in DB with voided_at set (append-only).
	ev1After, err := h.srv.db.ReadQueries().GetWatchEvent(context.Background(), batchOut.CreatedEventIDs[1])
	if err != nil || !ev1After.VoidedAt.Valid {
		t.Fatalf("expected append-only tombstone, err=%v voided=%v", err, ev1After.VoidedAt)
	}

	// Library entry progress recomputed to 0 watched.
	var libItem LibraryItemDTO
	h.must(http.MethodGet, "/api/profiles/"+p1.ID+"/library/show-void", "", http.StatusOK, &libItem)
	if libItem.Progress.WatchedEpisodes != 0 {
		t.Fatalf("library watched_episodes after void = %d, want 0", libItem.Progress.WatchedEpisodes)
	}

	// 5. Idempotent retry returns voided_count=0, already_voided_count=2.
	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-void",
		fmt.Sprintf(`{"event_ids":[%q,%q]}`, patchOut.Event.ID, batchOut.CreatedEventIDs[1]),
		http.StatusOK, &voidOut)
	if voidOut.VoidedCount != 0 || voidOut.AlreadyVoidedCount != 2 {
		t.Fatalf("idempotent retry voidOut = %+v, want 0/2", voidOut)
	}
}

func waitForBatchTitlesJob(t *testing.T, h *libHarness, profileID, jobID string) BatchTitlesJobDTO {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var job BatchTitlesJobDTO
		h.must(http.MethodGet, "/api/profiles/"+profileID+"/history/batch-titles/"+jobID, "", http.StatusOK, &job)
		if job.Status == "completed" {
			return job
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for batch-titles job %s", jobID)
	return BatchTitlesJobDTO{}
}

func TestBatchTitlesAsyncJob_MixedHydrationPartialFailureAndUndo(t *testing.T) {
	var cachedMovieTMDBHits atomic.Int32

	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/movie/1001":
			cachedMovieTMDBHits.Add(1)
			_, _ = w.Write([]byte(`{"id":1001,"title":"Cached Movie","original_title":"Cached Movie","original_language":"en","release_date":"2020-01-01","runtime":110}`))
		case "/3/tv/2001":
			_, _ = w.Write([]byte(`{"id":2001,"name":"Unhydrated Local TV","original_name":"Unhydrated Local TV","original_language":"en","first_air_date":"2024-01-01","status":"Ended","number_of_seasons":1,"number_of_episodes":2,"seasons":[{"season_number":1,"episode_count":2}]}`))
		case "/3/tv/2001/season/1":
			_, _ = w.Write([]byte(`{"season_number":1,"episodes":[{"id":200101,"season_number":1,"episode_number":1,"name":"Ep 1","air_date":"2024-01-01"},{"id":200102,"season_number":1,"episode_number":2,"name":"Ep 2","air_date":"2026-12-31"}]}`))
		case "/3/tv/2002":
			_, _ = w.Write([]byte(`{"id":2002,"name":"Discover TV Show","original_name":"Discover TV Show","original_language":"en","first_air_date":"2025-01-01","status":"Returning Series","number_of_seasons":1,"number_of_episodes":2,"seasons":[{"season_number":0,"episode_count":1},{"season_number":1,"episode_count":2}]}`))
		case "/3/tv/2002/season/1":
			_, _ = w.Write([]byte(`{"season_number":1,"episodes":[{"id":200201,"season_number":1,"episode_number":1,"name":"Pilot","air_date":"2025-01-01"},{"id":200202,"season_number":1,"episode_number":2,"name":"Second","air_date":"2025-01-08"}]}`))
		case "/3/tv/2999":
			_, _ = w.Write([]byte(`{"id":2999,"name":"Broken Hydration TV","original_name":"Broken Hydration TV","original_language":"en","first_air_date":"2025-01-01","status":"Returning Series","number_of_seasons":1,"seasons":[{"season_number":1,"episode_count":1}]}`))
		case "/3/tv/2999/season/1":
			http.Error(w, `{"status_message":"upstream error"}`, http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockTMDB.Close()

	fixed := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken: "test-token",
		BaseURL:   mockTMDB.URL,
		Now:       func() time.Time { return fixed },
	})
	srv, password := newTestServer(t, func(o *ServerOptions) {
		o.Now = func() time.Time { return fixed }
		o.DefaultTimezone = "America/New_York"
		o.TMDBClient = tmdbClient
	})
	cookie, csrf := loginTestSession(t, srv, password)
	h := &libHarness{t: t, srv: srv, cookie: cookie, csrf: csrf}

	p1 := h.profile("Henry", "")
	p2 := h.profile("Guest", "")

	// Seed local titles:
	// 1. Unwatched movie (with tmdb_id=1001 so we can also test cached TMDB-ref reuse)
	ctx := context.Background()
	q := h.srv.db.WriteQueries()
	_, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
		ID: "movie-1", Type: "movie", TmdbID: sql.NullInt64{Int64: 1001, Valid: true},
		Title: "Cached Movie", OriginalTitle: "Cached Movie", OriginalLanguage: "en",
		MetadataJson: "{}", FetchedAt: "2026-06-01T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("seed movie-1: %v", err)
	}
	// 2. Already watched movie
	h.seedTitle("movie-already", "movie", "Already Watched Movie", "", false)
	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history", `{"title_id":"movie-already"}`, http.StatusCreated, nil)
	// 3. Hydrated TV show
	h.seedTitle("tv-hyd", "tv", "Hydrated TV", "ended", true,
		seedEp{1, 1, "2025-01-01"},
		seedEp{1, 2, "2025-01-08"},
	)
	// 4. Unhydrated local TV show (tmdb_id=2001)
	_, err = q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
		ID: "tv-unhyd", Type: "tv", TmdbID: sql.NullInt64{Int64: 2001, Valid: true},
		Title: "Unhydrated Local TV", OriginalTitle: "Unhydrated Local TV", OriginalLanguage: "en",
		MetadataJson: "{}", FetchedAt: "2026-06-01T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("seed tv-unhyd: %v", err)
	}
	// 5. Unhydrated local TV show whose season fetch fails (tmdb_id=2999)
	_, err = q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
		ID: "tv-fail", Type: "tv", TmdbID: sql.NullInt64{Int64: 2999, Valid: true},
		Title: "Broken Hydration TV", OriginalTitle: "Broken Hydration TV", OriginalLanguage: "en",
		MetadataJson: "{}", FetchedAt: "2026-06-01T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("seed tv-fail: %v", err)
	}

	// Submit mixed batch with duplicate target included to verify dedup:
	body := `{
		"watched_date": "2026-06-14",
		"targets": [
			{"media_type": "movie", "tmdb_id": 1001},
			{"media_type": "movie", "tmdb_id": 1001},
			{"title_id": "movie-already"},
			{"title_id": "tv-hyd"},
			{"title_id": "tv-unhyd"},
			{"media_type": "tv", "tmdb_id": 2002},
			{"title_id": "missing-id"},
			{"title_id": "tv-fail"}
		]
	}`
	var started BatchTitlesJobDTO
	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-titles", body, http.StatusAccepted, &started)
	if started.JobID == "" || started.Total != 7 {
		t.Fatalf("unexpected initial job: %+v (want total=7 after dedup)", started)
	}

	// Cross-profile job lookup must return 404.
	rec := h.do(http.MethodGet, "/api/profiles/"+p2.ID+"/history/batch-titles/"+started.JobID, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-profile job lookup status = %d, want 404", rec.Code)
	}

	// Wait for completion.
	done := waitForBatchTitlesJob(t, h, p1.ID, started.JobID)
	if done.Completed != 7 || done.MarkedTitles != 4 || done.AlreadyWatchedTitles != 1 || done.FailedTitles != 2 {
		t.Fatalf("unexpected job summary: %+v", done)
	}
	// Events created: movie-1 (1) + tv-hyd (2) + tv-unhyd (1 released, 1 unreleased skipped) + tv:2002 (2) = 6 events.
	if done.MarkedEvents != 6 || len(done.CreatedEventIDs) != 6 {
		t.Fatalf("marked_events=%d created_event_ids=%d, want 6", done.MarkedEvents, len(done.CreatedEventIDs))
	}
	if cachedMovieTMDBHits.Load() != 0 {
		t.Fatalf("cached TMDB movie triggered %d network calls, want 0", cachedMovieTMDBHits.Load())
	}

	// Verify tv-fail kept episodes_fetched_at NULL (fail-closed hydration guard).
	failTitle, err := h.srv.db.ReadQueries().GetMediaTitle(ctx, "tv-fail")
	if err != nil || failTitle.EpisodesFetchedAt.Valid {
		t.Fatalf("tv-fail should remain unhydrated: err=%v fetched_at=%v", err, failTitle.EpisodesFetchedAt)
	}

	// Status endpoint returns latest completed job for p1, and idle for p2.
	var p1Status BatchTitlesJobDTO
	h.must(http.MethodGet, "/api/profiles/"+p1.ID+"/history/batch-titles/status", "", http.StatusOK, &p1Status)
	if p1Status.JobID != started.JobID || p1Status.Status != "completed" {
		t.Fatalf("unexpected p1 status: %+v", p1Status)
	}
	var p2Status BatchTitlesJobDTO
	h.must(http.MethodGet, "/api/profiles/"+p2.ID+"/history/batch-titles/status", "", http.StatusOK, &p2Status)
	if p2Status.Status != "idle" {
		t.Fatalf("unexpected p2 status: %+v, want idle", p2Status)
	}

	// One-click Undo via batch-void cleanly voids all 6 created events.
	idsJSON, _ := json.Marshal(done.CreatedEventIDs)
	var voidOut struct {
		VoidedCount int `json:"voided_count"`
	}
	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-void",
		fmt.Sprintf(`{"event_ids":%s}`, string(idsJSON)), http.StatusOK, &voidOut)
	if voidOut.VoidedCount != 6 {
		t.Fatalf("undo voided_count = %d, want 6", voidOut.VoidedCount)
	}
}

func TestBatchTitlesAsyncJob_OverlapConflictAndBoundedRetention(t *testing.T) {
	blockCh := make(chan struct{})
	startedCh := make(chan struct{}, 1)

	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/3/tv/3001" {
			select {
			case startedCh <- struct{}{}:
			default:
			}
			<-blockCh
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":3001,"name":"Slow TV","original_name":"Slow TV","original_language":"en","first_air_date":"2024-01-01","status":"Ended","number_of_seasons":1,"seasons":[{"season_number":1,"episode_count":1}]}`))
			return
		}
		if r.URL.Path == "/3/tv/3001/season/1" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"season_number":1,"episodes":[{"id":300101,"season_number":1,"episode_number":1,"name":"Ep 1","air_date":"2024-01-01"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer mockTMDB.Close()

	fixed := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken: "test-token",
		BaseURL:   mockTMDB.URL,
		Now:       func() time.Time { return fixed },
	})
	srv, password := newTestServer(t, func(o *ServerOptions) {
		o.Now = func() time.Time { return fixed }
		o.TMDBClient = tmdbClient
	})
	cookie, csrf := loginTestSession(t, srv, password)
	h := &libHarness{t: t, srv: srv, cookie: cookie, csrf: csrf}
	prof := h.profile("OverlapUser", "")
	h.seedTitle("m-quick", "movie", "Quick Movie", "", false)

	// Start blocking job #1.
	var job1 BatchTitlesJobDTO
	h.must(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch-titles",
		`{"targets":[{"media_type":"tv","tmdb_id":3001}]}`, http.StatusAccepted, &job1)

	select {
	case <-startedCh:
	case <-time.After(5 * time.Second):
		close(blockCh)
		t.Fatal("timed out waiting for blocking TMDB request")
	}

	// Overlapping job #2 for same profile must return 409 Conflict.
	rec := h.do(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch-titles",
		`{"targets":[{"title_id":"m-quick"}]}`)
	if rec.Code != http.StatusConflict {
		close(blockCh)
		t.Fatalf("overlapping batch-titles status = %d, want 409 (body=%s)", rec.Code, rec.Body.String())
	}

	close(blockCh)
	waitForBatchTitlesJob(t, h, prof.ID, job1.JobID)

	// Run maxRetainedBatchTitleJobsPerProfile more quick jobs and verify job1 is evicted.
	var lastJobID string
	for i := 0; i < maxRetainedBatchTitleJobsPerProfile; i++ {
		var j BatchTitlesJobDTO
		h.must(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch-titles",
			`{"targets":[{"title_id":"m-quick"}]}`, http.StatusAccepted, &j)
		waitForBatchTitlesJob(t, h, prof.ID, j.JobID)
		lastJobID = j.JobID
	}

	if rec := h.do(http.MethodGet, "/api/profiles/"+prof.ID+"/history/batch-titles/"+job1.JobID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("oldest job should have been pruned (status=%d, want 404)", rec.Code)
	}
	h.must(http.MethodGet, "/api/profiles/"+prof.ID+"/history/batch-titles/"+lastJobID, "", http.StatusOK, nil)
}

func TestBatchUndoOver2000Events(t *testing.T) {
	h := newLibHarness(t)
	p1 := h.profile("LongShowUser", "")
	p2 := h.profile("OtherUser", "")

	// Seed a hydrated TV show with 2,050 released regular episodes (> 2,000 cap).
	const totalEps = 2050
	ctx := context.Background()
	err := h.srv.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: "long-tv", Type: "tv", Title: "Long Running Series",
			SeriesStatus: sql.NullString{String: "returning", Valid: true},
			MetadataJson: "{}", FetchedAt: "2026-06-01T00:00:00Z",
			EpisodesFetchedAt: sql.NullString{String: "2026-06-01T00:00:00Z", Valid: true},
		}); err != nil {
			return err
		}
		for i := 1; i <= totalEps; i++ {
			season := int64((i-1)/100 + 1)
			epNum := int64((i-1)%100 + 1)
			if _, err := q.UpsertEpisode(ctx, sqlc.UpsertEpisodeParams{
				ID:            fmt.Sprintf("long-tv-s%de%d", season, epNum),
				TitleID:       "long-tv",
				SeasonNumber:  season,
				EpisodeNumber: epNum,
				Name:          fmt.Sprintf("Ep %d", i),
				AirDate:       sql.NullString{String: "2020-01-01", Valid: true},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed long-tv: %v", err)
	}

	// 1. POST /history/batch creates 2,050 events and returns undo_batch_id.
	var batchOut struct {
		MarkedCount     int      `json:"marked_count"`
		CreatedEventIDs []string `json:"created_event_ids"`
		UndoBatchID     string   `json:"undo_batch_id"`
	}
	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch",
		`{"title_id":"long-tv","scope":"all_released"}`, http.StatusOK, &batchOut)
	if batchOut.MarkedCount != totalEps || len(batchOut.CreatedEventIDs) != totalEps || batchOut.UndoBatchID == "" {
		t.Fatalf("unexpected batchOut: marked=%d ids=%d undo_batch_id=%q", batchOut.MarkedCount, len(batchOut.CreatedEventIDs), batchOut.UndoBatchID)
	}

	// Cross-profile undo_batch_id is rejected with 404.
	if rec := h.do(http.MethodPost, "/api/profiles/"+p2.ID+"/history/batch-void",
		fmt.Sprintf(`{"undo_batch_id":%q}`, batchOut.UndoBatchID)); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-profile undo_batch_id status = %d, want 404", rec.Code)
	}

	// Atomic undo via undo_batch_id voids all 2,050 events in one transaction.
	var voidOut struct {
		VoidedCount        int `json:"voided_count"`
		AlreadyVoidedCount int `json:"already_voided_count"`
	}
	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-void",
		fmt.Sprintf(`{"undo_batch_id":%q}`, batchOut.UndoBatchID), http.StatusOK, &voidOut)
	if voidOut.VoidedCount != totalEps || voidOut.AlreadyVoidedCount != 0 {
		t.Fatalf("undo_batch_id voidOut = %+v, want %d/0", voidOut, totalEps)
	}

	var libAfterBatchUndo LibraryItemDTO
	h.must(http.MethodGet, "/api/profiles/"+p1.ID+"/library/long-tv", "", http.StatusOK, &libAfterBatchUndo)
	if libAfterBatchUndo.Progress.WatchedEpisodes != 0 {
		t.Fatalf("watched_episodes after undo_batch_id = %d, want 0", libAfterBatchUndo.Progress.WatchedEpisodes)
	}

	// 2. POST /history/batch-titles marks the same 2,050-episode show asynchronously,
	//    then POST /history/batch-void with job_id atomically undoes all 2,050 events.
	var started BatchTitlesJobDTO
	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-titles",
		`{"targets":[{"title_id":"long-tv"}]}`, http.StatusAccepted, &started)
	done := waitForBatchTitlesJob(t, h, p1.ID, started.JobID)
	if done.MarkedEvents != totalEps || len(done.CreatedEventIDs) != totalEps {
		t.Fatalf("batch-titles marked_events=%d, want %d", done.MarkedEvents, totalEps)
	}

	h.must(http.MethodPost, "/api/profiles/"+p1.ID+"/history/batch-void",
		fmt.Sprintf(`{"job_id":%q}`, done.JobID), http.StatusOK, &voidOut)
	if voidOut.VoidedCount != totalEps || voidOut.AlreadyVoidedCount != 0 {
		t.Fatalf("job_id voidOut = %+v, want %d/0", voidOut, totalEps)
	}

	// Job status now reports undone=true.
	var jobAfterUndo BatchTitlesJobDTO
	h.must(http.MethodGet, "/api/profiles/"+p1.ID+"/history/batch-titles/"+done.JobID, "", http.StatusOK, &jobAfterUndo)
	if !jobAfterUndo.Undone {
		t.Fatal("expected job.Undone = true after job_id batch-void")
	}

	var libAfterJobUndo LibraryItemDTO
	h.must(http.MethodGet, "/api/profiles/"+p1.ID+"/library/long-tv", "", http.StatusOK, &libAfterJobUndo)
	if libAfterJobUndo.Progress.WatchedEpisodes != 0 {
		t.Fatalf("watched_episodes after job_id undo = %d, want 0", libAfterJobUndo.Progress.WatchedEpisodes)
	}
}

func TestBatchTitlesAsyncJob_RevokedSessionAndPINGrantFailClosed(t *testing.T) {
	t.Run("revoked session mid-hydration writes zero events", func(t *testing.T) {
		blockCh := make(chan struct{})
		startedCh := make(chan struct{}, 1)
		mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/3/tv/4001" {
				select {
				case startedCh <- struct{}{}:
				default:
				}
				<-blockCh
				_, _ = w.Write([]byte(`{"id":4001,"name":"Revoke Session TV","original_name":"Revoke Session TV","original_language":"en","first_air_date":"2024-01-01","status":"Ended","number_of_seasons":1,"seasons":[{"season_number":1,"episode_count":1}]}`))
				return
			}
			if r.URL.Path == "/3/tv/4001/season/1" {
				_, _ = w.Write([]byte(`{"season_number":1,"episodes":[{"id":400101,"season_number":1,"episode_number":1,"name":"Ep 1","air_date":"2024-01-01"}]}`))
				return
			}
			http.NotFound(w, r)
		}))
		defer mockTMDB.Close()

		fixed := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
			ReadToken: "test-token",
			BaseURL:   mockTMDB.URL,
			Now:       func() time.Time { return fixed },
		})
		srv, password := newTestServer(t, func(o *ServerOptions) {
			o.Now = func() time.Time { return fixed }
			o.TMDBClient = tmdbClient
		})
		cookie1, csrf1 := loginTestSession(t, srv, password)
		h1 := &libHarness{t: t, srv: srv, cookie: cookie1, csrf: csrf1}
		h2 := h1.newSession()

		prof := h1.profile("SessionUser", "")
		h1.seedTitle("m-after", "movie", "Second Target Movie", "", false)

		var job BatchTitlesJobDTO
		h1.must(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch-titles",
			`{"targets":[{"media_type":"tv","tmdb_id":4001},{"title_id":"m-after"}]}`, http.StatusAccepted, &job)

		select {
		case <-startedCh:
		case <-time.After(5 * time.Second):
			close(blockCh)
			t.Fatal("timed out waiting for TMDB request")
		}

		// Revoke session 1 via logout while job is mid-hydration.
		h1.must(http.MethodPost, "/api/auth/logout", "", http.StatusOK, nil)
		close(blockCh)

		// Poll using session 2 until job completes.
		done := waitForBatchTitlesJob(t, h2, prof.ID, job.JobID)
		if done.MarkedEvents != 0 || len(done.CreatedEventIDs) != 0 || done.Error == "" {
			t.Fatalf("expected zero writes and auth revocation error, got: %+v", done)
		}
		events, err := srv.db.ReadQueries().ListActiveWatchEventsByProfile(context.Background(), sql.NullString{String: prof.ID, Valid: true})
		if err != nil || len(events) != 0 {
			t.Fatalf("expected 0 active watch events in DB after session revoke, got err=%v count=%d", err, len(events))
		}
	})

	t.Run("revoked PIN grant mid-hydration writes zero events", func(t *testing.T) {
		blockCh := make(chan struct{})
		startedCh := make(chan struct{}, 1)
		mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/3/tv/4002" {
				select {
				case startedCh <- struct{}{}:
				default:
				}
				<-blockCh
				_, _ = w.Write([]byte(`{"id":4002,"name":"Revoke PIN TV","original_name":"Revoke PIN TV","original_language":"en","first_air_date":"2024-01-01","status":"Ended","number_of_seasons":1,"seasons":[{"season_number":1,"episode_count":1}]}`))
				return
			}
			if r.URL.Path == "/3/tv/4002/season/1" {
				_, _ = w.Write([]byte(`{"season_number":1,"episodes":[{"id":400201,"season_number":1,"episode_number":1,"name":"Ep 1","air_date":"2024-01-01"}]}`))
				return
			}
			http.NotFound(w, r)
		}))
		defer mockTMDB.Close()

		fixed := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
			ReadToken: "test-token",
			BaseURL:   mockTMDB.URL,
			Now:       func() time.Time { return fixed },
		})
		srv, password := newTestServer(t, func(o *ServerOptions) {
			o.Now = func() time.Time { return fixed }
			o.TMDBClient = tmdbClient
		})
		cookie1, csrf1 := loginTestSession(t, srv, password)
		h1 := &libHarness{t: t, srv: srv, cookie: cookie1, csrf: csrf1}
		h2 := h1.newSession()

		prof := h1.profile("PINUser", "1234")
		h1.must(http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"1234"}`, http.StatusOK, nil)
		h2.must(http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"1234"}`, http.StatusOK, nil)
		h1.seedTitle("m-after-pin", "movie", "Second PIN Movie", "", false)

		var job BatchTitlesJobDTO
		h1.must(http.MethodPost, "/api/profiles/"+prof.ID+"/history/batch-titles",
			`{"targets":[{"media_type":"tv","tmdb_id":4002},{"title_id":"m-after-pin"}]}`, http.StatusAccepted, &job)

		select {
		case <-startedCh:
		case <-time.After(5 * time.Second):
			close(blockCh)
			t.Fatal("timed out waiting for TMDB request")
		}

		// Session 2 changes the profile PIN, revoking session 1's PIN grant!
		h2.must(http.MethodPatch, "/api/profiles/"+prof.ID, `{"pin":"9999"}`, http.StatusOK, nil)
		close(blockCh)

		// Poll from session 2 (which holds the new PIN grant) until job completes.
		done := waitForBatchTitlesJob(t, h2, prof.ID, job.JobID)
		if done.MarkedEvents != 0 || len(done.CreatedEventIDs) != 0 || done.Error == "" {
			t.Fatalf("expected zero writes and PIN revocation error, got: %+v", done)
		}
		events, err := srv.db.ReadQueries().ListActiveWatchEventsByProfile(context.Background(), sql.NullString{String: prof.ID, Valid: true})
		if err != nil || len(events) != 0 {
			t.Fatalf("expected 0 active watch events in DB after PIN revoke, got err=%v count=%d", err, len(events))
		}
	})
}
