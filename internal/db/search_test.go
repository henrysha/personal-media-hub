package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

func seedSearchCatalog(t *testing.T, d *DB) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)

	type seedTitle struct {
		id      string
		kind    string
		title   string
		orig    string
		lang    string
		aliases []struct {
			alias string
			lang  string
		}
	}

	catalog := []seedTitle{
		{
			id:    "title_squid_game",
			kind:  "tv",
			title: "Squid Game",
			orig:  "오징어 게임",
			lang:  "ko",
			aliases: []struct {
				alias string
				lang  string
			}{
				{alias: "Squid Game", lang: "en"},
				{alias: "오징어 게임", lang: "ko"},
			},
		},
		{
			id:    "title_kingdom",
			kind:  "tv",
			title: "Kingdom",
			orig:  "킹덤",
			lang:  "ko",
			aliases: []struct {
				alias string
				lang  string
			}{
				{alias: "Kingdom", lang: "en"},
				{alias: "킹덤", lang: "ko"},
			},
		},
		{
			id:    "title_up",
			kind:  "movie",
			title: "Up",
			orig:  "Up",
			lang:  "en",
			aliases: []struct {
				alias string
				lang  string
			}{
				{alias: "Up", lang: "en"},
				{alias: "업", lang: "ko"},
			},
		},
		{
			id:    "title_parasite",
			kind:  "movie",
			title: "Parasite",
			orig:  "기생충",
			lang:  "ko",
			aliases: []struct {
				alias string
				lang  string
			}{
				{alias: "Parasite", lang: "en"},
				{alias: "기생충", lang: "ko"},
			},
		},
	}

	err := d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		for _, item := range catalog {
			if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
				ID:               item.id,
				Type:             item.kind,
				Title:            item.title,
				OriginalTitle:    item.orig,
				OriginalLanguage: item.lang,
				MetadataJson:     `{}`,
				FetchedAt:        now,
			}); err != nil {
				return err
			}
			for _, a := range item.aliases {
				if _, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
					TitleID:         item.id,
					Alias:           a.alias,
					NormalizedAlias: NormalizeAlias(a.alias),
					LanguageTag:     a.lang,
					Source:          "tmdb",
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seedSearchCatalog error: %v", err)
	}
}

func TestBilingualFTS5AndShortRuneFallbackSearch(t *testing.T) {
	d, _ := openTestDB(t)
	seedSearchCatalog(t, d)
	ctx := context.Background()

	tests := []struct {
		name      string
		query     string
		wantFirst string
	}{
		{
			name:      "English full title via FTS5 trigram",
			query:     "Squid Game",
			wantFirst: "title_squid_game",
		},
		{
			name:      "English case-insensitive substring via FTS5 trigram",
			query:     "QUID",
			wantFirst: "title_squid_game",
		},
		{
			name:      "Korean full title via FTS5 trigram",
			query:     "오징어 게임",
			wantFirst: "title_squid_game",
		},
		{
			name:      "Korean 3-rune substring via FTS5 trigram",
			query:     "오징어",
			wantFirst: "title_squid_game",
		},
		{
			name:      "Korean 3-rune movie title via FTS5 trigram",
			query:     "기생충",
			wantFirst: "title_parasite",
		},
		{
			name:      "2-rune Korean title via normalized prefix fallback",
			query:     "킹덤",
			wantFirst: "title_kingdom",
		},
		{
			name:      "2-rune English title via normalized prefix fallback",
			query:     "Up",
			wantFirst: "title_up",
		},
		{
			name:      "2-rune lowercase English title via normalized prefix fallback",
			query:     "up",
			wantFirst: "title_up",
		},
		{
			name:      "1-rune Korean title via normalized prefix fallback",
			query:     "업",
			wantFirst: "title_up",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hits, err := d.SearchMediaTitles(ctx, tc.query, 10)
			if err != nil {
				t.Fatalf("SearchMediaTitles(%q) error: %v", tc.query, err)
			}
			if len(hits) == 0 {
				t.Fatalf("SearchMediaTitles(%q) returned 0 hits, want %s", tc.query, tc.wantFirst)
			}
			if hits[0].Title.ID != tc.wantFirst {
				t.Errorf("SearchMediaTitles(%q) top hit = %q, want %q", tc.query, hits[0].Title.ID, tc.wantFirst)
			}
		})
	}

	// Empty/whitespace and special FTS5 punctuation must not error.
	if hits, err := d.SearchMediaTitles(ctx, "   ", 10); err != nil || len(hits) != 0 {
		t.Errorf("empty query = (%v, %v), want ([], nil)", hits, err)
	}
	if _, err := d.SearchMediaTitles(ctx, `"squid" -game*`, 10); err != nil {
		t.Errorf("special FTS5 syntax query returned unexpected error: %v", err)
	}
}

