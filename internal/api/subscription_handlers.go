package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
	"github.com/henrysha/personal-media-hub/internal/domain/subscriptions"
)

// ProviderTMDBMappingDTO exposes one TMDB watch-provider mapping for a canonical provider.
type ProviderTMDBMappingDTO struct {
	Region           string `json:"region"`
	TMDBProviderID   int64  `json:"tmdb_provider_id"`
	TierKind         string `json:"tier_kind" enum:"standard,ads,addon_channel"`
	IncludeByDefault bool   `json:"include_by_default"`
}

// ProviderDTO represents a canonical streaming provider and its regional TMDB mappings.
type ProviderDTO struct {
	ID          string                   `json:"id"`
	DisplayName string                   `json:"display_name"`
	HomeURL     string                   `json:"home_url"`
	AccountURL  string                   `json:"account_url,omitempty"`
	IsActive    bool                     `json:"is_active"`
	Mappings    []ProviderTMDBMappingDTO `json:"mappings"`
}

type ListProvidersInput struct {
	Region string `query:"region" maxLength:"8" doc:"Optional ISO 3166-1 alpha-2 region filter (defaults to configured region)"`
}

type ListProvidersOutput struct {
	Body struct {
		Region            string        `json:"region"`
		ReportingCurrency string        `json:"reporting_currency"`
		Providers         []ProviderDTO `json:"providers"`
	}
}

// SubscriptionPricePeriodDTO represents one effective-dated price period.
type SubscriptionPricePeriodDTO struct {
	ID              string  `json:"id"`
	Currency        string  `json:"currency" example:"USD"`
	AmountMinor     int64   `json:"amount_minor" example:"1599"`
	ReportingFXRate float64 `json:"reporting_fx_rate" example:"1"`
	EffectiveFrom   string  `json:"effective_from" example:"2026-01-01"`
	EffectiveTo     string  `json:"effective_to,omitempty" example:"2026-06-30"`
}

// SubscriptionEntitlementDTO represents one provider entitled by a subscription.
type SubscriptionEntitlementDTO struct {
	ProviderID   string  `json:"provider_id"`
	ProviderName string  `json:"provider_name"`
	PlanTier     string  `json:"plan_tier,omitempty"`
	CostWeight   float64 `json:"cost_weight"`
}

// SubscriptionDTO is the full subscription record with dated price periods and entitlements.
type SubscriptionDTO struct {
	ID                     string                       `json:"id"`
	Name                   string                       `json:"name"`
	BillingInterval        string                       `json:"billing_interval" enum:"monthly,quarterly,annual,weekly,custom_months"`
	IntervalMonths         int                          `json:"interval_months"`
	StartedOn              string                       `json:"started_on"`
	EndedOn                string                       `json:"ended_on,omitempty"`
	NextRenewalOn          string                       `json:"next_renewal_on,omitempty"`
	Status                 string                       `json:"status" enum:"active,paused,canceled,expired"`
	PlanTier               string                       `json:"plan_tier" enum:"paid,free"`
	MustKeep               bool                         `json:"must_keep"`
	CommitmentUntil        string                       `json:"commitment_until,omitempty"`
	Notes                  string                       `json:"notes"`
	ReportingCurrency      string                       `json:"reporting_currency"`
	MonthlyEquivalentMinor int64                        `json:"monthly_equivalent_minor"`
	ActivePricePeriod      *SubscriptionPricePeriodDTO  `json:"active_price_period,omitempty"`
	PricePeriods           []SubscriptionPricePeriodDTO `json:"price_periods"`
	Entitlements           []SubscriptionEntitlementDTO `json:"entitlements"`
	CreatedAt              string                       `json:"created_at"`
	UpdatedAt              string                       `json:"updated_at"`
}

type ListSubscriptionsOutput struct {
	Body struct {
		ReportingCurrency string            `json:"reporting_currency"`
		Today             string            `json:"today"`
		Subscriptions     []SubscriptionDTO `json:"subscriptions"`
	}
}

type PricePeriodInput struct {
	Currency        string   `json:"currency" minLength:"3" maxLength:"3" doc:"ISO 4217 3-letter currency code"`
	AmountMinor     int64    `json:"amount_minor" minimum:"0" doc:"Amount in minor units (e.g. 1599 for $15.99)"`
	ReportingFXRate *float64 `json:"reporting_fx_rate,omitempty" doc:"Manual FX multiplier into settings.reporting_currency (defaults to 1.0 when currency matches)"`
	EffectiveFrom   string   `json:"effective_from" minLength:"10" maxLength:"10" doc:"Inclusive start date (YYYY-MM-DD)"`
	EffectiveTo     string   `json:"effective_to,omitempty" doc:"Optional inclusive end date (YYYY-MM-DD); omit for open-ended"`
}

type EntitlementInput struct {
	ProviderID string   `json:"provider_id" minLength:"1"`
	PlanTier   string   `json:"plan_tier,omitempty" maxLength:"100"`
	CostWeight *float64 `json:"cost_weight,omitempty" doc:"Positive allocation weight for bundle spend (default 1.0)"`
}

type CreateSubscriptionInput struct {
	Body struct {
		Name            string             `json:"name" minLength:"1" maxLength:"120"`
		BillingInterval string             `json:"billing_interval" enum:"monthly,quarterly,annual,weekly,custom_months"`
		IntervalMonths  int                `json:"interval_months,omitempty" minimum:"1" doc:"Required for custom_months; normalized automatically for monthly/quarterly/annual/weekly"`
		StartedOn       string             `json:"started_on" minLength:"10" maxLength:"10"`
		EndedOn         string             `json:"ended_on,omitempty"`
		NextRenewalOn   string             `json:"next_renewal_on,omitempty"`
		Status          string             `json:"status,omitempty" enum:"active,paused,canceled,expired"`
		PlanTier        string             `json:"plan_tier,omitempty" enum:"paid,free" doc:"Entitlement tier for Discover filtering: 'paid' (default, flatrate+ads) or 'free' (free+ads only)"`
		MustKeep        bool               `json:"must_keep,omitempty"`
		CommitmentUntil string             `json:"commitment_until,omitempty"`
		Notes           string             `json:"notes,omitempty" maxLength:"2000"`
		PricePeriods    []PricePeriodInput `json:"price_periods" minItems:"1"`
		Entitlements    []EntitlementInput `json:"entitlements" minItems:"1"`
	}
}

type SubscriptionOutput struct {
	Body SubscriptionDTO
}

