package subscriptions

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestIntervalNormalizationAndFXConversion(t *testing.T) {
	// Annual $120.00/yr USD -> $10.00/mo (1000 minor)
	annual := PricePeriod{Currency: "USD", AmountMinor: 12000, ReportingFXRate: 1.0, EffectiveFrom: "2026-01-01"}
	if got := roundMinor(MonthlyEquivalentFloat(IntervalAnnual, 12, annual)); got != 1000 {
		t.Fatalf("annual monthly equivalent = %d, want 1000", got)
	}

	// Quarterly €30.00/3mo at 1.10 USD/EUR -> €10/mo -> $11.00/mo (1100 minor)
	quarterly := PricePeriod{Currency: "EUR", AmountMinor: 3000, ReportingFXRate: 1.10, EffectiveFrom: "2026-01-01"}
	if got := roundMinor(MonthlyEquivalentFloat(IntervalQuarterly, 3, quarterly)); got != 1100 {
		t.Fatalf("quarterly EUR->USD monthly equivalent = %d, want 1100", got)
	}

	// Weekly $3.00/wk USD -> 300 * 52 / 12 = 1300 minor ($13.00/mo)
	weekly := PricePeriod{Currency: "USD", AmountMinor: 300, ReportingFXRate: 1.0, EffectiveFrom: "2026-01-01"}
	if got := roundMinor(MonthlyEquivalentFloat(IntervalWeekly, 1, weekly)); got != 1300 {
		t.Fatalf("weekly monthly equivalent = %d, want 1300", got)
	}

	// Custom 6 months $90.00 -> $15.00/mo (1500 minor)
	custom := PricePeriod{Currency: "USD", AmountMinor: 9000, ReportingFXRate: 1.0, EffectiveFrom: "2026-01-01"}
	if got := roundMinor(MonthlyEquivalentFloat(IntervalCustomMonths, 6, custom)); got != 1500 {
		t.Fatalf("custom_months(6) monthly equivalent = %d, want 1500", got)
	}

	// FX validation: non-reporting currency without positive FX rate must fail.
	if _, err := ValidatePricePeriod(PricePeriod{
		Currency: "EUR", AmountMinor: 1000, ReportingFXRate: 0, EffectiveFrom: "2026-01-01",
	}, "USD"); !errors.Is(err, ErrInvalidFXRate) {
		t.Fatalf("expected ErrInvalidFXRate for missing FX on EUR->USD, got %v", err)
	}
	// Matching currency with non-1.0 FX rate must fail.
	if _, err := ValidatePricePeriod(PricePeriod{
		Currency: "USD", AmountMinor: 1000, ReportingFXRate: 1.25, EffectiveFrom: "2026-01-01",
	}, "USD"); !errors.Is(err, ErrInvalidFXRate) {
		t.Fatalf("expected ErrInvalidFXRate for non-1.0 FX on USD->USD, got %v", err)
	}
}

func TestOverlappingPricePeriodsRejected(t *testing.T) {
	existing := []PricePeriod{
		{ID: "p1", Currency: "USD", AmountMinor: 1599, ReportingFXRate: 1.0, EffectiveFrom: "2026-01-01", EffectiveTo: "2026-06-30"},
		{ID: "p2", Currency: "USD", AmountMinor: 1799, ReportingFXRate: 1.0, EffectiveFrom: "2026-07-01", EffectiveTo: ""},
	}

	// Overlap on boundary date 2026-06-30 must be rejected.
	err := ValidatePricePeriods(append(existing, PricePeriod{
		ID: "p3", Currency: "USD", AmountMinor: 1999, ReportingFXRate: 1.0, EffectiveFrom: "2026-06-30", EffectiveTo: "2026-07-05",
	}), "USD")
	if !errors.Is(err, ErrOverlappingPricePeriod) {
		t.Fatalf("expected ErrOverlappingPricePeriod, got %v", err)
	}

	// Appending without closePrevious against open-ended p2 must be rejected.
	_, _, err = CheckAppendPricePeriod(existing, PricePeriod{
		Currency: "USD", AmountMinor: 2199, ReportingFXRate: 1.0, EffectiveFrom: "2026-10-01",
	}, "USD", false)
	if !errors.Is(err, ErrOverlappingPricePeriod) {
		t.Fatalf("expected ErrOverlappingPricePeriod when closePrevious=false, got %v", err)
	}

	// Appending with closePrevious=true closes p2 on 2026-09-30.
	closeID, closeTo, err := CheckAppendPricePeriod(existing, PricePeriod{
		Currency: "USD", AmountMinor: 2199, ReportingFXRate: 1.0, EffectiveFrom: "2026-10-01",
	}, "USD", true)
	if err != nil {
		t.Fatalf("CheckAppendPricePeriod(closePrevious=true) unexpected err: %v", err)
	}
	if closeID != "p2" || closeTo != "2026-09-30" {
		t.Fatalf("got close=(%q, %q), want (p2, 2026-09-30)", closeID, closeTo)
	}
}

