package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/tmdb"
)

func TestDiscoverAPI_EntitledFilteringAddonsRentBuyStaleAndSubscriptionUpdates(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)

	var seenTMDBProviders []string
	var seenMonetization []string
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/discover/movie", "/3/discover/tv":
			seenTMDBProviders = append(seenTMDBProviders, r.URL.Query().Get("with_watch_providers"))
			seenMonetization = append(seenMonetization, r.URL.Query().Get("with_watch_monetization_types"))
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/3/discover/movie" {
				_, _ = w.Write([]byte(`{"page":1,"results":[{"id":5501,"title":"TMDB Entitled Movie","original_title":"TMDB Entitled Movie","original_language":"en","release_date":"2025-05-01","vote_average":8.1,"vote_count":420,"popularity":88.5,"genre_ids":[878,53]}],"total_pages":1,"total_results":1}`))
			} else {
				_, _ = w.Write([]byte(`{"page":1,"results":[],"total_pages":1,"total_results":0}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken:    "test-token",
		BaseURL:      tmdbSrv.URL,
		ImageBaseURL: tmdbSrv.URL,
		Now:          func() time.Time { return now },
	})

	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.TMDBClient = tmdbClient
		opts.PosterCacheDir = filepath.Join(t.TempDir(), "posters")
		opts.DefaultRegion = "US"
		opts.DefaultLanguage = "en-US"
		opts.Now = func() time.Time { return now }
	})
	defer srv.Close()

	cookie, csrf := loginTestSession(t, srv, password)
	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Seed local catalog titles and regional availability directly in SQLite:
	// 1. title-netflix-fresh: fresh flatrate on canonical "netflix" (8), movie, Korean, Sci-Fi, 110 min
	// 2. title-netflix-legacy-stale: STALE (expires_at == now) ads on legacy Phase 1 "tmdb-1796" (reconciles to netflix!)
	// 3. title-max-addon: flatrate on Max Amazon Channel (1825, addon_channel, include_by_default = 0)
	// 4. title-rent-only: rent/buy ONLY on netflix (must NEVER qualify as entitled streaming!)
	// 5. title-disney-series: ended TV series with 6 episodes on disney-plus (not subscribed initially)
	ctx := context.Background()
	freshExp := now.Add(12 * time.Hour).Format(time.RFC3339)
	staleExp := now.Format(time.RFC3339) // expiry <= now is stale
	obs := now.Add(-2 * time.Hour).Format(time.RFC3339)

	err := srv.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		// Ensure legacy tmdb-1796 provider row exists for FK.
		if _, err := q.UpsertProvider(ctx, sqlc.UpsertProviderParams{
			ID: "tmdb-1796", DisplayName: "Netflix Standard with Ads", HomeUrl: "https://www.themoviedb.org", IsActive: 1,
		}); err != nil {
			return err
		}

		seedTitle := func(id, typ string, tmdbID int64, title, lang string, year, runtime int64, seriesStatus string, genres []string, epCount int) error {
			metaBytes, _ := json.Marshal(tmdb.TitleMetadata{
				Overview:     title + " overview",
				Genres:       genres,
				VoteAverage:  8.0,
				VoteCount:    300,
				Popularity:   50,
				EpisodeCount: epCount,
			})
			var st sql.NullString
			if seriesStatus != "" {
				st = sql.NullString{String: seriesStatus, Valid: true}
			}
			_, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID:               id,
				Type:             typ,
				TmdbID:           sql.NullInt64{Int64: tmdbID, Valid: true},
				Title:            title,
				OriginalTitle:    title,
				OriginalLanguage: lang,
				ReleaseYear:      sql.NullInt64{Int64: year, Valid: true},
				RuntimeMinutes:   sql.NullInt64{Int64: runtime, Valid: true},
				SeriesStatus:     st,
				MetadataJson:     string(metaBytes),
				FetchedAt:        obs,
			})
			return err
		}

		if err := seedTitle("title-netflix-fresh", "movie", 101, "Seoul Signal", "ko", 2024, 110, "", []string{"Sci-Fi", "Thriller"}, 0); err != nil {
			return err
		}
		if err := seedTitle("title-netflix-legacy-stale", "movie", 102, "Legacy Ad Movie", "en", 2023, 95, "", []string{"Drama"}, 0); err != nil {
			return err
		}
		if err := seedTitle("title-max-addon", "movie", 103, "Addon Channel Movie", "en", 2024, 100, "", []string{"Drama"}, 0); err != nil {
			return err
		}
		if err := seedTitle("title-rent-only", "movie", 104, "Rent Only Movie", "en", 2024, 105, "", []string{"Action"}, 0); err != nil {
			return err
		}
		if err := seedTitle("title-disney-series", "tv", 105, "Short Ended Series", "en", 2022, 45, "ended", []string{"Sci-Fi"}, 6); err != nil {
			return err
		}

		seedAvail := func(id, titleID, providerID string, tmdbPID int64, offerType, link, expiresAt string) error {
			var src sql.NullString
			if link != "" {
				src = sql.NullString{String: link, Valid: true}
			}
			_, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
				ID: id, TitleID: titleID, ProviderID: providerID, TmdbProviderID: tmdbPID,
				Region: "US", OfferType: offerType, SourceLink: src, ObservedAt: obs, ExpiresAt: expiresAt,
			})
			return err
		}

		if err := seedAvail("av-1", "title-netflix-fresh", "netflix", 8, "flatrate", "https://www.themoviedb.org/movie/101/watch", freshExp); err != nil {
			return err
		}
		if err := seedAvail("av-2", "title-netflix-legacy-stale", "tmdb-1796", 1796, "ads", "https://www.themoviedb.org/movie/102/watch", staleExp); err != nil {
			return err
		}
		if err := seedAvail("av-3", "title-max-addon", "max", 1825, "flatrate", "https://www.themoviedb.org/movie/103/watch", freshExp); err != nil {
			return err
		}
		if err := seedAvail("av-4", "title-rent-only", "netflix", 8, "rent", "https://www.themoviedb.org/movie/104/watch", freshExp); err != nil {
			return err
		}
		if err := seedAvail("av-5", "title-disney-series", "disney-plus", 337, "flatrate", "https://www.themoviedb.org/tv/105/watch", freshExp); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed catalog: %v", err)
	}

	// Subscribe to Netflix and Max (standard, NOT addon_channel).
	rec := doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Netflix + Max",
		"billing_interval":"monthly",
		"started_on":"2026-01-01",
		"price_periods":[{"currency":"USD","amount_minor":2599,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"netflix"},{"provider_id":"max"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create subscription status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}

	// 1. GET /api/discover defaults to entitled_only=true when active subscriptions exist.
	rec = doAuth(http.MethodGet, "/api/discover", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/discover status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var disc tmdb.DiscoverCatalogResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &disc); err != nil {
		t.Fatalf("decode discover: %v", err)
	}
	if !disc.EntitledOnly {
		t.Error("expected entitled_only=true by default when active subscriptions exist")
	}

	// Verify TMDB /3/discover received Netflix (8, 1796) + Max Standard (1899), NOT Max addon_channel (1825)!
	if len(seenTMDBProviders) == 0 {
		t.Fatal("expected mocked TMDB /3/discover to be called")
	}
	if seenTMDBProviders[0] != "8|1796|1899" {
		t.Errorf("TMDB with_watch_providers = %q, want %q (must exclude addon_channel 1825)", seenTMDBProviders[0], "8|1796|1899")
	}
	if seenMonetization[0] != "flatrate|ads" {
		t.Errorf("TMDB with_watch_monetization_types = %q, want flatrate|ads", seenMonetization[0])
	}

	byID := map[string]tmdb.DiscoverItem{}
	for _, it := range disc.Results {
		byID[it.ID] = it
	}
	staleByID := map[string]tmdb.DiscoverItem{}
	for _, it := range disc.UnverifiedOrStaleResults {
		staleByID[it.ID] = it
	}

	if fresh, ok := byID["title-netflix-fresh"]; !ok {
		t.Error("expected title-netflix-fresh in confirmed entitled discover results")
	} else if fresh.AvailabilityStatus != tmdb.AvailabilityStatusVerified {
		t.Errorf("fresh availability_status = %q, want verified", fresh.AvailabilityStatus)
	}
	if _, ok := byID["title-netflix-legacy-stale"]; ok {
		t.Error("stale-only title MUST NOT appear in confirmed subscription-only Results")
	}
	if legacy, ok := staleByID["title-netflix-legacy-stale"]; !ok {
		t.Error("expected legacy tmdb-1796 stale-only title to reconcile to netflix and appear in UnverifiedOrStaleResults")
	} else {
		if !legacy.AvailabilityStale || legacy.AvailabilityStatus != tmdb.AvailabilityStatusStale {
			t.Errorf("expected stale availability status on legacy title, got stale=%v status=%q", legacy.AvailabilityStale, legacy.AvailabilityStatus)
		}
		if len(legacy.EntitledOffers) != 0 {
			t.Errorf("stale-only title must have 0 fresh entitled_offers, got %+v", legacy.EntitledOffers)
		}
		if len(legacy.StaleEntitledOffers) == 0 || legacy.StaleEntitledOffers[0].ProviderID != "netflix" {
			t.Errorf("expected reconciled canonical provider_id=netflix in stale_entitled_offers, got %+v", legacy.StaleEntitledOffers)
		}
	}
	// Unverified upstream TMDB Discover match must stay in UnverifiedOrStaleResults, not confirmed Results.
	foundUnverifiedTMDB := false
	for _, it := range disc.Results {
		if it.Title == "TMDB Entitled Movie" {
			t.Error("unverified cold-cache TMDB Discover hit must not appear in confirmed Results")
		}
	}
	for _, it := range disc.UnverifiedOrStaleResults {
		if it.Title == "TMDB Entitled Movie" {
			foundUnverifiedTMDB = true
			if it.AvailabilityStatus != tmdb.AvailabilityStatusUnverified || !it.AvailabilityUnverified {
				t.Errorf("expected unverified status on cold-cache TMDB hit, got status=%q unverified=%v", it.AvailabilityStatus, it.AvailabilityUnverified)
			}
		}
	}
	if !foundUnverifiedTMDB {
		t.Error("expected cold-cache TMDB Entitled Movie in UnverifiedOrStaleResults")
	}
	if _, ok := byID["title-max-addon"]; ok {
		t.Error("unentitled addon_channel (1825) title MUST be excluded from entitled discover")
	}
	if _, ok := staleByID["title-max-addon"]; ok {
		t.Error("unentitled addon_channel (1825) title MUST be excluded from unverified/stale discover too")
	}
	if _, ok := byID["title-rent-only"]; ok {
		t.Error("rent-only title MUST be excluded from entitled streaming discover")
	}
	if _, ok := byID["title-disney-series"]; ok {
		t.Error("unsubscribed disney-plus title MUST be excluded from entitled discover")
	}

	// 2. Toggle entitled_only=false -> rent-only title appears with transactional_offers separated from entitled_offers.
	rec = doAuth(http.MethodGet, "/api/discover?entitled_only=false&local_only=true", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/discover?entitled_only=false status = %d", rec.Code)
	}
	var allDisc tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &allDisc)
	var rentItem *tmdb.DiscoverItem
	for i := range allDisc.Results {
		if allDisc.Results[i].ID == "title-rent-only" {
			rentItem = &allDisc.Results[i]
		}
	}
	if rentItem == nil {
		t.Fatal("expected title-rent-only when entitled_only=false")
	}
	if len(rentItem.EntitledOffers) != 0 {
		t.Errorf("rent-only title must have 0 entitled_offers, got %+v", rentItem.EntitledOffers)
	}
	if len(rentItem.TransactionalOffers) != 1 || rentItem.TransactionalOffers[0].OfferType != "rent" {
		t.Errorf("expected 1 rent transactional_offer, got %+v", rentItem.TransactionalOffers)
	}

	// 3. Adding Disney+ subscription immediately updates eligible discovery (including completed_only & max_episodes filters).
	rec = doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Disney+",
		"billing_interval":"monthly",
		"started_on":"2026-01-01",
		"price_periods":[{"currency":"USD","amount_minor":1399,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"disney-plus"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Disney+ status = %d", rec.Code)
	}

	rec = doAuth(http.MethodGet, "/api/discover?local_only=true&media_type=tv&completed_only=true&max_episodes=8", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/discover TV filtered status = %d", rec.Code)
	}
	var tvDisc tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &tvDisc)
	if len(tvDisc.Results) != 1 || tvDisc.Results[0].ID != "title-disney-series" {
		t.Fatalf("expected [title-disney-series] immediately after subscribing to Disney+, got %+v", tvDisc.Results)
	}
}

func TestRecommendationsAPI_PINEnforcementAndHouseholdMemberIsolation(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.DefaultRegion = "US"
		opts.Now = func() time.Time { return now }
	})
	defer srv.Close()

	cookie, csrf := loginTestSession(t, srv, password)
	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Create unlocked member Alice (likes Sci-Fi) and PIN-locked member Bob (vetoes Horror, dismisses t-horror).
	rec := doAuth(http.MethodPost, "/api/profiles", `{"name":"Alice","kind":"individual","preferences":{"preferred_genres":["Sci-Fi"]}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Alice status = %d", rec.Code)
	}
	var alice ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &alice)

	rec = doAuth(http.MethodPost, "/api/profiles", `{"name":"Bob","kind":"individual","pin":"2468","preferences":{"disliked_genres":["Horror"]}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Bob status = %d", rec.Code)
	}
	var bob ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &bob)

	// Create household profile containing Alice and Bob.
	rec = doAuth(http.MethodPost, "/api/profiles", `{"name":"Living Room","kind":"household","member_profile_ids":["`+alice.ID+`","`+bob.ID+`"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Living Room status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	var household ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &household)

	// Seed Netflix subscription + two titles (t-horror rated higher than t-scifi).
	rec = doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Netflix",
		"billing_interval":"monthly",
		"started_on":"2026-01-01",
		"price_periods":[{"currency":"USD","amount_minor":1599,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"netflix"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Netflix status = %d", rec.Code)
	}

	obs := now.Add(-time.Hour).Format(time.RFC3339)
	exp := now.Add(24 * time.Hour).Format(time.RFC3339)
	err := srv.db.WithWriteQueries(context.Background(), func(ctx context.Context, q *sqlc.Queries) error {
		for _, item := range []struct {
			id     string
			title  string
			genres []string
			vote   float64
		}{
			{"t-horror", "Midnight Terror", []string{"Horror"}, 9.1},
			{"t-scifi", "Orbital Dawn", []string{"Sci-Fi"}, 8.0},
		} {
			meta, _ := json.Marshal(tmdb.TitleMetadata{Genres: item.genres, VoteAverage: item.vote, VoteCount: 800, Popularity: 100})
			if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID: item.id, Type: "movie", TmdbID: sql.NullInt64{Int64: int64(len(item.title) * 100), Valid: true},
				Title: item.title, OriginalTitle: item.title, OriginalLanguage: "en",
				ReleaseYear: sql.NullInt64{Int64: 2025, Valid: true}, MetadataJson: string(meta), FetchedAt: obs,
			}); err != nil {
				return err
			}
			if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
				ID: "av-" + item.id, TitleID: item.id, ProviderID: "netflix", TmdbProviderID: 8,
				Region: "US", OfferType: "flatrate", ObservedAt: obs, ExpiresAt: exp,
			}); err != nil {
				return err
			}
		}
		// Bob dismissed t-horror directly in DB (before Bob is unlocked in this session).
		_, err := q.UpsertLibraryEntry(ctx, sqlc.UpsertLibraryEntryParams{
			ProfileID: bob.ID, TitleID: "t-horror", DismissedAt: sql.NullString{String: obs, Valid: true},
			CreatedAt: obs, UpdatedAt: obs,
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed titles & Bob dismissal: %v", err)
	}

	// 1. Direct request to PIN-locked Bob returns 403 Forbidden.
	if rec := doAuth(http.MethodGet, "/api/profiles/"+bob.ID+"/recommendations", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("GET locked profile recommendations status = %d, want 403", rec.Code)
	}

	// 2. Request to household while Bob is locked: succeeds (200), excludes Bob (locked_member_count=1, included_member_count=1),
	//    so Bob's veto on t-horror does NOT leak into household results yet.
	rec = doAuth(http.MethodGet, "/api/profiles/"+household.ID+"/recommendations", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET household recommendations status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var hhLocked struct {
		IncludedMemberCount int                     `json:"included_member_count"`
		LockedMemberCount   int                     `json:"locked_member_count"`
		Items               []RecommendationItemDTO `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &hhLocked); err != nil {
		t.Fatalf("decode household locked response: %v", err)
	}
	if hhLocked.IncludedMemberCount != 1 || hhLocked.LockedMemberCount != 1 {
		t.Fatalf("counts while Bob locked = (included=%d, locked=%d), want (1, 1)", hhLocked.IncludedMemberCount, hhLocked.LockedMemberCount)
	}
	// Verify no raw internal scores leaked in JSON.
	if strings.Contains(rec.Body.String(), "base_score") || strings.Contains(rec.Body.String(), "mmr_score") {
		t.Errorf("recommendation response must not expose raw internal scores: %s", rec.Body.String())
	}

	// 3. Unlock Bob with PIN -> now Bob is included (included_member_count=2, locked_member_count=0)
	//    and Bob's veto on Horror puts t-scifi strictly ahead of t-horror!
	if rec := doAuth(http.MethodPost, "/api/profiles/"+bob.ID+"/select", `{"pin":"2468"}`); rec.Code != http.StatusOK {
		t.Fatalf("unlock Bob status = %d, want 200", rec.Code)
	}
	rec = doAuth(http.MethodGet, "/api/profiles/"+household.ID+"/recommendations", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET household recommendations after unlock status = %d", rec.Code)
	}
	var hhUnlocked struct {
		IncludedMemberCount int                     `json:"included_member_count"`
		LockedMemberCount   int                     `json:"locked_member_count"`
		Items               []RecommendationItemDTO `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &hhUnlocked)
	if hhUnlocked.IncludedMemberCount != 2 || hhUnlocked.LockedMemberCount != 0 {
		t.Fatalf("counts after Bob unlocked = (included=%d, locked=%d), want (2, 0)", hhUnlocked.IncludedMemberCount, hhUnlocked.LockedMemberCount)
	}
	if len(hhUnlocked.Items) < 2 || hhUnlocked.Items[0].TitleID != "t-scifi" {
		t.Fatalf("expected t-scifi ranked #1 after Bob's Horror veto is included, got %+v", hhUnlocked.Items)
	}

	// 4. PIN-locked household profile itself returns 403 until unlocked.
	rec = doAuth(http.MethodPost, "/api/profiles", `{"name":"Locked Family","kind":"household","pin":"9999","member_profile_ids":["`+alice.ID+`"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Locked Family status = %d", rec.Code)
	}
	var lockedHH ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &lockedHH)
	if rec := doAuth(http.MethodGet, "/api/profiles/"+lockedHH.ID+"/recommendations", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("GET PIN-locked household recommendations status = %d, want 403", rec.Code)
	}

	// 5. Subscription changes immediately update recommendation eligibility.
	// Pause Netflix -> entitled recommendations immediately drop Netflix-only titles.
	subsRec := doAuth(http.MethodGet, "/api/subscriptions", "")
	var subsList struct {
		Subscriptions []SubscriptionDTO `json:"subscriptions"`
	}
	_ = json.Unmarshal(subsRec.Body.Bytes(), &subsList)
	if len(subsList.Subscriptions) == 0 {
		t.Fatal("expected Netflix subscription")
	}
	netflixSubID := subsList.Subscriptions[0].ID
	if rec := doAuth(http.MethodPatch, "/api/subscriptions/"+netflixSubID, `{"status":"paused"}`); rec.Code != http.StatusOK {
		t.Fatalf("pause Netflix status = %d", rec.Code)
	}

	rec = doAuth(http.MethodGet, "/api/profiles/"+alice.ID+"/recommendations?entitled_only=true", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET recommendations after pausing Netflix status = %d", rec.Code)
	}
	var afterPause struct {
		Items []RecommendationItemDTO `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &afterPause)
	if len(afterPause.Items) != 0 {
		t.Fatalf("expected 0 entitled recommendations after pausing Netflix, got %+v", afterPause.Items)
	}
}

func TestDiscoverAndRecommendations_SubscriptionStartAndEndDates(t *testing.T) {
	now := time.Date(2026, 6, 15, 16, 0, 0, 0, time.UTC) // today = 2026-06-15
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.DefaultRegion = "US"
		opts.DefaultTimezone = "UTC"
		opts.Now = func() time.Time { return now }
	})
	defer srv.Close()

	cookie, csrf := loginTestSession(t, srv, password)
	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Create viewer profile.
	rec := doAuth(http.MethodPost, "/api/profiles", `{"name":"DateTester","kind":"individual"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create profile status = %d", rec.Code)
	}
	var prof ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &prof)

	// 1. Future plan (started_on = 2026-06-20 > today): Netflix -> must be EXCLUDED.
	rec = doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Future Netflix","billing_interval":"monthly","started_on":"2026-06-20","status":"active",
		"price_periods":[{"currency":"USD","amount_minor":1599,"effective_from":"2026-06-20"}],
		"entitlements":[{"provider_id":"netflix"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create future sub status = %d (body=%s)", rec.Code, rec.Body.String())
	}

	// 2. Expired plan (ended_on = 2026-06-14 < today, status still 'active'): Hulu -> must be EXCLUDED.
	rec = doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Expired Hulu","billing_interval":"monthly","started_on":"2026-01-01","ended_on":"2026-06-14","status":"active",
		"price_periods":[{"currency":"USD","amount_minor":999,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"hulu"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create expired sub status = %d (body=%s)", rec.Code, rec.Body.String())
	}

	// 3. Inclusive end date (ended_on = 2026-06-15 == today): Disney+ -> must be INCLUDED.
	rec = doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Ending Today Disney+","billing_interval":"monthly","started_on":"2026-01-01","ended_on":"2026-06-15","status":"active",
		"price_periods":[{"currency":"USD","amount_minor":1399,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"disney-plus"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create ending-today sub status = %d (body=%s)", rec.Code, rec.Body.String())
	}

	obs := now.Add(-time.Hour).Format(time.RFC3339)
	exp := now.Add(24 * time.Hour).Format(time.RFC3339)
	err := srv.db.WithWriteQueries(context.Background(), func(ctx context.Context, q *sqlc.Queries) error {
		for _, tc := range []struct {
			id, title, pid string
			tmdbPID        int64
		}{
			{"t-future", "Future Plan Movie", "netflix", 8},
			{"t-expired", "Expired Plan Movie", "hulu", 15},
			{"t-inclusive", "Ending Today Movie", "disney-plus", 337},
		} {
			meta, _ := json.Marshal(tmdb.TitleMetadata{Genres: []string{"Drama"}, VoteAverage: 8.2, VoteCount: 500, Popularity: 80})
			if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID: tc.id, Type: "movie", TmdbID: sql.NullInt64{Int64: tc.tmdbPID * 100, Valid: true},
				Title: tc.title, OriginalTitle: tc.title, OriginalLanguage: "en",
				ReleaseYear: sql.NullInt64{Int64: 2025, Valid: true}, MetadataJson: string(meta), FetchedAt: obs,
			}); err != nil {
				return err
			}
			if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
				ID: "av-" + tc.id, TitleID: tc.id, ProviderID: tc.pid, TmdbProviderID: tc.tmdbPID,
				Region: "US", OfferType: "flatrate", ObservedAt: obs, ExpiresAt: exp,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed titles: %v", err)
	}

	// Verify Discover honors start/end dates.
	discRec := doAuth(http.MethodGet, "/api/discover?local_only=true&entitled_only=true", "")
	if discRec.Code != http.StatusOK {
		t.Fatalf("GET /api/discover status = %d", discRec.Code)
	}
	var disc tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(discRec.Body.Bytes(), &disc)
	if len(disc.Results) != 1 || disc.Results[0].ID != "t-inclusive" {
		t.Fatalf("Discover results = %+v, want only [t-inclusive]", disc.Results)
	}

	// Verify Recommendations honors start/end dates.
	recResp := doAuth(http.MethodGet, "/api/profiles/"+prof.ID+"/recommendations?entitled_only=true", "")
	if recResp.Code != http.StatusOK {
		t.Fatalf("GET recommendations status = %d", recResp.Code)
	}
	var recs struct {
		Items []RecommendationItemDTO `json:"items"`
	}
	_ = json.Unmarshal(recResp.Body.Bytes(), &recs)
	if len(recs.Items) != 1 || recs.Items[0].TitleID != "t-inclusive" {
		t.Fatalf("Recommendations items = %+v, want only [t-inclusive]", recs.Items)
	}
}

func TestDiscover_ExplicitPerMappingAddonEligibility(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	var seenTMDBProviders []string
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenTMDBProviders = append(seenTMDBProviders, r.URL.Query().Get("with_watch_providers"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"page":1,"results":[],"total_pages":1,"total_results":0}`))
	}))
	defer tmdbSrv.Close()

	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken: "test-token", BaseURL: tmdbSrv.URL, ImageBaseURL: tmdbSrv.URL,
		Now: func() time.Time { return now },
	})
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.TMDBClient = tmdbClient
		opts.DefaultRegion = "US"
		opts.Now = func() time.Time { return now }
	})
	defer srv.Close()

	cookie, csrf := loginTestSession(t, srv, password)
	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Seed sibling addon_channel (1826) and a non-default standard mapping (1827, include_by_default=0) for Max.
	obs := now.Add(-time.Hour).Format(time.RFC3339)
	exp := now.Add(24 * time.Hour).Format(time.RFC3339)
	err := srv.db.WithWriteQueries(context.Background(), func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.UpsertProviderTMDBMapping(ctx, sqlc.UpsertProviderTMDBMappingParams{
			ProviderID: "max", Region: "US", TmdbProviderID: 1826, TierKind: "addon_channel", IncludeByDefault: 0,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertProviderTMDBMapping(ctx, sqlc.UpsertProviderTMDBMappingParams{
			ProviderID: "max", Region: "US", TmdbProviderID: 1827, TierKind: "standard", IncludeByDefault: 0,
		}); err != nil {
			return err
		}

		for _, tc := range []struct {
			id      string
			tmdbPID int64
		}{
			{"t-max-std", 1899},
			{"t-max-addon1", 1825},
			{"t-max-addon2", 1826},
			{"t-max-nondef", 1827},
		} {
			meta, _ := json.Marshal(tmdb.TitleMetadata{Genres: []string{"Drama"}, VoteAverage: 8.0, VoteCount: 200})
			if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID: tc.id, Type: "movie", TmdbID: sql.NullInt64{Int64: tc.tmdbPID, Valid: true},
				Title: tc.id, OriginalTitle: tc.id, OriginalLanguage: "en",
				ReleaseYear: sql.NullInt64{Int64: 2025, Valid: true}, MetadataJson: string(meta), FetchedAt: obs,
			}); err != nil {
				return err
			}
			if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
				ID: "av-" + tc.id, TitleID: tc.id, ProviderID: "max", TmdbProviderID: tc.tmdbPID,
				Region: "US", OfferType: "flatrate", ObservedAt: obs, ExpiresAt: exp,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed mappings and titles: %v", err)
	}

	// 1. Free-text plan_tier "no add-on channels" must grant ZERO add-ons and ZERO non-default mappings.
	rec := doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Max Base","billing_interval":"monthly","started_on":"2026-01-01",
		"price_periods":[{"currency":"USD","amount_minor":1699,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"max","plan_tier":"no add-on channels"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Max Base status = %d", rec.Code)
	}
	var maxSub SubscriptionDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &maxSub)

	discRec := doAuth(http.MethodGet, "/api/discover?media_type=movie", "")
	if discRec.Code != http.StatusOK {
		t.Fatalf("GET /api/discover status = %d", discRec.Code)
	}
	if len(seenTMDBProviders) == 0 || seenTMDBProviders[0] != "1899" {
		t.Fatalf("upstream with_watch_providers = %v, want [1899] (free-text 'no add-on channels' must not unlock add-ons)", seenTMDBProviders)
	}
	var disc tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(discRec.Body.Bytes(), &disc)
	if len(disc.Results) != 1 || disc.Results[0].ID != "t-max-std" {
		t.Fatalf("cached results = %+v, want only [t-max-std] (must exclude addon 1825, 1826, and non-default 1827)", disc.Results)
	}

	// 2. Explicitly targeting addon_channel:1825 unlocks ONLY 1825 (plus default 1899), NOT sibling 1826 or non-default 1827.
	seenTMDBProviders = nil
	rec = doAuth(http.MethodPatch, "/api/subscriptions/"+maxSub.ID, `{
		"entitlements":[{"provider_id":"max","plan_tier":"addon_channel:1825"}]
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch Max entitlement status = %d (body=%s)", rec.Code, rec.Body.String())
	}

	discRec = doAuth(http.MethodGet, "/api/discover?media_type=movie", "")
	if discRec.Code != http.StatusOK {
		t.Fatalf("GET /api/discover status = %d", discRec.Code)
	}
	if len(seenTMDBProviders) == 0 || seenTMDBProviders[0] != "1825|1899" {
		t.Fatalf("upstream with_watch_providers = %v, want [1825|1899] (must not unlock sibling 1826 or non-default 1827)", seenTMDBProviders)
	}
	var disc2 tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(discRec.Body.Bytes(), &disc2)
	gotIDs := map[string]bool{}
	for _, r := range disc2.Results {
		gotIDs[r.ID] = true
	}
	if !gotIDs["t-max-std"] || !gotIDs["t-max-addon1"] || gotIDs["t-max-addon2"] || gotIDs["t-max-nondef"] {
		t.Fatalf("explicit addon 1825 results = %v, want only t-max-std and t-max-addon1", gotIDs)
	}
}

func TestDiscover_ColdCacheFiltersMaxRuntimeCompletedOnlyMaxEpisodes(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)

	// Realistic TMDB discover list payloads omit runtime, status, and number_of_episodes.
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/discover/movie":
			if r.URL.Query().Get("with_runtime.lte") != "100" {
				t.Errorf("expected with_runtime.lte=100, got %q", r.URL.Query().Get("with_runtime.lte"))
			}
			_, _ = w.Write([]byte(`{"page":1,"results":[{"id":7001,"title":"Tight 90m Movie","original_title":"Tight 90m Movie","original_language":"en","release_date":"2025-02-01","vote_average":8.0,"vote_count":300,"popularity":75.0,"genre_ids":[53]}],"total_pages":1,"total_results":1}`))
		case "/3/discover/tv":
			_, _ = w.Write([]byte(`{"page":1,"results":[
				{"id":8001,"name":"Short Mini Series","original_name":"Short Mini Series","original_language":"en","first_air_date":"2024-03-01","vote_average":8.4,"vote_count":400,"popularity":90.0,"genre_ids":[18]},
				{"id":8002,"name":"Long Soap Series","original_name":"Long Soap Series","original_language":"en","first_air_date":"2020-01-01","vote_average":7.2,"vote_count":200,"popularity":60.0,"genre_ids":[18]}
			],"total_pages":1,"total_results":2}`))
		case "/3/tv/8001":
			_, _ = w.Write([]byte(`{"id":8001,"name":"Short Mini Series","original_name":"Short Mini Series","original_language":"en","first_air_date":"2024-03-01","status":"Ended","number_of_seasons":1,"number_of_episodes":6,"genres":[{"id":18,"name":"Drama"}],"watch/providers":{"results":{"US":{"flatrate":[{"provider_id":8,"provider_name":"Netflix"}]}}}}`))
		case "/3/tv/8002":
			_, _ = w.Write([]byte(`{"id":8002,"name":"Long Soap Series","original_name":"Long Soap Series","original_language":"en","first_air_date":"2020-01-01","status":"Ended","number_of_seasons":3,"number_of_episodes":36,"genres":[{"id":18,"name":"Drama"}],"watch/providers":{"results":{"US":{"flatrate":[{"provider_id":8,"provider_name":"Netflix"}]}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken: "test-token", BaseURL: tmdbSrv.URL, ImageBaseURL: tmdbSrv.URL,
		Now: func() time.Time { return now },
	})
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.TMDBClient = tmdbClient
		opts.DefaultRegion = "US"
		opts.Now = func() time.Time { return now }
	})
	defer srv.Close()

	cookie, csrf := loginTestSession(t, srv, password)
	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Subscribe to Netflix on an empty SQLite catalog.
	rec := doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Netflix","billing_interval":"monthly","started_on":"2026-01-01",
		"price_periods":[{"currency":"USD","amount_minor":1599,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"netflix"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Netflix status = %d", rec.Code)
	}

	// 1. Cold-cache max_runtime=100 must preserve upstream movie match (in UnverifiedOrStaleResults).
	rec = doAuth(http.MethodGet, "/api/discover?media_type=movie&max_runtime=100", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cold-cache max_runtime status = %d", rec.Code)
	}
	var rtResp tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &rtResp)
	if len(rtResp.UnverifiedOrStaleResults) != 1 || rtResp.UnverifiedOrStaleResults[0].Title != "Tight 90m Movie" {
		t.Fatalf("cold-cache max_runtime unverified results = %+v, want [Tight 90m Movie]", rtResp.UnverifiedOrStaleResults)
	}

	// 2. Cold-cache completed_only=true must preserve upstream TV matches.
	rec = doAuth(http.MethodGet, "/api/discover?media_type=tv&completed_only=true", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cold-cache completed_only status = %d", rec.Code)
	}
	var compResp tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &compResp)
	if len(compResp.UnverifiedOrStaleResults) != 2 {
		t.Fatalf("cold-cache completed_only unverified results = %d, want 2", len(compResp.UnverifiedOrStaleResults))
	}

	// 3. Cold-cache max_episodes=8 resolves TV details, keeps Short Mini Series (6 eps) and excludes Long Soap Series (36 eps).
	rec = doAuth(http.MethodGet, "/api/discover?media_type=tv&max_episodes=8", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cold-cache max_episodes status = %d", rec.Code)
	}
	var epResp tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &epResp)
	if len(epResp.Results) != 1 || epResp.Results[0].Title != "Short Mini Series" {
		t.Fatalf("cold-cache max_episodes confirmed results = %+v, want [Short Mini Series]", epResp.Results)
	}
}

