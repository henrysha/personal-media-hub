package recommendations

import (
	"fmt"
	"strings"
	"testing"

	"github.com/henrysha/personal-media-hub/internal/domain/library"
)

func intPtr(v int) *int { return &v }

func TestRecommend_HardExclusionsAndRewatchToggle(t *testing.T) {
	candidates := []Candidate{
		{TitleID: "t-dismissed", Type: "movie", Title: "Dismissed", Genres: []string{"Sci-Fi"}, VoteAverage: 9.0, VoteCount: 1000, Popularity: 100, ReleaseYear: 2025, EntitledProviderIDs: []string{"netflix"}, EntitledProviderNames: []string{"Netflix"}},
		{TitleID: "t-dropped", Type: "tv", Title: "Dropped", Genres: []string{"Sci-Fi"}, VoteAverage: 9.0, VoteCount: 1000, Popularity: 100, ReleaseYear: 2025, EntitledProviderIDs: []string{"netflix"}, EntitledProviderNames: []string{"Netflix"}},
		{TitleID: "t-completed", Type: "movie", Title: "Completed Favorite", Genres: []string{"Sci-Fi"}, VoteAverage: 9.0, VoteCount: 1000, Popularity: 100, ReleaseYear: 2025, EntitledProviderIDs: []string{"netflix"}, EntitledProviderNames: []string{"Netflix"}},
		{TitleID: "t-watching", Type: "tv", Title: "Continue Watching", Genres: []string{"Sci-Fi"}, VoteAverage: 9.0, VoteCount: 1000, Popularity: 100, ReleaseYear: 2025, EntitledProviderIDs: []string{"netflix"}, EntitledProviderNames: []string{"Netflix"}},
		{TitleID: "t-eligible", Type: "movie", Title: "Fresh Pick", Genres: []string{"Sci-Fi"}, VoteAverage: 8.2, VoteCount: 500, Popularity: 80, ReleaseYear: 2025, EntitledProviderIDs: []string{"netflix"}, EntitledProviderNames: []string{"Netflix"}},
	}

	member := MemberProfile{
		ProfileID: "p1",
		Name:      "Alex",
		Signals: map[string]LibrarySignal{
			"t-dismissed": {TitleID: "t-dismissed", Dismissed: true},
			"t-dropped":   {TitleID: "t-dropped", Status: library.StatusDropped, StatusOverride: string(library.StatusDropped)},
			"t-completed": {TitleID: "t-completed", Status: library.StatusCompleted, Favorite: true, Rating: intPtr(9)},
			"t-watching":  {TitleID: "t-watching", Status: library.StatusWatching},
		},
	}

	// Default mode (rewatch = false): only t-eligible should remain.
	got := Recommend(Request{
		ProfileKind: "individual",
		Members:     []MemberProfile{member},
		Candidates:  candidates,
		Filters:     Filters{EntitledOnly: true, Rewatch: false},
		NowYear:     2026,
	})
	if len(got) != 1 || got[0].Candidate.TitleID != "t-eligible" {
		t.Fatalf("default mode returned %d items (%+v), want only [t-eligible]", len(got), got)
	}

	// Rewatch mode (rewatch = true): t-completed becomes eligible, while dismissed/dropped/watching remain excluded.
	gotRewatch := Recommend(Request{
		ProfileKind: "individual",
		Members:     []MemberProfile{member},
		Candidates:  candidates,
		Filters:     Filters{EntitledOnly: true, Rewatch: true},
		NowYear:     2026,
	})
	ids := make(map[string]bool)
	for _, r := range gotRewatch {
		ids[r.Candidate.TitleID] = true
	}
	if !ids["t-completed"] || !ids["t-eligible"] {
		t.Fatalf("rewatch mode ids = %v, want t-completed and t-eligible", ids)
	}
	if ids["t-dismissed"] || ids["t-dropped"] || ids["t-watching"] {
		t.Fatalf("rewatch mode leaked excluded titles: %v", ids)
	}
}

func TestBayesianQualityPrior_ShrinkageAndLogPopularityDamping(t *testing.T) {
	// Low vote count (v=5) with 9.8 rating should shrink significantly toward prior mean C=6.5,
	// losing to a well-established 8.5 rating with 1000 votes.
	fewVotes := BayesianQualityPrior(9.8, 5, 20)
	manyVotes := BayesianQualityPrior(8.5, 1000, 20)
	if !(manyVotes > fewVotes) {
		t.Errorf("expected established title (%0.4f) > low-vote title (%0.4f)", manyVotes, fewVotes)
	}

	// Log-popularity damping: niche acclaimed title (8.6, 500 votes, pop 25) should beat
	// mediocre blockbuster (6.8, 5000 votes, pop 1000).
	nicheAcclaimed := BayesianQualityPrior(8.6, 500, 25)
	mediocreBlockbuster := BayesianQualityPrior(6.8, 5000, 1000)
	if !(nicheAcclaimed > mediocreBlockbuster) {
		t.Errorf("expected niche acclaimed (%0.4f) > mediocre blockbuster (%0.4f)", nicheAcclaimed, mediocreBlockbuster)
	}
}

