package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

func makeAPITestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 10, 15))
	img.Set(0, 0, color.RGBA{R: 255, G: 80, B: 40, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestCatalogAPI_SearchDetailsHydrationAndPosters(t *testing.T) {
	posterBytes := makeAPITestJPEG(t)
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/w342/squid.jpg" {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(posterBytes)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/search/multi":
			_, _ = w.Write([]byte(`{
				"page": 1,
				"results": [
					{"id": 93405, "media_type": "tv", "name": "Squid Game", "original_name": "오징어 게임", "original_language": "ko", "first_air_date": "2021-09-17", "overview": "Survival game.", "poster_path": "/squid.jpg", "vote_average": 7.9},
					{"id": 999, "media_type": "person", "name": "Ignored Person"}
				]
			}`))
		case "/3/tv/93405":
			_, _ = w.Write([]byte(`{
				"id": 93405,
				"name": "Squid Game",
				"original_name": "오징어 게임",
				"original_language": "ko",
				"overview": "Hundreds of cash-strapped players accept a strange invitation.",
				"first_air_date": "2021-09-17",
				"episode_run_time": [55],
				"status": "Ended",
				"number_of_seasons": 1,
				"poster_path": "/squid.jpg",
				"vote_average": 7.9,
				"genres": [{"id": 18, "name": "Drama"}],
				"seasons": [
					{"id": 101, "season_number": 1, "name": "Season 1", "episode_count": 2}
				],
				"alternative_titles": {
					"results": [{"iso_3166_1": "KR", "title": "오징어 게임"}]
				},
				"watch/providers": {
					"results": {
						"US": {
							"link": "https://www.themoviedb.org/tv/93405/watch?locale=US",
							"flatrate": [{"provider_id": 8, "provider_name": "Netflix"}]
						}
					}
				}
			}`))
		case "/3/tv/93405/season/1":
			_, _ = w.Write([]byte(`{
				"id": 101,
				"season_number": 1,
				"episodes": [
					{"id": 1001, "season_number": 1, "episode_number": 1, "name": "Red Light, Green Light", "air_date": "2021-09-17", "runtime": 60},
					{"id": 1002, "season_number": 1, "episode_number": 2, "name": "Hell", "air_date": "2021-09-17", "runtime": 63}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken:    "test-token",
		BaseURL:      tmdbSrv.URL,
		ImageBaseURL: tmdbSrv.URL,
	})

	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.TMDBClient = tmdbClient
	})
	cookie, _ := loginTestSession(t, srv, password)

	// 1. Authenticated search returns merged hit promptly without blocking on uncached poster downloads.
	searchReq := newLocalRequest(http.MethodGet, "/api/search?q="+url.QueryEscape("Squid Game"), "")
	searchReq.AddCookie(cookie)
	searchRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(searchRec, searchReq)
	if searchRec.Code != http.StatusOK {
		t.Fatalf("GET /api/search status = %d, want 200 (body=%s)", searchRec.Code, searchRec.Body.String())
	}

	var searchResp tmdb.SearchResponse
	if err := json.Unmarshal(searchRec.Body.Bytes(), &searchResp); err != nil {
		t.Fatalf("decode search response: %v", err)
	}
	if len(searchResp.Results) != 1 || searchResp.Results[0].Title != "Squid Game" {
		t.Fatalf("unexpected search results: %+v", searchResp.Results)
	}
	titleID := searchResp.Results[0].ID

	// 2. GET /api/titles/{id} returns full details, caches w342 poster, availability, attribution, and triggers async hydration.
	detailReq := newLocalRequest(http.MethodGet, "/api/titles/"+titleID, "")
	detailReq.AddCookie(cookie)
	detailRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(detailRec, detailReq)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET /api/titles/%s status = %d, want 200 (body=%s)", titleID, detailRec.Code, detailRec.Body.String())
	}

	var detail tmdb.TitleDetail
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode title detail: %v", err)
	}
	if detail.Title != "Squid Game" || len(detail.Availability) != 1 || detail.Availability[0].ProviderName != "Netflix" {
		t.Errorf("unexpected title detail: %+v", detail)
	}
	if detail.PosterURL == nil || !strings.HasPrefix(*detail.PosterURL, "/api/posters/") {
		t.Fatalf("expected local /api/posters/... URL on title detail, got %v", detail.PosterURL)
	}
	if detail.Attribution.TMDBNotice == "" || detail.Attribution.JustWatchNotice == "" {
		t.Errorf("missing attribution notices: %+v", detail.Attribution)
	}
	posterURL := *detail.PosterURL

	// 3. Authenticated GET /api/posters/{file} serves image bytes with nosniff header.
	posterReq := newLocalRequest(http.MethodGet, posterURL, "")
	posterReq.AddCookie(cookie)
	posterRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(posterRec, posterReq)
	if posterRec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body=%s)", posterURL, posterRec.Code, posterRec.Body.String())
	}
	if ct := posterRec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("poster Content-Type = %q, want image/jpeg", ct)
	}
	if nosniff := posterRec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", nosniff)
	}
	if !bytes.Equal(posterRec.Body.Bytes(), posterBytes) {
		t.Error("poster body bytes did not match cached JPEG")
	}

	// 4. Unauthenticated GET /api/posters/{file} must return 401.
	unauthPosterReq := newLocalRequest(http.MethodGet, posterURL, "")
	unauthPosterRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthPosterRec, unauthPosterReq)
	if unauthPosterRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET %s status = %d, want 401", posterURL, unauthPosterRec.Code)
	}

	// 5. Path traversal attempts on /api/posters/ must be rejected (400).
	for _, badPath := range []string{
		"/api/posters/..%2f..%2fetc%2fpasswd",
		"/api/posters/.hidden.jpg",
		"/api/posters/sub/file.jpg",
		"/api/posters/evil.html",
	} {
		req := newLocalRequest(http.MethodGet, badPath, "")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s status = %d, want 400 (body=%s)", badPath, rec.Code, rec.Body.String())
		}
	}

	// Wait briefly for background season hydration to finish and verify episodes appear.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		pollReq := newLocalRequest(http.MethodGet, "/api/titles/"+titleID, "")
		pollReq.AddCookie(cookie)
		pollRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(pollRec, pollReq)
		var polled tmdb.TitleDetail
		if err := json.Unmarshal(pollRec.Body.Bytes(), &polled); err == nil && polled.HydrationStatus == "complete" {
			if len(polled.Seasons) != 1 || len(polled.Seasons[0].Episodes) != 2 {
				t.Fatalf("expected 1 season with 2 episodes after hydration, got %+v", polled.Seasons)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for background TV season hydration to complete")
}

func TestCatalogAPI_ConsecutiveMultiLanguageDetailsAndFastSearchOnHangingImageHost(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/search/multi":
			_, _ = w.Write([]byte(`{
				"page": 1,
				"results": [
					{"id": 93405, "media_type": "tv", "name": "Squid Game", "original_name": "오징어 게임", "original_language": "ko", "first_air_date": "2021-09-17", "poster_path": "/hang.jpg"}
				]
			}`))
		case "/3/tv/93405":
			if r.URL.Query().Get("language") == "ko-KR" {
				_, _ = w.Write([]byte(`{
					"id": 93405,
					"name": "오징어 게임",
					"original_name": "오징어 게임",
					"original_language": "ko",
					"overview": "한국어 줄거리",
					"status": "Ended",
					"number_of_seasons": 1,
					"first_air_date": "2021-09-17",
					"genres": [{"id": 18, "name": "드라마"}]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"id": 93405,
				"name": "Squid Game",
				"original_name": "오징어 게임",
				"original_language": "ko",
				"overview": "English overview",
				"status": "Ended",
				"number_of_seasons": 1,
				"first_air_date": "2021-09-17",
				"genres": [{"id": 18, "name": "Drama"}]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	// Hanging image CDN: search must NOT block on it.
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer imgSrv.Close()

	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken:      "test-token",
		BaseURL:        apiSrv.URL,
		ImageBaseURL:   imgSrv.URL,
		RequestTimeout: 5 * time.Second,
	})

	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.TMDBClient = tmdbClient
	})
	cookie, _ := loginTestSession(t, srv, password)

	// 1. GET /api/search returns promptly even while image CDN hangs.
	start := time.Now()
	searchReq := newLocalRequest(http.MethodGet, "/api/search?q="+url.QueryEscape("Squid Game"), "")
	searchReq.AddCookie(cookie)
	searchRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(searchRec, searchReq)
	if searchRec.Code != http.StatusOK {
		t.Fatalf("GET /api/search status = %d, want 200", searchRec.Code)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("GET /api/search took %v, expected prompt response", elapsed)
	}
	var searchResp tmdb.SearchResponse
	if err := json.Unmarshal(searchRec.Body.Bytes(), &searchResp); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	titleID := searchResp.Results[0].ID

	// 2. Consecutive GET /api/titles/{id} requests in en-US -> ko-KR -> en-US.
	// Note: use a second server without hanging image path for details (since details has no poster_path here).
	getDetail := func(lang string) tmdb.TitleDetail {
		req := newLocalRequest(http.MethodGet, "/api/titles/"+titleID+"?language="+lang, "")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/titles/%s?language=%s status = %d (body=%s)", titleID, lang, rec.Code, rec.Body.String())
		}
		var d tmdb.TitleDetail
		if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
			t.Fatalf("decode detail (%s): %v", lang, err)
		}
		return d
	}

	dEn1 := getDetail("en-US")
	if dEn1.Title != "Squid Game" || dEn1.Overview != "English overview" {
		t.Fatalf("en-US detail mismatch: %+v", dEn1)
	}
	dKo := getDetail("ko-KR")
	if dKo.Title != "오징어 게임" || dKo.Overview != "한국어 줄거리" {
		t.Fatalf("ko-KR detail mismatch: %+v", dKo)
	}
	dEn2 := getDetail("en-US")
	if dEn2.Title != "Squid Game" || dEn2.Overview != "English overview" {
		t.Fatalf("en-US detail corrupted after ko-KR request: %+v", dEn2)
	}
}

