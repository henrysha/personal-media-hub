package db

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

const defaultSearchLimit = 20

// SearchResult represents a deduplicated local catalog search hit.
type SearchResult struct {
	Title        sqlc.MediaTitle
	MatchedAlias string
}

// NormalizeAlias canonicalizes an alias or search query for normalized_alias
// storage, prefix fallback matching, and FTS5 trigram queries.
func NormalizeAlias(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	fields := strings.Fields(strings.ToLower(trimmed))
	return strings.Join(fields, " ")
}

// SearchMediaTitles searches local media_titles via media_title_aliases:
//   - Queries with >= 3 Unicode runes use the external-content FTS5 trigram index
//     (media_search_fts) for case-insensitive Latin and Hangul substring/phrase matching.
//   - Queries with < 3 Unicode runes fall back to an index-backed UTF-8 range prefix/exact
//     lookup over media_title_aliases(normalized_alias) so short titles like "킹덤" or "Up"
//     match without scanning the table.
func (d *DB) SearchMediaTitles(ctx context.Context, query string, limit int) ([]SearchResult, error) {
	normalized := NormalizeAlias(query)
	if normalized == "" {
		return []SearchResult{}, nil
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}

	q := d.ReadQueries()
	if utf8.RuneCountInString(normalized) >= 3 {
		// Over-fetch slightly so multiple matching aliases for the same title
		// deduplicate cleanly in rank order up to limit.
		fetchLimit := int64(limit * 4)
		if fetchLimit < int64(limit) {
			fetchLimit = int64(limit)
		}
		rows, err := q.SearchMediaTitlesFTS(ctx, sqlc.SearchMediaTitlesFTSParams{
			FtsQuery:   quoteFTS5Query(normalized),
			LimitCount: fetchLimit,
		})
		if err != nil {
			return nil, err
		}
		seen := make(map[string]struct{}, limit)
		results := make([]SearchResult, 0, min(len(rows), limit))
		for _, r := range rows {
			if _, ok := seen[r.ID]; ok {
				continue
			}
			seen[r.ID] = struct{}{}
			results = append(results, SearchResult{
				Title: sqlc.MediaTitle{
					ID:                r.ID,
					Type:              r.Type,
					TmdbID:            r.TmdbID,
					Title:             r.Title,
					OriginalTitle:     r.OriginalTitle,
					OriginalLanguage:  r.OriginalLanguage,
					ReleaseYear:       r.ReleaseYear,
					RuntimeMinutes:    r.RuntimeMinutes,
					SeriesStatus:      r.SeriesStatus,
					SeasonCount:       r.SeasonCount,
					PosterLocalPath:   r.PosterLocalPath,
					MetadataJson:      r.MetadataJson,
					FetchedAt:         r.FetchedAt,
					EpisodesFetchedAt: r.EpisodesFetchedAt,
				},
				MatchedAlias: r.MatchedAlias,
			})
			if len(results) >= limit {
				break
			}
		}
		return results, nil
	}

	prefixEnd := prefixUpperBound(normalized)
	rows, err := q.SearchMediaTitlesPrefix(ctx, sqlc.SearchMediaTitlesPrefixParams{
		PrefixStart: normalized,
		PrefixEnd:   prefixEnd,
		LimitCount:  int64(limit),
	})
	if err != nil {
		return nil, err
	}
	results := make([]SearchResult, 0, len(rows))
	for _, r := range rows {
		results = append(results, SearchResult{
			Title: sqlc.MediaTitle{
				ID:                r.ID,
				Type:              r.Type,
				TmdbID:            r.TmdbID,
				Title:             r.Title,
				OriginalTitle:     r.OriginalTitle,
				OriginalLanguage:  r.OriginalLanguage,
				ReleaseYear:       r.ReleaseYear,
				RuntimeMinutes:    r.RuntimeMinutes,
				SeriesStatus:      r.SeriesStatus,
				SeasonCount:       r.SeasonCount,
				PosterLocalPath:   r.PosterLocalPath,
				MetadataJson:      r.MetadataJson,
				FetchedAt:         r.FetchedAt,
				EpisodesFetchedAt: r.EpisodesFetchedAt,
			},
			MatchedAlias: r.MatchedAlias,
		})
	}
	return results, nil
}

func quoteFTS5Query(q string) string {
	return `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
}

// prefixUpperBound returns the smallest string strictly greater than every
// string sharing prefix under SQLite's BINARY (UTF-8 byte-order) collation.
func prefixUpperBound(prefix string) string {
	b := []byte(prefix)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] < 0xFF {
			out := make([]byte, i+1)
			copy(out, b[:i+1])
			out[i]++
			return string(out)
		}
	}
	// Valid UTF-8 never contains 0xFF; append 0xFF as a safe fallback upper bound.
	return prefix + "\xff"
}