type PatchSubscriptionInput struct {
	ID   string `path:"id" doc:"Subscription ID"`
	Body struct {
		Name                *string             `json:"name,omitempty" minLength:"1" maxLength:"120"`
		BillingInterval     *string             `json:"billing_interval,omitempty" enum:"monthly,quarterly,annual,weekly,custom_months"`
		IntervalMonths      *int                `json:"interval_months,omitempty" minimum:"1"`
		StartedOn           *string             `json:"started_on,omitempty"`
		EndedOn             *string             `json:"ended_on,omitempty" doc:"Set empty string to clear"`
		NextRenewalOn       *string             `json:"next_renewal_on,omitempty" doc:"Set empty string to clear"`
		Status              *string             `json:"status,omitempty" enum:"active,paused,canceled,expired"`
		PlanTier            *string             `json:"plan_tier,omitempty" enum:"paid,free"`
		MustKeep            *bool               `json:"must_keep,omitempty"`
		CommitmentUntil     *string             `json:"commitment_until,omitempty" doc:"Set empty string to clear"`
		Notes               *string             `json:"notes,omitempty" maxLength:"2000"`
		Entitlements        *[]EntitlementInput `json:"entitlements,omitempty" doc:"Optional full replacement of provider entitlements"`
		AppendPricePeriod   *PricePeriodInput   `json:"append_price_period,omitempty" doc:"Optional new non-overlapping dated price period"`
		ClosePreviousPeriod bool                `json:"close_previous_period,omitempty" doc:"When true and appending a price period, closes any prior open-ended period to effective_from - 1 day"`
	}
}

type SubscriptionInsightsInput struct {
	ProfileID      string  `query:"profile_id" doc:"Optional profile ID scope (enforces server-side PIN check when PIN-protected); omit for household-wide scope"`
	WindowDays     int     `query:"window_days" minimum:"1" maximum:"366" default:"30" doc:"Rolling lookback window in days when start_date/end_date are omitted"`
	StartDate      string  `query:"start_date" doc:"Optional explicit window start date (YYYY-MM-DD)"`
	EndDate        string  `query:"end_date" doc:"Optional explicit window end date (YYYY-MM-DD)"`
	CoverageTarget float64 `query:"coverage_target" default:"0.8" doc:"Watchlist coverage target in (0, 1] for the 2^k rotation planner"`
}

type SubscriptionInsightDTO struct {
	SubscriptionID         string                      `json:"subscription_id"`
	Name                   string                      `json:"name"`
	Status                 string                      `json:"status"`
	BillingInterval        string                      `json:"billing_interval"`
	IntervalMonths         int                         `json:"interval_months"`
	MustKeep               bool                        `json:"must_keep"`
	CommitmentUntil        string                      `json:"commitment_until,omitempty"`
	LockedReason           string                      `json:"locked_reason,omitempty"`
	NextRenewalOn          string                      `json:"next_renewal_on,omitempty"`
	ActivePricePeriod      *SubscriptionPricePeriodDTO `json:"active_price_period,omitempty"`
	MonthlyEquivalentMinor int64                       `json:"monthly_equivalent_minor"`
	WindowCostMinor        int64                       `json:"window_cost_minor"`
	EntitledProviderIDs    []string                    `json:"entitled_provider_ids"`
	WatchEventCount        int                         `json:"watch_event_count"`
	DistinctTitlesWatched  int                         `json:"distinct_titles_watched"`
	ObservedSeconds        int64                       `json:"observed_seconds"`
	DurationCoveragePct    float64                     `json:"duration_coverage_pct"`
	MetricMode             string                      `json:"metric_mode" enum:"cost_per_hour,utilization_proxy"`
	CostPerHourMinor       *int64                      `json:"cost_per_hour_minor,omitempty"`
	WatchlistCoveredCount  int                         `json:"watchlist_covered_count"`
	WatchlistCoveragePct   float64                     `json:"watchlist_coverage_pct"`
}

type ProviderInsightDTO struct {
	ProviderID             string  `json:"provider_id"`
	ProviderName           string  `json:"provider_name"`
	Entitled               bool    `json:"entitled"`
	MonthlyEquivalentMinor int64   `json:"monthly_equivalent_minor"`
	WindowCostMinor        int64   `json:"window_cost_minor"`
	WatchEventCount        int     `json:"watch_event_count"`
	DistinctTitlesWatched  int     `json:"distinct_titles_watched"`
	ObservedSeconds        int64   `json:"observed_seconds"`
	DurationCoveragePct    float64 `json:"duration_coverage_pct"`
	MetricMode             string  `json:"metric_mode" enum:"cost_per_hour,utilization_proxy"`
	CostPerHourMinor       *int64  `json:"cost_per_hour_minor,omitempty"`
	WatchlistCoveredCount  int     `json:"watchlist_covered_count"`
	WatchlistCoveragePct   float64 `json:"watchlist_coverage_pct"`
}

type UpcomingRenewalDTO struct {
	SubscriptionID         string `json:"subscription_id"`
	Name                   string `json:"name"`
	NextRenewalOn          string `json:"next_renewal_on"`
	DaysUntil              int    `json:"days_until"`
	BillingInterval        string `json:"billing_interval"`
	Currency               string `json:"currency"`
	AmountMinor            int64  `json:"amount_minor"`
	ReportingCurrency      string `json:"reporting_currency"`
	ReportingAmountMinor   int64  `json:"reporting_amount_minor"`
	MonthlyEquivalentMinor int64  `json:"monthly_equivalent_minor"`
	MustKeep               bool   `json:"must_keep"`
	CommitmentUntil        string `json:"commitment_until,omitempty"`
}

type RotationOptionDTO struct {
	Label                    string   `json:"label"`
	KeepSubscriptionIDs      []string `json:"keep_subscription_ids"`
	PauseSubscriptionIDs     []string `json:"pause_subscription_ids"`
	MonthlyEquivalentMinor   int64    `json:"monthly_equivalent_minor"`
	MonthlySavingsMinor      int64    `json:"monthly_savings_minor"`
	CoveredDesiredTitleCount int      `json:"covered_desired_title_count"`
	WatchlistCoveragePct     float64  `json:"watchlist_coverage_pct"`
	MeetsTarget              bool     `json:"meets_target"`
}

type RotationPlanDTO struct {
	TargetCoveragePct       float64             `json:"target_coverage_pct"`
	EvaluatedRotatableCount int                 `json:"evaluated_rotatable_count"`
	ExactSearchComplete     bool                `json:"exact_search_complete"`
	CurrentMonthlyMinor     int64               `json:"current_monthly_minor"`
	CurrentCoveredCount     int                 `json:"current_covered_count"`
	CurrentCoveragePct      float64             `json:"current_coverage_pct"`
	Recommended             *RotationOptionDTO  `json:"recommended,omitempty"`
	Options                 []RotationOptionDTO `json:"options"`
	Disclaimers             []string            `json:"disclaimers"`
}

type SubscriptionInsightsOutput struct {
	Body struct {
		Scope                      string                   `json:"scope" doc:"household or profile:<id>"`
		ReportingCurrency          string                   `json:"reporting_currency"`
		Today                      string                   `json:"today"`
		WindowStart                string                   `json:"window_start"`
		WindowEnd                  string                   `json:"window_end"`
		WindowDays                 int                      `json:"window_days"`
		ActiveSubscriptionCount    int                      `json:"active_subscription_count"`
		MonthlyEquivalentMinor     int64                    `json:"monthly_equivalent_minor"`
		WindowCostMinor            int64                    `json:"window_cost_minor"`
		TotalWatchEvents           int                      `json:"total_watch_events"`
		TotalDistinctTitlesWatched int                      `json:"total_distinct_titles_watched"`
		TotalObservedSeconds       int64                    `json:"total_observed_seconds"`
		DurationCoveragePct        float64                  `json:"duration_coverage_pct"`
		MetricMode                 string                   `json:"metric_mode" enum:"cost_per_hour,utilization_proxy"`
		CostPerHourMinor           *int64                   `json:"cost_per_hour_minor,omitempty"`
		DesiredTitleCount          int                      `json:"desired_title_count"`
		CoveredDesiredTitleCount   int                      `json:"covered_desired_title_count"`
		WatchlistCoveragePct       float64                  `json:"watchlist_coverage_pct"`
		StaleAvailabilityCount     int                      `json:"stale_availability_count"`
		Subscriptions              []SubscriptionInsightDTO `json:"subscriptions"`
		Providers                  []ProviderInsightDTO     `json:"providers"`
		UpcomingRenewals           []UpcomingRenewalDTO     `json:"upcoming_renewals"`
		Rotation                   RotationPlanDTO          `json:"rotation"`
	}
}