func TestRecommendations_StaleOnlyExcludedFromConfirmedAndNoAvailableOnReason(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.DefaultRegion = "US"
		opts.Now = func() time.Time { return now }
	})
	defer srv.Close()

	cookie, csrf := loginTestSession(t, srv, password)
	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := doAuth(http.MethodPost, "/api/profiles", `{"name":"StaleTester","kind":"individual"}`)
	var prof ProfileDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &prof)

	rec = doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Netflix","billing_interval":"monthly","started_on":"2026-01-01",
		"price_periods":[{"currency":"USD","amount_minor":1599,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"netflix"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Netflix status = %d", rec.Code)
	}

	obs := now.Add(-48 * time.Hour).Format(time.RFC3339)
	freshExp := now.Add(12 * time.Hour).Format(time.RFC3339)
	staleExp := now.Add(-1 * time.Hour).Format(time.RFC3339)

	err := srv.db.WithWriteQueries(context.Background(), func(ctx context.Context, q *sqlc.Queries) error {
		for _, tc := range []struct {
			id, title, exp string
			tmdbID         int64
		}{
			{"t-fresh", "Fresh Pick", freshExp, 9001},
			{"t-stale", "Expired Pick", staleExp, 9002},
		} {
			meta, _ := json.Marshal(tmdb.TitleMetadata{Genres: []string{"Sci-Fi"}, VoteAverage: 8.5, VoteCount: 600, Popularity: 100})
			if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID: tc.id, Type: "movie", TmdbID: sql.NullInt64{Int64: tc.tmdbID, Valid: true},
				Title: tc.title, OriginalTitle: tc.title, OriginalLanguage: "en",
				ReleaseYear: sql.NullInt64{Int64: 2025, Valid: true}, MetadataJson: string(meta), FetchedAt: obs,
			}); err != nil {
				return err
			}
			if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
				ID: "av-" + tc.id, TitleID: tc.id, ProviderID: "netflix", TmdbProviderID: 8,
				Region: "US", OfferType: "flatrate", ObservedAt: obs, ExpiresAt: tc.exp,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed titles: %v", err)
	}

	respRec := doAuth(http.MethodGet, "/api/profiles/"+prof.ID+"/recommendations?entitled_only=true", "")
	if respRec.Code != http.StatusOK {
		t.Fatalf("GET recommendations status = %d", respRec.Code)
	}
	var out struct {
		Items      []RecommendationItemDTO `json:"items"`
		StaleItems []RecommendationItemDTO `json:"stale_items"`
	}
	if err := json.Unmarshal(respRec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode recommendations: %v", err)
	}

	if len(out.Items) != 1 || out.Items[0].TitleID != "t-fresh" {
		t.Fatalf("confirmed items = %+v, want only [t-fresh]", out.Items)
	}
	if out.Items[0].AvailabilityStatus != tmdb.AvailabilityStatusVerified {
		t.Errorf("t-fresh availability_status = %q, want verified", out.Items[0].AvailabilityStatus)
	}

	if len(out.StaleItems) != 1 || out.StaleItems[0].TitleID != "t-stale" {
		t.Fatalf("stale_items = %+v, want only [t-stale]", out.StaleItems)
	}
	staleItem := out.StaleItems[0]
	if staleItem.AvailabilityStatus != tmdb.AvailabilityStatusStale || !staleItem.AvailabilityStale {
		t.Errorf("t-stale status=%q stale=%v, want stale/true", staleItem.AvailabilityStatus, staleItem.AvailabilityStale)
	}
	if len(staleItem.EntitledOffers) != 0 || len(staleItem.StaleEntitledOffers) != 1 {
		t.Errorf("t-stale offers = (fresh=%d, stale=%d), want (0, 1)", len(staleItem.EntitledOffers), len(staleItem.StaleEntitledOffers))
	}
	for _, r := range staleItem.Reasons {
		if strings.HasPrefix(r, "Available on ") {
			t.Errorf("stale-only title must NEVER emit 'Available on' reason, got %v", staleItem.Reasons)
		}
	}
}

