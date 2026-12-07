package tmdb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscover_MaxEpisodesEnrichesAfterSlowTierFailure(t *testing.T) {
	ctx := t.Context()
	database := openTestDB(t)
	if _, err := database.Write().ExecContext(ctx, `
		INSERT INTO subscriptions (id, name, billing_interval, started_on, plan_tier, created_at, updated_at) VALUES
			('paid', 'Synthetic paid plan', 'monthly', '2026-01-01', 'paid', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'),
			('free', 'Synthetic free plan', 'monthly', '2026-01-01', 'free', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO subscription_entitlements (subscription_id, provider_id, cost_weight) VALUES
			('paid', 'netflix', 1), ('free', 'rakuten-viki', 1);
	`); err != nil {
		t.Fatal(err)
	}

	const budget = 400 * time.Millisecond
	var freeRequests, detailRequests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/discover/tv":
			switch r.URL.Query().Get("with_watch_monetization_types") {
			case "flatrate|ads":
				_, _ = w.Write([]byte(`{"results":[{"id":9601,"name":"Synthetic Miniseries","popularity":100}]}`))
			case "free|ads":
				freeRequests.Add(1)
				time.Sleep(budget + 100*time.Millisecond)
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				t.Errorf("unexpected Discover query: %s", r.URL.RawQuery)
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/3/tv/9601":
			detailRequests.Add(1)
			_, _ = w.Write([]byte(`{
				"id":9601,"name":"Synthetic Miniseries","number_of_episodes":6,
				"watch/providers":{"results":{"US":{"flatrate":[{"provider_id":8,"provider_name":"Netflix"}]}}}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	catalog := NewCatalogService(CatalogServiceOptions{
		DB:                      database,
		Client:                  NewClient(ClientOptions{ReadToken: "test-token", BaseURL: upstream.URL}),
		DefaultRegion:           "US",
		ColdEpisodeEnrichBudget: budget,
	})

	out, err := catalog.Discover(ctx, DiscoverQuery{MediaType: "tv", MaxEpisodes: 8, Today: "2026-12-01"})
	if err != nil {
		t.Fatal(err)
	}
	if free, details := freeRequests.Load(), detailRequests.Load(); free != 1 || details != 1 {
		t.Errorf("free-tier and episode-details requests = (%d, %d), want (1, 1)", free, details)
	}
	if out.Offline || out.Warning != nil || len(out.Results) != 1 {
		t.Fatalf("Discover response = %+v, want one confirmed result from the successful paid tier", out)
	}
	result := out.Results[0]
	if result.Title != "Synthetic Miniseries" || result.Source != "tmdb" || result.EpisodeCount == nil || *result.EpisodeCount != 6 {
		t.Errorf("result = %+v, want Synthetic Miniseries with 6 episodes from TMDB", result)
	}
}

func TestCatalogSearchBilingualShortAndOfflineFallback(t *testing.T) {
	database := openTestDB(t)
	posterJPG := makeTestJPEG(t, 12, 18)
	var failTMDB atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/w342/squid.jpg" || r.URL.Path == "/w342/kingdom.jpg" || r.URL.Path == "/w342/up.jpg" {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(posterJPG)
			return
		}
		if failTMDB.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/3/search/multi" {
			q := r.URL.Query().Get("query")
			switch q {
			case "Squid Game", "오징어 게임":
				_, _ = w.Write([]byte(`{
					"page": 1,
					"results": [
						{"id": 93405, "media_type": "tv", "name": "Squid Game", "original_name": "오징어 게임", "original_language": "ko", "first_air_date": "2021-09-17", "poster_path": "/squid.jpg"},
						{"id": 123, "media_type": "person", "name": "Lee Jung-jae"}
					]
				}`))
			case "킹덤", "Kingdom":
				_, _ = w.Write([]byte(`{
					"page": 1,
					"results": [
						{"id": 70593, "media_type": "tv", "name": "Kingdom", "original_name": "킹덤", "original_language": "ko", "first_air_date": "2019-01-25", "poster_path": "/kingdom.jpg"}
					]
				}`))
			case "Up":
				_, _ = w.Write([]byte(`{
					"page": 1,
					"results": [
						{"id": 14160, "media_type": "movie", "title": "Up", "original_title": "Up", "original_language": "en", "release_date": "2009-05-29", "poster_path": "/up.jpg"}
					]
				}`))
			default:
				_, _ = w.Write([]byte(`{"page": 1, "results": []}`))
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	client := NewClient(ClientOptions{
		ReadToken:    "tok",
		BaseURL:      srv.URL,
		ImageBaseURL: srv.URL,
	})
	posters := NewPosterCache(filepath.Join(t.TempDir(), "posters"), client, DefaultMaxPosterBytes)
	posterDone := make(chan string, 10)
	prefetcher := NewPosterPrefetcher(PosterPrefetcherOptions{
		DB:      database,
		Cache:   posters,
		Workers: 2,
		OnComplete: func(titleID, filename string, err error) {
			if err == nil && filename != "" {
				posterDone <- titleID
			}
		},
	})
	prefetcher.Start(context.Background())
	defer prefetcher.Stop()

	catalog := NewCatalogService(CatalogServiceOptions{
		DB:               database,
		Client:           client,
		PosterCache:      posters,
		PosterPrefetcher: prefetcher,
		DefaultRegion:    "US",
		DefaultLanguage:  "en-US",
	})

	ctx := context.Background()

	// Online searches populate SQLite aliases and enqueue async w342 poster prefetching.
	for _, tc := range []struct {
		query     string
		wantTitle string
	}{
		{"Squid Game", "Squid Game"},
		{"킹덤", "Kingdom"},
		{"Up", "Up"},
	} {
		resp, err := catalog.Search(ctx, tc.query, "", "", 10)
		if err != nil {
			t.Fatalf("online Search(%q) error: %v", tc.query, err)
		}
		if resp.Offline || resp.Stale {
			t.Errorf("online Search(%q) unexpected offline=%v stale=%v", tc.query, resp.Offline, resp.Stale)
		}
		if len(resp.Results) == 0 || resp.Results[0].Title != tc.wantTitle {
			t.Fatalf("online Search(%q) results = %+v, want %q", tc.query, resp.Results, tc.wantTitle)
		}
	}

	// Wait for the 3 async poster prefetches to complete, then confirm cached poster_url is served.
	for i := 0; i < 3; i++ {
		select {
		case <-posterDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for async poster prefetch %d/3", i+1)
		}
	}

	// Simulate TMDB outage (503) -> stale-if-error fallback serves local FTS5 + short prefix hits
	// along with the asynchronously cached local /api/posters/... URLs.
	failTMDB.Store(true)
	for _, tc := range []struct {
		query     string
		wantTitle string
	}{
		{"Squid Game", "Squid Game"},
		{"오징어 게임", "Squid Game"},
		{"킹덤", "Kingdom"},
		{"Up", "Up"},
	} {
		resp, err := catalog.Search(ctx, tc.query, "", "", 10)
		if err != nil {
			t.Fatalf("offline fallback Search(%q) error: %v", tc.query, err)
		}
		if !resp.Offline || !resp.Stale || resp.Warning == nil {
			t.Errorf("offline fallback Search(%q) expected offline=true stale=true warning!=nil", tc.query)
		}
		if len(resp.Results) == 0 || resp.Results[0].Title != tc.wantTitle {
			t.Fatalf("offline fallback Search(%q) results = %+v, want %q", tc.query, resp.Results, tc.wantTitle)
		}
		if resp.Results[0].PosterURL == nil || *resp.Results[0].PosterURL == "" {
			t.Errorf("offline fallback Search(%q) expected cached local poster_url", tc.query)
		}
	}
}

func TestCatalogTTLsAndHTTPSAvailabilityValidation(t *testing.T) {
	database := openTestDB(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	var ongoingHits atomic.Int32
	var movieHits atomic.Int32
	var movieWatchProviderHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/tv/500":
			ongoingHits.Add(1)
			_, _ = w.Write([]byte(`{
				"id": 500,
				"name": "Ongoing Show",
				"original_name": "Ongoing Show",
				"original_language": "en",
				"status": "Returning Series",
				"number_of_seasons": 1,
				"first_air_date": "2024-01-01",
				"overview": "Still airing.",
				"genres": [{"id": 18, "name": "Drama"}],
				"watch/providers": {
					"results": {
						"US": {
							"link": "javascript:alert(1)",
							"flatrate": [{"provider_id": 8, "provider_name": "Netflix"}]
						}
					}
				}
			}`))
		case "/3/movie/600":
			movieHits.Add(1)
			_, _ = w.Write([]byte(`{
				"id": 600,
				"title": "Ended Classic",
				"original_title": "Ended Classic",
				"original_language": "en",
				"release_date": "2009-05-29",
				"runtime": 96,
				"overview": "A classic movie.",
				"genres": [{"id": 16, "name": "Animation"}],
				"watch/providers": {
					"results": {
						"US": {
							"link": "https://www.themoviedb.org/movie/600/watch?locale=US",
							"flatrate": [{"provider_id": 337, "provider_name": "Disney Plus"}],
							"rent": [{"provider_id": 2, "provider_name": "Apple TV"}]
						}
					}
				}
			}`))
		case "/3/movie/600/watch/providers":
			movieWatchProviderHits.Add(1)
			_, _ = w.Write([]byte(`{
				"id": 600,
				"results": {
					"US": {
						"link": "https://www.themoviedb.org/movie/600/watch?locale=US",
						"flatrate": [{"provider_id": 337, "provider_name": "Disney Plus"}]
					}
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(ClientOptions{
		ReadToken: "tok",
		BaseURL:   srv.URL,
		Now:       func() time.Time { return now },
	})
	catalog := NewCatalogService(CatalogServiceOptions{
		DB:              database,
		Client:          client,
		DefaultRegion:   "US",
		DefaultLanguage: "en-US",
		Now:             func() time.Time { return now },
	})

	ctx := context.Background()

	// 1. Ongoing TV: fetched initially; javascript: link must be stripped!
	tvDetail, err := catalog.GetTitleByTMDB(ctx, "tv", 500, "US", "en-US")
	if err != nil {
		t.Fatalf("GetTitleByTMDB(tv/500) error: %v", err)
	}
	if ongoingHits.Load() != 1 {
		t.Fatalf("ongoingHits = %d, want 1", ongoingHits.Load())
	}
	if len(tvDetail.Availability) != 1 {
		t.Fatalf("expected 1 availability offer, got %d", len(tvDetail.Availability))
	}
	if tvDetail.Availability[0].SourceLink != nil {
		t.Errorf("non-https source_link was not stripped: %q", *tvDetail.Availability[0].SourceLink)
	}

	// At +23h: still fresh, zero additional TMDB calls.
	now = now.Add(23 * time.Hour)
	if _, err := catalog.GetTitleDetails(ctx, tvDetail.ID, "US", "en-US"); err != nil {
		t.Fatalf("GetTitleDetails(+23h) error: %v", err)
	}
	if ongoingHits.Load() != 1 {
		t.Errorf("ongoingHits at +23h = %d, want 1 (should stay cached)", ongoingHits.Load())
	}

	// At +25h: past 24h TTL -> refreshes from TMDB.
	now = now.Add(2 * time.Hour)
	if _, err := catalog.GetTitleDetails(ctx, tvDetail.ID, "US", "en-US"); err != nil {
		t.Fatalf("GetTitleDetails(+25h) error: %v", err)
	}
	if ongoingHits.Load() != 2 {
		t.Errorf("ongoingHits at +25h = %d, want 2 (should refresh after 24h)", ongoingHits.Load())
	}

	// 2. Movie: valid https:// link is preserved.
	movieDetail, err := catalog.GetTitleByTMDB(ctx, "movie", 600, "US", "en-US")
	if err != nil {
		t.Fatalf("GetTitleByTMDB(movie/600) error: %v", err)
	}
	if movieHits.Load() != 1 {
		t.Fatalf("movieHits = %d, want 1", movieHits.Load())
	}
	if len(movieDetail.Availability) != 2 {
		t.Fatalf("expected 2 availability offers, got %d", len(movieDetail.Availability))
	}
	for _, av := range movieDetail.Availability {
		if av.SourceLink == nil || *av.SourceLink != "https://www.themoviedb.org/movie/600/watch?locale=US" {
			t.Errorf("unexpected https source_link: %v", av.SourceLink)
		}
	}

	// At +6d: movie metadata is still within 7d TTL (no /3/movie/600 call),
	// while availability refreshes via /3/movie/600/watch/providers (24h TTL).
	now = now.Add(6 * 24 * time.Hour)
	if _, err := catalog.GetTitleDetails(ctx, movieDetail.ID, "US", "en-US"); err != nil {
		t.Fatalf("GetTitleDetails(+6d) error: %v", err)
	}
	if movieHits.Load() != 1 {
		t.Errorf("movieHits at +6d = %d, want 1 (metadata TTL is 7d)", movieHits.Load())
	}
	if movieWatchProviderHits.Load() != 1 {
		t.Errorf("movieWatchProviderHits at +6d = %d, want 1 (availability TTL is 24h)", movieWatchProviderHits.Load())
	}

	// At +8d: past 7d metadata TTL -> refreshes full movie metadata via /3/movie/600.
	now = now.Add(2 * 24 * time.Hour)
	if _, err := catalog.GetTitleDetails(ctx, movieDetail.ID, "US", "en-US"); err != nil {
		t.Fatalf("GetTitleDetails(+8d) error: %v", err)
	}
	if movieHits.Load() != 2 {
		t.Errorf("movieHits at +8d = %d, want 2 (should refresh full metadata after 7d)", movieHits.Load())
	}

	// Verify MetadataTTL helper directly for 7d vs 24h.
	if got := MetadataTTL("movie", ""); got != 7*24*time.Hour {
		t.Errorf("movie MetadataTTL = %v, want 7d", got)
	}
	if got := MetadataTTL("tv", "ended"); got != 7*24*time.Hour {
		t.Errorf("ended tv MetadataTTL = %v, want 7d", got)
	}
	if got := MetadataTTL("tv", "returning"); got != 24*time.Hour {
		t.Errorf("returning tv MetadataTTL = %v, want 24h", got)
	}
}

func TestCatalogSearchNonBlockingWhenImageHostHangs(t *testing.T) {
	database := openTestDB(t)

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/3/search/multi" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"page": 1,
				"results": [
					{"id": 93405, "media_type": "tv", "name": "Squid Game", "original_name": "오징어 게임", "original_language": "ko", "first_air_date": "2021-09-17", "poster_path": "/slow.jpg"}
				]
			}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer apiSrv.Close()

	// Unresponsive image host that hangs until the request context is cancelled.
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer imgSrv.Close()

	client := NewClient(ClientOptions{
		ReadToken:      "tok",
		BaseURL:        apiSrv.URL,
		ImageBaseURL:   imgSrv.URL,
		RequestTimeout: 5 * time.Second,
	})
	posters := NewPosterCache(filepath.Join(t.TempDir(), "posters"), client, DefaultMaxPosterBytes)
	prefetcher := NewPosterPrefetcher(PosterPrefetcherOptions{
		DB:      database,
		Cache:   posters,
		Workers: 1,
	})
	prefetcher.Start(context.Background())
	defer prefetcher.Stop()

	catalog := NewCatalogService(CatalogServiceOptions{
		DB:               database,
		Client:           client,
		PosterCache:      posters,
		PosterPrefetcher: prefetcher,
		DefaultRegion:    "US",
		DefaultLanguage:  "en-US",
	})

	start := time.Now()
	resp, err := catalog.Search(context.Background(), "Squid Game", "US", "en-US", 10)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Search() error: %v", err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Title != "Squid Game" {
		t.Fatalf("unexpected search results: %+v", resp.Results)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("Search() took %v, expected prompt return despite hanging image host", elapsed)
	}
}

func TestCatalogRetryAfterExceedsBudgetServesStaleFallback(t *testing.T) {
	database := openTestDB(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var rateLimit atomic.Bool
	var attempts atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if rateLimit.Load() {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": 777,
			"name": "Cached Show",
			"original_name": "Cached Show",
			"original_language": "en",
			"status": "Returning Series",
			"number_of_seasons": 1,
			"first_air_date": "2024-01-01",
			"overview": "Cached overview."
		}`))
	}))
	defer srv.Close()

	client := NewClient(ClientOptions{
		ReadToken:     "tok",
		BaseURL:       srv.URL,
		MaxRetries:    2,
		MaxRetryAfter: 10 * time.Second,
		Now:           func() time.Time { return now },
	})
	catalog := NewCatalogService(CatalogServiceOptions{
		DB:              database,
		Client:          client,
		DefaultRegion:   "US",
		DefaultLanguage: "en-US",
		Now:             func() time.Time { return now },
	})

	initial, err := catalog.GetTitleByTMDB(context.Background(), "tv", 777, "US", "en-US")
	if err != nil {
		t.Fatalf("initial GetTitleByTMDB() error: %v", err)
	}

	// Advance past 24h TTL and return 429 Retry-After: 120 -> must fail fast with 1 attempt
	// and serve stale cached data immediately.
	now = now.Add(25 * time.Hour)
	rateLimit.Store(true)
	attempts.Store(0)

	start := time.Now()
	staleDetail, err := catalog.GetTitleDetails(context.Background(), initial.ID, "US", "en-US")
	if err != nil {
		t.Fatalf("stale fallback GetTitleDetails() error: %v", err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("stale fallback stalled for %v", time.Since(start))
	}
	if attempts.Load() != 1 {
		t.Errorf("upstream attempts = %d, want 1 (no early retry)", attempts.Load())
	}
	if !staleDetail.Stale || !staleDetail.Offline || staleDetail.Title != "Cached Show" {
		t.Errorf("unexpected stale detail: stale=%v offline=%v title=%q", staleDetail.Stale, staleDetail.Offline, staleDetail.Title)
	}
}

func TestCatalogTitleDetailsLanguageIsolation(t *testing.T) {
	database := openTestDB(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	var enHits atomic.Int32
	var koHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/3/tv/93405" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		lang := r.URL.Query().Get("language")
		if lang == "ko-KR" {
			koHits.Add(1)
			_, _ = w.Write([]byte(`{
				"id": 93405,
				"name": "오징어 게임",
				"original_name": "오징어 게임",
				"original_language": "ko",
				"overview": "빚에 쫓기는 참가자들이 생존 게임에 참여합니다.",
				"tagline": "456억 원의 상금",
				"status": "Ended",
				"number_of_seasons": 2,
				"first_air_date": "2021-09-17",
				"genres": [{"id": 18, "name": "드라마"}]
			}`))
			return
		}
		enHits.Add(1)
		_, _ = w.Write([]byte(`{
			"id": 93405,
			"name": "Squid Game",
			"original_name": "오징어 게임",
			"original_language": "ko",
			"overview": "Cash-strapped players compete in deadly children's games.",
			"tagline": "45.6 billion won is child's play.",
			"status": "Ended",
			"number_of_seasons": 2,
			"first_air_date": "2021-09-17",
			"genres": [{"id": 18, "name": "Drama"}]
		}`))
	}))
	defer srv.Close()

	client := NewClient(ClientOptions{
		ReadToken: "tok",
		BaseURL:   srv.URL,
		Now:       func() time.Time { return now },
	})
	catalog := NewCatalogService(CatalogServiceOptions{
		DB:              database,
		Client:          client,
		DefaultRegion:   "US",
		DefaultLanguage: "en-US",
		Now:             func() time.Time { return now },
	})

	ctx := context.Background()

	// 1. Fetch in en-US.
	enDetail, err := catalog.GetTitleByTMDB(ctx, "tv", 93405, "US", "en-US")
	if err != nil {
		t.Fatalf("GetTitleByTMDB(en-US) error: %v", err)
	}
	if enDetail.Title != "Squid Game" || enDetail.Overview != "Cash-strapped players compete in deadly children's games." || len(enDetail.Genres) != 1 || enDetail.Genres[0] != "Drama" {
		t.Fatalf("unexpected en-US detail: %+v", enDetail)
	}

	// 2. Fetch same title in ko-KR -> must fetch ko-KR and return Korean fields without overwriting en-US.
	koDetail, err := catalog.GetTitleDetails(ctx, enDetail.ID, "US", "ko-KR")
	if err != nil {
		t.Fatalf("GetTitleDetails(ko-KR) error: %v", err)
	}
	if koDetail.Title != "오징어 게임" || koDetail.Overview != "빚에 쫓기는 참가자들이 생존 게임에 참여합니다." || len(koDetail.Genres) != 1 || koDetail.Genres[0] != "드라마" {
		t.Fatalf("unexpected ko-KR detail: %+v", koDetail)
	}

	// 3. Re-fetch in en-US -> served from fresh canonical en-US cache (0 new TMDB calls), intact!
	enAgain, err := catalog.GetTitleDetails(ctx, enDetail.ID, "US", "en-US")
	if err != nil {
		t.Fatalf("second GetTitleDetails(en-US) error: %v", err)
	}
	if enAgain.Title != "Squid Game" || enAgain.Overview != "Cash-strapped players compete in deadly children's games." || len(enAgain.Genres) != 1 || enAgain.Genres[0] != "Drama" {
		t.Fatalf("en-US detail was corrupted by ko-KR request: %+v", enAgain)
	}

	// 4. Re-fetch in ko-KR -> served from fresh ko-KR localization cache (0 new TMDB calls), intact!
	koAgain, err := catalog.GetTitleDetails(ctx, enDetail.ID, "US", "ko-KR")
	if err != nil {
		t.Fatalf("second GetTitleDetails(ko-KR) error: %v", err)
	}
	if koAgain.Title != "오징어 게임" || koAgain.Overview != "빚에 쫓기는 참가자들이 생존 게임에 참여합니다." {
		t.Fatalf("ko-KR cached detail mismatch: %+v", koAgain)
	}

	if enHits.Load() != 1 || koHits.Load() != 1 {
		t.Errorf("TMDB hits en=%d ko=%d, want en=1 ko=1", enHits.Load(), koHits.Load())
	}
}

func TestCatalogTVRehydrationOnSeasonChangeAndPartialFailure(t *testing.T) {
	database := openTestDB(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	var season2Added atomic.Bool
	var season2Fail atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/tv/93405":
			if !season2Added.Load() {
				_, _ = w.Write([]byte(`{
					"id": 93405,
					"name": "Squid Game",
					"original_name": "오징어 게임",
					"original_language": "ko",
					"status": "Returning Series",
					"number_of_seasons": 1,
					"number_of_episodes": 2,
					"first_air_date": "2021-09-17",
					"seasons": [
						{"id": 101, "season_number": 1, "name": "Season 1", "episode_count": 2}
					]
				}`))
			} else {
				_, _ = w.Write([]byte(`{
					"id": 93405,
					"name": "Squid Game",
					"original_name": "오징어 게임",
					"original_language": "ko",
					"status": "Returning Series",
					"number_of_seasons": 2,
					"number_of_episodes": 3,
					"first_air_date": "2021-09-17",
					"seasons": [
						{"id": 101, "season_number": 1, "name": "Season 1", "episode_count": 2},
						{"id": 102, "season_number": 2, "name": "Season 2", "episode_count": 1}
					]
				}`))
			}
		case "/3/tv/93405/season/1":
			_, _ = w.Write([]byte(`{
				"id": 101,
				"season_number": 1,
				"episodes": [
					{"id": 1001, "season_number": 1, "episode_number": 1, "name": "Red Light, Green Light", "air_date": "2021-09-17", "runtime": 60},
					{"id": 1002, "season_number": 1, "episode_number": 2, "name": "Hell", "air_date": "2021-09-17", "runtime": 63}
				]
			}`))
		case "/3/tv/93405/season/2":
			if season2Fail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{
				"id": 102,
				"season_number": 2,
				"episodes": [
					{"id": 2001, "season_number": 2, "episode_number": 1, "name": "Bread and Lottery", "air_date": "2024-12-26", "runtime": 65}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(ClientOptions{
		ReadToken: "tok",
		BaseURL:   srv.URL,
		Now:       func() time.Time { return now },
	})

	hydrationDone := make(chan error, 4)
	hydrator := NewSeasonHydrator(SeasonHydratorOptions{
		DB:      database,
		Client:  client,
		Workers: 1,
		Now:     func() time.Time { return now },
		OnComplete: func(_ string, err error) {
			hydrationDone <- err
		},
	})
	hydrator.Start(context.Background())
	defer hydrator.Stop()

	catalog := NewCatalogService(CatalogServiceOptions{
		DB:              database,
		Client:          client,
		Hydrator:        hydrator,
		DefaultRegion:   "US",
		DefaultLanguage: "en-US",
		Now:             func() time.Time { return now },
	})

	ctx := context.Background()

	// 1. Initial fetch + Season 1 hydration.
	detail1, err := catalog.GetTitleByTMDB(ctx, "tv", 93405, "US", "en-US")
	if err != nil {
		t.Fatalf("initial GetTitleByTMDB error: %v", err)
	}
	select {
	case err := <-hydrationDone:
		if err != nil {
			t.Fatalf("initial hydration failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial hydration")
	}

	hydrated1, err := catalog.GetTitleDetails(ctx, detail1.ID, "US", "en-US")
	if err != nil {
		t.Fatalf("GetTitleDetails after initial hydration: %v", err)
	}
	if len(hydrated1.Seasons) != 1 || len(hydrated1.Seasons[0].Episodes) != 2 || hydrated1.EpisodesFetchedAt == nil {
		t.Fatalf("unexpected initial hydrated state: %+v", hydrated1)
	}
	initialEpisodesFetchedAt := *hydrated1.EpisodesFetchedAt

	// 2. Upstream adds Season 2 and 25h elapses, but Season 2 fetch fails partway (500):
	// existing Season 1 episodes and initial episodes_fetched_at must be retained!
	now = now.Add(25 * time.Hour)
	season2Added.Store(true)
	season2Fail.Store(true)

	if _, err := catalog.GetTitleDetails(ctx, detail1.ID, "US", "en-US"); err != nil {
		t.Fatalf("GetTitleDetails on season 2 addition: %v", err)
	}
	select {
	case err := <-hydrationDone:
		if err == nil {
			t.Fatal("expected partial refresh error when season 2 returns 500")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for failed re-hydration")
	}

	// Verify existing Season 1 episodes & original episodes_fetched_at are still intact.
	titleAfterFail, err := database.ReadQueries().GetMediaTitle(ctx, detail1.ID)
	if err != nil {
		t.Fatalf("GetMediaTitle after failed refresh: %v", err)
	}
	if titleAfterFail.EpisodesFetchedAt.String != initialEpisodesFetchedAt {
		t.Errorf("episodes_fetched_at changed on partial failure: got %q, want %q", titleAfterFail.EpisodesFetchedAt.String, initialEpisodesFetchedAt)
	}
	epsAfterFail, err := database.ReadQueries().ListEpisodesByTitle(ctx, detail1.ID)
	if err != nil {
		t.Fatalf("ListEpisodesByTitle after failed refresh: %v", err)
	}
	if len(epsAfterFail) != 2 {
		t.Fatalf("expected 2 retained Season 1 episodes after partial failure, got %d", len(epsAfterFail))
	}

	// 3. Verify failed status + backoff: within the 30s backoff window, repeated
	// GetTitleDetails calls must NOT re-enqueue the failing job and must report
	// hydration_status == "failed", episodes_stale == true, with cached episodes visible.
	failedDetail, err := catalog.GetTitleDetails(ctx, detail1.ID, "US", "en-US")
	if err != nil {
		t.Fatalf("GetTitleDetails during backoff: %v", err)
	}
	if failedDetail.HydrationStatus != "failed" || !failedDetail.EpisodesStale {
		t.Errorf("got hydration_status=%q episodes_stale=%v, want failed / true", failedDetail.HydrationStatus, failedDetail.EpisodesStale)
	}
	if len(failedDetail.Seasons) != 1 || len(failedDetail.Seasons[0].Episodes) != 2 {
		t.Errorf("cached Season 1 episodes should stay visible on failed refresh, got %+v", failedDetail.Seasons)
	}
	select {
	case <-hydrationDone:
		t.Fatal("hydration was re-enqueued inside the failure backoff window")
	case <-time.After(60 * time.Millisecond):
	}

	// 4. Advance clock past backoff window and let Season 2 succeed -> re-hydration
	// stores all 3 episodes across Seasons 1 & 2 and updates episodes_fetched_at atomically!
	now = now.Add(35 * time.Second)
	season2Fail.Store(false)
	if _, err := catalog.GetTitleDetails(ctx, detail1.ID, "US", "en-US"); err != nil {
		t.Fatalf("GetTitleDetails retry after backoff: %v", err)
	}
	select {
	case err := <-hydrationDone:
		if err != nil {
			t.Fatalf("retry re-hydration failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for successful re-hydration")
	}

	hydrated2, err := catalog.GetTitleDetails(ctx, detail1.ID, "US", "en-US")
	if err != nil {
		t.Fatalf("GetTitleDetails after Season 2 hydration: %v", err)
	}
	if len(hydrated2.Seasons) != 2 || len(hydrated2.Seasons[0].Episodes) != 2 || len(hydrated2.Seasons[1].Episodes) != 1 {
		t.Fatalf("expected 2 seasons (2 + 1 episodes), got %+v", hydrated2.Seasons)
	}
	if hydrated2.HydrationStatus != "complete" || hydrated2.EpisodesStale {
		t.Errorf("got hydration_status=%q episodes_stale=%v, want complete / false", hydrated2.HydrationStatus, hydrated2.EpisodesStale)
	}
	if hydrated2.EpisodesFetchedAt == nil || *hydrated2.EpisodesFetchedAt != now.Format(time.RFC3339) {
		t.Errorf("episodes_fetched_at = %v, want %s", hydrated2.EpisodesFetchedAt, now.Format(time.RFC3339))
	}
}