func (s *Server) registerSubscriptionRoutes() {
	huma.Register(s.api, huma.Operation{
		OperationID: "list-providers",
		Method:      http.MethodGet,
		Path:        "/api/providers",
		Summary:     "List canonical streaming providers",
		Description: "Returns canonical streaming providers and their regional TMDB watch-provider mappings (standard, ads, addon_channel).",
		Tags:        []string{"Subscriptions"},
	}, s.handleListProviders)

	huma.Register(s.api, huma.Operation{
		OperationID: "list-subscriptions",
		Method:      http.MethodGet,
		Path:        "/api/subscriptions",
		Summary:     "List subscriptions",
		Description: "Returns all active and historical single-service and bundled subscriptions with effective-dated price periods and provider entitlements.",
		Tags:        []string{"Subscriptions"},
	}, s.handleListSubscriptions)

	huma.Register(s.api, huma.Operation{
		OperationID:   "create-subscription",
		Method:        http.MethodPost,
		Path:          "/api/subscriptions",
		Summary:       "Create a subscription",
		Description:   "Creates a single or bundled subscription along with initial dated price periods and provider entitlements atomically.",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Subscriptions"},
	}, s.handleCreateSubscription)

	huma.Register(s.api, huma.Operation{
		OperationID: "patch-subscription",
		Method:      http.MethodPatch,
		Path:        "/api/subscriptions/{id}",
		Summary:     "Update a subscription",
		Description: "Updates subscription metadata, lock-ins (must_keep, commitment_until), entitlements, or appends a non-overlapping dated price period.",
		Tags:        []string{"Subscriptions"},
	}, s.handlePatchSubscription)

	huma.Register(s.api, huma.Operation{
		OperationID: "get-subscription-insights",
		Method:      http.MethodGet,
		Path:        "/api/subscriptions/insights",
		Summary:     "Subscription spend, value, and rotation insights",
		Description: "Computes monthly equivalent spend, day-by-day historical window cost integral, bundle-allocated provider spend, duration-gated cost-per-hour vs utilization proxy, watchlist coverage, upcoming renewals, and 2^k constraint-aware rotation suggestions.",
		Tags:        []string{"Subscriptions"},
	}, s.handleGetSubscriptionInsights)
}

func (s *Server) reportingCurrency(ctx context.Context, q *sqlc.Queries) string {
	if q != nil {
		if row, err := q.GetSetting(ctx, "reporting_currency"); err == nil {
			var v string
			if json.Unmarshal([]byte(row.ValueJson), &v) == nil {
				if c, err := subscriptions.NormalizeCurrency(v); err == nil {
					return c
				}
			}
		}
	}
	return subscriptions.DefaultReportingCurrency
}

func (s *Server) configuredRegion(ctx context.Context, q *sqlc.Queries) string {
	if q != nil {
		if row, err := q.GetSetting(ctx, "region"); err == nil {
			var v string
			if json.Unmarshal([]byte(row.ValueJson), &v) == nil {
				v = strings.ToUpper(strings.TrimSpace(v))
				if len(v) == 2 {
					return v
				}
			}
		}
	}
	if r := strings.ToUpper(strings.TrimSpace(s.defaultRegion)); len(r) == 2 {
		return r
	}
	return "US"
}

func (s *Server) handleListProviders(ctx context.Context, in *ListProvidersInput) (*ListProvidersOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	q, closeSnapshot, err := s.trackingReadQueries(ctx)
	if err != nil {
		return nil, err
	}
	defer closeSnapshot()

	region := strings.ToUpper(strings.TrimSpace(in.Region))
	if region == "" {
		region = s.configuredRegion(ctx, q)
	}
	repCur := s.reportingCurrency(ctx, q)

	providers, err := q.ListProviders(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list providers")
	}
	mappings, err := q.ListProviderTMDBMappings(ctx, region)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to list provider TMDB mappings")
	}

	mappingsByProvider := make(map[string][]ProviderTMDBMappingDTO)
	for _, m := range mappings {
		mappingsByProvider[m.ProviderID] = append(mappingsByProvider[m.ProviderID], ProviderTMDBMappingDTO{
			Region:           m.Region,
			TMDBProviderID:   m.TmdbProviderID,
			TierKind:         m.TierKind,
			IncludeByDefault: m.IncludeByDefault == 1,
		})
	}

	out := &ListProvidersOutput{}
	out.Body.Region = region
	out.Body.ReportingCurrency = repCur
	out.Body.Providers = make([]ProviderDTO, 0, len(providers))
	for _, p := range providers {
		ms := mappingsByProvider[p.ID]
		if ms == nil {
			ms = []ProviderTMDBMappingDTO{}
		}
		out.Body.Providers = append(out.Body.Providers, ProviderDTO{
			ID:          p.ID,
			DisplayName: p.DisplayName,
			HomeURL:     p.HomeUrl,
			AccountURL:  nullStr(p.AccountUrl),
			IsActive:    p.IsActive == 1,
			Mappings:    ms,
		})
	}
	return out, nil
}

func (s *Server) handleListSubscriptions(ctx context.Context, _ *struct{}) (*ListSubscriptionsOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	q, closeSnapshot, err := s.trackingReadQueries(ctx)
	if err != nil {
		return nil, err
	}
	defer closeSnapshot()

	today, _ := s.localToday(ctx, q)
	repCur := s.reportingCurrency(ctx, q)

	dtos, _, _, err := s.loadAllSubscriptions(ctx, q, today, repCur)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load subscriptions")
	}

	out := &ListSubscriptionsOutput{}
	out.Body.ReportingCurrency = repCur
	out.Body.Today = today
	out.Body.Subscriptions = dtos
	return out, nil
}