func TestDiscover_ColdCacheMaxEpisodesSharedBudgetAndNoSyncImageFetch(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)

	// Unresponsive/hanging image host that blocks until request context cancels or test finishes.
	releaseHang := make(chan struct{})
	imageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-releaseHang:
		}
	}))
	defer func() {
		close(releaseHang)
		imageSrv.Close()
	}()

	var thirdShowRequested atomic.Int32
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/3/discover/tv":
			_, _ = w.Write([]byte(`{"page":1,"results":[
				{"id":9101,"name":"Fast Mini Series","original_name":"Fast Mini Series","original_language":"en","first_air_date":"2025-01-01","poster_path":"/hang1.jpg","vote_average":8.5,"vote_count":500,"popularity":90.0,"genre_ids":[18]},
				{"id":9102,"name":"Slow Stalled Series","original_name":"Slow Stalled Series","original_language":"en","first_air_date":"2025-01-01","poster_path":"/hang2.jpg","vote_average":8.0,"vote_count":300,"popularity":70.0,"genre_ids":[18]},
				{"id":9103,"name":"Never Reached Series","original_name":"Never Reached Series","original_language":"en","first_air_date":"2025-01-01","poster_path":"/hang3.jpg","vote_average":7.8,"vote_count":200,"popularity":60.0,"genre_ids":[18]}
			],"total_pages":1,"total_results":3}`))
		case "/3/tv/9101":
			_, _ = w.Write([]byte(`{"id":9101,"name":"Fast Mini Series","original_name":"Fast Mini Series","original_language":"en","first_air_date":"2025-01-01","status":"Ended","number_of_seasons":1,"number_of_episodes":6,"poster_path":"/hang1.jpg","genres":[{"id":18,"name":"Drama"}],"watch/providers":{"results":{"US":{"flatrate":[{"provider_id":8,"provider_name":"Netflix"}]}}}}`))
		case "/3/tv/9102":
			// Stall until the shared cold-episode enrichment budget cancels r.Context().
			select {
			case <-r.Context().Done():
			case <-releaseHang:
			}
		case "/3/tv/9103":
			thirdShowRequested.Add(1)
			select {
			case <-r.Context().Done():
			case <-releaseHang:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer tmdbSrv.Close()

	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken:      "test-token",
		BaseURL:        tmdbSrv.URL,
		ImageBaseURL:   imageSrv.URL,
		RequestTimeout: 5 * time.Second,
		Now:            func() time.Time { return now },
	})

	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.TMDBClient = tmdbClient
		opts.PosterCacheDir = filepath.Join(t.TempDir(), "posters")
		opts.DefaultRegion = "US"
		opts.ColdEpisodeEnrichBudget = 150 * time.Millisecond
		opts.Now = func() time.Time { return now }
	})
	defer srv.Close()

	cookie, csrf := loginTestSession(t, srv, password)
	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Netflix","billing_interval":"monthly","started_on":"2026-01-01",
		"price_periods":[{"currency":"USD","amount_minor":1599,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"netflix"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Netflix status = %d", rec.Code)
	}

	start := time.Now()
	discRec := doAuth(http.MethodGet, "/api/discover?media_type=tv&max_episodes=10", "")
	elapsed := time.Since(start)

	if discRec.Code != http.StatusOK {
		t.Fatalf("GET /api/discover status = %d, want 200 (body=%s)", discRec.Code, discRec.Body.String())
	}
	if elapsed > 750*time.Millisecond {
		t.Fatalf("Discover took %s, expected prompt return within shared 150ms budget without waiting on hanging image host", elapsed)
	}
	if thirdShowRequested.Load() != 0 {
		t.Errorf("expected enrichment loop to stop after shared budget expired, but /3/tv/9103 was called %d time(s)", thirdShowRequested.Load())
	}

	var out tmdb.DiscoverCatalogResponse
	if err := json.Unmarshal(discRec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode discover response: %v", err)
	}
	if len(out.Results) != 1 || out.Results[0].Title != "Fast Mini Series" {
		t.Fatalf("confirmed results = %+v, want [Fast Mini Series]", out.Results)
	}
	if out.Results[0].PosterURL != nil {
		t.Errorf("expected poster_url=nil while image host is hanging, got %q", *out.Results[0].PosterURL)
	}
}

