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