func (s *Server) handleCreateSubscription(ctx context.Context, in *CreateSubscriptionInput) (*SubscriptionOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	name := strings.TrimSpace(in.Body.Name)
	if name == "" {
		return nil, huma.Error400BadRequest("name is required")
	}
	interval, intervalMonths, err := subscriptions.NormalizeInterval(in.Body.BillingInterval, in.Body.IntervalMonths)
	if err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}
	status := in.Body.Status
	if status == "" {
		status = subscriptions.StatusActive
	}
	status, err = subscriptions.ValidateStatus(status)
	if err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}
	planTier, err := subscriptions.NormalizePlanTier(in.Body.PlanTier)
	if err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}
	if _, err := subscriptions.ParseDate(in.Body.StartedOn); err != nil {
		return nil, huma.Error400BadRequest("started_on: " + err.Error())
	}
	if in.Body.EndedOn != "" {
		if _, err := subscriptions.ParseDate(in.Body.EndedOn); err != nil {
			return nil, huma.Error400BadRequest("ended_on: " + err.Error())
		}
		if in.Body.EndedOn < in.Body.StartedOn {
			return nil, huma.Error400BadRequest("ended_on must be on or after started_on")
		}
	}
	if in.Body.NextRenewalOn != "" {
		if _, err := subscriptions.ParseDate(in.Body.NextRenewalOn); err != nil {
			return nil, huma.Error400BadRequest("next_renewal_on: " + err.Error())
		}
	}
	if in.Body.CommitmentUntil != "" {
		if _, err := subscriptions.ParseDate(in.Body.CommitmentUntil); err != nil {
			return nil, huma.Error400BadRequest("commitment_until: " + err.Error())
		}
	}

	var created SubscriptionDTO
	err = s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		repCur := s.reportingCurrency(ctx, q)
		today, _ := s.localToday(ctx, q)

		// Validate entitlements and confirm providers exist.
		seenProviders := make(map[string]struct{}, len(in.Body.Entitlements))
		for _, ent := range in.Body.Entitlements {
			pid := strings.TrimSpace(ent.ProviderID)
			if pid == "" {
				return huma.Error400BadRequest("entitlement provider_id is required")
			}
			if _, dup := seenProviders[pid]; dup {
				return huma.Error400BadRequest("duplicate provider_id in entitlements: " + pid)
			}
			seenProviders[pid] = struct{}{}
			if ent.CostWeight != nil && *ent.CostWeight <= 0 {
				return huma.Error400BadRequest("cost_weight must be > 0")
			}
			if _, err := q.GetProvider(ctx, pid); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return huma.Error400BadRequest("unknown provider_id: " + pid)
				}
				return huma.Error500InternalServerError("failed to verify provider")
			}
		}

		// Validate all price periods (including non-overlap).
		periods := make([]subscriptions.PricePeriod, 0, len(in.Body.PricePeriods))
		for _, pp := range in.Body.PricePeriods {
			fx := 0.0
			if pp.ReportingFXRate != nil {
				fx = *pp.ReportingFXRate
			}
			vp, err := subscriptions.ValidatePricePeriod(subscriptions.PricePeriod{
				Currency:        pp.Currency,
				AmountMinor:     pp.AmountMinor,
				ReportingFXRate: fx,
				EffectiveFrom:   pp.EffectiveFrom,
				EffectiveTo:     pp.EffectiveTo,
			}, repCur)
			if err != nil {
				return huma.Error400BadRequest(err.Error())
			}
			periods = append(periods, vp)
		}
		if err := subscriptions.ValidatePricePeriods(periods, repCur); err != nil {
			if errors.Is(err, subscriptions.ErrOverlappingPricePeriod) {
				return huma.Error409Conflict(err.Error())
			}
			return huma.Error400BadRequest(err.Error())
		}

		now := s.clock().UTC().Format(time.RFC3339)
		subID := "sub_" + uuid.NewString()
		mustKeepInt := int64(0)
		if in.Body.MustKeep {
			mustKeepInt = 1
		}

		if _, err := q.CreateSubscription(ctx, sqlc.CreateSubscriptionParams{
			ID:              subID,
			Name:            name,
			BillingInterval: interval,
			IntervalMonths:  int64(intervalMonths),
			StartedOn:       in.Body.StartedOn,
			EndedOn:         nullableString(in.Body.EndedOn),
			NextRenewalOn:   nullableString(in.Body.NextRenewalOn),
			Status:          status,
			MustKeep:        mustKeepInt,
			CommitmentUntil: nullableString(in.Body.CommitmentUntil),
			Notes:           strings.TrimSpace(in.Body.Notes),
			PlanTier:        planTier,
			CreatedAt:       now,
			UpdatedAt:       now,
		}); err != nil {
			return huma.Error500InternalServerError("failed to create subscription")
		}

		for _, pp := range periods {
			if _, err := q.CreateSubscriptionPricePeriod(ctx, sqlc.CreateSubscriptionPricePeriodParams{
				ID:              "spp_" + uuid.NewString(),
				SubscriptionID:  subID,
				Currency:        pp.Currency,
				AmountMinor:     pp.AmountMinor,
				ReportingFxRate: pp.ReportingFXRate,
				EffectiveFrom:   pp.EffectiveFrom,
				EffectiveTo:     nullableString(pp.EffectiveTo),
				CreatedAt:       now,
			}); err != nil {
				return huma.Error500InternalServerError("failed to create subscription price period")
			}
		}

		for _, ent := range in.Body.Entitlements {
			weight := 1.0
			if ent.CostWeight != nil {
				weight = *ent.CostWeight
			}
			if _, err := q.UpsertSubscriptionEntitlement(ctx, sqlc.UpsertSubscriptionEntitlementParams{
				SubscriptionID: subID,
				ProviderID:     strings.TrimSpace(ent.ProviderID),
				PlanTier:       nullableString(strings.TrimSpace(ent.PlanTier)),
				CostWeight:     weight,
			}); err != nil {
				return huma.Error500InternalServerError("failed to create subscription entitlement")
			}
		}

		dto, err := s.loadOneSubscription(ctx, q, subID, today, repCur)
		if err != nil {
			return huma.Error500InternalServerError("failed to reload created subscription")
		}
		created = dto
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &SubscriptionOutput{Body: created}, nil
}

