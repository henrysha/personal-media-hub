package subscriptions

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	IntervalMonthly      = "monthly"
	IntervalQuarterly    = "quarterly"
	IntervalAnnual       = "annual"
	IntervalWeekly       = "weekly"
	IntervalCustomMonths = "custom_months"

	StatusActive   = "active"
	StatusPaused   = "paused"
	StatusCanceled = "canceled"
	StatusExpired  = "expired"

	PlanTierPaid = "paid"
	PlanTierFree = "free"

	MetricModeCostPerHour      = "cost_per_hour"
	MetricModeUtilizationProxy = "utilization_proxy"

	// MinDurationCoverageForCostPerHour is the Design Doc Section 10 threshold (70%)
	// required before displaying cost per observed hour instead of utilization proxy.
	MinDurationCoverageForCostPerHour = 0.70

	// MaxExactRotationPlans caps exact 2^k enumeration so degenerate inputs remain fast.
	MaxExactRotationPlans = 14

	// DefaultReportingCurrency is used when settings.reporting_currency is unset.
	DefaultReportingCurrency = "USD"
)

var (
	ErrInvalidInterval        = errors.New("invalid billing_interval")
	ErrInvalidStatus          = errors.New("invalid subscription status")
	ErrInvalidPlanTier        = errors.New("invalid subscription plan_tier (expected paid or free)")
	ErrInvalidDate            = errors.New("invalid calendar date (expected YYYY-MM-DD)")
	ErrInvalidCurrency        = errors.New("invalid ISO 4217 currency code (expected 3 uppercase letters)")
	ErrInvalidFXRate          = errors.New("reporting_fx_rate must be > 0 (and 1.0 when currency matches reporting_currency)")
	ErrInvalidPriceRange      = errors.New("effective_to must be on or after effective_from")
	ErrOverlappingPricePeriod = errors.New("subscription price periods must not overlap")
	ErrInvalidCostWeight      = errors.New("cost_weight must be > 0")
)

// Subscription is the domain representation of a single or bundled plan.
type Subscription struct {
	ID              string
	Name            string
	BillingInterval string
	IntervalMonths  int
	StartedOn       string // YYYY-MM-DD
	EndedOn         string // optional YYYY-MM-DD
	NextRenewalOn   string // optional YYYY-MM-DD
	Status          string
	PlanTier        string
	MustKeep        bool
	CommitmentUntil string // optional YYYY-MM-DD
	Notes           string
	PricePeriods    []PricePeriod
	Entitlements    []Entitlement
}

// PricePeriod is one effective-dated price interval for a subscription.
type PricePeriod struct {
	ID              string
	SubscriptionID  string
	Currency        string  // 3-letter ISO 4217
	AmountMinor     int64   // minor units in Currency
	ReportingFXRate float64 // multiplier into reporting_currency minor units
	EffectiveFrom   string  // YYYY-MM-DD inclusive
	EffectiveTo     string  // optional YYYY-MM-DD inclusive; "" = open-ended
}

// Entitlement maps a subscription to a streaming provider with an allocation weight.
type Entitlement struct {
	ProviderID   string
	ProviderName string
	PlanTier     string
	CostWeight   float64
}

// WatchObservation is one active (non-voided, non-superseded) watch event in the window.
type WatchObservation struct {
	EventID               string
	TitleID               string
	EpisodeID             string
	ProviderID            string
	WatchedDate           string // YYYY-MM-DD
	ProgressSeconds       int64
	CompletionState       string // "completed" | "in_progress" | "started"
	EpisodeRuntimeSeconds int64
	TitleRuntimeMinutes   int64
	TitleType             string
}

// DesiredTitle is a watchlist / watching title eligible for watchlist coverage.
type DesiredTitle struct {
	TitleID string
	Title   string
}

// ProviderAvailability maps title availability on a provider in the configured region.
type ProviderAvailability struct {
	TitleID    string
	ProviderID string
	Stale      bool
}

// InsightsInput bundles all pure inputs for computing subscription analytics and rotation plans.
type InsightsInput struct {
	ReportingCurrency string
	Today             string // YYYY-MM-DD
	WindowStart       string // YYYY-MM-DD inclusive
	WindowEnd         string // YYYY-MM-DD inclusive
	CoverageTarget    float64
	Subscriptions     []Subscription
	ProviderNames     map[string]string
	WatchEvents       []WatchObservation
	DesiredTitles     []DesiredTitle
	Availability      []ProviderAvailability
}

// InsightsReport is the computed subscription intelligence summary.
type InsightsReport struct {
	ReportingCurrency          string
	Today                      string
	WindowStart                string
	WindowEnd                  string
	WindowDays                 int
	ActiveSubscriptionCount    int
	MonthlyEquivalentMinor     int64
	WindowCostMinor            int64
	TotalWatchEvents           int
	TotalDistinctTitlesWatched int
	TotalObservedSeconds       int64
	DurationCoveragePct        float64
	MetricMode                 string
	CostPerHourMinor           *int64
	DesiredTitleCount          int
	CoveredDesiredTitleCount   int
	WatchlistCoveragePct       float64
	StaleAvailabilityCount     int
	Subscriptions              []SubscriptionInsight
	Providers                  []ProviderInsight
	UpcomingRenewals           []UpcomingRenewal
	Rotation                   RotationPlan
}

