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
	catalog := NewCatalogService(CatalogServiceOptions{
		DB:              database,
		Client:          client,
		PosterCache:     posters,
		DefaultRegion:   "US",
		DefaultLanguage: "en-US",
	})

	ctx := context.Background()

	// Online searches populate SQLite aliases + local w342 poster cache.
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
		if resp.Results[0].PosterURL == nil || *resp.Results[0].PosterURL == "" {
			t.Errorf("online Search(%q) expected cached local poster_url", tc.query)
		}
	}

	// Simulate TMDB outage (503) -> stale-if-error fallback serves local FTS5 + short prefix hits.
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