func TestFTS5TriggerSynchronizationOnInsertUpdateDelete(t *testing.T) {
	d, _ := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)

	var aliasID int64
	if err := d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		if _, err := q.UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID:           "title_dyn",
			Type:         "movie",
			Title:        "Decision to Leave",
			MetadataJson: `{}`,
			FetchedAt:    now,
		}); err != nil {
			return err
		}
		a, err := q.UpsertMediaTitleAlias(ctx, sqlc.UpsertMediaTitleAliasParams{
			TitleID:         "title_dyn",
			Alias:           "헤어질 결심",
			NormalizedAlias: NormalizeAlias("헤어질 결심"),
			LanguageTag:     "ko",
			Source:          "manual",
		})
		if err != nil {
			return err
		}
		aliasID = a.ID
		return nil
	}); err != nil {
		t.Fatalf("insert title/alias error: %v", err)
	}

	// 1. AFTER INSERT trigger: searchable immediately.
	hits, err := d.SearchMediaTitles(ctx, "헤어질", 5)
	if err != nil {
		t.Fatalf("search after insert error: %v", err)
	}
	if len(hits) != 1 || hits[0].Title.ID != "title_dyn" {
		t.Fatalf("after insert hits = %+v, want title_dyn", hits)
	}

	// 2. AFTER UPDATE trigger: old text removed, new text searchable.
	if err := d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		_, err := q.UpdateMediaTitleAlias(ctx, sqlc.UpdateMediaTitleAliasParams{
			Alias:           "Decision to Leave",
			NormalizedAlias: NormalizeAlias("Decision to Leave"),
			LanguageTag:     "en",
			Source:          "manual",
			ID:              aliasID,
		})
		return err
	}); err != nil {
		t.Fatalf("update alias error: %v", err)
	}

	hitsOld, err := d.SearchMediaTitles(ctx, "헤어질", 5)
	if err != nil {
		t.Fatalf("search old alias after update error: %v", err)
	}
	if len(hitsOld) != 0 {
		t.Errorf("old alias still matched after UPDATE trigger: %+v", hitsOld)
	}

	hitsNew, err := d.SearchMediaTitles(ctx, "Decision", 5)
	if err != nil {
		t.Fatalf("search new alias after update error: %v", err)
	}
	if len(hitsNew) != 1 || hitsNew[0].Title.ID != "title_dyn" {
		t.Errorf("new alias hits after UPDATE = %+v, want title_dyn", hitsNew)
	}

	// 3. AFTER DELETE trigger: removed from FTS index.
	if err := d.WithWriteQueries(ctx, func(ctx context.Context, q *sqlc.Queries) error {
		return q.DeleteMediaTitleAlias(ctx, aliasID)
	}); err != nil {
		t.Fatalf("delete alias error: %v", err)
	}

	hitsAfterDelete, err := d.SearchMediaTitles(ctx, "Decision", 5)
	if err != nil {
		t.Fatalf("search after delete error: %v", err)
	}
	if len(hitsAfterDelete) != 0 {
		t.Errorf("deleted alias still matched after DELETE trigger: %+v", hitsAfterDelete)
	}
}

func TestShortRunePrefixSearchUsesNormalizedAliasIndex(t *testing.T) {
	d, _ := openTestDB(t)
	seedSearchCatalog(t, d)
	ctx := context.Background()

	const explainQuery = `
EXPLAIN QUERY PLAN
SELECT
    mt.id,
    CAST(MIN(mta.alias) AS TEXT) AS matched_alias,
    CAST(MIN(CASE WHEN mta.normalized_alias = ?1 THEN 0 ELSE 1 END) AS INTEGER) AS exact_rank
FROM media_title_aliases mta
INNER JOIN media_titles mt ON mt.id = mta.title_id
WHERE mta.normalized_alias >= ?1
  AND mta.normalized_alias < ?2
GROUP BY mt.id
ORDER BY exact_rank ASC, LENGTH(MIN(mta.normalized_alias)) ASC, mt.title ASC
LIMIT ?3`

	for _, q := range []string{"up", "킹덤"} {
		rows, err := d.Read().QueryContext(ctx, explainQuery, q, prefixUpperBound(q), 10)
		if err != nil {
			t.Fatalf("EXPLAIN QUERY PLAN(%q): %v", q, err)
		}
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				_ = rows.Close()
				t.Fatalf("scan EXPLAIN QUERY PLAN: %v", err)
			}
			details = append(details, detail)
		}
		_ = rows.Close()

		plan := strings.Join(details, " | ")
		if !strings.Contains(plan, "idx_media_title_aliases_normalized_alias") {
			t.Errorf("short-rune query %q plan did not use idx_media_title_aliases_normalized_alias: %s", q, plan)
		}
		if strings.Contains(plan, "SCAN mta") {
			t.Errorf("short-rune query %q plan performed full table scan on mta: %s", q, plan)
		}
	}
}