func TestDiscover_FreeTierRakutenVikiAndMixedSubscriptions(t *testing.T) {
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)

	type upstreamCall struct {
		path         string
		providers    string
		monetization string
	}
	var mu sync.Mutex
	var calls []upstreamCall
	var failPaid, failFree atomic.Bool
	takeCalls := func() []upstreamCall {
		mu.Lock()
		defer mu.Unlock()
		got := calls
		calls = nil
		return got
	}
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := upstreamCall{
			path:         r.URL.Path,
			providers:    r.URL.Query().Get("with_watch_providers"),
			monetization: r.URL.Query().Get("with_watch_monetization_types"),
		}
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		if call.path != "/3/discover/tv" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch call.monetization {
		case "free|ads":
			if failFree.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"page":1,"results":[
				{"id":9501,"name":"Synthetic Free Series","popularity":120},
				{"id":9502,"name":"Synthetic Ad-Supported Series","popularity":90},
				{"id":9506,"name":"Synthetic Shared Candidate","popularity":70}
			]}`))
		case "flatrate|ads":
			if failPaid.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"page":1,"results":[
				{"id":9504,"name":"Synthetic Subscription Series","popularity":100},
				{"id":9505,"name":"Synthetic Second Subscription Series","popularity":80},
				{"id":9506,"name":"Synthetic Shared Candidate","popularity":70}
			]}`))
		default:
			http.Error(w, "unexpected monetization filter", http.StatusBadRequest)
		}
	}))
	defer tmdbSrv.Close()

	tmdbClient := tmdb.NewClient(tmdb.ClientOptions{
		ReadToken: "test-token", BaseURL: tmdbSrv.URL, ImageBaseURL: tmdbSrv.URL,
		Now: func() time.Time { return now },
	})
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.TMDBClient = tmdbClient
		opts.DefaultRegion = "US"
		opts.Now = func() time.Time { return now }
	})
	defer srv.Close()

	cookie, csrf := loginTestSession(t, srv, password)
	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		req := newLocalRequest(method, path, body)
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Seed fresh offers for the returned titles and a paid-only Viki title.
	// The shared upstream candidate deliberately has no cached availability.
	obs := now.Add(-1 * time.Hour).Format(time.RFC3339)
	exp := now.Add(24 * time.Hour).Format(time.RFC3339)
	err := srv.db.WithWriteQueries(context.Background(), func(ctx context.Context, q *sqlc.Queries) error {
		for _, tc := range []struct {
			id, title, providerID, offerType, genre string
			tmdbID, tmdbProviderID                  int64
		}{
			{"t-viki-free", "Synthetic Free Series", "rakuten-viki", "free", "Comedy", 9501, 344},
			{"t-viki-ads", "Synthetic Ad-Supported Series", "rakuten-viki", "ads", "Drama", 9502, 344},
			{"t-viki-pass", "Synthetic Viki Pass Series", "rakuten-viki", "flatrate", "Mystery", 9503, 344},
			{"t-netflix-paid", "Synthetic Subscription Series", "netflix", "flatrate", "Sci-Fi", 9504, 8},
			{"t-netflix-second", "Synthetic Second Subscription Series", "netflix", "flatrate", "Documentary", 9505, 8},
		} {
			meta, _ := json.Marshal(tmdb.TitleMetadata{Genres: []string{tc.genre}, VoteAverage: 8.2, VoteCount: 200, Popularity: 80})
			if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID: tc.id, Type: "tv", TmdbID: sql.NullInt64{Int64: tc.tmdbID, Valid: true},
				Title: tc.title, OriginalTitle: tc.title, OriginalLanguage: "ko",
				ReleaseYear: sql.NullInt64{Int64: 2025, Valid: true}, MetadataJson: string(meta), FetchedAt: obs,
			}); err != nil {
				return err
			}
			if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
				ID: "av-" + tc.id, TitleID: tc.id, ProviderID: tc.providerID, TmdbProviderID: tc.tmdbProviderID,
				Region: "US", OfferType: tc.offerType, ObservedAt: obs, ExpiresAt: exp,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed titles/availability: %v", err)
	}

	// 1. Create a $0/mo free-tier Rakuten Viki subscription.
	rec := doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Rakuten Viki Free","billing_interval":"monthly","started_on":"2026-01-01",
		"plan_tier":"free",
		"price_periods":[{"currency":"USD","amount_minor":0,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"rakuten-viki"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Rakuten Viki free sub status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var vikiSub SubscriptionDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &vikiSub); err != nil {
		t.Fatalf("decode vikiSub: %v", err)
	}
	if vikiSub.PlanTier != "free" {
		t.Fatalf("vikiSub.PlanTier = %q, want free", vikiSub.PlanTier)
	}

	discRec := doAuth(http.MethodGet, "/api/discover?media_type=tv", "")
	if discRec.Code != http.StatusOK {
		t.Fatalf("discover free-only status = %d, body = %s", discRec.Code, discRec.Body.String())
	}
	if calls := takeCalls(); len(calls) != 1 || calls[0].providers != "344" || calls[0].monetization != "free|ads" {
		t.Fatalf("free-only upstream calls = %+v, want 1 call with providers=344 monetization=free|ads", calls)
	}
	var disc1 tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(discRec.Body.Bytes(), &disc1)
	got1 := map[string]bool{}
	for _, r := range disc1.Results {
		got1[r.ID] = true
	}
	if !got1["t-viki-free"] || !got1["t-viki-ads"] || got1["t-viki-pass"] || got1["t-netflix-paid"] {
		t.Fatalf("free-tier Viki discover results = %v, want only t-viki-free and t-viki-ads (must exclude flatrate-only t-viki-pass)", got1)
	}

	// 2. Add a paid Netflix subscription (mixed-tier: paid Netflix + free Rakuten Viki).
	rec = doAuth(http.MethodPost, "/api/subscriptions", `{
		"name":"Netflix Standard","billing_interval":"monthly","started_on":"2026-01-01",
		"price_periods":[{"currency":"USD","amount_minor":1599,"effective_from":"2026-01-01"}],
		"entitlements":[{"provider_id":"netflix"}]
	}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create Netflix paid sub status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var netflixSub SubscriptionDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &netflixSub)
	if netflixSub.PlanTier != "paid" {
		t.Fatalf("default netflixSub.PlanTier = %q, want paid", netflixSub.PlanTier)
	}

	discRec = doAuth(http.MethodGet, "/api/discover?media_type=tv", "")
	if discRec.Code != http.StatusOK {
		t.Fatalf("discover mixed status = %d, body = %s", discRec.Code, discRec.Body.String())
	}
	wantCalls := []upstreamCall{{"/3/discover/tv", "8|1796", "flatrate|ads"}, {"/3/discover/tv", "344", "free|ads"}}
	if calls := takeCalls(); !slices.Equal(calls, wantCalls) {
		t.Fatalf("mixed-tier upstream calls = %+v, want %+v", calls, wantCalls)
	}
	var disc2 tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(discRec.Body.Bytes(), &disc2)
	got2 := map[string]bool{}
	for _, r := range disc2.Results {
		got2[r.ID] = true
	}
	if !got2["t-netflix-paid"] || !got2["t-viki-free"] || !got2["t-viki-ads"] || got2["t-viki-pass"] {
		t.Fatalf("mixed-tier discover results = %v, want netflix-paid + viki-free + viki-ads, excluding viki-pass", got2)
	}

	for _, tc := range []struct {
		name               string
		paidDown, freeDown bool
		wantIDs            []string
	}{
		{name: "paid bucket fails", paidDown: true, wantIDs: []string{"t-viki-free", "t-viki-ads"}},
		{name: "free bucket fails", freeDown: true, wantIDs: []string{"t-netflix-paid", "t-netflix-second"}},
		{name: "both buckets fail", paidDown: true, freeDown: true},
		{name: "both buckets rank before limit", wantIDs: []string{"t-viki-free", "t-netflix-paid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failPaid.Store(tc.paidDown)
			failFree.Store(tc.freeDown)
			rec := doAuth(http.MethodGet, "/api/discover?media_type=tv&limit=2", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("discover status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if calls := takeCalls(); !slices.Equal(calls, wantCalls) {
				t.Fatalf("mixed-tier upstream calls = %+v, want %+v", calls, wantCalls)
			}
			var out tmdb.DiscoverCatalogResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if tc.paidDown && tc.freeDown {
				if !out.Offline || !out.Stale || out.Warning == nil || out.Source != "cache" || len(out.Results) != 2 {
					t.Fatalf("expected offline fallback to cached titles after both failures, got %+v", out)
				}
				return
			}
			if out.Offline || out.Warning != nil || out.Source != "tmdb" {
				t.Fatalf("expected successful upstream response, got %+v", out)
			}
			var gotIDs []string
			for _, item := range out.Results {
				gotIDs = append(gotIDs, item.ID)
				if item.Source != "tmdb" {
					t.Errorf("result %s source = %q, want tmdb", item.ID, item.Source)
				}
			}
			if !slices.Equal(gotIDs, tc.wantIDs) {
				t.Errorf("results = %v, want %v", gotIDs, tc.wantIDs)
			}
			if stale := out.UnverifiedOrStaleResults; len(stale) != 1 || stale[0].TMDBID == nil || *stale[0].TMDBID != 9506 {
				t.Errorf("unverified results = %+v, want the shared upstream candidate once", stale)
			}
		})
	}

	t.Run("recommendations honor both tiers", func(t *testing.T) {
		rec := doAuth(http.MethodPost, "/api/profiles", `{"name":"Synthetic Profile","kind":"individual"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create profile status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var profile ProfileDTO
		if err := json.Unmarshal(rec.Body.Bytes(), &profile); err != nil {
			t.Fatal(err)
		}
		url := "/api/profiles/" + profile.ID + "/recommendations?entitled_only="
		wantReasons := map[string]string{
			"t-viki-free": "Available on Rakuten Viki", "t-viki-ads": "Available on Rakuten Viki",
			"t-netflix-paid": "Available on Netflix", "t-netflix-second": "Available on Netflix",
		}
		for _, entitledOnly := range []string{"true", "false"} {
			rec := doAuth(http.MethodGet, url+entitledOnly, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("recommendations status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var out struct {
				Items      []RecommendationItemDTO `json:"items"`
				StaleItems []RecommendationItemDTO `json:"stale_items"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			items := make(map[string]RecommendationItemDTO)
			for _, item := range out.Items {
				items[item.TitleID] = item
			}
			for id, reason := range wantReasons {
				item, found := items[id]
				if !found || len(item.EntitledOffers) == 0 || !slices.Contains(item.Reasons, reason) {
					t.Errorf("entitled_only=%s: %s = %+v, want an entitled offer and %q", entitledOnly, id, item, reason)
				}
			}
			pass, found := items["t-viki-pass"]
			if entitledOnly == "true" {
				if found || len(out.StaleItems) != 0 || len(out.Items) != len(wantReasons) {
					t.Errorf("entitled recommendations = %+v, stale = %+v, want only the four entitled titles", out.Items, out.StaleItems)
				}
				continue
			}
			if !found || len(pass.StreamingOffers) != 1 || len(pass.EntitledOffers) != 0 ||
				slices.ContainsFunc(pass.Reasons, func(reason string) bool { return strings.HasPrefix(reason, "Available on ") }) {
				t.Errorf("paid-only Viki recommendation = %+v, want a streaming offer with no entitlement or availability reason", pass)
			}
		}
	})

	// 3. Upgrade Rakuten Viki to paid via PATCH -> now flatrate Viki Pass is included.
	rec = doAuth(http.MethodPatch, "/api/subscriptions/"+vikiSub.ID, `{"plan_tier":"paid"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch Viki to paid status = %d, body = %s", rec.Code, rec.Body.String())
	}
	discRec = doAuth(http.MethodGet, "/api/discover?media_type=tv", "")
	if discRec.Code != http.StatusOK {
		t.Fatalf("discover all-paid status = %d", discRec.Code)
	}
	if calls := takeCalls(); len(calls) != 1 || calls[0].providers != "8|344|1796" || calls[0].monetization != "flatrate|ads" {
		t.Fatalf("all-paid upstream calls = %+v, want 1 call with providers=8|344|1796 monetization=flatrate|ads", calls)
	}
	var disc3 tmdb.DiscoverCatalogResponse
	_ = json.Unmarshal(discRec.Body.Bytes(), &disc3)
	got3 := map[string]bool{}
	for _, r := range disc3.Results {
		got3[r.ID] = true
	}
	if !got3["t-netflix-paid"] || !got3["t-viki-pass"] || !got3["t-viki-ads"] {
		t.Fatalf("paid Viki discover results = %v, want netflix-paid + viki-pass + viki-ads", got3)
	}
}
