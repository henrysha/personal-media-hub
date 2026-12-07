package db

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

// DefaultProviderSeed describes a canonical streaming provider and its default
// regional TMDB watch-provider mappings.
type DefaultProviderSeed struct {
	ID          string
	DisplayName string
	HomeURL     string
	AccountURL  string
	Mappings    []DefaultTMDBMappingSeed
}

// DefaultTMDBMappingSeed describes one provider_tmdb_mappings entry.
type DefaultTMDBMappingSeed struct {
	Region           string
	TMDBProviderID   int64
	TierKind         string
	IncludeByDefault bool
}

// DefaultProviders returns the canonical provider registry matching migration
// 0004_phase2_seed_providers.sql.
func DefaultProviders() []DefaultProviderSeed {
	return []DefaultProviderSeed{
		{
			ID: "netflix", DisplayName: "Netflix",
			HomeURL: "https://www.netflix.com", AccountURL: "https://www.netflix.com/account",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 8, TierKind: "standard", IncludeByDefault: true},
				{Region: "US", TMDBProviderID: 1796, TierKind: "ads", IncludeByDefault: true},
			},
		},
		{
			ID: "prime-video", DisplayName: "Prime Video",
			HomeURL: "https://www.primevideo.com", AccountURL: "https://www.amazon.com/gp/primecentral",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 9, TierKind: "standard", IncludeByDefault: true},
				{Region: "US", TMDBProviderID: 2100, TierKind: "ads", IncludeByDefault: true},
			},
		},
		{
			ID: "disney-plus", DisplayName: "Disney+",
			HomeURL: "https://www.disneyplus.com", AccountURL: "https://www.disneyplus.com/account",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 337, TierKind: "standard", IncludeByDefault: true},
			},
		},
		{
			ID: "max", DisplayName: "Max",
			HomeURL: "https://www.max.com", AccountURL: "https://www.max.com/account",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 1899, TierKind: "standard", IncludeByDefault: true},
				{Region: "US", TMDBProviderID: 1825, TierKind: "addon_channel", IncludeByDefault: false},
			},
		},
		{
			ID: "hulu", DisplayName: "Hulu",
			HomeURL: "https://www.hulu.com", AccountURL: "https://secure.hulu.com/account",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 15, TierKind: "standard", IncludeByDefault: true},
			},
		},
		{
			ID: "apple-tv-plus", DisplayName: "Apple TV+",
			HomeURL: "https://tv.apple.com", AccountURL: "https://tv.apple.com/settings",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 350, TierKind: "standard", IncludeByDefault: true},
				{Region: "US", TMDBProviderID: 2243, TierKind: "addon_channel", IncludeByDefault: false},
			},
		},
		{
			ID: "peacock", DisplayName: "Peacock",
			HomeURL: "https://www.peacocktv.com", AccountURL: "https://www.peacocktv.com/account",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 386, TierKind: "ads", IncludeByDefault: true},
				{Region: "US", TMDBProviderID: 387, TierKind: "standard", IncludeByDefault: true},
			},
		},
		{
			ID: "paramount-plus", DisplayName: "Paramount+",
			HomeURL: "https://www.paramountplus.com", AccountURL: "https://www.paramountplus.com/account",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 531, TierKind: "standard", IncludeByDefault: true},
				{Region: "US", TMDBProviderID: 1770, TierKind: "ads", IncludeByDefault: true},
				{Region: "US", TMDBProviderID: 582, TierKind: "addon_channel", IncludeByDefault: false},
			},
		},
		{
			ID: "crunchyroll", DisplayName: "Crunchyroll",
			HomeURL: "https://www.crunchyroll.com", AccountURL: "https://www.crunchyroll.com/account",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 283, TierKind: "standard", IncludeByDefault: true},
				{Region: "US", TMDBProviderID: 1968, TierKind: "addon_channel", IncludeByDefault: false},
			},
		},
		{
			ID: "criterion-channel", DisplayName: "The Criterion Channel",
			HomeURL: "https://www.criterionchannel.com", AccountURL: "https://www.criterionchannel.com/account",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 258, TierKind: "standard", IncludeByDefault: true},
			},
		},
		{
			ID: "rakuten-viki", DisplayName: "Rakuten Viki",
			HomeURL: "https://www.viki.com", AccountURL: "https://www.viki.com/user-account-settings",
			Mappings: []DefaultTMDBMappingSeed{
				{Region: "US", TMDBProviderID: 344, TierKind: "standard", IncludeByDefault: true},
			},
		},
	}
}

// SeedDefaultProviders idempotently upserts canonical streaming providers and
// their default TMDB watch-provider mappings.
func SeedDefaultProviders(ctx context.Context, q *sqlc.Queries) error {
	for _, p := range DefaultProviders() {
		var accountURL sql.NullString
		if p.AccountURL != "" {
			accountURL = sql.NullString{String: p.AccountURL, Valid: true}
		}
		if _, err := q.UpsertProvider(ctx, sqlc.UpsertProviderParams{
			ID:          p.ID,
			DisplayName: p.DisplayName,
			HomeUrl:     p.HomeURL,
			AccountUrl:  accountURL,
			IsActive:    1,
		}); err != nil {
			return fmt.Errorf("upsert provider %s: %w", p.ID, err)
		}
		for _, m := range p.Mappings {
			inc := int64(0)
			if m.IncludeByDefault {
				inc = 1
			}
			if _, err := q.UpsertProviderTMDBMapping(ctx, sqlc.UpsertProviderTMDBMappingParams{
				ProviderID:       p.ID,
				Region:           m.Region,
				TmdbProviderID:   m.TMDBProviderID,
				TierKind:         m.TierKind,
				IncludeByDefault: inc,
			}); err != nil {
				return fmt.Errorf("upsert tmdb mapping %s/%s/%d: %w", p.ID, m.Region, m.TMDBProviderID, err)
			}
		}
	}
	return nil
}
