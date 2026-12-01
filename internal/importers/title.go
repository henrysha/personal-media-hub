package importers

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

// AliasIndex holds normalized local media_title_aliases for longest-prefix
// Netflix title resolution.
type AliasIndex struct {
	byNormalized map[string][]AliasTarget
}

// AliasTarget is a local media_title referenced by an alias.
type AliasTarget struct {
	TitleID          string
	TitleType        string
	TitleName        string
	TMDBID           int64
	HasTMDBID        bool
	RuntimeMinutes   int64
	EpisodesHydrated bool
	MatchedAlias     string
}

// BuildAliasIndex constructs an AliasIndex from sqlc alias rows.
func BuildAliasIndex(rows []sqlc.ListAllMediaTitleAliasesRow) *AliasIndex {
	idx := &AliasIndex{
		byNormalized: make(map[string][]AliasTarget, len(rows)),
	}
	seenPerKey := make(map[string]map[string]struct{}, len(rows))
	for _, r := range rows {
		norm := db.NormalizeAlias(r.NormalizedAlias)
		if norm == "" {
			continue
		}
		if seenPerKey[norm] == nil {
			seenPerKey[norm] = make(map[string]struct{})
		}
		if _, dup := seenPerKey[norm][r.TitleID]; dup {
			continue
		}
		seenPerKey[norm][r.TitleID] = struct{}{}
		idx.byNormalized[norm] = append(idx.byNormalized[norm], AliasTarget{
			TitleID:          r.TitleID,
			TitleType:        r.TitleType,
			TitleName:        r.TitleName,
			TMDBID:           r.TmdbID.Int64,
			HasTMDBID:        r.TmdbID.Valid,
			RuntimeMinutes:   r.RuntimeMinutes.Int64,
			EpisodesHydrated: r.EpisodesFetchedAt.Valid && r.EpisodesFetchedAt.String != "",
			MatchedAlias:     r.Alias,
		})
	}
	return idx
}

// Lookup returns all distinct local titles matching raw after normalization.
func (idx *AliasIndex) Lookup(raw string) []AliasTarget {
	if idx == nil {
		return nil
	}
	norm := db.NormalizeAlias(raw)
	if norm == "" {
		return nil
	}
	return idx.byNormalized[norm]
}

// ParsedTitle holds the structured result of parsing a Netflix title string.
type ParsedTitle struct {
	RawTitle      string
	SeriesTitle   string
	SeasonNumber  *int
	EpisodeNumber *int
	EpisodeName   string
	Matches       []AliasTarget
}

var (
	reSeasonNumbered = regexp.MustCompile(`(?i)^(?:season|series|part|book|volume|vol\.?|collection|temporada|saison|staffel|시즌|파트|シーズン|パート)\s*(\d+)$`)
	reLimitedSeries  = regexp.MustCompile(`(?i)^(?:limited\s+series|miniseries|mini-series|리미티드\s*시리즈|リミテッドシリーズ)$`)
	reTrailingNum    = regexp.MustCompile(`^(.*\S)\s+(\d+)$`)
	reEpisodePrefix  = regexp.MustCompile(`(?i)^(?:episode|ep\.?|chapter|제)\s*(\d+)(?:\s*(?:화|회))?(?:\s*[:.\-]\s*(.*))?$`)
	reEpisodeSuffix  = regexp.MustCompile(`^(\d+)\s*(?:화|회)(?:\s*[:.\-]\s*(.*))?$`)
)

// ParseNetflixTitle parses a Netflix viewing-history title (including colon-
// containing series names like "Star Wars: The Clone Wars: Season 1: Ambush" or
// "오징어 게임: 시즌 1: 무궁화 꽃이 피던 날") using longest-prefix alias matching
// against local media_title_aliases plus localized season/part markers.
func ParseNetflixTitle(raw string, idx *AliasIndex) ParsedTitle {
	trimmed := strings.TrimSpace(raw)
	res := ParsedTitle{
		RawTitle:    trimmed,
		SeriesTitle: trimmed,
	}
	if trimmed == "" {
		return res
	}

	rawSegments := strings.Split(trimmed, ":")
	segs := make([]string, 0, len(rawSegments))
	for _, seg := range rawSegments {
		s := strings.TrimSpace(seg)
		if s != "" {
			segs = append(segs, s)
		}
	}
	if len(segs) == 0 {
		return res
	}

	// 1. Longest-prefix alias match against local media_title_aliases.
	if idx != nil {
		for k := len(segs); k >= 1; k-- {
			candidate := strings.Join(segs[:k], ": ")
			if hits := idx.Lookup(candidate); len(hits) > 0 {
				res.SeriesTitle = candidate
				res.Matches = hits
				if k < len(segs) {
					parseTailSegments(candidate, segs[k:], &res)
				}
				return res
			}
		}
	}

	// 2. Structural fallback using localized season/part markers when the series
	// is not yet in local media_title_aliases (or punctuation differs slightly).
	for i := 1; i < len(segs); i++ {
		if seasonNum, ok := parseSeasonMarker(segs[i], strings.Join(segs[:i], ": ")); ok {
			res.SeriesTitle = strings.Join(segs[:i], ": ")
			res.SeasonNumber = &seasonNum
			if i+1 < len(segs) {
				epRaw := strings.Join(segs[i+1:], ": ")
				res.EpisodeName, res.EpisodeNumber = parseEpisodeNameAndNumber(epRaw)
			}
			if idx != nil {
				res.Matches = idx.Lookup(res.SeriesTitle)
			}
			return res
		}
	}

	// 3. No alias match and no explicit season marker; keep whole string as title.
	return res
}