// SubscriptionInsight holds per-subscription spend, utilization, and watchlist coverage.
type SubscriptionInsight struct {
	SubscriptionID             string
	Name                       string
	Status                     string
	BillingInterval            string
	IntervalMonths             int
	MustKeep                   bool
	CommitmentUntil            string
	LockedReason               string // "", "must_keep", "commitment"
	NextRenewalOn              string
	ActivePeriod               *PricePeriod
	MonthlyEquivalentMinor     int64
	WindowCostMinor            int64
	EntitledProviderIDs        []string
	WatchEventCount            int
	DistinctTitlesWatched      int
	ObservedSeconds            int64
	DurationCoveragePct        float64
	MetricMode                 string
	CostPerHourMinor           *int64
	WatchlistCoveredCount      int
	WatchlistCoveragePct       float64
}

// ProviderInsight holds per-provider bundle-allocated spend, utilization, and coverage.
type ProviderInsight struct {
	ProviderID             string
	ProviderName           string
	Entitled               bool
	MonthlyEquivalentMinor int64
	WindowCostMinor        int64
	WatchEventCount        int
	DistinctTitlesWatched  int
	ObservedSeconds        int64
	DurationCoveragePct    float64
	MetricMode             string
	CostPerHourMinor       *int64
	WatchlistCoveredCount  int
	WatchlistCoveragePct   float64
}

// UpcomingRenewal represents a renewal date reminder for active subscriptions.
type UpcomingRenewal struct {
	SubscriptionID         string
	Name                   string
	NextRenewalOn          string
	DaysUntil              int
	BillingInterval        string
	Currency               string
	AmountMinor            int64
	ReportingAmountMinor   int64
	MonthlyEquivalentMinor int64
	MustKeep               bool
	CommitmentUntil        string
}

// RotationPlan holds constraint-aware 2^k subset recommendations and disclaimers.
type RotationPlan struct {
	TargetCoveragePct          float64
	EvaluatedRotatableCount    int
	ExactSearchComplete        bool
	CurrentMonthlyMinor        int64
	CurrentCoveredCount        int
	CurrentCoveragePct         float64
	Recommended                *RotationOption
	Options                    []RotationOption
	Disclaimers                []string
}

// RotationOption is one candidate subset of active subscriptions.
type RotationOption struct {
	Label                     string
	KeepSubscriptionIDs       []string
	PauseSubscriptionIDs      []string
	MonthlyEquivalentMinor    int64
	MonthlySavingsMinor       int64
	CoveredDesiredTitleCount  int
	WatchlistCoveragePct      float64
	MeetsTarget               bool
}

// NormalizeInterval validates billing_interval and returns the canonical interval and interval_months.
func NormalizeInterval(interval string, intervalMonths int) (string, int, error) {
	switch strings.ToLower(strings.TrimSpace(interval)) {
	case IntervalMonthly:
		return IntervalMonthly, 1, nil
	case IntervalQuarterly:
		return IntervalQuarterly, 3, nil
	case IntervalAnnual:
		return IntervalAnnual, 12, nil
	case IntervalWeekly:
		return IntervalWeekly, 1, nil
	case IntervalCustomMonths:
		if intervalMonths < 1 {
			return "", 0, fmt.Errorf("%w: custom_months requires interval_months >= 1", ErrInvalidInterval)
		}
		return IntervalCustomMonths, intervalMonths, nil
	default:
		return "", 0, fmt.Errorf("%w: %q", ErrInvalidInterval, interval)
	}
}

// ValidateStatus verifies a subscription status value.
func ValidateStatus(status string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(status))
	switch s {
	case StatusActive, StatusPaused, StatusCanceled, StatusExpired:
		return s, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidStatus, status)
	}
}

// NormalizePlanTier validates a subscription plan_tier value, defaulting empty to "paid".
func NormalizePlanTier(tier string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(tier))
	if t == "" {
		return PlanTierPaid, nil
	}
	switch t {
	case PlanTierPaid, PlanTierFree:
		return t, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidPlanTier, tier)
	}
}

// ParseDate parses a strict YYYY-MM-DD calendar date.
func ParseDate(s string) (time.Time, error) {
	if len(s) != 10 {
		return time.Time{}, fmt.Errorf("%w: %q", ErrInvalidDate, s)
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %q", ErrInvalidDate, s)
	}
	return t, nil
}

// NormalizeCurrency validates an ISO 4217 3-letter currency code and uppercases it.
func NormalizeCurrency(code string) (string, error) {
	c := strings.ToUpper(strings.TrimSpace(code))
	if len(c) != 3 {
		return "", fmt.Errorf("%w: %q", ErrInvalidCurrency, code)
	}
	for i := 0; i < 3; i++ {
		if c[i] < 'A' || c[i] > 'Z' {
			return "", fmt.Errorf("%w: %q", ErrInvalidCurrency, code)
		}
	}
	return c, nil
}

