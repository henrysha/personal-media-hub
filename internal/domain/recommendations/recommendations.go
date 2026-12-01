// Package recommendations implements the local two-stage recommendation engine
// with greedy Maximal Marginal Relevance (MMR) diversity reranking per Design
// Doc v0.2 Section 9. It is pure and deterministic: no database, network, or
// wall-clock access.
package recommendations

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/henrysha/personal-media-hub/internal/domain/library"
)

const (
	// Stage 1 base_score weights (Design Doc Section 9.2).
	WeightContentAffinity    = 0.40
	WeightExplicitPreference = 0.30
	WeightQualityPrior       = 0.20
	WeightFreshness          = 0.10

	// Stage 2 MMR & diversity constants (Design Doc Section 9.2).
	DefaultTopK               = 100
	DefaultLambda             = 0.15
	SlidingWindowSize         = 5
	MaxSameClusterPerWindow   = 2
	MaxSameFranchisePerWindow = 2

	// Bayesian quality prior parameters.
	bayesianPriorMeanC  = 6.5
	bayesianPriorVotesM = 100.0
	logPopCeiling       = 1000.0

	// Household veto penalty constants.
	vetoPenaltyDismissedOrDropped = 0.40
	vetoPenaltyLowRating          = 0.30
	vetoPenaltyDislikedGenre      = 0.20
	maxVetoPenalty                = 0.85
)

// Candidate describes a catalog title eligible for recommendation scoring.
type Candidate struct {
	TitleID               string
	Type                  string // "movie" or "tv"
	Title                 string
	OriginalLanguage      string
	ReleaseYear           int
	RuntimeMinutes        int
	SeriesStatus          string
	EpisodeCount          int
	Genres                []string
	Keywords              []string
	FranchiseID           string
	VoteAverage                float64
	VoteCount                  int64
	Popularity                 float64
	// EntitledProviderIDs / EntitledProviderNames contain ONLY fresh (non-expired)
	// eligible entitled streaming offers.
	EntitledProviderIDs        []string
	EntitledProviderNames      []string
	// StaleEntitledProviderIDs / StaleEntitledProviderNames hold expired entitled
	// streaming offers separately; they never qualify for confirmed entitled_only
	// inclusion or "Available on <Provider>" reason tags.
	StaleEntitledProviderIDs   []string
	StaleEntitledProviderNames []string
	PrimaryProviderID          string
	AvailabilityStale          bool
}

// LibrarySignal captures one viewer profile's library & watch state for a title.
type LibrarySignal struct {
	TitleID        string
	Status         library.Status
	StatusOverride string
	Watchlist      bool
	Favorite       bool
	Rating         *int
	Dismissed      bool
	WatchCount     int
}

// ExplicitPreferences holds structured preference hints parsed from profiles.preferences_json.
type ExplicitPreferences struct {
	PreferredGenres    []string
	DislikedGenres     []string
	PreferredLanguages []string
	MaxRuntimeMinutes  int
}

// MemberProfile holds one viewer's preferences and library signals.
type MemberProfile struct {
	ProfileID   string
	Name        string
	Preferences ExplicitPreferences
	Signals     map[string]LibrarySignal
}

// Filters restricts which candidates can enter Stage 1 scoring.
type Filters struct {
	EntitledOnly  bool
	Rewatch       bool
	MediaType     string // "", "movie", "tv"
	Language      string
	Genre         string
	MaxRuntime    int
	YearMin       int
	YearMax       int
	CompletedOnly bool
	MaxEpisodes   int
}

// Request is the complete deterministic input to Recommend.
type Request struct {
	ProfileKind string // "individual" or "household"
	ProfileName string
	// HouseholdSignals optionally holds direct library signals on the household
	// profile itself (e.g. household-level dismissals or continue-watching).
	HouseholdSignals map[string]LibrarySignal
	// Members contains 1 entry for an individual profile, or the unlocked
	// member profiles for a household profile.
	Members []MemberProfile
	// Candidates are the catalog titles to filter, score, and rerank.
	Candidates []Candidate
	// CatalogMeta provides metadata for titles referenced in Members[*].Signals
	// (including already-completed titles) so content affinity can be learned.
	CatalogMeta map[string]Candidate
	Filters     Filters
	Limit       int
	NowYear     int
	TopK        int
	Lambda      float64
}