func (s *Server) handlePatchSubscription(ctx context.Context, in *PatchSubscriptionInput) (*SubscriptionOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}

	var updated SubscriptionDTO
	err := s.db.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		repCur := s.reportingCurrency(ctx, q)
		today, _ := s.localToday(ctx, q)

		existing, err := q.GetSubscription(ctx, in.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return huma.Error404NotFound("subscription not found")
			}
			return huma.Error500InternalServerError("failed to load subscription")
		}

		name := existing.Name
		if in.Body.Name != nil {
			name = strings.TrimSpace(*in.Body.Name)
			if name == "" {
				return huma.Error400BadRequest("name cannot be empty")
			}
		}

		interval := existing.BillingInterval
		intervalMonths := int(existing.IntervalMonths)
		if in.Body.BillingInterval != nil {
			interval = *in.Body.BillingInterval
		}
		if in.Body.IntervalMonths != nil {
			intervalMonths = *in.Body.IntervalMonths
		}
		interval, intervalMonths, err = subscriptions.NormalizeInterval(interval, intervalMonths)
		if err != nil {
			return huma.Error400BadRequest(err.Error())
		}

		startedOn := existing.StartedOn
		if in.Body.StartedOn != nil {
			if _, err := subscriptions.ParseDate(*in.Body.StartedOn); err != nil {
				return huma.Error400BadRequest("started_on: " + err.Error())
			}
			startedOn = *in.Body.StartedOn
		}

		endedOn := nullStr(existing.EndedOn)
		if in.Body.EndedOn != nil {
			if *in.Body.EndedOn != "" {
				if _, err := subscriptions.ParseDate(*in.Body.EndedOn); err != nil {
					return huma.Error400BadRequest("ended_on: " + err.Error())
				}
			}
			endedOn = *in.Body.EndedOn
		}
		if endedOn != "" && endedOn < startedOn {
			return huma.Error400BadRequest("ended_on must be on or after started_on")
		}

		nextRenewal := nullStr(existing.NextRenewalOn)
		if in.Body.NextRenewalOn != nil {
			if *in.Body.NextRenewalOn != "" {
				if _, err := subscriptions.ParseDate(*in.Body.NextRenewalOn); err != nil {
					return huma.Error400BadRequest("next_renewal_on: " + err.Error())
				}
			}
			nextRenewal = *in.Body.NextRenewalOn
		}

		status := existing.Status
		if in.Body.Status != nil {
			status, err = subscriptions.ValidateStatus(*in.Body.Status)
			if err != nil {
				return huma.Error400BadRequest(err.Error())
			}
		}

		planTier := existing.PlanTier
		if planTier == "" {
			planTier = subscriptions.PlanTierPaid
		}
		if in.Body.PlanTier != nil {
			planTier, err = subscriptions.NormalizePlanTier(*in.Body.PlanTier)
			if err != nil {
				return huma.Error400BadRequest(err.Error())
			}
		}

		mustKeep := existing.MustKeep
		if in.Body.MustKeep != nil {
			if *in.Body.MustKeep {
				mustKeep = 1
			} else {
				mustKeep = 0
			}
		}

		commitmentUntil := nullStr(existing.CommitmentUntil)
		if in.Body.CommitmentUntil != nil {
			if *in.Body.CommitmentUntil != "" {
				if _, err := subscriptions.ParseDate(*in.Body.CommitmentUntil); err != nil {
					return huma.Error400BadRequest("commitment_until: " + err.Error())
				}
			}
			commitmentUntil = *in.Body.CommitmentUntil
		}

		notes := existing.Notes
		if in.Body.Notes != nil {
			notes = strings.TrimSpace(*in.Body.Notes)
		}

		// Validate and append price period inside the same BEGIN IMMEDIATE transaction.
		now := s.clock().UTC().Format(time.RFC3339)
		if in.Body.AppendPricePeriod != nil {
			existingPeriodsRows, err := q.ListSubscriptionPricePeriods(ctx, existing.ID)
			if err != nil {
				return huma.Error500InternalServerError("failed to list existing price periods")
			}
			existingPeriods := make([]subscriptions.PricePeriod, 0, len(existingPeriodsRows))
			for _, r := range existingPeriodsRows {
				existingPeriods = append(existingPeriods, subscriptions.PricePeriod{
					ID:              r.ID,
					SubscriptionID:  r.SubscriptionID,
					Currency:        r.Currency,
					AmountMinor:     r.AmountMinor,
					ReportingFXRate: r.ReportingFxRate,
					EffectiveFrom:   r.EffectiveFrom,
					EffectiveTo:     nullStr(r.EffectiveTo),
				})
			}

			fx := 0.0
			if in.Body.AppendPricePeriod.ReportingFXRate != nil {
				fx = *in.Body.AppendPricePeriod.ReportingFXRate
			}
			cand := subscriptions.PricePeriod{
				SubscriptionID:  existing.ID,
				Currency:        in.Body.AppendPricePeriod.Currency,
				AmountMinor:     in.Body.AppendPricePeriod.AmountMinor,
				ReportingFXRate: fx,
				EffectiveFrom:   in.Body.AppendPricePeriod.EffectiveFrom,
				EffectiveTo:     in.Body.AppendPricePeriod.EffectiveTo,
			}

			closeID, closeTo, err := subscriptions.CheckAppendPricePeriod(existingPeriods, cand, repCur, in.Body.ClosePreviousPeriod)
			if err != nil {
				if errors.Is(err, subscriptions.ErrOverlappingPricePeriod) {
					return huma.Error409Conflict(err.Error())
				}
				return huma.Error400BadRequest(err.Error())
			}
			vc, err := subscriptions.ValidatePricePeriod(cand, repCur)
			if err != nil {
				return huma.Error400BadRequest(err.Error())
			}

			if closeID != "" {
				if _, err := q.CloseSubscriptionPricePeriod(ctx, sqlc.CloseSubscriptionPricePeriodParams{
					EffectiveTo: sql.NullString{String: closeTo, Valid: true},
					ID:          closeID,
				}); err != nil {
					return huma.Error500InternalServerError("failed to close previous price period")
				}
			}

			if _, err := q.CreateSubscriptionPricePeriod(ctx, sqlc.CreateSubscriptionPricePeriodParams{
				ID:              "spp_" + uuid.NewString(),
				SubscriptionID:  existing.ID,
				Currency:        vc.Currency,
				AmountMinor:     vc.AmountMinor,
				ReportingFxRate: vc.ReportingFXRate,
				EffectiveFrom:   vc.EffectiveFrom,
				EffectiveTo:     nullableString(vc.EffectiveTo),
				CreatedAt:       now,
			}); err != nil {
				return huma.Error500InternalServerError("failed to append price period")
			}
		}

		// Optional full replacement of provider entitlements.
		if in.Body.Entitlements != nil {
			ents := *in.Body.Entitlements
			if len(ents) == 0 {
				return huma.Error400BadRequest("entitlements cannot be empty")
			}
			seen := make(map[string]struct{}, len(ents))
			for _, ent := range ents {
				pid := strings.TrimSpace(ent.ProviderID)
				if pid == "" {
					return huma.Error400BadRequest("entitlement provider_id is required")
				}
				if _, dup := seen[pid]; dup {
					return huma.Error400BadRequest("duplicate provider_id in entitlements: " + pid)
				}
				seen[pid] = struct{}{}
				if ent.CostWeight != nil && *ent.CostWeight <= 0 {
					return huma.Error400BadRequest("cost_weight must be > 0")
				}
				if _, err := q.GetProvider(ctx, pid); err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						return huma.Error400BadRequest("unknown provider_id: " + pid)
					}
					return huma.Error500InternalServerError("failed to verify provider")
				}
			}
			if err := q.DeleteSubscriptionEntitlementsBySubscription(ctx, existing.ID); err != nil {
				return huma.Error500InternalServerError("failed to replace entitlements")
			}
			for _, ent := range ents {
				weight := 1.0
				if ent.CostWeight != nil {
					weight = *ent.CostWeight
				}
				if _, err := q.UpsertSubscriptionEntitlement(ctx, sqlc.UpsertSubscriptionEntitlementParams{
					SubscriptionID: existing.ID,
					ProviderID:     strings.TrimSpace(ent.ProviderID),
					PlanTier:       nullableString(strings.TrimSpace(ent.PlanTier)),
					CostWeight:     weight,
				}); err != nil {
					return huma.Error500InternalServerError("failed to save subscription entitlement")
				}
			}
		}

		if _, err := q.UpdateSubscription(ctx, sqlc.UpdateSubscriptionParams{
			Name:            name,
			BillingInterval: interval,
			IntervalMonths:  int64(intervalMonths),
			StartedOn:       startedOn,
			EndedOn:         nullableString(endedOn),
			NextRenewalOn:   nullableString(nextRenewal),
			Status:          status,
			MustKeep:        mustKeep,
			CommitmentUntil: nullableString(commitmentUntil),
			Notes:           notes,
			PlanTier:        planTier,
			UpdatedAt:       now,
			ID:              existing.ID,
		}); err != nil {
			return huma.Error500InternalServerError("failed to update subscription")
		}

		dto, err := s.loadOneSubscription(ctx, q, existing.ID, today, repCur)
		if err != nil {
			return huma.Error500InternalServerError("failed to reload updated subscription")
		}
		updated = dto
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &SubscriptionOutput{Body: updated}, nil
}