func TestWindowCostDayByDayIntegralMidWindowPriceHike(t *testing.T) {
	// January 2026 has 31 days.
	// Days 1..15 (15 days) at $10.00/mo (1000 minor)
	// Days 16..31 (16 days) at $20.00/mo (2000 minor)
	// Exact integral = 15*(1000/31) + 16*(2000/31) = 47000/31 = 1516.129... -> 1516 minor.
	sub := Subscription{
		ID:              "sub_nf",
		Name:            "Netflix",
		BillingInterval: IntervalMonthly,
		IntervalMonths:  1,
		StartedOn:       "2026-01-01",
		Status:          StatusActive,
		PricePeriods: []PricePeriod{
			{ID: "p1", Currency: "USD", AmountMinor: 1000, ReportingFXRate: 1.0, EffectiveFrom: "2026-01-01", EffectiveTo: "2026-01-15"},
			{ID: "p2", Currency: "USD", AmountMinor: 2000, ReportingFXRate: 1.0, EffectiveFrom: "2026-01-16", EffectiveTo: ""},
		},
	}

	got, err := WindowCostFloat(sub, "2026-01-01", "2026-01-31")
	if err != nil {
		t.Fatalf("WindowCostFloat error: %v", err)
	}
	want := 15.0*(1000.0/31.0) + 16.0*(2000.0/31.0)
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("WindowCostFloat = %.6f, want %.6f", got, want)
	}
	if roundMinor(got) != 1516 {
		t.Fatalf("rounded window cost = %d, want 1516", roundMinor(got))
	}

	// Partial-period boundary: started_on 2026-01-11, ended_on 2026-01-20 (5 days @ 1000/31 + 5 days @ 2000/31)
	sub.StartedOn = "2026-01-11"
	sub.EndedOn = "2026-01-20"
	partial, err := WindowCostFloat(sub, "2026-01-01", "2026-01-31")
	if err != nil {
		t.Fatalf("partial WindowCostFloat error: %v", err)
	}
	wantPartial := 5.0*(1000.0/31.0) + 5.0*(2000.0/31.0)
	if math.Abs(partial-wantPartial) > 1e-6 {
		t.Fatalf("partial WindowCostFloat = %.6f, want %.6f", partial, wantPartial)
	}

	// Full non-leap year annual plan $120.00/yr integrates to exact 12000 minor.
	annualSub := Subscription{
		ID:              "sub_annual",
		Name:            "Annual Plan",
		BillingInterval: IntervalAnnual,
		IntervalMonths:  12,
		StartedOn:       "2026-01-01",
		Status:          StatusActive,
		PricePeriods: []PricePeriod{
			{ID: "pa1", Currency: "USD", AmountMinor: 12000, ReportingFXRate: 1.0, EffectiveFrom: "2026-01-01"},
		},
	}
	yearCost, err := WindowCostFloat(annualSub, "2026-01-01", "2026-12-31")
	if err != nil {
		t.Fatalf("annual WindowCostFloat error: %v", err)
	}
	if roundMinor(yearCost) != 12000 {
		t.Fatalf("full-year annual cost = %d, want 12000", roundMinor(yearCost))
	}
}