// ResultItem is one recommended title with deterministic rule-based reasons.
// Raw scores are kept internal/unexported from UI DTOs per Design Doc 9.2.
type ResultItem struct {
	Candidate         Candidate
	Reasons           []string
	BaseScore         float64
	MMRScore          float64
	VetoPenalty       float64
	PrimaryCluster    string
	InWatchlist       bool
	AvailabilityStale bool
}

// Recommend executes candidate filtering, Stage 1 scoring (with household
// mean - veto_penalty aggregation), Stage 2 greedy MMR + 5-item sliding-window
// diversity cap, and rule-based reason generation.
func Recommend(req Request) []ResultItem {
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	topK := req.TopK
	if topK <= 0 {
		topK = DefaultTopK
	}
	lambda := req.Lambda
	if lambda <= 0 || lambda >= 1 {
		lambda = DefaultLambda
	}
	nowYear := req.NowYear
	if nowYear <= 0 {
		nowYear = 2026
	}

	// Build lookup map of catalog metadata for learning affinities.
	catalogMeta := make(map[string]Candidate, len(req.CatalogMeta)+len(req.Candidates))
	for id, c := range req.CatalogMeta {
		catalogMeta[id] = c
	}
	for _, c := range req.Candidates {
		if _, ok := catalogMeta[c.TitleID]; !ok {
			catalogMeta[c.TitleID] = c
		}
	}

	// Build per-member learned affinity profiles from positive/negative history.
	memberAffinities := make([]affinityProfile, len(req.Members))
	for i, m := range req.Members {
		memberAffinities[i] = buildAffinityProfile(m, catalogMeta)
	}

	isHousehold := req.ProfileKind == "household"

	type scoredCandidate struct {
		candidate      Candidate
		baseScore      float64
		vetoPenalty    float64
		matchedGenres  []string
		inWatchlist    bool
		rewatchTarget  bool
		primaryCluster string
	}

	eligible := make([]scoredCandidate, 0, len(req.Candidates))

	for _, c := range req.Candidates {
		if !passesFilters(c, req.Filters) {
			continue
		}
		if isHardExcluded(c.TitleID, isHousehold, req.HouseholdSignals, req.Members, req.Filters.Rewatch) {
			continue
		}

		quality := BayesianQualityPrior(c.VoteAverage, c.VoteCount, c.Popularity)
		fresh := FreshnessScore(c.ReleaseYear, nowYear)

		var baseScore float64
		var vetoPenalty float64
		var matchedGenres []string
		inWatchlist := false
		rewatchTarget := false

		if len(req.Members) == 0 {
			// Cold-start fallback when no members are present.
			baseScore = WeightContentAffinity*0.5 +
				WeightExplicitPreference*0.5 +
				WeightQualityPrior*quality +
				WeightFreshness*fresh
		} else if !isHousehold || len(req.Members) == 1 {
			m := req.Members[0]
			aff := memberAffinities[0]
			sig := m.Signals[c.TitleID]
			inWatchlist = sig.Watchlist
			rewatchTarget = req.Filters.Rewatch && (sig.Status == library.StatusCompleted || sig.Favorite)

			contentAff, mg := scoreContentAffinity(c, aff, sig)
			explicitAff, _ := scoreExplicitPreferences(c, m.Preferences)
			matchedGenres = mg
			baseScore = clamp01(
				WeightContentAffinity*contentAff +
					WeightExplicitPreference*explicitAff +
					WeightQualityPrior*quality +
					WeightFreshness*fresh,
			)
		} else {
			// Household aggregation: mean(member_scores) - veto_penalty (Design Doc 9.2).
			var sumScores float64
			genreMatchCounts := make(map[string]int)
			for i, m := range req.Members {
				aff := memberAffinities[i]
				sig := m.Signals[c.TitleID]
				if sig.Watchlist {
					inWatchlist = true
				}
				if req.Filters.Rewatch && (sig.Status == library.StatusCompleted || sig.Favorite) {
					rewatchTarget = true
				}

				contentAff, mg := scoreContentAffinity(c, aff, sig)
				explicitAff, dislikedGenreHit := scoreExplicitPreferences(c, m.Preferences)
				for _, g := range mg {
					genreMatchCounts[g]++
				}

				memberScore := clamp01(
					WeightContentAffinity*contentAff +
						WeightExplicitPreference*explicitAff +
						WeightQualityPrior*quality +
						WeightFreshness*fresh,
				)
				sumScores += memberScore

				// Apply veto penalty if this member dismissed, dropped, rated <= 4, or dislikes a genre.
				switch {
				case sig.Dismissed || isDropped(sig):
					vetoPenalty += vetoPenaltyDismissedOrDropped
				case sig.Rating != nil && *sig.Rating <= 4:
					vetoPenalty += vetoPenaltyLowRating
				}
				if dislikedGenreHit {
					vetoPenalty += vetoPenaltyDislikedGenre
				}
			}

			if vetoPenalty > maxVetoPenalty {
				vetoPenalty = maxVetoPenalty
			}
			meanScore := sumScores / float64(len(req.Members))
			baseScore = clamp01(meanScore - vetoPenalty)

			for g := range genreMatchCounts {
				matchedGenres = append(matchedGenres, g)
			}
			sort.Strings(matchedGenres)
		}

		// Also check household-level watchlist flag.
		if hs, ok := req.HouseholdSignals[c.TitleID]; ok && hs.Watchlist {
			inWatchlist = true
		}

		eligible = append(eligible, scoredCandidate{
			candidate:      c,
			baseScore:      baseScore,
			vetoPenalty:    vetoPenalty,
			matchedGenres:  matchedGenres,
			inWatchlist:    inWatchlist,
			rewatchTarget:  rewatchTarget,
			primaryCluster: PrimaryGenreCluster(c.Genres),
		})
	}

	// Sort Stage 1 candidates by base_score DESC (deterministic tie-breakers).
	sort.SliceStable(eligible, func(i, j int) bool {
		a, b := eligible[i], eligible[j]
		if math.Abs(a.baseScore-b.baseScore) > 1e-9 {
			return a.baseScore > b.baseScore
		}
		if math.Abs(a.candidate.VoteAverage-b.candidate.VoteAverage) > 1e-9 {
			return a.candidate.VoteAverage > b.candidate.VoteAverage
		}
		return a.candidate.TitleID < b.candidate.TitleID
	})

	if len(eligible) > topK {
		eligible = eligible[:topK]
	}

	// Stage 2: Greedy MMR reranking with 5-item sliding-window diversity cap.
	selected := make([]ResultItem, 0, min(limit, len(eligible)))
	used := make([]bool, len(eligible))

	for len(selected) < limit {
		bestIdx := -1
		bestMMR := -math.MaxFloat64

		for i, sc := range eligible {
			if used[i] {
				continue
			}
			if violatesWindowCap(selected, sc.primaryCluster, sc.candidate.FranchiseID) {
				continue
			}

			maxSim := 0.0
			for _, prev := range selected {
				sim := Similarity(sc.candidate, prev.Candidate)
				if sim > maxSim {
					maxSim = sim
				}
			}
			mmr := (1.0-lambda)*sc.baseScore - lambda*maxSim

			if bestIdx == -1 || mmr > bestMMR+1e-9 ||
				(math.Abs(mmr-bestMMR) <= 1e-9 && sc.baseScore > eligible[bestIdx].baseScore+1e-9) ||
				(math.Abs(mmr-bestMMR) <= 1e-9 && math.Abs(sc.baseScore-eligible[bestIdx].baseScore) <= 1e-9 && sc.candidate.TitleID < eligible[bestIdx].candidate.TitleID) {
				bestIdx = i
				bestMMR = mmr
			}
		}

		if bestIdx == -1 {
			break
		}

		used[bestIdx] = true
		pick := eligible[bestIdx]
		reasons := buildReasons(
			pick.candidate,
			pick.matchedGenres,
			pick.inWatchlist,
			pick.rewatchTarget,
			isHousehold && len(req.Members) >= 2 && pick.vetoPenalty == 0 && pick.baseScore >= 0.55,
			nowYear,
		)

		selected = append(selected, ResultItem{
			Candidate:         pick.candidate,
			Reasons:           reasons,
			BaseScore:         pick.baseScore,
			MMRScore:          bestMMR,
			VetoPenalty:       pick.vetoPenalty,
			PrimaryCluster:    pick.primaryCluster,
			InWatchlist:       pick.inWatchlist,
			AvailabilityStale: pick.candidate.AvailabilityStale,
		})
	}

	return selected
}