func parseTailSegments(seriesPrefix string, tail []string, out *ParsedTitle) {
	if len(tail) == 0 {
		return
	}
	idx := 0
	if seasonNum, ok := parseSeasonMarker(tail[0], seriesPrefix); ok {
		out.SeasonNumber = &seasonNum
		idx = 1
	}
	if idx < len(tail) {
		epRaw := strings.Join(tail[idx:], ": ")
		out.EpisodeName, out.EpisodeNumber = parseEpisodeNameAndNumber(epRaw)
	}
}

func parseSeasonMarker(seg string, seriesPrefix string) (int, bool) {
	s := strings.TrimSpace(seg)
	if s == "" {
		return 0, false
	}
	if m := reSeasonNumbered.FindStringSubmatch(s); len(m) == 2 {
		n, err := strconv.Atoi(m[1])
		if err == nil && n >= 0 {
			return n, true
		}
	}
	if reLimitedSeries.MatchString(s) {
		return 1, true
	}
	// Handle Netflix's "<Series Name> <N>" convention, e.g. "Stranger Things: Stranger Things 4: ...".
	if seriesPrefix != "" {
		if m := reTrailingNum.FindStringSubmatch(s); len(m) == 3 {
			if db.NormalizeAlias(m[1]) == db.NormalizeAlias(seriesPrefix) {
				n, err := strconv.Atoi(m[2])
				if err == nil && n > 0 {
					return n, true
				}
			}
		}
	}
	return 0, false
}

func parseEpisodeNameAndNumber(raw string) (name string, epNum *int) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if m := reEpisodePrefix.FindStringSubmatch(s); len(m) == 3 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			num := n
			epNum = &num
		}
		if strings.TrimSpace(m[2]) != "" {
			return strings.TrimSpace(m[2]), epNum
		}
		return s, epNum
	}
	if m := reEpisodeSuffix.FindStringSubmatch(s); len(m) == 3 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			num := n
			epNum = &num
		}
		if strings.TrimSpace(m[2]) != "" {
			return strings.TrimSpace(m[2]), epNum
		}
		return s, epNum
	}
	return s, nil
}

// MatchEpisode resolves a parsed TV episode against a title's cached episodes.
// Returns (matchedEpisode, ambiguous).
func MatchEpisode(episodes []sqlc.Episode, seasonNumber *int, episodeNumber *int, episodeName string) (*sqlc.Episode, bool) {
	if len(episodes) == 0 {
		return nil, false
	}

	// 1. Exact (season_number, episode_number) match.
	if seasonNumber != nil && episodeNumber != nil {
		for i := range episodes {
			if int(episodes[i].SeasonNumber) == *seasonNumber && int(episodes[i].EpisodeNumber) == *episodeNumber {
				return &episodes[i], false
			}
		}
	}

	normEpName := db.NormalizeAlias(episodeName)

	// 2. Match by (season_number, normalized episode name).
	if seasonNumber != nil && normEpName != "" {
		var hits []*sqlc.Episode
		for i := range episodes {
			if int(episodes[i].SeasonNumber) != *seasonNumber {
				continue
			}
			if db.NormalizeAlias(episodes[i].Name) == normEpName {
				hits = append(hits, &episodes[i])
			}
		}
		if len(hits) == 1 {
			return hits[0], false
		}
		if len(hits) > 1 {
			return nil, true
		}
	}

	// 3. Match by normalized episode name across all seasons (only if unique).
	if normEpName != "" {
		var hits []*sqlc.Episode
		for i := range episodes {
			if db.NormalizeAlias(episodes[i].Name) == normEpName {
				hits = append(hits, &episodes[i])
			}
		}
		if len(hits) == 1 {
			return hits[0], false
		}
		if len(hits) > 1 {
			return nil, true
		}
	}

	return nil, false
}