// ValidatePricePeriod validates a single price period against reportingCurrency.
func ValidatePricePeriod(p PricePeriod, reportingCurrency string) (PricePeriod, error) {
	cur, err := NormalizeCurrency(p.Currency)
	if err != nil {
		return PricePeriod{}, err
	}
	p.Currency = cur

	if p.AmountMinor < 0 {
		return PricePeriod{}, errors.New("amount_minor must be >= 0")
	}

	repCur := strings.ToUpper(strings.TrimSpace(reportingCurrency))
	if repCur == "" {
		repCur = DefaultReportingCurrency
	}
	if p.Currency == repCur {
		if p.ReportingFXRate == 0 {
			p.ReportingFXRate = 1.0
		} else if math.Abs(p.ReportingFXRate-1.0) > 1e-9 {
			return PricePeriod{}, fmt.Errorf("%w: got %v for matching currency %s", ErrInvalidFXRate, p.ReportingFXRate, repCur)
		}
	} else {
		if p.ReportingFXRate <= 0 || math.IsNaN(p.ReportingFXRate) || math.IsInf(p.ReportingFXRate, 0) {
			return PricePeriod{}, fmt.Errorf("%w: non-reporting currency %s requires explicit positive reporting_fx_rate to %s", ErrInvalidFXRate, p.Currency, repCur)
		}
	}

	fromDate, err := ParseDate(p.EffectiveFrom)
	if err != nil {
		return PricePeriod{}, fmt.Errorf("effective_from: %w", err)
	}
	if p.EffectiveTo != "" {
		toDate, err := ParseDate(p.EffectiveTo)
		if err != nil {
			return PricePeriod{}, fmt.Errorf("effective_to: %w", err)
		}
		if toDate.Before(fromDate) {
			return PricePeriod{}, ErrInvalidPriceRange
		}
	}
	return p, nil
}

// PeriodsOverlap reports whether two inclusive calendar-date periods overlap.
func PeriodsOverlap(a, b PricePeriod) bool {
	// a ends before b starts?
	if a.EffectiveTo != "" && a.EffectiveTo < b.EffectiveFrom {
		return false
	}
	// b ends before a starts?
	if b.EffectiveTo != "" && b.EffectiveTo < a.EffectiveFrom {
		return false
	}
	return true
}

// ValidatePricePeriods verifies that every period is valid and no two overlap.
func ValidatePricePeriods(periods []PricePeriod, reportingCurrency string) error {
	validated := make([]PricePeriod, len(periods))
	for i, p := range periods {
		vp, err := ValidatePricePeriod(p, reportingCurrency)
		if err != nil {
			return err
		}
		validated[i] = vp
	}
	sort.Slice(validated, func(i, j int) bool {
		if validated[i].EffectiveFrom != validated[j].EffectiveFrom {
			return validated[i].EffectiveFrom < validated[j].EffectiveFrom
		}
		return validated[i].EffectiveTo < validated[j].EffectiveTo
	})
	for i := 1; i < len(validated); i++ {
		if PeriodsOverlap(validated[i-1], validated[i]) {
			return fmt.Errorf("%w: [%s..%s] overlaps [%s..%s]",
				ErrOverlappingPricePeriod,
				validated[i-1].EffectiveFrom, openLabel(validated[i-1].EffectiveTo),
				validated[i].EffectiveFrom, openLabel(validated[i].EffectiveTo),
			)
		}
	}
	return nil
}

// CheckAppendPricePeriod validates appending candidate to existing periods.
// When closePrevious is true and an existing open-ended period starts strictly before
// candidate.EffectiveFrom, it returns that period's ID and the closing date
// (candidate.EffectiveFrom - 1 day) after verifying no remaining overlap exists.
func CheckAppendPricePeriod(existing []PricePeriod, candidate PricePeriod, reportingCurrency string, closePrevious bool) (closeID string, closeTo string, err error) {
	vc, err := ValidatePricePeriod(candidate, reportingCurrency)
	if err != nil {
		return "", "", err
	}
	candFrom, _ := ParseDate(vc.EffectiveFrom)

	working := make([]PricePeriod, len(existing))
	copy(working, existing)

	if closePrevious {
		for i := range working {
			if working[i].EffectiveTo == "" && working[i].EffectiveFrom < vc.EffectiveFrom {
				prevEnd := candFrom.AddDate(0, 0, -1).Format("2006-01-02")
				working[i].EffectiveTo = prevEnd
				closeID = working[i].ID
				closeTo = prevEnd
				break
			}
		}
	}

	for _, p := range working {
		if PeriodsOverlap(p, vc) {
			return "", "", fmt.Errorf("%w: new period [%s..%s] overlaps existing [%s..%s]",
				ErrOverlappingPricePeriod,
				vc.EffectiveFrom, openLabel(vc.EffectiveTo),
				p.EffectiveFrom, openLabel(p.EffectiveTo),
			)
		}
	}
	return closeID, closeTo, nil
}

func openLabel(s string) string {
	if s == "" {
		return "open"
	}
	return s
}

// MonthlyEquivalentFloat computes a price period's monthly-equivalent cost in
// reporting currency minor units.
func MonthlyEquivalentFloat(interval string, intervalMonths int, p PricePeriod) float64 {
	repMinor := float64(p.AmountMinor) * p.ReportingFXRate
	switch interval {
	case IntervalMonthly:
		return repMinor
	case IntervalQuarterly:
		return repMinor / 3.0
	case IntervalAnnual:
		return repMinor / 12.0
	case IntervalWeekly:
		return repMinor * (52.0 / 12.0)
	case IntervalCustomMonths:
		m := intervalMonths
		if m < 1 {
			m = 1
		}
		return repMinor / float64(m)
	default:
		return repMinor
	}
}

