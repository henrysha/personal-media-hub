package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

func doAuthedJSON(
	t *testing.T,
	srv *Server,
	cookie *http.Cookie,
	csrf string,
	method string,
	path string,
	body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := newLocalRequest(method, path, body)
	req.AddCookie(cookie)
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if method != http.MethodGet && csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestSubscriptionsEndToEndPriceHikeInsightsAndHomeRenewals(t *testing.T) {
	fixedNow := time.Date(2026, 1, 31, 18, 0, 0, 0, time.UTC)
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time { return fixedNow }
		opts.DefaultTimezone = "UTC"
		opts.DefaultRegion = "US"
	})
	cookie, csrf := loginTestSession(t, srv, password)

	// 1. GET /api/providers returns canonical seeded providers + TMDB mappings.
	provRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodGet, "/api/providers", "")
	if provRec.Code != http.StatusOK {
		t.Fatalf("GET /api/providers status = %d, want 200 (body=%s)", provRec.Code, provRec.Body.String())
	}
	var provOut struct {
		Region            string        `json:"region"`
		ReportingCurrency string        `json:"reporting_currency"`
		Providers         []ProviderDTO `json:"providers"`
	}
	if err := json.Unmarshal(provRec.Body.Bytes(), &provOut); err != nil {
		t.Fatalf("decode providers: %v", err)
	}
	if len(provOut.Providers) < 5 {
		t.Fatalf("expected seeded canonical providers, got %d", len(provOut.Providers))
	}
	foundMaxAddon := false
	for _, p := range provOut.Providers {
		if p.ID == "max" {
			for _, m := range p.Mappings {
				if m.TierKind == "addon_channel" && !m.IncludeByDefault {
					foundMaxAddon = true
				}
			}
		}
	}
	if !foundMaxAddon {
		t.Error("expected max to include an addon_channel mapping with include_by_default=false")
	}

	// 2. Create a profile + watchlist titles + availability + watch events.
	profRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/profiles", `{"name":"Alice","kind":"individual"}`)
	if profRec.Code != http.StatusCreated {
		t.Fatalf("create profile status = %d, want 201 (body=%s)", profRec.Code, profRec.Body.String())
	}
	var prof ProfileDTO
	if err := json.Unmarshal(profRec.Body.Bytes(), &prof); err != nil {
		t.Fatalf("decode profile: %v", err)
	}

	ctx := context.Background()
	nowStr := fixedNow.Format(time.RFC3339)
	futureStr := fixedNow.Add(48 * time.Hour).Format(time.RFC3339)
	if err := srv.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		for _, tid := range []string{"t_nf", "t_dp", "t_hulu"} {
			if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID: tid, Type: "movie", Title: "Title " + tid,
				RuntimeMinutes: sql.NullInt64{Int64: 120, Valid: true},
				MetadataJson:   "{}", FetchedAt: nowStr,
			}); err != nil {
				return err
			}
			if _, err := q.UpsertLibraryEntry(ctx, sqlc.UpsertLibraryEntryParams{
				ProfileID: prof.ID, TitleID: tid, Watchlist: 1,
				CreatedAt: nowStr, UpdatedAt: nowStr,
			}); err != nil {
				return err
			}
		}
		if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
			ID: "av_nf", TitleID: "t_nf", ProviderID: "netflix", TmdbProviderID: 8,
			Region: "US", OfferType: "flatrate", ObservedAt: nowStr, ExpiresAt: futureStr,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
			ID: "av_dp", TitleID: "t_dp", ProviderID: "disney-plus", TmdbProviderID: 337,
			Region: "US", OfferType: "flatrate", ObservedAt: nowStr, ExpiresAt: futureStr,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
			ID: "av_hulu", TitleID: "t_hulu", ProviderID: "hulu", TmdbProviderID: 15,
			Region: "US", OfferType: "flatrate", ObservedAt: nowStr, ExpiresAt: futureStr,
		}); err != nil {
			return err
		}
		// 2 watch events on Netflix with 2h each -> 100% duration coverage (4h total).
		for _, wid := range []string{"we_nf_1", "we_nf_2"} {
			if _, err := q.CreateWatchEvent(ctx, sqlc.CreateWatchEventParams{
				ID: wid, ProfileID: sql.NullString{String: prof.ID, Valid: true},
				TitleID: "t_nf", ProviderID: sql.NullString{String: "netflix", Valid: true},
				Source: "manual", WatchedDate: "2026-01-10",
				ProgressSeconds: sql.NullInt64{Int64: 7200, Valid: true},
				CompletionState: "completed", CreatedAt: nowStr,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed catalog/events: %v", err)
	}

	// 3. Create Netflix subscription at $10.00/mo starting 2026-01-01.
	createNFRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/subscriptions", `{
		"name": "Netflix Standard",
		"billing_interval": "monthly",
		"started_on": "2026-01-01",
		"next_renewal_on": "2026-02-05",
		"price_periods": [{"currency": "USD", "amount_minor": 1000, "effective_from": "2026-01-01"}],
		"entitlements": [{"provider_id": "netflix", "plan_tier": "Standard", "cost_weight": 1}]
	}`)
	if createNFRec.Code != http.StatusCreated {
		t.Fatalf("create netflix status = %d, want 201 (body=%s)", createNFRec.Code, createNFRec.Body.String())
	}
	var nfSub SubscriptionDTO
	if err := json.Unmarshal(createNFRec.Body.Bytes(), &nfSub); err != nil {
		t.Fatalf("decode netflix sub: %v", err)
	}

	// 4. Attempting to append an overlapping price period WITHOUT close_previous_period must fail with 409 Conflict!
	overlapRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPatch, "/api/subscriptions/"+nfSub.ID, `{
		"append_price_period": {"currency": "USD", "amount_minor": 2000, "effective_from": "2026-01-16"}
	}`)
	if overlapRec.Code != http.StatusConflict {
		t.Fatalf("overlapping price period status = %d, want 409 (body=%s)", overlapRec.Code, overlapRec.Body.String())
	}

	// 5. Appending the mid-month price hike WITH close_previous_period=true succeeds (Jan 1..15 @ $10, Jan 16..31 @ $20).
	hikeRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPatch, "/api/subscriptions/"+nfSub.ID, `{
		"append_price_period": {"currency": "USD", "amount_minor": 2000, "effective_from": "2026-01-16"},
		"close_previous_period": true
	}`)
	if hikeRec.Code != http.StatusOK {
		t.Fatalf("price hike status = %d, want 200 (body=%s)", hikeRec.Code, hikeRec.Body.String())
	}
	var nfUpdated SubscriptionDTO
	if err := json.Unmarshal(hikeRec.Body.Bytes(), &nfUpdated); err != nil {
		t.Fatalf("decode updated netflix: %v", err)
	}
	if len(nfUpdated.PricePeriods) != 2 || nfUpdated.PricePeriods[0].EffectiveTo != "2026-01-15" {
		t.Fatalf("unexpected price periods after hike: %+v", nfUpdated.PricePeriods)
	}

	// 6. Create a bundled Disney+ & Hulu subscription ($15/mo, weights 2 & 1, must_keep=true).
	createBundleRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/subscriptions", `{
		"name": "Disney+ Hulu Bundle",
		"billing_interval": "monthly",
		"started_on": "2026-01-01",
		"next_renewal_on": "2026-02-10",
		"must_keep": true,
		"price_periods": [{"currency": "USD", "amount_minor": 1500, "effective_from": "2026-01-01"}],
		"entitlements": [
			{"provider_id": "disney-plus", "cost_weight": 2},
			{"provider_id": "hulu", "cost_weight": 1}
		]
	}`)
	if createBundleRec.Code != http.StatusCreated {
		t.Fatalf("create bundle status = %d, want 201 (body=%s)", createBundleRec.Code, createBundleRec.Body.String())
	}

	// 7. Query GET /api/subscriptions/insights for Jan 2026 (2026-01-01..2026-01-31).
	insRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodGet,
		"/api/subscriptions/insights?start_date=2026-01-01&end_date=2026-01-31&coverage_target=0.6", "")
	if insRec.Code != http.StatusOK {
		t.Fatalf("GET /api/subscriptions/insights status = %d, want 200 (body=%s)", insRec.Code, insRec.Body.String())
	}
	var ins SubscriptionInsightsOutput
	if err := json.Unmarshal(insRec.Body.Bytes(), &ins.Body); err != nil {
		t.Fatalf("decode insights: %v", err)
	}

	// Monthly spend today (Jan 31): Netflix $20 (2000) + Bundle $15 (1500) = 3500 minor (zero double counting).
	if ins.Body.MonthlyEquivalentMinor != 3500 {
		t.Errorf("monthly_equivalent_minor = %d, want 3500", ins.Body.MonthlyEquivalentMinor)
	}
	// Window cost (Jan 1..31): Netflix 15*(1000/31)+16*(2000/31) = 1516.13 + Bundle 1500 = 3016 minor.
	if ins.Body.WindowCostMinor != 3016 {
		t.Errorf("window_cost_minor = %d, want 3016", ins.Body.WindowCostMinor)
	}
	if ins.Body.MetricMode != "cost_per_hour" || ins.Body.CostPerHourMinor == nil {
		t.Errorf("expected cost_per_hour mode at 100%% duration coverage, got mode=%s cph=%v", ins.Body.MetricMode, ins.Body.CostPerHourMinor)
	}
	if ins.Body.DesiredTitleCount != 3 || ins.Body.CoveredDesiredTitleCount != 3 {
		t.Errorf("watchlist coverage = %d/%d, want 3/3", ins.Body.CoveredDesiredTitleCount, ins.Body.DesiredTitleCount)
	}
	if ins.Body.Rotation.Recommended == nil || ins.Body.Rotation.Recommended.MonthlySavingsMinor != 2000 {
		t.Errorf("expected rotation planner to suggest pausing Netflix (saving 2000 minor) while keeping must_keep bundle (66.7%% >= 60%%), got %+v", ins.Body.Rotation.Recommended)
	}

	// 8. GET /api/profiles/{id}/home returns upcoming renewals sorted by days_until.
	homeRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodGet, "/api/profiles/"+prof.ID+"/home", "")
	if homeRec.Code != http.StatusOK {
		t.Fatalf("GET /api/profiles/{id}/home status = %d, want 200 (body=%s)", homeRec.Code, homeRec.Body.String())
	}
	var home HomeOutput
	if err := json.Unmarshal(homeRec.Body.Bytes(), &home.Body); err != nil {
		t.Fatalf("decode home: %v", err)
	}
	if len(home.Body.UpcomingRenewals) != 2 {
		t.Fatalf("home upcoming_renewals len = %d, want 2", len(home.Body.UpcomingRenewals))
	}
	if home.Body.UpcomingRenewals[0].Name != "Netflix Standard" || home.Body.UpcomingRenewals[0].DaysUntil != 5 {
		t.Errorf("first renewal = %+v, want Netflix Standard in 5 days", home.Body.UpcomingRenewals[0])
	}
}

func TestSubscriptionInsightsProfilePINProtection(t *testing.T) {
	srv, password := newTestServer(t, nil)
	cookie, csrf := loginTestSession(t, srv, password)

	// Create a PIN-locked profile.
	profRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/profiles", `{
		"name": "LockedBob",
		"kind": "individual",
		"pin": "2468"
	}`)
	if profRec.Code != http.StatusCreated {
		t.Fatalf("create locked profile status = %d, want 201 (body=%s)", profRec.Code, profRec.Body.String())
	}
	var prof ProfileDTO
	if err := json.Unmarshal(profRec.Body.Bytes(), &prof); err != nil {
		t.Fatalf("decode profile: %v", err)
	}

	// Insights scoped to the locked profile must return 403 Forbidden.
	lockedRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodGet, "/api/subscriptions/insights?profile_id="+prof.ID, "")
	if lockedRec.Code != http.StatusForbidden {
		t.Fatalf("locked profile insights status = %d, want 403 (body=%s)", lockedRec.Code, lockedRec.Body.String())
	}

	// Unlock profile via POST /api/profiles/{id}/select with the PIN.
	selRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/profiles/"+prof.ID+"/select", `{"pin":"2468"}`)
	if selRec.Code != http.StatusOK {
		t.Fatalf("select locked profile status = %d, want 200 (body=%s)", selRec.Code, selRec.Body.String())
	}

	// Now insights scoped to the unlocked profile returns 200 OK.
	okRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodGet, "/api/subscriptions/insights?profile_id="+prof.ID, "")
	if okRec.Code != http.StatusOK {
		t.Fatalf("unlocked profile insights status = %d, want 200 (body=%s)", okRec.Code, okRec.Body.String())
	}
}

func TestSubscriptionInsightsPINIsolationInDefaultAndHouseholdScopes(t *testing.T) {
	fixedNow := time.Date(2026, 1, 31, 18, 0, 0, 0, time.UTC)
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time { return fixedNow }
		opts.DefaultTimezone = "UTC"
		opts.DefaultRegion = "US"
	})
	cookie, csrf := loginTestSession(t, srv, password)

	// Create unlocked Alice, PIN-locked Bob, and a Household profile containing both.
	aliceRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/profiles", `{"name":"Alice","kind":"individual"}`)
	if aliceRec.Code != http.StatusCreated {
		t.Fatalf("create Alice status = %d", aliceRec.Code)
	}
	var alice ProfileDTO
	_ = json.Unmarshal(aliceRec.Body.Bytes(), &alice)

	bobRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/profiles", `{"name":"LockedBob","kind":"individual","pin":"1357"}`)
	if bobRec.Code != http.StatusCreated {
		t.Fatalf("create Bob status = %d", bobRec.Code)
	}
	var bob ProfileDTO
	_ = json.Unmarshal(bobRec.Body.Bytes(), &bob)

	houseRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/profiles",
		`{"name":"Household","kind":"household","member_profile_ids":["`+alice.ID+`","`+bob.ID+`"]}`)
	if houseRec.Code != http.StatusCreated {
		t.Fatalf("create Household status = %d (body=%s)", houseRec.Code, houseRec.Body.String())
	}
	var house ProfileDTO
	_ = json.Unmarshal(houseRec.Body.Bytes(), &house)

	// Seed a title, watch event (2h verified duration), and watchlist entry ONLY for LockedBob.
	ctx := context.Background()
	nowStr := fixedNow.Format(time.RFC3339)
	futureStr := fixedNow.Add(48 * time.Hour).Format(time.RFC3339)
	if err := srv.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: "t_bob", Type: "movie", Title: "Bob Secret Movie",
			RuntimeMinutes: sql.NullInt64{Int64: 120, Valid: true},
			MetadataJson:   "{}", FetchedAt: nowStr,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertLibraryEntry(ctx, sqlc.UpsertLibraryEntryParams{
			ProfileID: bob.ID, TitleID: "t_bob", Watchlist: 1,
			CreatedAt: nowStr, UpdatedAt: nowStr,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
			ID: "av_bob", TitleID: "t_bob", ProviderID: "netflix", TmdbProviderID: 8,
			Region: "US", OfferType: "flatrate", ObservedAt: nowStr, ExpiresAt: futureStr,
		}); err != nil {
			return err
		}
		if _, err := q.CreateWatchEvent(ctx, sqlc.CreateWatchEventParams{
			ID: "we_bob", ProfileID: sql.NullString{String: bob.ID, Valid: true},
			TitleID: "t_bob", ProviderID: sql.NullString{String: "netflix", Valid: true},
			Source: "manual", WatchedDate: "2026-01-15",
			ProgressSeconds: sql.NullInt64{Int64: 7200, Valid: true},
			CompletionState: "completed", CreatedAt: nowStr,
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed bob data: %v", err)
	}

	// Create Netflix subscription.
	subRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/subscriptions", `{
		"name": "Netflix", "billing_interval": "monthly", "started_on": "2026-01-01",
		"price_periods": [{"currency": "USD", "amount_minor": 1500, "effective_from": "2026-01-01"}],
		"entitlements": [{"provider_id": "netflix"}]
	}`)
	if subRec.Code != http.StatusCreated {
		t.Fatalf("create sub status = %d", subRec.Code)
	}

	// Helper to fetch insights.
	fetchInsights := func(query string) SubscriptionInsightsOutput {
		t.Helper()
		rec := doAuthedJSON(t, srv, cookie, csrf, http.MethodGet, "/api/subscriptions/insights"+query, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET insights%s status = %d (body=%s)", query, rec.Code, rec.Body.String())
		}
		var out SubscriptionInsightsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatalf("decode insights: %v", err)
		}
		return out
	}

	// 1. Default scope (no profile_id): LockedBob must contribute ZERO events, ZERO time, ZERO watchlist.
	defLocked := fetchInsights("?window_days=30")
	if defLocked.Body.TotalWatchEvents != 0 || defLocked.Body.TotalObservedSeconds != 0 || defLocked.Body.DesiredTitleCount != 0 {
		t.Fatalf("default scope leaked locked profile data: events=%d secs=%d desired=%d",
			defLocked.Body.TotalWatchEvents, defLocked.Body.TotalObservedSeconds, defLocked.Body.DesiredTitleCount)
	}

	// 2. Explicit household profile scope: LockedBob (member) must still contribute ZERO until unlocked.
	houseLocked := fetchInsights("?window_days=30&profile_id=" + house.ID)
	if houseLocked.Body.TotalWatchEvents != 0 || houseLocked.Body.TotalObservedSeconds != 0 || houseLocked.Body.DesiredTitleCount != 0 {
		t.Fatalf("household scope leaked locked member data: events=%d secs=%d desired=%d",
			houseLocked.Body.TotalWatchEvents, houseLocked.Body.TotalObservedSeconds, houseLocked.Body.DesiredTitleCount)
	}

	// 3. Unlock Bob via PIN -> both default scope and household profile scope now include Bob's data.
	selRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/profiles/"+bob.ID+"/select", `{"pin":"1357"}`)
	if selRec.Code != http.StatusOK {
		t.Fatalf("unlock Bob status = %d (body=%s)", selRec.Code, selRec.Body.String())
	}

	defUnlocked := fetchInsights("?window_days=30")
	if defUnlocked.Body.TotalWatchEvents != 1 || defUnlocked.Body.TotalObservedSeconds != 7200 || defUnlocked.Body.DesiredTitleCount != 1 {
		t.Fatalf("default scope after unlock = events=%d secs=%d desired=%d, want 1/7200/1",
			defUnlocked.Body.TotalWatchEvents, defUnlocked.Body.TotalObservedSeconds, defUnlocked.Body.DesiredTitleCount)
	}
	houseUnlocked := fetchInsights("?window_days=30&profile_id=" + house.ID)
	if houseUnlocked.Body.TotalWatchEvents != 1 || houseUnlocked.Body.TotalObservedSeconds != 7200 || houseUnlocked.Body.DesiredTitleCount != 1 {
		t.Fatalf("household scope after unlock = events=%d secs=%d desired=%d, want 1/7200/1",
			houseUnlocked.Body.TotalWatchEvents, houseUnlocked.Body.TotalObservedSeconds, houseUnlocked.Body.DesiredTitleCount)
	}
}

func TestSubscriptionInsightsCalendarDateWindowInAmericaNewYork(t *testing.T) {
	// 2026-01-31 20:00:00 EST -> local calendar date in America/New_York is 2026-01-31.
	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	fixedNow := time.Date(2026, 1, 31, 20, 0, 0, 0, nyLoc)
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time { return fixedNow }
		opts.DefaultTimezone = "America/New_York"
	})
	cookie, csrf := loginTestSession(t, srv, password)

	// Test both default window (window_days=30) and explicit end_date=2026-01-31.
	for _, query := range []string{
		"?window_days=30",
		"?window_days=30&end_date=2026-01-31",
	} {
		rec := doAuthedJSON(t, srv, cookie, csrf, http.MethodGet, "/api/subscriptions/insights"+query, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET insights%s status = %d (body=%s)", query, rec.Code, rec.Body.String())
		}
		var out SubscriptionInsightsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatalf("decode insights: %v", err)
		}
		if out.Body.WindowDays != 30 {
			t.Errorf("%s: window_days = %d, want 30 (start=%s end=%s)", query, out.Body.WindowDays, out.Body.WindowStart, out.Body.WindowEnd)
		}
		if out.Body.WindowStart != "2026-01-02" || out.Body.WindowEnd != "2026-01-31" {
			t.Errorf("%s: window = [%s..%s], want [2026-01-02..2026-01-31]", query, out.Body.WindowStart, out.Body.WindowEnd)
		}
	}
}

func TestPhase1TMDBAvailabilityResolvesToCanonicalNetflixEntitlement(t *testing.T) {
	fixedNow := time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)
	srv, password := newTestServer(t, func(opts *ServerOptions) {
		opts.Now = func() time.Time { return fixedNow }
		opts.DefaultTimezone = "UTC"
		opts.DefaultRegion = "US"
	})
	cookie, csrf := loginTestSession(t, srv, password)

	profRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/profiles", `{"name":"Alice","kind":"individual"}`)
	var prof ProfileDTO
	_ = json.Unmarshal(profRec.Body.Bytes(), &prof)

	// Seed a Phase 1 style availability row using provider_id = 'tmdb-8' (before Phase 2 canonical seeding).
	ctx := context.Background()
	nowStr := fixedNow.Format(time.RFC3339)
	futureStr := fixedNow.Add(48 * time.Hour).Format(time.RFC3339)
	if err := srv.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.UpsertProvider(ctx, sqlc.UpsertProviderParams{
			ID: "tmdb-8", DisplayName: "Netflix (Phase 1)", HomeUrl: "https://www.themoviedb.org", IsActive: 1,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID: "t_p1", Type: "movie", Title: "Legacy Cached Movie",
			MetadataJson: "{}", FetchedAt: nowStr,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertLibraryEntry(ctx, sqlc.UpsertLibraryEntryParams{
			ProfileID: prof.ID, TitleID: "t_p1", Watchlist: 1,
			CreatedAt: nowStr, UpdatedAt: nowStr,
		}); err != nil {
			return err
		}
		if _, err := q.UpsertAvailability(ctx, sqlc.UpsertAvailabilityParams{
			ID: "av_legacy_tmdb8", TitleID: "t_p1", ProviderID: "tmdb-8", TmdbProviderID: 8,
			Region: "US", OfferType: "flatrate", ObservedAt: nowStr, ExpiresAt: futureStr,
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed legacy tmdb-8 availability: %v", err)
	}

	// Create a Phase 2 subscription entitled to canonical 'netflix'.
	subRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodPost, "/api/subscriptions", `{
		"name": "Netflix", "billing_interval": "monthly", "started_on": "2026-01-01",
		"price_periods": [{"currency": "USD", "amount_minor": 1599, "effective_from": "2026-01-01"}],
		"entitlements": [{"provider_id": "netflix"}]
	}`)
	if subRec.Code != http.StatusCreated {
		t.Fatalf("create netflix sub status = %d", subRec.Code)
	}

	// Without any catalog refresh, insights must immediately resolve tmdb-8 -> netflix for watchlist coverage!
	insRec := doAuthedJSON(t, srv, cookie, csrf, http.MethodGet, "/api/subscriptions/insights?window_days=30", "")
	if insRec.Code != http.StatusOK {
		t.Fatalf("GET insights status = %d (body=%s)", insRec.Code, insRec.Body.String())
	}
	var ins SubscriptionInsightsOutput
	_ = json.Unmarshal(insRec.Body.Bytes(), &ins.Body)
	if ins.Body.DesiredTitleCount != 1 || ins.Body.CoveredDesiredTitleCount != 1 || ins.Body.WatchlistCoveragePct != 100.0 {
		t.Fatalf("expected legacy tmdb-8 availability to cover 1/1 (100%%) for canonical netflix, got %d/%d (%.1f%%)",
			ins.Body.CoveredDesiredTitleCount, ins.Body.DesiredTitleCount, ins.Body.WatchlistCoveragePct)
	}
}
