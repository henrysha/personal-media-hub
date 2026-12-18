package history

import (
	"errors"
	"testing"
	"time"
)

func TestResolve(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	// 2026-06-15 02:30 UTC == 2026-06-14 22:30 in New York.
	now := time.Date(2026, 6, 15, 2, 30, 0, 0, time.UTC)

	tests := []struct {
		name    string
		date    string
		at      string
		want    Moment
		wantErr error
	}{
		{"date only stored verbatim", "2026-06-01", "", Moment{Date: "2026-06-01"}, nil},
		{"default is local today, date-only", "", "", Moment{Date: "2026-06-14"}, nil},
		{"exact instant projected in local zone", "", "2026-06-10T01:30:00Z", Moment{Date: "2026-06-09", At: "2026-06-10T01:30:00Z"}, nil},
		{"offset instants normalize to UTC", "", "2026-06-10T21:30:00-04:00", Moment{Date: "2026-06-10", At: "2026-06-11T01:30:00Z"}, nil},
		{"exact instant preserves fractional seconds", "", "2026-06-10T21:30:00.123456789-04:00", Moment{Date: "2026-06-10", At: "2026-06-11T01:30:00.123456789Z"}, nil},
		{"instant wins over supplied date", "2026-01-01", "2026-06-10T12:00:00Z", Moment{Date: "2026-06-10", At: "2026-06-10T12:00:00Z"}, nil},
		{"bad date", "06/01/2026", "", Moment{}, ErrInvalidDate},
		{"bad instant", "", "yesterday", Moment{}, ErrInvalidTime},
		{"future date", "2026-06-15", "", Moment{}, ErrFutureDate},
		{"future instant", "", "2026-06-16T12:00:00Z", Moment{}, ErrFutureDate},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Resolve(tc.date, tc.at, ny, now)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestResolveCorrectionRequiresInput(t *testing.T) {
	if _, err := ResolveCorrection("", "", time.UTC, time.Now()); !errors.Is(err, ErrNoCorrection) {
		t.Errorf("err = %v, want ErrNoCorrection", err)
	}
}

func TestPrecisionAndState(t *testing.T) {
	if PrecisionOf("") != PrecisionDate || PrecisionOf("2026-01-01T00:00:00Z") != PrecisionExact {
		t.Error("PrecisionOf mismatch")
	}
	if StateOf("", "") != StateActive || StateOf("x", "") != StateSuperseded ||
		StateOf("", "t") != StateVoided || StateOf("x", "t") != StateVoided {
		t.Error("StateOf mismatch")
	}
}

func TestPlanBatch(t *testing.T) {
	const today = "2026-06-15"
	eps := []Episode{
		{ID: "sp", SeasonNumber: 0, EpisodeNumber: 1, AirDate: "2019-01-01"},
		{ID: "s1e1", SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-01-01", Watched: true},
		{ID: "s1e2", SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-01-08"},
		{ID: "s2e1", SeasonNumber: 2, EpisodeNumber: 1, AirDate: "2026-06-15"},
		{ID: "s2e2", SeasonNumber: 2, EpisodeNumber: 2, AirDate: "2026-06-22"},
		{ID: "s2e3", SeasonNumber: 2, EpisodeNumber: 3},
	}
	ids := func(p BatchPlan) []string {
		var out []string
		for _, e := range p.ToMark {
			out = append(out, e.ID)
		}
		return out
	}
	tests := []struct {
		name        string
		req         BatchRequest
		wantIDs     []string
		wantAlready int
		wantSkipped int
	}{
		{"all released skips specials, unreleased and watched", BatchRequest{Scope: ScopeAllReleased, WatchedDate: today}, []string{"s1e2", "s2e1"}, 1, 2},
		{"season marks released only", BatchRequest{Scope: ScopeSeason, SeasonNumber: 2, WatchedDate: today}, []string{"s2e1"}, 0, 2},
		{"season 0 only when asked", BatchRequest{Scope: ScopeSeason, SeasonNumber: 0, WatchedDate: today}, []string{"sp"}, 0, 0},
		{"selected honors ids, even unreleased, and skips watched", BatchRequest{Scope: ScopeSelected, EpisodeIDs: []string{"s1e1", "s2e2"}, WatchedDate: today}, []string{"s2e2"}, 1, 0},
		{"up_to_episode marks S1E1 through target inclusive across seasons, skipping specials/watched/unreleased", BatchRequest{Scope: ScopeUpToEpisode, TargetEpisodeID: "s2e2", WatchedDate: today}, []string{"s1e2", "s2e1"}, 1, 1},
		{"up_to_episode stops at target boundary", BatchRequest{Scope: ScopeUpToEpisode, TargetEpisodeID: "s1e2", WatchedDate: today}, []string{"s1e2"}, 1, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := PlanBatch(eps, tc.req)
			if err != nil {
				t.Fatal(err)
			}
			got := ids(plan)
			if len(got) != len(tc.wantIDs) {
				t.Fatalf("ToMark = %v, want %v", got, tc.wantIDs)
			}
			for i := range got {
				if got[i] != tc.wantIDs[i] {
					t.Fatalf("ToMark = %v, want %v", got, tc.wantIDs)
				}
			}
			if plan.AlreadyWatched != tc.wantAlready || plan.SkippedUnreleased != tc.wantSkipped {
				t.Errorf("already=%d skipped=%d, want %d/%d", plan.AlreadyWatched, plan.SkippedUnreleased, tc.wantAlready, tc.wantSkipped)
			}
		})
	}
	if _, err := PlanBatch(eps, BatchRequest{Scope: "bogus"}); !errors.Is(err, ErrInvalidScope) {
		t.Errorf("err = %v, want ErrInvalidScope", err)
	}
	if _, err := PlanBatch(eps, BatchRequest{Scope: ScopeUpToEpisode, TargetEpisodeID: "sp", WatchedDate: today}); !errors.Is(err, ErrSpecialEpisode) {
		t.Errorf("err = %v, want ErrSpecialEpisode", err)
	}
	if _, err := PlanBatch(eps, BatchRequest{Scope: ScopeUpToEpisode, TargetEpisodeID: "missing", WatchedDate: today}); !errors.Is(err, ErrInvalidEpisode) {
		t.Errorf("err = %v, want ErrInvalidEpisode", err)
	}
}