// DailyCostFloat computes the cost accrued on a single calendar day in reporting
// currency minor units, using exact days-in-month / days-in-year denominators.
func DailyCostFloat(day time.Time, interval string, intervalMonths int, p PricePeriod) float64 {
	repMinor := float64(p.AmountMinor) * p.ReportingFXRate
	switch interval {
	case IntervalWeekly:
		return repMinor / 7.0
	case IntervalAnnual:
		return repMinor / float64(daysInYear(day.Year()))
	case IntervalMonthly:
		return repMinor / float64(daysInMonth(day.Year(), day.Month()))
	case IntervalQuarterly:
		return (repMinor / 3.0) / float64(daysInMonth(day.Year(), day.Month()))
	case IntervalCustomMonths:
		m := intervalMonths
		if m < 1 {
			m = 1
		}
		return (repMinor / float64(m)) / float64(daysInMonth(day.Year(), day.Month()))
	default:
		return repMinor / float64(daysInMonth(day.Year(), day.Month()))
	}
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func daysInYear(year int) int {
	if (year%4 == 0 && year%100 != 0) || year%400 == 0 {
		return 366
	}
	return 365
}

// PeriodEffectiveOn returns the price period active on date (YYYY-MM-DD), if any.
func PeriodEffectiveOn(periods []PricePeriod, date string) *PricePeriod {
	for i := range periods {
		p := periods[i]
		if p.EffectiveFrom <= date && (p.EffectiveTo == "" || date <= p.EffectiveTo) {
			cp := p
			return &cp
		}
	}
	return nil
}

// IsActiveOn reports whether a subscription with the given status and calendar
// date bounds is active on today (YYYY-MM-DD, inclusive of both started_on and
// ended_on).
func IsActiveOn(status, startedOn, endedOn, today string) bool {
	if status != StatusActive {
		return false
	}
	if startedOn != "" && startedOn > today {
		return false
	}
	if endedOn != "" && endedOn < today {
		return false
	}
	return true
}

// WindowCostFloat integrates the day-by-day cost of sub across [windowStart, windowEnd]
// inclusive, respecting sub.StartedOn, sub.EndedOn, and dated PricePeriods.
func WindowCostFloat(sub Subscription, windowStart, windowEnd string) (float64, error) {
	startT, err := ParseDate(windowStart)
	if err != nil {
		return 0, err
	}
	endT, err := ParseDate(windowEnd)
	if err != nil {
		return 0, err
	}
	if endT.Before(startT) {
		return 0, nil
	}

	var total float64
	for cur := startT; !cur.After(endT); cur = cur.AddDate(0, 0, 1) {
		ds := cur.Format("2006-01-02")
		if ds < sub.StartedOn {
			continue
		}
		if sub.EndedOn != "" && ds > sub.EndedOn {
			continue
		}
		p := PeriodEffectiveOn(sub.PricePeriods, ds)
		if p == nil {
			continue
		}
		total += DailyCostFloat(cur, sub.BillingInterval, sub.IntervalMonths, *p)
	}
	return total, nil
}

// ComputeInsights computes spend rollups, historical window integrals, bundle-allocated
// provider spend, cost-per-hour vs utilization proxy, watchlist coverage, upcoming
// renewals, and constraint-aware 2^k rotation recommendations.
func ComputeInsights(in InsightsInput) (InsightsReport, error) {
	repCur := strings.ToUpper(strings.TrimSpace(in.ReportingCurrency))
	if repCur == "" {
		repCur = DefaultReportingCurrency
	}

	todayT, err := ParseDate(in.Today)
	if err != nil {
		return InsightsReport{}, fmt.Errorf("today: %w", err)
	}
	winStartT, err := ParseDate(in.WindowStart)
	if err != nil {
		return InsightsReport{}, fmt.Errorf("window_start: %w", err)
	}
	winEndT, err := ParseDate(in.WindowEnd)
	if err != nil {
		return InsightsReport{}, fmt.Errorf("window_end: %w", err)
	}
	if winEndT.Before(winStartT) {
		return InsightsReport{}, errors.New("window_end must be on or after window_start")
	}
	windowDays := int(winEndT.Sub(winStartT)/(24*time.Hour)) + 1

	coverageTarget := in.CoverageTarget
	if coverageTarget <= 0 || coverageTarget > 1 {
		coverageTarget = 0.80
	}

	// Build desired title set and provider -> desired title set map.
	desiredSet := make(map[string]struct{}, len(in.DesiredTitles))
	for _, dt := range in.DesiredTitles {
		desiredSet[dt.TitleID] = struct{}{}
	}
	providerDesiredTitles := make(map[string]map[string]struct{})
	staleCount := 0
	for _, av := range in.Availability {
		if av.Stale {
			staleCount++
			continue
		}
		if _, ok := desiredSet[av.TitleID]; !ok {
			continue
		}
		if providerDesiredTitles[av.ProviderID] == nil {
			providerDesiredTitles[av.ProviderID] = make(map[string]struct{})
		}
		providerDesiredTitles[av.ProviderID][av.TitleID] = struct{}{}
	}

	// Accumulate watch observations overall and per provider.
	type watchStats struct {
		events        int
		withDuration  int
		observedSecs  int64
		distinctTitle map[string]struct{}
	}
	newStats := func() *watchStats {
		return &watchStats{distinctTitle: make(map[string]struct{})}
	}
	addObs := func(st *watchStats, ev WatchObservation) {
		st.events++
		st.distinctTitle[ev.TitleID] = struct{}{}
		if dur, ok := observedDurationSeconds(ev); ok {
			st.withDuration++
			st.observedSecs += dur
		}
	}

	totalWatch := newStats()
	providerWatch := make(map[string]*watchStats)
	for _, ev := range in.WatchEvents {
		if ev.WatchedDate < in.WindowStart || ev.WatchedDate > in.WindowEnd {
			continue
		}
		addObs(totalWatch, ev)
		if ev.ProviderID != "" {
			if providerWatch[ev.ProviderID] == nil {
				providerWatch[ev.ProviderID] = newStats()
			}
			addObs(providerWatch[ev.ProviderID], ev)
		}
	}

	// Per-provider accumulators.
	type providerAcc struct {
		id           string
		name         string
		entitled     bool
		monthlyFloat float64
		windowFloat  float64
	}
	providersByID := make(map[string]*providerAcc)
	getProv := func(id, name string) *providerAcc {
		acc, ok := providersByID[id]
		if !ok {
			if name == "" && in.ProviderNames != nil {
				name = in.ProviderNames[id]
			}
			if name == "" {
				name = id
			}
			acc = &providerAcc{id: id, name: name}
			providersByID[id] = acc
		}
		return acc
	}

	var (
		totalMonthlyFloat float64
		totalWindowFloat  float64
		activeCount       int
		activeEntitledSet = make(map[string]struct{})
		subInsights       = make([]SubscriptionInsight, 0, len(in.Subscriptions))
		upcomingRenewals  = make([]UpcomingRenewal, 0)
		activeSubsForRot  = make([]rotatableSub, 0)
	)

	for _, sub := range in.Subscriptions {
		winCostFloat, err := WindowCostFloat(sub, in.WindowStart, in.WindowEnd)
		if err != nil {
			return InsightsReport{}, fmt.Errorf("subscription %s window cost: %w", sub.ID, err)
		}
		totalWindowFloat += winCostFloat

		isActive := IsActiveOn(sub.Status, sub.StartedOn, sub.EndedOn, in.Today)

		var activePeriod *PricePeriod
		var monthlyFloat float64
		if isActive {
			activeCount++
			activePeriod = PeriodEffectiveOn(sub.PricePeriods, in.Today)
			if activePeriod != nil {
				monthlyFloat = MonthlyEquivalentFloat(sub.BillingInterval, sub.IntervalMonths, *activePeriod)
				totalMonthlyFloat += monthlyFloat
			}
		}

		// Sum entitlement weights to allocate spend proportionally without double-counting.
		var totalWeight float64
		entitledIDs := make([]string, 0, len(sub.Entitlements))
		entitledMap := make(map[string]struct{}, len(sub.Entitlements))
		for _, ent := range sub.Entitlements {
			w := ent.CostWeight
			if w <= 0 {
				w = 1.0
			}
			totalWeight += w
			entitledIDs = append(entitledIDs, ent.ProviderID)
			entitledMap[ent.ProviderID] = struct{}{}
			if isActive {
				activeEntitledSet[ent.ProviderID] = struct{}{}
			}
		}
		sort.Strings(entitledIDs)

		for _, ent := range sub.Entitlements {
			w := ent.CostWeight
			if w <= 0 {
				w = 1.0
			}
			share := w / totalWeight
			acc := getProv(ent.ProviderID, ent.ProviderName)
			if isActive {
				acc.entitled = true
			}
			acc.monthlyFloat += monthlyFloat * share
			acc.windowFloat += winCostFloat * share
		}

		// Subscription-level watch stats (across entitled providers, without double-counting events).
		subWatch := newStats()
		for _, ev := range in.WatchEvents {
			if ev.WatchedDate < in.WindowStart || ev.WatchedDate > in.WindowEnd {
				continue
			}
			if _, ok := entitledMap[ev.ProviderID]; ok {
				addObs(subWatch, ev)
			}
		}

		subCovCount, subCovPct := watchlistCoverageForProviders(entitledMap, providerDesiredTitles, len(desiredSet))
		subDurPct, subMode, subCPH := computeCostPerHour(winCostFloat, subWatch.events, subWatch.withDuration, subWatch.observedSecs)

		lockedReason := ""
		if sub.MustKeep {
			lockedReason = "must_keep"
		} else if sub.CommitmentUntil != "" && sub.CommitmentUntil > in.Today {
			lockedReason = "commitment"
		}

		subInsights = append(subInsights, SubscriptionInsight{
			SubscriptionID:         sub.ID,
			Name:                   sub.Name,
			Status:                 sub.Status,
			BillingInterval:        sub.BillingInterval,
			IntervalMonths:         sub.IntervalMonths,
			MustKeep:               sub.MustKeep,
			CommitmentUntil:        sub.CommitmentUntil,
			LockedReason:           lockedReason,
			NextRenewalOn:          sub.NextRenewalOn,
			ActivePeriod:           activePeriod,
			MonthlyEquivalentMinor: roundMinor(monthlyFloat),
			WindowCostMinor:        roundMinor(winCostFloat),
			EntitledProviderIDs:    entitledIDs,
			WatchEventCount:        subWatch.events,
			DistinctTitlesWatched:  len(subWatch.distinctTitle),
			ObservedSeconds:        subWatch.observedSecs,
			DurationCoveragePct:    subDurPct,
			MetricMode:             subMode,
			CostPerHourMinor:       subCPH,
			WatchlistCoveredCount:  subCovCount,
			WatchlistCoveragePct:   subCovPct,
		})

		if isActive {
			activeSubsForRot = append(activeSubsForRot, rotatableSub{
				id:           sub.ID,
				monthlyFloat: monthlyFloat,
				locked:       lockedReason != "",
				providers:    entitledMap,
			})
		}

		if isActive && sub.NextRenewalOn != "" {
			if renewT, err := ParseDate(sub.NextRenewalOn); err == nil {
				daysUntil := int(renewT.Sub(todayT) / (24 * time.Hour))
				if daysUntil >= 0 && daysUntil <= 60 {
					var cur string
					var amt, repAmt int64
					if activePeriod != nil {
						cur = activePeriod.Currency
						amt = activePeriod.AmountMinor
						repAmt = roundMinor(float64(activePeriod.AmountMinor) * activePeriod.ReportingFXRate)
					} else {
						cur = repCur
					}
					upcomingRenewals = append(upcomingRenewals, UpcomingRenewal{
						SubscriptionID:         sub.ID,
						Name:                   sub.Name,
						NextRenewalOn:          sub.NextRenewalOn,
						DaysUntil:              daysUntil,
						BillingInterval:        sub.BillingInterval,
						Currency:               cur,
						AmountMinor:            amt,
						ReportingAmountMinor:   repAmt,
						MonthlyEquivalentMinor: roundMinor(monthlyFloat),
						MustKeep:               sub.MustKeep,
						CommitmentUntil:        sub.CommitmentUntil,
					})
				}
			}
		}
	}

	// Ensure providers with watch events or desired-title availability appear in breakdown if relevant.
	for pid := range providerWatch {
		getProv(pid, "")
	}

	sort.Slice(upcomingRenewals, func(i, j int) bool {
		if upcomingRenewals[i].DaysUntil != upcomingRenewals[j].DaysUntil {
			return upcomingRenewals[i].DaysUntil < upcomingRenewals[j].DaysUntil
		}
		return upcomingRenewals[i].Name < upcomingRenewals[j].Name
	})

	providerInsights := make([]ProviderInsight, 0, len(providersByID))
	for _, acc := range providersByID {
		pw := providerWatch[acc.id]
		if pw == nil {
			pw = newStats()
		}
		durPct, mode, cph := computeCostPerHour(acc.windowFloat, pw.events, pw.withDuration, pw.observedSecs)
		covCount := len(providerDesiredTitles[acc.id])
		covPct := 0.0
		if len(desiredSet) > 0 {
			covPct = roundPct(float64(covCount) / float64(len(desiredSet)) * 100.0)
		}
		providerInsights = append(providerInsights, ProviderInsight{
			ProviderID:             acc.id,
			ProviderName:           acc.name,
			Entitled:               acc.entitled,
			MonthlyEquivalentMinor: roundMinor(acc.monthlyFloat),
			WindowCostMinor:        roundMinor(acc.windowFloat),
			WatchEventCount:        pw.events,
			DistinctTitlesWatched:  len(pw.distinctTitle),
			ObservedSeconds:        pw.observedSecs,
			DurationCoveragePct:    durPct,
			MetricMode:             mode,
			CostPerHourMinor:       cph,
			WatchlistCoveredCount:  covCount,
			WatchlistCoveragePct:   covPct,
		})
	}
	sort.Slice(providerInsights, func(i, j int) bool {
		if providerInsights[i].MonthlyEquivalentMinor != providerInsights[j].MonthlyEquivalentMinor {
			return providerInsights[i].MonthlyEquivalentMinor > providerInsights[j].MonthlyEquivalentMinor
		}
		if providerInsights[i].WindowCostMinor != providerInsights[j].WindowCostMinor {
			return providerInsights[i].WindowCostMinor > providerInsights[j].WindowCostMinor
		}
		return providerInsights[i].ProviderName < providerInsights[j].ProviderName
	})

	totalDurPct, totalMode, totalCPH := computeCostPerHour(totalWindowFloat, totalWatch.events, totalWatch.withDuration, totalWatch.observedSecs)
	coveredTotal, coveredPct := watchlistCoverageForProviders(activeEntitledSet, providerDesiredTitles, len(desiredSet))

	rotation := computeRotationPlan(activeSubsForRot, providerDesiredTitles, len(desiredSet), coverageTarget, staleCount)

	return InsightsReport{
		ReportingCurrency:          repCur,
		Today:                      in.Today,
		WindowStart:                in.WindowStart,
		WindowEnd:                  in.WindowEnd,
		WindowDays:                 windowDays,
		ActiveSubscriptionCount:    activeCount,
		MonthlyEquivalentMinor:     roundMinor(totalMonthlyFloat),
		WindowCostMinor:            roundMinor(totalWindowFloat),
		TotalWatchEvents:           totalWatch.events,
		TotalDistinctTitlesWatched: len(totalWatch.distinctTitle),
		TotalObservedSeconds:       totalWatch.observedSecs,
		DurationCoveragePct:        totalDurPct,
		MetricMode:                 totalMode,
		CostPerHourMinor:           totalCPH,
		DesiredTitleCount:          len(desiredSet),
		CoveredDesiredTitleCount:   coveredTotal,
		WatchlistCoveragePct:       coveredPct,
		StaleAvailabilityCount:     staleCount,
		Subscriptions:              subInsights,
		Providers:                  providerInsights,
		UpcomingRenewals:           upcomingRenewals,
		Rotation:                   rotation,
	}, nil
}

type rotatableSub struct {
	id           string
	monthlyFloat float64
	locked       bool
	providers    map[string]struct{}
}

func computeRotationPlan(
	activeSubs []rotatableSub,
	providerDesiredTitles map[string]map[string]struct{},
	totalDesired int,
	targetCoverage float64,
	staleAvailabilityCount int,
) RotationPlan {
	var locked []rotatableSub
	var rotatable []rotatableSub
	var currentMonthly float64
	allProviders := make(map[string]struct{})

	for _, s := range activeSubs {
		currentMonthly += s.monthlyFloat
		for p := range s.providers {
			allProviders[p] = struct{}{}
		}
		if s.locked {
			locked = append(locked, s)
		} else {
			rotatable = append(rotatable, s)
		}
	}

	// Deterministic order for rotatable plans.
	sort.Slice(rotatable, func(i, j int) bool {
		if rotatable[i].monthlyFloat != rotatable[j].monthlyFloat {
			return rotatable[i].monthlyFloat > rotatable[j].monthlyFloat
		}
		return rotatable[i].id < rotatable[j].id
	})

	exactComplete := true
	if len(rotatable) > MaxExactRotationPlans {
		// Keep lower-cost tail locked so exact 2^k search stays bounded and fast.
		locked = append(locked, rotatable[MaxExactRotationPlans:]...)
		rotatable = rotatable[:MaxExactRotationPlans]
		exactComplete = false
	}

	currentCovered, currentCovPct := watchlistCoverageForProviders(allProviders, providerDesiredTitles, totalDesired)
	currentMonthlyMinor := roundMinor(currentMonthly)

	var lockedMonthly float64
	lockedProviders := make(map[string]struct{})
	lockedIDs := make([]string, 0, len(locked))
	for _, s := range locked {
		lockedMonthly += s.monthlyFloat
		lockedIDs = append(lockedIDs, s.id)
		for p := range s.providers {
			lockedProviders[p] = struct{}{}
		}
	}
	sort.Strings(lockedIDs)

	type candidate struct {
		keepIDs      []string
		pauseIDs     []string
		monthlyMinor int64
		covered      int
		coverageFrac float64
		coveragePct  float64
		meetsTarget  bool
	}

	k := len(rotatable)
	totalMasks := 1 << k
	var bestMeets *candidate
	var minCost *candidate
	var maxCov *candidate

	evalCandidate := func(mask int) candidate {
		monthly := lockedMonthly
		provs := make(map[string]struct{}, len(lockedProviders)+k)
		for p := range lockedProviders {
			provs[p] = struct{}{}
		}
		keepIDs := make([]string, 0, len(lockedIDs)+k)
		keepIDs = append(keepIDs, lockedIDs...)
		pauseIDs := make([]string, 0, k)

		for i := 0; i < k; i++ {
			if (mask & (1 << i)) != 0 {
				monthly += rotatable[i].monthlyFloat
				keepIDs = append(keepIDs, rotatable[i].id)
				for p := range rotatable[i].providers {
					provs[p] = struct{}{}
				}
			} else {
				pauseIDs = append(pauseIDs, rotatable[i].id)
			}
		}
		sort.Strings(keepIDs)
		sort.Strings(pauseIDs)

		covered, covPct := watchlistCoverageForProviders(provs, providerDesiredTitles, totalDesired)
		covFrac := 1.0
		if totalDesired > 0 {
			covFrac = float64(covered) / float64(totalDesired)
		}
		meets := covFrac+1e-9 >= targetCoverage
		return candidate{
			keepIDs:      keepIDs,
			pauseIDs:     pauseIDs,
			monthlyMinor: roundMinor(monthly),
			covered:      covered,
			coverageFrac: covFrac,
			coveragePct:  covPct,
			meetsTarget:  meets,
		}
	}

	betterCheapest := func(a, b candidate) bool {
		if a.monthlyMinor != b.monthlyMinor {
			return a.monthlyMinor < b.monthlyMinor
		}
		if a.covered != b.covered {
			return a.covered > b.covered
		}
		return len(a.pauseIDs) < len(b.pauseIDs)
	}
	betterMaxCov := func(a, b candidate) bool {
		if a.covered != b.covered {
			return a.covered > b.covered
		}
		if a.monthlyMinor != b.monthlyMinor {
			return a.monthlyMinor < b.monthlyMinor
		}
		return len(a.pauseIDs) < len(b.pauseIDs)
	}

	for mask := 0; mask < totalMasks; mask++ {
		c := evalCandidate(mask)
		if minCost == nil || betterCheapest(c, *minCost) {
			cp := c
			minCost = &cp
		}
		if maxCov == nil || betterMaxCov(c, *maxCov) {
			cp := c
			maxCov = &cp
		}
		if c.meetsTarget && (bestMeets == nil || betterCheapest(c, *bestMeets)) {
			cp := c
			bestMeets = &cp
		}
	}

	toOption := func(label string, c candidate) RotationOption {
		savings := currentMonthlyMinor - c.monthlyMinor
		if savings < 0 {
			savings = 0
		}
		return RotationOption{
			Label:                    label,
			KeepSubscriptionIDs:      c.keepIDs,
			PauseSubscriptionIDs:     c.pauseIDs,
			MonthlyEquivalentMinor:   c.monthlyMinor,
			MonthlySavingsMinor:      savings,
			CoveredDesiredTitleCount: c.covered,
			WatchlistCoveragePct:     c.coveragePct,
			MeetsTarget:              c.meetsTarget,
		}
	}

	var recommended *RotationOption
	options := make([]RotationOption, 0, 3)
	seen := make(map[string]struct{})
	addOpt := func(opt RotationOption) {
		key := strings.Join(opt.KeepSubscriptionIDs, ",")
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		options = append(options, opt)
	}

	if bestMeets != nil {
		opt := toOption(fmt.Sprintf("Target coverage (>= %.0f%%)", targetCoverage*100), *bestMeets)
		recommended = &opt
		addOpt(opt)
	} else if maxCov != nil {
		opt := toOption("Maximum achievable coverage", *maxCov)
		recommended = &opt
		addOpt(opt)
	}
	if minCost != nil {
		addOpt(toOption("Minimum spend (locked plans only)", *minCost))
	}
	if maxCov != nil {
		addOpt(toOption("Maximum watchlist coverage", *maxCov))
	}

	disclaimers := []string{
		"Availability data is cached regionally from TMDB/JustWatch and may be stale or differ by plan tier; verify titles before canceling.",
		"Prepaid annual plans and promotional commitments represent sunk costs until their commitment_until date and are treated as locked.",
		"Pausing or canceling a plan may forfeit grandfathered or promotional pricing upon reactivation; all subscription changes must be performed manually at the provider.",
	}
	if staleAvailabilityCount > 0 {
		disclaimers = append(disclaimers, fmt.Sprintf("%d cached availability offer(s) have passed their refresh TTL and may be out of date.", staleAvailabilityCount))
	}
	if totalDesired == 0 {
		disclaimers = append(disclaimers, "No unwatched watchlist or watching titles were found for this scope; add titles to your watchlist for coverage-based rotation suggestions.")
	}
	if !exactComplete {
		disclaimers = append(disclaimers, fmt.Sprintf("Exact 2^k search was capped at the %d highest-cost rotatable plans; lower-cost plans were held fixed.", MaxExactRotationPlans))
	}

	return RotationPlan{
		TargetCoveragePct:       roundPct(targetCoverage * 100.0),
		EvaluatedRotatableCount: k,
		ExactSearchComplete:     exactComplete,
		CurrentMonthlyMinor:     currentMonthlyMinor,
		CurrentCoveredCount:     currentCovered,
		CurrentCoveragePct:      currentCovPct,
		Recommended:             recommended,
		Options:                 options,
		Disclaimers:             disclaimers,
	}
}

// observedDurationSeconds returns verified/measured viewing duration in seconds.
// Only explicit measured playback durations (ProgressSeconds > 0) count as verified
// viewing time toward the >= 70% cost-per-hour threshold; catalog runtimes on
// missing-duration or incomplete events are intentionally excluded so date-only
// imports (such as 2-column Netflix CSV) fall back to the utilization proxy.
func observedDurationSeconds(ev WatchObservation) (int64, bool) {
	if ev.ProgressSeconds > 0 {
		return ev.ProgressSeconds, true
	}
	return 0, false
}

func computeCostPerHour(windowCostFloat float64, totalEvents, withDuration int, observedSecs int64) (durPct float64, mode string, cph *int64) {
	if totalEvents == 0 {
		return 0, MetricModeUtilizationProxy, nil
	}
	cov := float64(withDuration) / float64(totalEvents)
	durPct = roundPct(cov * 100.0)
	if cov+1e-9 >= MinDurationCoverageForCostPerHour && observedSecs > 0 {
		hours := float64(observedSecs) / 3600.0
		v := roundMinor(windowCostFloat / hours)
		return durPct, MetricModeCostPerHour, &v
	}
	return durPct, MetricModeUtilizationProxy, nil
}

func watchlistCoverageForProviders(
	providers map[string]struct{},
	providerDesiredTitles map[string]map[string]struct{},
	totalDesired int,
) (int, float64) {
	if totalDesired == 0 || len(providers) == 0 {
		return 0, 0
	}
	covered := make(map[string]struct{})
	for pid := range providers {
		for tid := range providerDesiredTitles[pid] {
			covered[tid] = struct{}{}
		}
	}
	return len(covered), roundPct(float64(len(covered)) / float64(totalDesired) * 100.0)
}

func roundMinor(v float64) int64 {
	return int64(math.Round(v))
}

func roundPct(v float64) float64 {
	return math.Round(v*10.0) / 10.0
}