// BayesianQualityPrior computes the vote-count-shrunk rating with log-popularity
// damping in [0, 1] per Design Doc Section 9.2 so niche acclaimed titles compete
// fairly with blockbusters.
func BayesianQualityPrior(voteAverage float64, voteCount int64, popularity float64) float64 {
	r := math.Max(0, math.Min(10, voteAverage))
	v := math.Max(0, float64(voteCount))
	bayes := (v/(v+bayesianPriorVotesM))*r + (bayesianPriorVotesM/(v+bayesianPriorVotesM))*bayesianPriorMeanC
	bayesNorm := clamp01(bayes / 10.0)

	pop := math.Max(0, popularity)
	dampedPop := clamp01(math.Log1p(pop) / math.Log1p(logPopCeiling))

	return clamp01(0.85*bayesNorm + 0.15*dampedPop)
}

// FreshnessScore maps release age to [0, 1] with smooth exponential decay.
func FreshnessScore(releaseYear, nowYear int) float64 {
	if releaseYear <= 0 {
		return 0.4
	}
	age := nowYear - releaseYear
	if age <= 0 {
		return 1.0
	}
	return clamp01(math.Exp(-float64(age) / 10.0))
}

// Similarity computes weighted Jaccard similarity in [0, 1] across genres,
// keywords, franchise/collection, and primary streaming provider.
func Similarity(a, b Candidate) float64 {
	genreSim := jaccardStrings(normalizeSlice(a.Genres), normalizeSlice(b.Genres))
	kwSim := jaccardStrings(normalizeSlice(a.Keywords), normalizeSlice(b.Keywords))

	franchiseSim := 0.0
	if a.FranchiseID != "" && a.FranchiseID == b.FranchiseID {
		franchiseSim = 1.0
	}

	providerSim := 0.0
	if a.PrimaryProviderID != "" && a.PrimaryProviderID == b.PrimaryProviderID {
		providerSim = 1.0
	}

	return clamp01(0.40*genreSim + 0.25*kwSim + 0.25*franchiseSim + 0.10*providerSim)
}