func TestBundleCostWeightNoDoubleCountingAndDurationCoverageGating(t *testing.T) {
	// Bundle: Disney+ (weight 3) + Hulu (weight 1) = $20.00/mo (2000 minor).
	// Total spend must be 2000 (never 4000!).
	// Disney+ gets 1500 minor (75%), Hulu gets 500 minor (25%).
	//
	// Watch events in January 2026 (31 days -> exact $20.00 window cost):
	// - Disney+: 10 events, 7 with 3600s duration (70% coverage -> cost_per_hour enabled: 1500 / 7h = 214 minor/hr)
	// - Hulu: 10 events, 6 with 3600s duration (60% coverage < 70% -> utilization_proxy, CostPerHourMinor == nil)
	events := make([]WatchObservation, 0, 20)
	for i := 0; i < 10; i++ {
		dur := int64(0)
		if i < 7 {
			dur = 3600
		}
		events = append(events, WatchObservation{
			EventID:         "d_" + string(rune('a'+i)),
			TitleID:         "t_disney",
			ProviderID:      "disney-plus",
			WatchedDate:     "2026-01-10",
			ProgressSeconds: dur,
		})
	}
	for i := 0; i < 10; i++ {
		dur := int64(0)
		if i < 6 {
			dur = 3600
		}
		events = append(events, WatchObservation{
			EventID:         "h_" + string(rune('a'+i)),
			TitleID:         "t_hulu",
			ProviderID:      "hulu",
			WatchedDate:     "2026-01-12",
			ProgressSeconds: dur,
		})
	}

	report, err := ComputeInsights(InsightsInput{
		ReportingCurrency: "USD",
		Today:             "2026-01-31",
		WindowStart:       "2026-01-01",
		WindowEnd:         "2026-01-31",
		Subscriptions: []Subscription{
			{
				ID:              "sub_bundle",
				Name:            "Disney+ Hulu Bundle",
				BillingInterval: IntervalMonthly,
				IntervalMonths:  1,
				StartedOn:       "2026-01-01",
				Status:          StatusActive,
				PricePeriods: []PricePeriod{
					{ID: "pb1", Currency: "USD", AmountMinor: 2000, ReportingFXRate: 1.0, EffectiveFrom: "2026-01-01"},
				},
				Entitlements: []Entitlement{
					{ProviderID: "disney-plus", ProviderName: "Disney+", CostWeight: 3.0},
					{ProviderID: "hulu", ProviderName: "Hulu", CostWeight: 1.0},
				},
			},
		},
		WatchEvents: events,
	})
	if err != nil {
		t.Fatalf("ComputeInsights error: %v", err)
	}

	if report.MonthlyEquivalentMinor != 2000 {
		t.Fatalf("total monthly spend = %d, want 2000 (no double counting)", report.MonthlyEquivalentMinor)
	}
	if report.WindowCostMinor != 2000 {
		t.Fatalf("total window spend = %d, want 2000", report.WindowCostMinor)
	}
	// Combined coverage is 13/20 = 65% < 70%, so overall falls back to utilization_proxy.
	if report.MetricMode != MetricModeUtilizationProxy || report.CostPerHourMinor != nil {
		t.Fatalf("overall metric mode = %s (cph=%v), want utilization_proxy/nil at 65%% coverage", report.MetricMode, report.CostPerHourMinor)
	}

	provMap := map[string]ProviderInsight{}
	for _, p := range report.Providers {
		provMap[p.ProviderID] = p
	}

	dp := provMap["disney-plus"]
	if dp.MonthlyEquivalentMinor != 1500 || dp.WindowCostMinor != 1500 {
		t.Fatalf("disney-plus spend = (%d, %d), want (1500, 1500)", dp.MonthlyEquivalentMinor, dp.WindowCostMinor)
	}
	if dp.MetricMode != MetricModeCostPerHour || dp.CostPerHourMinor == nil {
		t.Fatalf("disney-plus at 70%% coverage should show cost_per_hour, got mode=%s cph=%v", dp.MetricMode, dp.CostPerHourMinor)
	}
	if *dp.CostPerHourMinor != 214 { // 1500 / 7 = 214.28 -> 214
		t.Fatalf("disney-plus cost_per_hour = %d, want 214", *dp.CostPerHourMinor)
	}

	hulu := provMap["hulu"]
	if hulu.MonthlyEquivalentMinor != 500 || hulu.WindowCostMinor != 500 {
		t.Fatalf("hulu spend = (%d, %d), want (500, 500)", hulu.MonthlyEquivalentMinor, hulu.WindowCostMinor)
	}
	if hulu.MetricMode != MetricModeUtilizationProxy || hulu.CostPerHourMinor != nil {
		t.Fatalf("hulu at 60%% coverage should fall back to utilization_proxy, got mode=%s cph=%v", hulu.MetricMode, hulu.CostPerHourMinor)
	}
	if hulu.DurationCoveragePct != 60.0 {
		t.Fatalf("hulu duration coverage = %.1f, want 60.0", hulu.DurationCoveragePct)
	}
}