func TestCatalogAPI_FailedEpisodeRefreshBackoffAndLocalOnlyPosterRefresh(t *testing.T) {
	posterBytes := makeAPITestJPEG(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	var searchCalls atomic.Int32
	var season2Added atomic.Bool
	var season2Fail atomic.Bool
	var season2Calls atomic.Int32

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/w342/squid.jpg" {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(posterBytes)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/search/multi":
			searchCalls.Add(1)
			_, _ = w.Write([]byte(`{
				"page": 1,
				"results": [
					{"id": 93405, "media_type": "tv", "name": "Squid Game", "original_name": "오징어 게임", "original_language": "ko", "first_air_date": "2021-09-17", "poster_path": "/squid.jpg"}
				]
			}`))
		case "/3/tv/93405":
			if !season2Added.Load() {
				_, _ = w.Write([]byte(`{
					"id": 93405,
					"name": "Squid Game",
					"original_name": "오징어 게임",
					"original_language": "ko",
					"status": "Returning Series",
					"number_of_seasons": 1,
					"number_of_episodes": 1,
					"first_air_date": "2021-09-17",
					"seasons": [{"id": 101, "season_number": 1, "name": "Season 1", "episode_count": 1}]
				}`))
			} else {
				_, _ = w.Write([]byte(`{
					"id": 93405,
					"name": "Squid Game",
					"original_name": "오징어 게임",
					"original_language": "ko",
					"status": "Returning Series",
					"number_of_seasons": 2,
					"number_of_episodes": 2,
					"first_air_date": "2021-09-17",
					"seasons": [
						{"id": 101, "season_number": 1, "name": "Season 1", "episode_count": 1},
						{"id": 102, "season_number": 2, "name": "Season 2", "episode_count": 1}
					]
				}`))
			}
		case "/3/tv/93405/season/1":
			_, _ = w.Write([]byte(`{
				"id": 101,
				"season_number": 1,
				"episodes": [{"id": 1001, "season_number": 1, "episode_number": 1, "name": "Red Light, Green Light", "air_date": "2021-09-17", "runtime": 60}]
			}`))
		case "/3/tv/93405/season/2":
			season2Calls.Add(1)
			if season2Fail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{
				"id": 102,
				"season_number": 2,
				"episodes": [{"id": 2001, "season_number": 2, "episode_number": 1, "name": "Bread and Lottery", "air_date": "2024-12-26", "runtime": 65}]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	client := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken:    "tok",
		BaseURL:      tmdbSrv.URL,
		ImageBaseURL: tmdbSrv.URL,
		Now:          func() time.Time { return now },
	})

	hydrationDone := make(chan error, 4)
	posterDone := make(chan struct{}, 2)

	var hydrator *tmdb.SeasonHydrator
	var prefetcher *tmdb.PosterPrefetcher
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.TMDBClient = client
		opts.Now = func() time.Time { return now }
		cache := tmdb.NewPosterCache(opts.PosterCacheDir, client, tmdb.DefaultMaxPosterBytes)
		opts.PosterCache = cache
		prefetcher = tmdb.NewPosterPrefetcher(tmdb.PosterPrefetcherOptions{
			DB:      opts.DB,
			Cache:   cache,
			Workers: 1,
			OnComplete: func(_, _ string, err error) {
				if err == nil {
					posterDone <- struct{}{}
				}
			},
		})
		prefetcher.Start(context.Background())
		opts.PosterPrefetcher = prefetcher

		hydrator = tmdb.NewSeasonHydrator(tmdb.SeasonHydratorOptions{
			DB:           opts.DB,
			Client:       client,
			Workers:      1,
			RetryBackoff: 30 * time.Second,
			Now:          func() time.Time { return now },
			OnComplete: func(_ string, err error) {
				hydrationDone <- err
			},
		})
		hydrator.Start(context.Background())
		opts.SeasonHydrator = hydrator
	})
	t.Cleanup(func() {
		prefetcher.Stop()
		hydrator.Stop()
	})

	cookie, _ := loginTestSession(t, srv, password)

	// 1. Initial search hits TMDB once and enqueues background poster prefetch.
	searchReq := newLocalRequest(http.MethodGet, "/api/search?q="+url.QueryEscape("Squid Game"), "")
	searchReq.AddCookie(cookie)
	searchRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(searchRec, searchReq)
	if searchRec.Code != http.StatusOK {
		t.Fatalf("GET /api/search status = %d", searchRec.Code)
	}
	var searchResp tmdb.SearchResponse
	_ = json.Unmarshal(searchRec.Body.Bytes(), &searchResp)
	titleID := searchResp.Results[0].ID

	// Wait for background poster prefetch, then call local_only=true and confirm
	// local poster_url is returned WITHOUT calling upstream /3/search/multi again.
	select {
	case <-posterDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for poster prefetch")
	}

	localReq := newLocalRequest(http.MethodGet, "/api/search?q="+url.QueryEscape("Squid Game")+"&local_only=true", "")
	localReq.AddCookie(cookie)
	localRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(localRec, localReq)
	if localRec.Code != http.StatusOK {
		t.Fatalf("GET /api/search?local_only=true status = %d", localRec.Code)
	}
	var localResp tmdb.SearchResponse
	_ = json.Unmarshal(localRec.Body.Bytes(), &localResp)
	if len(localResp.Results) != 1 || localResp.Results[0].PosterURL == nil || !strings.HasPrefix(*localResp.Results[0].PosterURL, "/api/posters/") {
		t.Fatalf("expected cached local poster_url from local_only search, got %+v", localResp.Results)
	}
	if searchCalls.Load() != 1 {
		t.Errorf("upstream /3/search/multi calls = %d, want 1 (local_only must not replay upstream)", searchCalls.Load())
	}

	// Verify ID-based GET /api/posters/status works for any title ID (even a remote-only
	// match whose alias wouldn't match a text query), requires auth (401 unauthenticated),
	// and makes zero upstream TMDB calls.
	unauthStatusReq := newLocalRequest(http.MethodGet, "/api/posters/status?ids="+url.QueryEscape(titleID), "")
	unauthStatusRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthStatusRec, unauthStatusReq)
	if unauthStatusRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/posters/status status = %d, want 401", unauthStatusRec.Code)
	}

	statusReq := newLocalRequest(http.MethodGet, "/api/posters/status?ids="+url.QueryEscape(titleID+",missing-id"), "")
	statusReq.AddCookie(cookie)
	statusRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET /api/posters/status status = %d, want 200 (body=%s)", statusRec.Code, statusRec.Body.String())
	}
	var statusResp tmdb.PosterStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("decode poster status: %v", err)
	}
	if len(statusResp.Posters) != 2 {
		t.Fatalf("got %d poster statuses, want 2", len(statusResp.Posters))
	}
	if statusResp.Posters[0].TitleID != titleID || statusResp.Posters[0].PosterURL == nil || !strings.HasPrefix(*statusResp.Posters[0].PosterURL, "/api/posters/") || statusResp.Posters[0].PosterPending {
		t.Errorf("unexpected poster status for %s: %+v", titleID, statusResp.Posters[0])
	}
	if statusResp.Posters[1].TitleID != "missing-id" || statusResp.Posters[1].PosterURL != nil || statusResp.Posters[1].PosterPending {
		t.Errorf("unexpected poster status for missing-id: %+v", statusResp.Posters[1])
	}
	if searchCalls.Load() != 1 {
		t.Errorf("upstream /3/search/multi calls = %d, want 1", searchCalls.Load())
	}

	getTitle := func() tmdb.TitleDetail {
		req := newLocalRequest(http.MethodGet, "/api/titles/"+titleID, "")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/titles/%s status = %d", titleID, rec.Code)
		}
		var d tmdb.TitleDetail
		_ = json.Unmarshal(rec.Body.Bytes(), &d)
		return d
	}

	// 2. Initial hydration succeeds for Season 1.
	_ = getTitle()
	if err := <-hydrationDone; err != nil {
		t.Fatalf("initial hydration failed: %v", err)
	}

	// 3. Advance 25h and add Season 2 with 500 failure.
	now = now.Add(25 * time.Hour)
	season2Added.Store(true)
	season2Fail.Store(true)

	_ = getTitle()
	if err := <-hydrationDone; err == nil {
		t.Fatal("expected season 2 hydration failure")
	}
	if season2Calls.Load() != 1 {
		t.Fatalf("season2Calls = %d, want 1", season2Calls.Load())
	}

	// Successive polls within 30s backoff must NOT re-enqueue, must show status="failed",
	// episodes_stale=true, and keep cached Season 1 episodes visible.
	for i := 0; i < 3; i++ {
		d := getTitle()
		if d.HydrationStatus != "failed" || !d.EpisodesStale {
			t.Fatalf("poll %d: hydration_status=%q episodes_stale=%v, want failed / true", i+1, d.HydrationStatus, d.EpisodesStale)
		}
		if len(d.Seasons) != 1 || len(d.Seasons[0].Episodes) != 1 {
			t.Fatalf("poll %d: cached Season 1 episodes missing: %+v", i+1, d.Seasons)
		}
	}
	if season2Calls.Load() != 1 {
		t.Errorf("season2Calls during backoff = %d, want 1 (backoff must gate retries)", season2Calls.Load())
	}

	// 4. Advance past 30s backoff and allow Season 2 to succeed -> next poll retries & completes.
	now = now.Add(35 * time.Second)
	season2Fail.Store(false)
	_ = getTitle()
	if err := <-hydrationDone; err != nil {
		t.Fatalf("post-backoff retry failed: %v", err)
	}
	finalDetail := getTitle()
	if finalDetail.HydrationStatus != "complete" || finalDetail.EpisodesStale || len(finalDetail.Seasons) != 2 {
		t.Fatalf("unexpected final detail after recovery: status=%q stale=%v seasons=%d", finalDetail.HydrationStatus, finalDetail.EpisodesStale, len(finalDetail.Seasons))
	}
}