func (s *Server) handleGetSubscriptionInsights(ctx context.Context, in *SubscriptionInsightsInput) (*SubscriptionInsightsOutput, error) {
	if s.db == nil {
		return nil, huma.Error500InternalServerError("database is not initialized")
	}
	q, closeSnapshot, err := s.trackingReadQueries(ctx)
	if err != nil {
		return nil, err
	}
	defer closeSnapshot()

	today, _ := s.localToday(ctx, q)
	repCur := s.reportingCurrency(ctx, q)
	region := s.configuredRegion(ctx, q)

	// Enforce per-profile PIN authorization in both default household scope and
	// explicit profile/household scope so PIN-locked profiles contribute zero
	// watch events, viewing time, or watchlist coverage until unlocked.
	scopeLabel := "household"
	allowedProfiles := make(map[string]struct{})
	if pid := strings.TrimSpace(in.ProfileID); pid != "" {
		prof, err := s.authorizeProfile(ctx, q, pid)
		if err != nil {
			return nil, err
		}
		scopeLabel = "profile:" + prof.ID
		allowedProfiles[prof.ID] = struct{}{}
		if prof.Kind == "household" {
			members, err := q.ListProfileMembers(ctx, prof.ID)
			if err != nil {
				return nil, huma.Error500InternalServerError("failed to load household members")
			}
			for _, m := range members {
				if s.RequireProfileUnlocked(ctx, m) == nil {
					allowedProfiles[m.ID] = struct{}{}
				}
			}
		}
	} else {
		allProfiles, err := q.ListProfiles(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError("failed to load profiles")
		}
		for _, p := range allProfiles {
			if s.RequireProfileUnlocked(ctx, p) == nil {
				allowedProfiles[p.ID] = struct{}{}
			}
		}
	}

	windowEnd := strings.TrimSpace(in.EndDate)
	if windowEnd == "" {
		windowEnd = today
	}
	if _, err := subscriptions.ParseDate(windowEnd); err != nil {
		return nil, huma.Error400BadRequest("end_date: " + err.Error())
	}

	windowStart := strings.TrimSpace(in.StartDate)
	if windowStart == "" {
		days := in.WindowDays
		if days <= 0 {
			days = 30
		}
		endT, _ := subscriptions.ParseDate(windowEnd)
		windowStart = endT.AddDate(0, 0, -(days - 1)).Format("2006-01-02")
	}
	if _, err := subscriptions.ParseDate(windowStart); err != nil {
		return nil, huma.Error400BadRequest("start_date: " + err.Error())
	}
	if windowEnd < windowStart {
		return nil, huma.Error400BadRequest("end_date must be on or after start_date")
	}

	coverageTarget := in.CoverageTarget
	if coverageTarget <= 0 || coverageTarget > 1 {
		coverageTarget = 0.80
	}

	_, domainSubs, providerNames, err := s.loadAllSubscriptions(ctx, q, today, repCur)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load subscriptions")
	}

	watchRows, err := q.ListActiveWatchEventsForAnalytics(ctx, sqlc.ListActiveWatchEventsForAnalyticsParams{
		WatchedDate:   windowStart,
		WatchedDate_2: windowEnd,
	})
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load watch events for analytics")
	}
	observations := make([]subscriptions.WatchObservation, 0, len(watchRows))
	for _, r := range watchRows {
		if !r.ProfileID.Valid {
			continue
		}
		if _, ok := allowedProfiles[r.ProfileID.String]; !ok {
			continue
		}
		observations = append(observations, subscriptions.WatchObservation{
			EventID:               r.ID,
			TitleID:               r.TitleID,
			EpisodeID:             nullStr(r.EpisodeID),
			ProviderID:            nullStr(r.ProviderID),
			WatchedDate:           r.WatchedDate,
			ProgressSeconds:       r.ProgressSeconds.Int64,
			CompletionState:       r.CompletionState,
			EpisodeRuntimeSeconds: r.EpisodeRuntimeSeconds.Int64,
			TitleRuntimeMinutes:   r.TitleRuntimeMinutes.Int64,
			TitleType:             r.TitleType,
		})
	}

	desiredRows, err := q.ListDesiredLibraryTitles(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load desired library titles")
	}
	desiredSeen := make(map[string]struct{})
	desiredTitles := make([]subscriptions.DesiredTitle, 0)
	for _, r := range desiredRows {
		if _, ok := allowedProfiles[r.ProfileID]; !ok {
			continue
		}
		if _, dup := desiredSeen[r.TitleID]; dup {
			continue
		}
		desiredSeen[r.TitleID] = struct{}{}
		desiredTitles = append(desiredTitles, subscriptions.DesiredTitle{
			TitleID: r.TitleID,
			Title:   r.TitleName,
		})
	}

	availRows, err := q.ListSubscriptionAvailabilityForRegion(ctx, region)
	if err != nil {
		return nil, huma.Error500InternalServerError("failed to load regional availability")
	}
	nowRFC := s.clock().UTC().Format(time.RFC3339)
	availability := make([]subscriptions.ProviderAvailability, 0, len(availRows))
	for _, r := range availRows {
		availability = append(availability, subscriptions.ProviderAvailability{
			TitleID:    r.TitleID,
			ProviderID: r.ProviderID,
			Stale:      r.ExpiresAt != "" && r.ExpiresAt < nowRFC,
		})
	}

	report, err := subscriptions.ComputeInsights(subscriptions.InsightsInput{
		ReportingCurrency: repCur,
		Today:             today,
		WindowStart:       windowStart,
		WindowEnd:         windowEnd,
		CoverageTarget:    coverageTarget,
		Subscriptions:     domainSubs,
		ProviderNames:     providerNames,
		WatchEvents:       observations,
		DesiredTitles:     desiredTitles,
		Availability:      availability,
	})
	if err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}

	out := &SubscriptionInsightsOutput{}
	out.Body.Scope = scopeLabel
	out.Body.ReportingCurrency = report.ReportingCurrency
	out.Body.Today = report.Today
	out.Body.WindowStart = report.WindowStart
	out.Body.WindowEnd = report.WindowEnd
	out.Body.WindowDays = report.WindowDays
	out.Body.ActiveSubscriptionCount = report.ActiveSubscriptionCount
	out.Body.MonthlyEquivalentMinor = report.MonthlyEquivalentMinor
	out.Body.WindowCostMinor = report.WindowCostMinor
	out.Body.TotalWatchEvents = report.TotalWatchEvents
	out.Body.TotalDistinctTitlesWatched = report.TotalDistinctTitlesWatched
	out.Body.TotalObservedSeconds = report.TotalObservedSeconds
	out.Body.DurationCoveragePct = report.DurationCoveragePct
	out.Body.MetricMode = report.MetricMode
	out.Body.CostPerHourMinor = report.CostPerHourMinor
	out.Body.DesiredTitleCount = report.DesiredTitleCount
	out.Body.CoveredDesiredTitleCount = report.CoveredDesiredTitleCount
	out.Body.WatchlistCoveragePct = report.WatchlistCoveragePct
	out.Body.StaleAvailabilityCount = report.StaleAvailabilityCount

	out.Body.Subscriptions = make([]SubscriptionInsightDTO, 0, len(report.Subscriptions))
	for _, si := range report.Subscriptions {
		var ap *SubscriptionPricePeriodDTO
		if si.ActivePeriod != nil {
			ap = &SubscriptionPricePeriodDTO{
				ID:              si.ActivePeriod.ID,
				Currency:        si.ActivePeriod.Currency,
				AmountMinor:     si.ActivePeriod.AmountMinor,
				ReportingFXRate: si.ActivePeriod.ReportingFXRate,
				EffectiveFrom:   si.ActivePeriod.EffectiveFrom,
				EffectiveTo:     si.ActivePeriod.EffectiveTo,
			}
		}
		out.Body.Subscriptions = append(out.Body.Subscriptions, SubscriptionInsightDTO{
			SubscriptionID:         si.SubscriptionID,
			Name:                   si.Name,
			Status:                 si.Status,
			BillingInterval:        si.BillingInterval,
			IntervalMonths:         si.IntervalMonths,
			MustKeep:               si.MustKeep,
			CommitmentUntil:        si.CommitmentUntil,
			LockedReason:           si.LockedReason,
			NextRenewalOn:          si.NextRenewalOn,
			ActivePricePeriod:      ap,
			MonthlyEquivalentMinor: si.MonthlyEquivalentMinor,
			WindowCostMinor:        si.WindowCostMinor,
			EntitledProviderIDs:    si.EntitledProviderIDs,
			WatchEventCount:        si.WatchEventCount,
			DistinctTitlesWatched:  si.DistinctTitlesWatched,
			ObservedSeconds:        si.ObservedSeconds,
			DurationCoveragePct:    si.DurationCoveragePct,
			MetricMode:             si.MetricMode,
			CostPerHourMinor:       si.CostPerHourMinor,
			WatchlistCoveredCount:  si.WatchlistCoveredCount,
			WatchlistCoveragePct:   si.WatchlistCoveragePct,
		})
	}

	out.Body.Providers = make([]ProviderInsightDTO, 0, len(report.Providers))
	for _, pi := range report.Providers {
		out.Body.Providers = append(out.Body.Providers, ProviderInsightDTO{
			ProviderID:             pi.ProviderID,
			ProviderName:           pi.ProviderName,
			Entitled:               pi.Entitled,
			MonthlyEquivalentMinor: pi.MonthlyEquivalentMinor,
			WindowCostMinor:        pi.WindowCostMinor,
			WatchEventCount:        pi.WatchEventCount,
			DistinctTitlesWatched:  pi.DistinctTitlesWatched,
			ObservedSeconds:        pi.ObservedSeconds,
			DurationCoveragePct:    pi.DurationCoveragePct,
			MetricMode:             pi.MetricMode,
			CostPerHourMinor:       pi.CostPerHourMinor,
			WatchlistCoveredCount:  pi.WatchlistCoveredCount,
			WatchlistCoveragePct:   pi.WatchlistCoveragePct,
		})
	}

	out.Body.UpcomingRenewals = upcomingRenewalsToDTO(report.UpcomingRenewals, report.ReportingCurrency)

	rot := RotationPlanDTO{
		TargetCoveragePct:       report.Rotation.TargetCoveragePct,
		EvaluatedRotatableCount: report.Rotation.EvaluatedRotatableCount,
		ExactSearchComplete:     report.Rotation.ExactSearchComplete,
		CurrentMonthlyMinor:     report.Rotation.CurrentMonthlyMinor,
		CurrentCoveredCount:     report.Rotation.CurrentCoveredCount,
		CurrentCoveragePct:      report.Rotation.CurrentCoveragePct,
		Options:                 make([]RotationOptionDTO, 0, len(report.Rotation.Options)),
		Disclaimers:             report.Rotation.Disclaimers,
	}
	if report.Rotation.Recommended != nil {
		rec := rotationOptionToDTO(*report.Rotation.Recommended)
		rot.Recommended = &rec
	}
	for _, opt := range report.Rotation.Options {
		rot.Options = append(rot.Options, rotationOptionToDTO(opt))
	}
	out.Body.Rotation = rot

	return out, nil
}