func TestRecommend_HouseholdMeanMinusVetoPenalty(t *testing.T) {
	consensus := Candidate{
		TitleID:               "t-consensus",
		Type:                  "movie",
		Title:                 "Consensus Sci-Fi",
		Genres:                []string{"Sci-Fi", "Drama"},
		VoteAverage:           8.1,
		VoteCount:             400,
		Popularity:            70,
		ReleaseYear:           2025,
		EntitledProviderIDs:   []string{"netflix"},
		EntitledProviderNames: []string{"Netflix"},
		PrimaryProviderID:     "netflix",
	}
	vetoed := Candidate{
		TitleID:               "t-vetoed",
		Type:                  "movie",
		Title:                 "Vetoed Horror",
		Genres:                []string{"Horror", "Thriller"},
		VoteAverage:           8.8,
		VoteCount:             900,
		Popularity:            200,
		ReleaseYear:           2026,
		EntitledProviderIDs:   []string{"netflix"},
		EntitledProviderNames: []string{"Netflix"},
		PrimaryProviderID:     "netflix",
	}

	alice := MemberProfile{
		ProfileID: "alice",
		Name:      "Alice",
		Preferences: ExplicitPreferences{
			PreferredGenres: []string{"Sci-Fi", "Horror"},
		},
		Signals: map[string]LibrarySignal{},
	}
	bob := MemberProfile{
		ProfileID: "bob",
		Name:      "Bob",
		Preferences: ExplicitPreferences{
			PreferredGenres: []string{"Sci-Fi", "Drama"},
			DislikedGenres:  []string{"Horror"},
		},
		Signals: map[string]LibrarySignal{
			"t-vetoed": {TitleID: "t-vetoed", Dismissed: true},
		},
	}

	got := Recommend(Request{
		ProfileKind: "household",
		ProfileName: "Living Room",
		Members:     []MemberProfile{alice, bob},
		Candidates:  []Candidate{vetoed, consensus},
		Filters:     Filters{EntitledOnly: true},
		NowYear:     2026,
	})
	if len(got) != 2 {
		t.Fatalf("got %d results, want 2", len(got))
	}
	if got[0].Candidate.TitleID != "t-consensus" {
		t.Fatalf("top household pick = %s (score=%.3f, veto=%.3f), want t-consensus first", got[0].Candidate.TitleID, got[0].BaseScore, got[0].VetoPenalty)
	}
	if got[1].VetoPenalty <= 0 {
		t.Errorf("expected positive veto penalty on t-vetoed, got %.3f", got[1].VetoPenalty)
	}

	// Consensus pick should include "High household fit" reason.
	foundHouseholdReason := false
	for _, r := range got[0].Reasons {
		if r == "High household fit" {
			foundHouseholdReason = true
		}
	}
	if !foundHouseholdReason {
		t.Errorf("expected 'High household fit' in consensus reasons, got %v", got[0].Reasons)
	}
}