// PrimaryGenreCluster returns a normalized primary genre cluster key for a title.
func PrimaryGenreCluster(genres []string) string {
	for _, g := range genres {
		n := normalizeGenre(g)
		if n != "" {
			return n
		}
	}
	return ""
}

func violatesWindowCap(selected []ResultItem, primaryCluster, franchiseID string) bool {
	if primaryCluster == "" && franchiseID == "" {
		return false
	}
	windowStart := len(selected) - (SlidingWindowSize - 1)
	if windowStart < 0 {
		windowStart = 0
	}
	clusterCount := 0
	franchiseCount := 0
	for _, item := range selected[windowStart:] {
		if primaryCluster != "" && item.PrimaryCluster == primaryCluster {
			clusterCount++
		}
		if franchiseID != "" && item.Candidate.FranchiseID == franchiseID {
			franchiseCount++
		}
	}
	if primaryCluster != "" && clusterCount >= MaxSameClusterPerWindow {
		return true
	}
	if franchiseID != "" && franchiseCount >= MaxSameFranchisePerWindow {
		return true
	}
	return false
}

func isDropped(sig LibrarySignal) bool {
	return sig.StatusOverride == string(library.StatusDropped) || sig.Status == library.StatusDropped
}

func isHardExcluded(
	titleID string,
	isHousehold bool,
	householdSignals map[string]LibrarySignal,
	members []MemberProfile,
	rewatch bool,
) bool {
	// Household-level direct signals always enforce hard exclusions.
	if hs, ok := householdSignals[titleID]; ok {
		if hs.Dismissed || isDropped(hs) || hs.Status == library.StatusWatching {
			return true
		}
		if !rewatch && hs.Status == library.StatusCompleted {
			return true
		}
	}

	if len(members) == 0 {
		return false
	}

	if !isHousehold || len(members) == 1 {
		sig, ok := members[0].Signals[titleID]
		if !ok {
			return false
		}
		if sig.Dismissed || isDropped(sig) || sig.Status == library.StatusWatching {
			return true
		}
		if !rewatch && sig.Status == library.StatusCompleted {
			return true
		}
		return false
	}

	// For multi-member household profiles:
	// - Hard-exclude if ALL members have dismissed/dropped/watching/completed (unless rewatch).
	// - Individual member dismissals/drops/low ratings apply veto_penalty in Stage 1.
	allCompleted := true
	allWatching := true
	allDismissedOrDropped := true
	for _, m := range members {
		sig := m.Signals[titleID]
		if sig.Status != library.StatusCompleted {
			allCompleted = false
		}
		if sig.Status != library.StatusWatching {
			allWatching = false
		}
		if !sig.Dismissed && !isDropped(sig) {
			allDismissedOrDropped = false
		}
	}
	if allDismissedOrDropped || allWatching {
		return true
	}
	if !rewatch && allCompleted {
		return true
	}
	return false
}