func rotationOptionToDTO(o subscriptions.RotationOption) RotationOptionDTO {
	keep := o.KeepSubscriptionIDs
	if keep == nil {
		keep = []string{}
	}
	pause := o.PauseSubscriptionIDs
	if pause == nil {
		pause = []string{}
	}
	return RotationOptionDTO{
		Label:                    o.Label,
		KeepSubscriptionIDs:      keep,
		PauseSubscriptionIDs:     pause,
		MonthlyEquivalentMinor:   o.MonthlyEquivalentMinor,
		MonthlySavingsMinor:      o.MonthlySavingsMinor,
		CoveredDesiredTitleCount: o.CoveredDesiredTitleCount,
		WatchlistCoveragePct:     o.WatchlistCoveragePct,
		MeetsTarget:              o.MeetsTarget,
	}
}

func upcomingRenewalsToDTO(items []subscriptions.UpcomingRenewal, repCur string) []UpcomingRenewalDTO {
	out := make([]UpcomingRenewalDTO, 0, len(items))
	for _, u := range items {
		out = append(out, UpcomingRenewalDTO{
			SubscriptionID:         u.SubscriptionID,
			Name:                   u.Name,
			NextRenewalOn:          u.NextRenewalOn,
			DaysUntil:              u.DaysUntil,
			BillingInterval:        u.BillingInterval,
			Currency:               u.Currency,
			AmountMinor:            u.AmountMinor,
			ReportingCurrency:      repCur,
			ReportingAmountMinor:   u.ReportingAmountMinor,
			MonthlyEquivalentMinor: u.MonthlyEquivalentMinor,
			MustKeep:               u.MustKeep,
			CommitmentUntil:        u.CommitmentUntil,
		})
	}
	return out
}

func (s *Server) loadUpcomingRenewalsForHome(ctx context.Context, q *sqlc.Queries, today string) ([]UpcomingRenewalDTO, error) {
	repCur := s.reportingCurrency(ctx, q)
	_, domainSubs, providerNames, err := s.loadAllSubscriptions(ctx, q, today, repCur)
	if err != nil {
		return nil, err
	}
	report, err := subscriptions.ComputeInsights(subscriptions.InsightsInput{
		ReportingCurrency: repCur,
		Today:             today,
		WindowStart:       today,
		WindowEnd:         today,
		Subscriptions:     domainSubs,
		ProviderNames:     providerNames,
	})
	if err != nil {
		return nil, err
	}
	return upcomingRenewalsToDTO(report.UpcomingRenewals, repCur), nil
}