func TestRecommend_MMRDiversityAndSlidingWindowCap(t *testing.T) {
	// Create 6 high-scoring Sci-Fi items from the same franchise + 4 Comedy + 4 Drama.
	// Without MMR + sliding window cap, the top 6 would all be the same Sci-Fi franchise.
	// With MMR (lambda=0.15) and the 5-item window cap (<= 2 same cluster or franchise),
	// every 5-item window must have <= 2 items from the same primary genre cluster or franchise.
	candidates := make([]Candidate, 0, 14)
	for i := 1; i <= 6; i++ {
		candidates = append(candidates, Candidate{
			TitleID:               fmt.Sprintf("scifi-%d", i),
			Type:                  "movie",
			Title:                 fmt.Sprintf("Galactic Saga %d", i),
			Genres:                []string{"Sci-Fi", "Action"},
			Keywords:              []string{"space", "empire", "starship"},
			FranchiseID:           "col-galactic",
			VoteAverage:           8.9 - float64(i)*0.02,
			VoteCount:             2000,
			Popularity:            250,
			ReleaseYear:           2025,
			EntitledProviderIDs:   []string{"disney-plus"},
			EntitledProviderNames: []string{"Disney+"},
			PrimaryProviderID:     "disney-plus",
		})
	}
	for i := 1; i <= 4; i++ {
		candidates = append(candidates, Candidate{
			TitleID:               fmt.Sprintf("comedy-%d", i),
			Type:                  "movie",
			Title:                 fmt.Sprintf("Laugh Track %d", i),
			Genres:                []string{"Comedy"},
			Keywords:              []string{"friendship", "roadtrip"},
			VoteAverage:           8.3 - float64(i)*0.05,
			VoteCount:             800,
			Popularity:            120,
			ReleaseYear:           2025,
			EntitledProviderIDs:   []string{"netflix"},
			EntitledProviderNames: []string{"Netflix"},
			PrimaryProviderID:     "netflix",
		})
	}
	for i := 1; i <= 4; i++ {
		candidates = append(candidates, Candidate{
			TitleID:               fmt.Sprintf("drama-%d", i),
			Type:                  "tv",
			Title:                 fmt.Sprintf("Prestige Drama %d", i),
			Genres:                []string{"Drama", "Mystery"},
			Keywords:              []string{"detective", "small town"},
			VoteAverage:           8.4 - float64(i)*0.05,
			VoteCount:             900,
			Popularity:            140,
			ReleaseYear:           2025,
			EntitledProviderIDs:   []string{"max"},
			EntitledProviderNames: []string{"Max"},
			PrimaryProviderID:     "max",
		})
	}

	got := Recommend(Request{
		ProfileKind: "individual",
		Members: []MemberProfile{{
			ProfileID:   "p1",
			Preferences: ExplicitPreferences{PreferredGenres: []string{"Sci-Fi"}},
		}},
		Candidates: candidates,
		Filters:    Filters{EntitledOnly: true},
		Limit:      10,
		NowYear:    2026,
		TopK:       DefaultTopK,
		Lambda:     DefaultLambda,
	})

	if len(got) < 8 {
		t.Fatalf("got %d results, want at least 8 diverse results", len(got))
	}

	// Verify 5-item sliding window invariant across the entire output.
	for start := 0; start+SlidingWindowSize <= len(got); start++ {
		window := got[start : start+SlidingWindowSize]
		clusterCounts := map[string]int{}
		franchiseCounts := map[string]int{}
		for _, item := range window {
			if item.PrimaryCluster != "" {
				clusterCounts[item.PrimaryCluster]++
				if clusterCounts[item.PrimaryCluster] > MaxSameClusterPerWindow {
					t.Errorf("window [%d:%d] has %d items in cluster %q (max %d)",
						start, start+SlidingWindowSize, clusterCounts[item.PrimaryCluster], item.PrimaryCluster, MaxSameClusterPerWindow)
				}
			}
			if item.Candidate.FranchiseID != "" {
				franchiseCounts[item.Candidate.FranchiseID]++
				if franchiseCounts[item.Candidate.FranchiseID] > MaxSameFranchisePerWindow {
					t.Errorf("window [%d:%d] has %d items in franchise %q (max %d)",
						start, start+SlidingWindowSize, franchiseCounts[item.Candidate.FranchiseID], item.Candidate.FranchiseID, MaxSameFranchisePerWindow)
				}
			}
		}
	}
}

func TestRecommend_RuleBasedReasonsNeverExposeRawScores(t *testing.T) {
	favHistory := Candidate{
		TitleID:          "hist-1",
		Type:             "movie",
		Title:            "Arrival",
		Genres:           []string{"Sci-Fi", "Thriller"},
		OriginalLanguage: "en",
	}
	cand := Candidate{
		TitleID:               "cand-1",
		Type:                  "movie",
		Title:                 "Ex Machina",
		Genres:                []string{"Sci-Fi", "Thriller"},
		OriginalLanguage:      "en",
		VoteAverage:           8.4,
		VoteCount:             1500,
		Popularity:            90,
		ReleaseYear:           2025,
		EntitledProviderIDs:   []string{"netflix"},
		EntitledProviderNames: []string{"Netflix"},
		PrimaryProviderID:     "netflix",
	}

	got := Recommend(Request{
		ProfileKind: "individual",
		Members: []MemberProfile{{
			ProfileID: "p1",
			Signals: map[string]LibrarySignal{
				"hist-1": {TitleID: "hist-1", Status: library.StatusCompleted, Favorite: true, Rating: intPtr(10)},
			},
		}},
		Candidates:  []Candidate{cand},
		CatalogMeta: map[string]Candidate{"hist-1": favHistory},
		Filters:     Filters{EntitledOnly: true},
		NowYear:     2026,
	})

	if len(got) != 1 {
		t.Fatalf("got %d results, want 1", len(got))
	}
	if len(got[0].Reasons) == 0 {
		t.Fatal("expected at least one human-readable reason")
	}
	joined := strings.Join(got[0].Reasons, " | ")
	if !strings.Contains(joined, "Available on Netflix") {
		t.Errorf("expected provider reason, got %v", got[0].Reasons)
	}
	if !strings.Contains(joined, "Matches your") {
		t.Errorf("expected genre affinity reason, got %v", got[0].Reasons)
	}
	for _, r := range got[0].Reasons {
		if strings.Contains(r, "0.") || strings.Contains(strings.ToLower(r), "score") {
			t.Errorf("reason %q must not expose raw scores", r)
		}
	}
}