func TestRotationPlannerMustKeepCommitmentAndAtomicBundles(t *testing.T) {
	// 4 active plans on 2026-06-01:
	// 1. prime (must_keep=true, $12/mo) -> prime-video (covers t1)
	// 2. annual_max (commitment_until=2026-12-31 > today, $10/mo) -> max (covers t2)
	// 3. bundle_dh (rotatable atomic bundle, $15/mo) -> disney-plus + hulu (covers t3, t4)
	// 4. netflix (rotatable, $20/mo) -> netflix (covers t5)
	// Total desired titles: 5 (t1..t5).
	// Target coverage: 80% (4/5 titles).
	// Optimal subset: keep prime (locked) + annual_max (locked) + bundle_dh ($15) -> covers 4/5 = 80%, cost $37/mo (saves $20/mo by pausing netflix).
	report, err := ComputeInsights(InsightsInput{
		ReportingCurrency: "USD",
		Today:             "2026-06-01",
		WindowStart:       "2026-05-01",
		WindowEnd:         "2026-06-01",
		CoverageTarget:    0.80,
		Subscriptions: []Subscription{
			{
				ID: "sub_prime", Name: "Prime", BillingInterval: IntervalMonthly, IntervalMonths: 1,
				StartedOn: "2025-01-01", Status: StatusActive, MustKeep: true,
				PricePeriods: []PricePeriod{{ID: "p1", Currency: "USD", AmountMinor: 1200, ReportingFXRate: 1, EffectiveFrom: "2025-01-01"}},
				Entitlements: []Entitlement{{ProviderID: "prime-video", CostWeight: 1}},
			},
			{
				ID: "sub_max", Name: "Max Annual", BillingInterval: IntervalAnnual, IntervalMonths: 12,
				StartedOn: "2026-01-01", Status: StatusActive, CommitmentUntil: "2026-12-31",
				PricePeriods: []PricePeriod{{ID: "p2", Currency: "USD", AmountMinor: 12000, ReportingFXRate: 1, EffectiveFrom: "2026-01-01"}},
				Entitlements: []Entitlement{{ProviderID: "max", CostWeight: 1}},
			},
			{
				ID: "sub_bundle", Name: "Disney+ Hulu Bundle", BillingInterval: IntervalMonthly, IntervalMonths: 1,
				StartedOn: "2026-01-01", Status: StatusActive,
				PricePeriods: []PricePeriod{{ID: "p3", Currency: "USD", AmountMinor: 1500, ReportingFXRate: 1, EffectiveFrom: "2026-01-01"}},
				Entitlements: []Entitlement{
					{ProviderID: "disney-plus", CostWeight: 1},
					{ProviderID: "hulu", CostWeight: 1},
				},
			},
			{
				ID: "sub_netflix", Name: "Netflix", BillingInterval: IntervalMonthly, IntervalMonths: 1,
				StartedOn: "2026-01-01", Status: StatusActive,
				PricePeriods: []PricePeriod{{ID: "p4", Currency: "USD", AmountMinor: 2000, ReportingFXRate: 1, EffectiveFrom: "2026-01-01"}},
				Entitlements: []Entitlement{{ProviderID: "netflix", CostWeight: 1}},
			},
		},
		DesiredTitles: []DesiredTitle{
			{TitleID: "t1", Title: "One"},
			{TitleID: "t2", Title: "Two"},
			{TitleID: "t3", Title: "Three"},
			{TitleID: "t4", Title: "Four"},
			{TitleID: "t5", Title: "Five"},
		},
		Availability: []ProviderAvailability{
			{TitleID: "t1", ProviderID: "prime-video"},
			{TitleID: "t2", ProviderID: "max"},
			{TitleID: "t3", ProviderID: "disney-plus"},
			{TitleID: "t4", ProviderID: "hulu"},
			{TitleID: "t5", ProviderID: "netflix"},
			{TitleID: "t5", ProviderID: "max", Stale: true},
		},
	})
	if err != nil {
		t.Fatalf("ComputeInsights error: %v", err)
	}

	rot := report.Rotation
	if rot.EvaluatedRotatableCount != 2 || !rot.ExactSearchComplete {
		t.Fatalf("EvaluatedRotatableCount=%d exact=%v, want 2/true", rot.EvaluatedRotatableCount, rot.ExactSearchComplete)
	}
	if rot.Recommended == nil {
		t.Fatal("expected non-nil recommended rotation option")
	}
	rec := rot.Recommended
	if !rec.MeetsTarget || rec.CoveredDesiredTitleCount != 4 || rec.WatchlistCoveragePct != 80.0 {
		t.Fatalf("unexpected recommended coverage: %+v", rec)
	}
	if rec.MonthlyEquivalentMinor != 3700 || rec.MonthlySavingsMinor != 2000 {
		t.Fatalf("recommended spend/savings = (%d, %d), want (3700, 2000)", rec.MonthlyEquivalentMinor, rec.MonthlySavingsMinor)
	}
	if strings.Join(rec.PauseSubscriptionIDs, ",") != "sub_netflix" {
		t.Fatalf("paused = %v, want [sub_netflix]", rec.PauseSubscriptionIDs)
	}
	// Verify must_keep and commitment_until plans are never paused in ANY option.
	for _, opt := range rot.Options {
		for _, pid := range opt.PauseSubscriptionIDs {
			if pid == "sub_prime" || pid == "sub_max" {
				t.Fatalf("locked subscription %s was suggested for pause in option %q", pid, opt.Label)
			}
		}
	}
	// Verify stale-data and sunk-cost disclaimers are present.
	joinedDisclaimers := strings.ToLower(strings.Join(rot.Disclaimers, " "))
	if !strings.Contains(joinedDisclaimers, "stale") || !strings.Contains(joinedDisclaimers, "sunk") {
		t.Fatalf("expected stale and sunk-cost disclaimers, got %v", rot.Disclaimers)
	}
}