func passesFilters(c Candidate, f Filters) bool {
	if f.EntitledOnly && len(c.EntitledProviderIDs) == 0 {
		return false
	}
	if f.MediaType != "" && c.Type != f.MediaType {
		return false
	}
	if f.Language != "" && primaryLang(c.OriginalLanguage) != primaryLang(f.Language) {
		return false
	}
	if f.Genre != "" && !candidateHasGenre(c.Genres, f.Genre) {
		return false
	}
	if f.MaxRuntime > 0 && (c.RuntimeMinutes <= 0 || c.RuntimeMinutes > f.MaxRuntime) {
		return false
	}
	if f.YearMin > 0 && (c.ReleaseYear <= 0 || c.ReleaseYear < f.YearMin) {
		return false
	}
	if f.YearMax > 0 && (c.ReleaseYear <= 0 || c.ReleaseYear > f.YearMax) {
		return false
	}
	if f.CompletedOnly {
		if c.Type != "tv" {
			return false
		}
		st := strings.ToLower(strings.TrimSpace(c.SeriesStatus))
		if st != "ended" && st != "canceled" {
			return false
		}
	}
	if f.MaxEpisodes > 0 {
		if c.Type != "tv" || c.EpisodeCount <= 0 || c.EpisodeCount > f.MaxEpisodes {
			return false
		}
	}
	return true
}

type affinityProfile struct {
	genreWeights   map[string]float64
	genreLabels    map[string]string
	keywordWeights map[string]float64
	langWeights    map[string]float64
	hasPositives   bool
}