func (s *Server) loadAllSubscriptions(
	ctx context.Context,
	q *sqlc.Queries,
	today string,
	repCur string,
) ([]SubscriptionDTO, []subscriptions.Subscription, map[string]string, error) {
	subRows, err := q.ListSubscriptions(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	periodRows, err := q.ListAllSubscriptionPricePeriods(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	entRows, err := q.ListAllSubscriptionEntitlements(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	provRows, err := q.ListProviders(ctx)
	if err != nil {
		return nil, nil, nil, err
	}

	providerNames := make(map[string]string, len(provRows))
	for _, p := range provRows {
		providerNames[p.ID] = p.DisplayName
	}

	periodsBySub := make(map[string][]sqlc.SubscriptionPricePeriod)
	for _, p := range periodRows {
		periodsBySub[p.SubscriptionID] = append(periodsBySub[p.SubscriptionID], p)
	}
	entsBySub := make(map[string][]sqlc.SubscriptionEntitlement)
	for _, e := range entRows {
		entsBySub[e.SubscriptionID] = append(entsBySub[e.SubscriptionID], e)
	}

	dtos := make([]SubscriptionDTO, 0, len(subRows))
	domainSubs := make([]subscriptions.Subscription, 0, len(subRows))
	for _, sr := range subRows {
		dto, dom := buildSubscriptionPair(sr, periodsBySub[sr.ID], entsBySub[sr.ID], providerNames, today, repCur)
		dtos = append(dtos, dto)
		domainSubs = append(domainSubs, dom)
	}
	return dtos, domainSubs, providerNames, nil
}

func (s *Server) loadOneSubscription(ctx context.Context, q *sqlc.Queries, subID, today, repCur string) (SubscriptionDTO, error) {
	sr, err := q.GetSubscription(ctx, subID)
	if err != nil {
		return SubscriptionDTO{}, err
	}
	periods, err := q.ListSubscriptionPricePeriods(ctx, subID)
	if err != nil {
		return SubscriptionDTO{}, err
	}
	ents, err := q.ListSubscriptionEntitlements(ctx, subID)
	if err != nil {
		return SubscriptionDTO{}, err
	}
	provs, err := q.ListProviders(ctx)
	if err != nil {
		return SubscriptionDTO{}, err
	}
	providerNames := make(map[string]string, len(provs))
	for _, p := range provs {
		providerNames[p.ID] = p.DisplayName
	}
	dto, _ := buildSubscriptionPair(sr, periods, ents, providerNames, today, repCur)
	return dto, nil
}

func buildSubscriptionPair(
	sr sqlc.Subscription,
	periodRows []sqlc.SubscriptionPricePeriod,
	entRows []sqlc.SubscriptionEntitlement,
	providerNames map[string]string,
	today string,
	repCur string,
) (SubscriptionDTO, subscriptions.Subscription) {
	domPeriods := make([]subscriptions.PricePeriod, 0, len(periodRows))
	dtoPeriods := make([]SubscriptionPricePeriodDTO, 0, len(periodRows))
	for _, pr := range periodRows {
		dp := subscriptions.PricePeriod{
			ID:              pr.ID,
			SubscriptionID:  pr.SubscriptionID,
			Currency:        pr.Currency,
			AmountMinor:     pr.AmountMinor,
			ReportingFXRate: pr.ReportingFxRate,
			EffectiveFrom:   pr.EffectiveFrom,
			EffectiveTo:     nullStr(pr.EffectiveTo),
		}
		domPeriods = append(domPeriods, dp)
		dtoPeriods = append(dtoPeriods, SubscriptionPricePeriodDTO{
			ID:              dp.ID,
			Currency:        dp.Currency,
			AmountMinor:     dp.AmountMinor,
			ReportingFXRate: dp.ReportingFXRate,
			EffectiveFrom:   dp.EffectiveFrom,
			EffectiveTo:     dp.EffectiveTo,
		})
	}

	domEnts := make([]subscriptions.Entitlement, 0, len(entRows))
	dtoEnts := make([]SubscriptionEntitlementDTO, 0, len(entRows))
	for _, er := range entRows {
		pname := providerNames[er.ProviderID]
		if pname == "" {
			pname = er.ProviderID
		}
		domEnts = append(domEnts, subscriptions.Entitlement{
			ProviderID:   er.ProviderID,
			ProviderName: pname,
			PlanTier:     nullStr(er.PlanTier),
			CostWeight:   er.CostWeight,
		})
		dtoEnts = append(dtoEnts, SubscriptionEntitlementDTO{
			ProviderID:   er.ProviderID,
			ProviderName: pname,
			PlanTier:     nullStr(er.PlanTier),
			CostWeight:   er.CostWeight,
		})
	}

	planTier := sr.PlanTier
	if planTier == "" {
		planTier = subscriptions.PlanTierPaid
	}
	dom := subscriptions.Subscription{
		ID:              sr.ID,
		Name:            sr.Name,
		BillingInterval: sr.BillingInterval,
		IntervalMonths:  int(sr.IntervalMonths),
		StartedOn:       sr.StartedOn,
		EndedOn:         nullStr(sr.EndedOn),
		NextRenewalOn:   nullStr(sr.NextRenewalOn),
		Status:          sr.Status,
		PlanTier:        planTier,
		MustKeep:        sr.MustKeep == 1,
		CommitmentUntil: nullStr(sr.CommitmentUntil),
		Notes:           sr.Notes,
		PricePeriods:    domPeriods,
		Entitlements:    domEnts,
	}

	var activeDTO *SubscriptionPricePeriodDTO
	var monthlyMinor int64
	if dom.Status == subscriptions.StatusActive && dom.StartedOn <= today && (dom.EndedOn == "" || dom.EndedOn >= today) {
		if ap := subscriptions.PeriodEffectiveOn(domPeriods, today); ap != nil {
			activeDTO = &SubscriptionPricePeriodDTO{
				ID:              ap.ID,
				Currency:        ap.Currency,
				AmountMinor:     ap.AmountMinor,
				ReportingFXRate: ap.ReportingFXRate,
				EffectiveFrom:   ap.EffectiveFrom,
				EffectiveTo:     ap.EffectiveTo,
			}
			monthlyMinor = int64(subscriptions.MonthlyEquivalentFloat(dom.BillingInterval, dom.IntervalMonths, *ap) + 0.5)
		}
	}

	dto := SubscriptionDTO{
		ID:                     dom.ID,
		Name:                   dom.Name,
		BillingInterval:        dom.BillingInterval,
		IntervalMonths:         dom.IntervalMonths,
		StartedOn:              dom.StartedOn,
		EndedOn:                dom.EndedOn,
		NextRenewalOn:          dom.NextRenewalOn,
		Status:                 dom.Status,
		PlanTier:               dom.PlanTier,
		MustKeep:               dom.MustKeep,
		CommitmentUntil:        dom.CommitmentUntil,
		Notes:                  dom.Notes,
		ReportingCurrency:      repCur,
		MonthlyEquivalentMinor: monthlyMinor,
		ActivePricePeriod:      activeDTO,
		PricePeriods:           dtoPeriods,
		Entitlements:           dtoEnts,
		CreatedAt:              sr.CreatedAt,
		UpdatedAt:              sr.UpdatedAt,
	}
	return dto, dom
}

func nullableString(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}