func TestRotationPlannerExcludesExpiredOffersFromCoverage(t *testing.T) {
	// t1 has a fresh offer on netflix; t2's ONLY offer (on netflix) is expired/stale.
	// Target coverage is 100% (2/2 titles). Because expired offers must NOT count
	// toward the optimizer's coverage guarantee, netflix covers only 1/2 (50%),
	// MeetsTarget must be false, and StaleAvailabilityCount must be 1.
	report, err := ComputeInsights(InsightsInput{
		ReportingCurrency: "USD",
		Today:             "2026-06-01",
		WindowStart:       "2026-05-01",
		WindowEnd:         "2026-06-01",
		CoverageTarget:    1.0,
		Subscriptions: []Subscription{
			{
				ID: "sub_nf", Name: "Netflix", BillingInterval: IntervalMonthly, IntervalMonths: 1,
				StartedOn: "2026-01-01", Status: StatusActive,
				PricePeriods: []PricePeriod{{ID: "p1", Currency: "USD", AmountMinor: 1500, ReportingFXRate: 1, EffectiveFrom: "2026-01-01"}},
				Entitlements: []Entitlement{{ProviderID: "netflix", CostWeight: 1}},
			},
		},
		DesiredTitles: []DesiredTitle{
			{TitleID: "t1", Title: "Fresh Title"},
			{TitleID: "t2", Title: "Expired Offer Only Title"},
		},
		Availability: []ProviderAvailability{
			{TitleID: "t1", ProviderID: "netflix", Stale: false},
			{TitleID: "t2", ProviderID: "netflix", Stale: true},
		},
	})
	if err != nil {
		t.Fatalf("ComputeInsights error: %v", err)
	}

	if report.StaleAvailabilityCount != 1 {
		t.Fatalf("StaleAvailabilityCount = %d, want 1", report.StaleAvailabilityCount)
	}
	if report.CoveredDesiredTitleCount != 1 || report.WatchlistCoveragePct != 50.0 {
		t.Fatalf("watchlist coverage = %d (%.1f%%), want 1 (50.0%%) excluding stale offer", report.CoveredDesiredTitleCount, report.WatchlistCoveragePct)
	}
	if report.Rotation.Recommended == nil {
		t.Fatal("expected non-nil recommended option")
	}
	if report.Rotation.Recommended.MeetsTarget {
		t.Fatalf("recommended option must NOT meet 100%% target using an expired offer: %+v", report.Rotation.Recommended)
	}
	if report.Rotation.Recommended.CoveredDesiredTitleCount != 1 {
		t.Fatalf("recommended covered count = %d, want 1", report.Rotation.Recommended.CoveredDesiredTitleCount)
	}
}