func buildAffinityProfile(m MemberProfile, catalogMeta map[string]Candidate) affinityProfile {
	prof := affinityProfile{
		genreWeights:   make(map[string]float64),
		genreLabels:    make(map[string]string),
		keywordWeights: make(map[string]float64),
		langWeights:    make(map[string]float64),
	}

	for titleID, sig := range m.Signals {
		meta, ok := catalogMeta[titleID]
		if !ok {
			continue
		}

		// Determine signed signal strength: only positive signals add positive
		// affinity; dropped/dismissed/low-rated act as negative signals.
		weight := 0.0
		switch {
		case sig.Dismissed || isDropped(sig):
			weight = -0.75
		case sig.Rating != nil && *sig.Rating <= 4:
			weight = -0.60
		default:
			if sig.Favorite {
				weight += 1.0
			}
			if sig.Rating != nil && *sig.Rating >= 7 {
				weight += 0.4 + 0.2*float64(*sig.Rating-6)
			}
			if sig.Status == library.StatusCompleted || sig.Status == library.StatusCaughtUp {
				weight += 0.5
			}
			if sig.WatchCount >= 2 {
				weight += 0.4
			}
			if sig.Watchlist && weight == 0 {
				weight += 0.25
			}
		}

		if weight == 0 {
			continue
		}
		if weight > 0 {
			prof.hasPositives = true
		}

		for _, g := range meta.Genres {
			norm := normalizeGenre(g)
			if norm == "" {
				continue
			}
			prof.genreWeights[norm] += weight
			if _, exists := prof.genreLabels[norm]; !exists {
				prof.genreLabels[norm] = g
			}
		}
		for _, kw := range meta.Keywords {
			norm := strings.ToLower(strings.TrimSpace(kw))
			if norm != "" {
				prof.keywordWeights[norm] += weight
			}
		}
		if lang := primaryLang(meta.OriginalLanguage); lang != "" {
			prof.langWeights[lang] += weight
		}
	}

	return prof
}

func scoreContentAffinity(c Candidate, prof affinityProfile, sig LibrarySignal) (float64, []string) {
	if !prof.hasPositives {
		base := 0.5
		if sig.Watchlist {
			base = 0.65
		}
		return base, nil
	}

	maxGenre := maxPositiveWeight(prof.genreWeights)
	maxKW := maxPositiveWeight(prof.keywordWeights)
	maxLang := maxPositiveWeight(prof.langWeights)

	var matchedGenres []string
	genreScore := 0.5
	if len(c.Genres) > 0 && maxGenre > 0 {
		sum := 0.0
		for _, g := range c.Genres {
			norm := normalizeGenre(g)
			w := prof.genreWeights[norm]
			sum += w / maxGenre
			if w > 0 {
				label := prof.genreLabels[norm]
				if label == "" {
					label = g
				}
				matchedGenres = append(matchedGenres, label)
			}
		}
		avg := sum / float64(len(c.Genres)) // in [-1, 1] roughly
		genreScore = clamp01(0.5 + 0.5*clampSigned(avg))
	}

	kwScore := 0.5
	if len(c.Keywords) > 0 && maxKW > 0 {
		sum := 0.0
		for _, kw := range c.Keywords {
			norm := strings.ToLower(strings.TrimSpace(kw))
			sum += prof.keywordWeights[norm] / maxKW
		}
		avg := sum / float64(len(c.Keywords))
		kwScore = clamp01(0.5 + 0.5*clampSigned(avg))
	}

	langScore := 0.5
	if lang := primaryLang(c.OriginalLanguage); lang != "" && maxLang > 0 {
		langScore = clamp01(0.5 + 0.5*clampSigned(prof.langWeights[lang]/maxLang))
	}

	score := 0.60*genreScore + 0.25*kwScore + 0.15*langScore
	if sig.Watchlist {
		score = clamp01(score + 0.12)
	}
	return clamp01(score), dedupeStrings(matchedGenres)
}

func scoreExplicitPreferences(c Candidate, prefs ExplicitPreferences) (float64, bool) {
	score := 0.5
	dislikedHit := false

	if len(prefs.PreferredGenres) > 0 && len(c.Genres) > 0 {
		prefSet := make(map[string]struct{}, len(prefs.PreferredGenres))
		for _, g := range prefs.PreferredGenres {
			if n := normalizeGenre(g); n != "" {
				prefSet[n] = struct{}{}
			}
		}
		hits := 0
		for _, g := range c.Genres {
			if _, ok := prefSet[normalizeGenre(g)]; ok {
				hits++
			}
		}
		if hits > 0 {
			score += 0.30 * math.Min(1.0, float64(hits)/float64(min(2, len(prefSet))))
		}
	}

	if len(prefs.DislikedGenres) > 0 && len(c.Genres) > 0 {
		disSet := make(map[string]struct{}, len(prefs.DislikedGenres))
		for _, g := range prefs.DislikedGenres {
			if n := normalizeGenre(g); n != "" {
				disSet[n] = struct{}{}
			}
		}
		for _, g := range c.Genres {
			if _, ok := disSet[normalizeGenre(g)]; ok {
				dislikedHit = true
				score -= 0.40
				break
			}
		}
	}

	if len(prefs.PreferredLanguages) > 0 && c.OriginalLanguage != "" {
		cLang := primaryLang(c.OriginalLanguage)
		for _, l := range prefs.PreferredLanguages {
			if primaryLang(l) == cLang {
				score += 0.20
				break
			}
		}
	}

	if prefs.MaxRuntimeMinutes > 0 && c.RuntimeMinutes > prefs.MaxRuntimeMinutes {
		score -= 0.25
	}

	return clamp01(score), dislikedHit
}

