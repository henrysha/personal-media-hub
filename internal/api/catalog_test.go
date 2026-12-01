package api

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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

	// 1. Authenticated search returns merged hit with local /api/posters/... URL.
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
	if searchResp.Results[0].PosterURL == nil || !strings.HasPrefix(*searchResp.Results[0].PosterURL, "/api/posters/") {
		t.Fatalf("expected local /api/posters/... URL, got %v", searchResp.Results[0].PosterURL)
	}
	titleID := searchResp.Results[0].ID
	posterURL := *searchResp.Results[0].PosterURL

	// 2. Authenticated GET /api/posters/{file} serves image bytes with nosniff header.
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

	// 3. Unauthenticated GET /api/posters/{file} must return 401.
	unauthPosterReq := newLocalRequest(http.MethodGet, posterURL, "")
	unauthPosterRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthPosterRec, unauthPosterReq)
	if unauthPosterRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET %s status = %d, want 401", posterURL, unauthPosterRec.Code)
	}

	// 4. Path traversal attempts on /api/posters/ must be rejected (400).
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

	// 5. GET /api/titles/{id} returns full details, availability, attribution, and triggers async hydration.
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
	if detail.Attribution.TMDBNotice == "" || detail.Attribution.JustWatchNotice == "" {
		t.Errorf("missing attribution notices: %+v", detail.Attribution)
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