func TestVerifiedDurationCoverageIgnoresCatalogRuntimeFallback(t *testing.T) {
	// 5 watch events on Netflix that have known catalog runtimes (EpisodeRuntimeSeconds
	// and TitleRuntimeMinutes) but ProgressSeconds == 0 (e.g., 2-col CSV or manual
	// completion without measured viewing duration), plus 1 incomplete event.
	// Verified duration coverage must be 0% (< 70%) and fall back to utilization_proxy.
	report, err := ComputeInsights(InsightsInput{
		ReportingCurrency: "USD",
		Today:             "2026-01-31",
		WindowStart:       "2026-01-01",
		WindowEnd:         "2026-01-31",
		Subscriptions: []Subscription{
			{
				ID: "sub_nf", Name: "Netflix", BillingInterval: IntervalMonthly, IntervalMonths: 1,
				StartedOn: "2026-01-01", Status: StatusActive,
				PricePeriods: []PricePeriod{{ID: "p1", Currency: "USD", AmountMinor: 1500, ReportingFXRate: 1, EffectiveFrom: "2026-01-01"}},
				Entitlements: []Entitlement{{ProviderID: "netflix", CostWeight: 1}},
			},
		},
		WatchEvents: []WatchObservation{
			{EventID: "e1", TitleID: "t1", ProviderID: "netflix", WatchedDate: "2026-01-05", CompletionState: "completed", ProgressSeconds: 0, EpisodeRuntimeSeconds: 3600, TitleRuntimeMinutes: 60, TitleType: "tv"},
			{EventID: "e2", TitleID: "t1", ProviderID: "netflix", WatchedDate: "2026-01-06", CompletionState: "completed", ProgressSeconds: 0, EpisodeRuntimeSeconds: 3600, TitleRuntimeMinutes: 60, TitleType: "tv"},
			{EventID: "e3", TitleID: "t2", ProviderID: "netflix", WatchedDate: "2026-01-07", CompletionState: "completed", ProgressSeconds: 0, TitleRuntimeMinutes: 120, TitleType: "movie"},
			{EventID: "e4", TitleID: "t2", ProviderID: "netflix", WatchedDate: "2026-01-08", CompletionState: "in_progress", ProgressSeconds: 0, TitleRuntimeMinutes: 120, TitleType: "movie"},
			{EventID: "e5", TitleID: "t3", ProviderID: "netflix", WatchedDate: "2026-01-09", CompletionState: "started", ProgressSeconds: 0, EpisodeRuntimeSeconds: 2700, TitleType: "tv"},
		},
	})
	if err != nil {
		t.Fatalf("ComputeInsights error: %v", err)
	}

	if report.TotalWatchEvents != 5 {
		t.Fatalf("TotalWatchEvents = %d, want 5", report.TotalWatchEvents)
	}
	if report.TotalObservedSeconds != 0 || report.DurationCoveragePct != 0 {
		t.Fatalf("observed seconds = %d, coverage = %.1f%%, want 0 / 0%%", report.TotalObservedSeconds, report.DurationCoveragePct)
	}
	if report.MetricMode != MetricModeUtilizationProxy || report.CostPerHourMinor != nil {
		t.Fatalf("expected utilization_proxy with nil CostPerHourMinor, got mode=%s cph=%v", report.MetricMode, report.CostPerHourMinor)
	}
}