func buildReasons(
	c Candidate,
	matchedGenres []string,
	inWatchlist bool,
	rewatchTarget bool,
	highHouseholdFit bool,
	nowYear int,
) []string {
	reasons := make([]string, 0, 3)

	if len(c.EntitledProviderNames) > 0 {
		reasons = append(reasons, fmt.Sprintf("Available on %s", c.EntitledProviderNames[0]))
	}
	if rewatchTarget {
		reasons = append(reasons, "Worth a rewatch")
	} else if inWatchlist {
		reasons = append(reasons, "In your watchlist")
	}
	if len(matchedGenres) >= 2 {
		reasons = append(reasons, fmt.Sprintf("Matches your %s & %s favorites", matchedGenres[0], matchedGenres[1]))
	} else if len(matchedGenres) == 1 {
		reasons = append(reasons, fmt.Sprintf("Matches your %s favorites", matchedGenres[0]))
	}
	if highHouseholdFit && len(reasons) < 3 {
		reasons = append(reasons, "High household fit")
	}
	if c.VoteAverage >= 7.8 && c.VoteCount >= 50 && len(reasons) < 3 {
		reasons = append(reasons, "Highly rated")
	}
	if c.ReleaseYear > 0 && nowYear-c.ReleaseYear <= 2 && len(reasons) < 3 {
		reasons = append(reasons, "Recently released")
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "Popular pick")
	}
	if len(reasons) > 3 {
		reasons = reasons[:3]
	}
	return reasons
}

func maxPositiveWeight(m map[string]float64) float64 {
	best := 0.0
	for _, v := range m {
		if v > best {
			best = v
		}
	}
	return best
}

func jaccardStrings(a, b []string) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	setA := make(map[string]struct{}, len(a))
	for _, s := range a {
		if s != "" {
			setA[s] = struct{}{}
		}
	}
	setB := make(map[string]struct{}, len(b))
	for _, s := range b {
		if s != "" {
			setB[s] = struct{}{}
		}
	}
	if len(setA) == 0 || len(setB) == 0 {
		return 0
	}
	inter := 0
	for k := range setA {
		if _, ok := setB[k]; ok {
			inter++
		}
	}
	union := len(setA) + len(setB) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

func normalizeSlice(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if n := normalizeGenre(s); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func normalizeGenre(g string) string {
	s := strings.ToLower(strings.TrimSpace(g))
	switch s {
	case "sci-fi", "scifi", "science fiction", "sci-fi & fantasy":
		return "sci-fi"
	case "action", "action & adventure":
		return "action"
	case "war", "war & politics":
		return "war"
	default:
		return s
	}
}

func candidateHasGenre(genres []string, filter string) bool {
	needle := normalizeGenre(filter)
	for _, g := range genres {
		if normalizeGenre(g) == needle || strings.Contains(strings.ToLower(g), strings.ToLower(strings.TrimSpace(filter))) {
			return true
		}
	}
	return false
}

func primaryLang(lang string) string {
	lang = strings.TrimSpace(lang)
	if lang == "" {
		return ""
	}
	if idx := strings.IndexAny(lang, "-_"); idx > 0 {
		return strings.ToLower(lang[:idx])
	}
	return strings.ToLower(lang)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func clampSigned(v float64) float64 {
	if v < -1 {
		return -1
	}
	if v > 1 {
		return 1
	}
	return v
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, dup := seen[s]; !dup {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}
