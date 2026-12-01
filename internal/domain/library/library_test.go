package library

import "testing"

const today = "2026-06-15"

func eps(specs ...Episode) []Episode { return specs }

func ep(id string, season, num int64, air string, watched bool) Episode {
	return Episode{ID: id, SeasonNumber: season, EpisodeNumber: num, AirDate: air, Watched: watched}
}

func TestDerive(t *testing.T) {
	tests := []struct {
		name       string
		in         Input
		want       Status
		wantDerive Status
		check      func(t *testing.T, r Result)
	}{
		{
			name: "watchlist only movie is want_to_watch",
			in:   Input{Type: "movie", Watchlist: true, Today: today},
			want: StatusWantToWatch, wantDerive: StatusWantToWatch,
		},
		{
			name: "not in watchlist and untouched has no status",
			in:   Input{Type: "movie", Favorite: true, Today: today},
			want: StatusNone, wantDerive: StatusNone,
		},
		{
			name: "watchlist is independent of completion: completed movie stays in watchlist",
			in:   Input{Type: "movie", Watchlist: true, MovieWatched: true, AnyActivity: true, Today: today},
			want: StatusCompleted, wantDerive: StatusCompleted,
			check: func(t *testing.T, r Result) {
				if !r.Watchlist {
					t.Error("watchlist membership must be preserved independently of status")
				}
			},
		},
		{
			name: "completed movie without watchlist membership",
			in:   Input{Type: "movie", MovieWatched: true, AnyActivity: true, Today: today},
			want: StatusCompleted, wantDerive: StatusCompleted,
			check: func(t *testing.T, r Result) {
				if r.Watchlist {
					t.Error("watching history must not imply watchlist membership")
				}
			},
		},
		{
			name: "in-progress movie is watching",
			in:   Input{Type: "movie", AnyActivity: true, Today: today},
			want: StatusWatching, wantDerive: StatusWatching,
		},
		{
			name: "hydration guard: unhydrated tv with every cached episode watched never completes",
			in: Input{
				Type: "tv", SeriesStatus: "ended", EpisodesHydrated: false, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2020-01-01", true)), Today: today,
			},
			want: StatusWatching, wantDerive: StatusWatching,
		},
		{
			name: "hydration guard: unhydrated tv with zero cached episodes never caught_up",
			in:   Input{Type: "tv", SeriesStatus: "returning", EpisodesHydrated: false, AnyActivity: true, Watchlist: true, Today: today},
			want: StatusWatching, wantDerive: StatusWatching,
		},
		{
			name: "hydration guard: unhydrated unwatched watchlist tv is want_to_watch",
			in:   Input{Type: "tv", EpisodesHydrated: false, Watchlist: true, Today: today},
			want: StatusWantToWatch, wantDerive: StatusWantToWatch,
		},
		{
			name: "hydrated ongoing series with all released watched is caught_up",
			in: Input{
				Type: "tv", SeriesStatus: "returning", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2026-06-01", true), ep("b", 1, 2, "2026-06-08", true), ep("c", 1, 3, "2026-06-22", false)),
				Today:    today,
			},
			want: StatusCaughtUp, wantDerive: StatusCaughtUp,
		},
		{
			name: "unreleased episodes are excluded from ongoing progress",
			in: Input{
				Type: "tv", SeriesStatus: "returning", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2026-06-01", true), ep("b", 1, 2, "2026-12-25", false)),
				Today:    today,
			},
			want: StatusCaughtUp, wantDerive: StatusCaughtUp,
			check: func(t *testing.T, r Result) {
				if r.Progress.ReleasedEpisodes != 1 || r.Progress.WatchedEpisodes != 1 || r.Next != nil {
					t.Errorf("unreleased episode affected released progress: %+v", r)
				}
			},
		},
		{
			name: "ended series with an unwatched undated episode is still watching",
			in: Input{
				Type: "tv", SeriesStatus: "ended", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2026-06-01", true), ep("b", 1, 2, "", false)),
				Today:    today,
			},
			want: StatusWatching, wantDerive: StatusWatching,
		},
		{
			name: "ended series with a watched undated episode is still watching",
			in: Input{
				Type: "tv", SeriesStatus: "ended", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2026-06-01", true), ep("b", 1, 2, "", true)), Today: today,
			},
			want: StatusWatching, wantDerive: StatusWatching,
		},
		{
			name: "canceled series with a watched future episode is still watching",
			in: Input{
				Type: "tv", SeriesStatus: "canceled", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2026-06-01", true), ep("b", 1, 2, "2026-06-16", true)), Today: today,
			},
			want: StatusWatching, wantDerive: StatusWatching,
		},
		{
			name: "ongoing series with all known episodes released and watched remains caught up",
			in: Input{
				Type: "tv", SeriesStatus: "returning", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2026-06-01", true)), Today: today,
			},
			want: StatusCaughtUp, wantDerive: StatusCaughtUp,
		},
		{
			name: "ended series with all regular episodes watched is completed",
			in: Input{
				Type: "tv", SeriesStatus: "ended", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2020-01-01", true), ep("b", 2, 1, "2021-01-01", true)),
				Today:    today,
			},
			want: StatusCompleted, wantDerive: StatusCompleted,
		},
		{
			name: "canceled series with all regular episodes watched is completed",
			in: Input{
				Type: "tv", SeriesStatus: "canceled", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2020-01-01", true)), Today: today,
			},
			want: StatusCompleted, wantDerive: StatusCompleted,
		},
		{
			name: "season 0 specials unwatched do not block completion",
			in: Input{
				Type: "tv", SeriesStatus: "ended", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("sp", 0, 1, "2019-01-01", false), ep("a", 1, 1, "2020-01-01", true)),
				Today:    today,
			},
			want: StatusCompleted, wantDerive: StatusCompleted,
			check: func(t *testing.T, r Result) {
				if r.Progress.TotalEpisodes != 1 || r.Progress.ReleasedEpisodes != 1 {
					t.Errorf("specials must be excluded from counts: %+v", r.Progress)
				}
			},
		},
		{
			name: "watching only a special does not count toward progress but is activity",
			in: Input{
				Type: "tv", SeriesStatus: "ended", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("sp", 0, 1, "2019-01-01", true), ep("a", 1, 1, "2020-01-01", false)),
				Today:    today,
			},
			want: StatusWatching, wantDerive: StatusWatching,
		},
		{
			name: "season 0 specials are counted only when explicitly included",
			in: Input{
				Type: "tv", SeriesStatus: "ended", EpisodesHydrated: true, AnyActivity: true, IncludeSpecials: true,
				Episodes: eps(ep("sp", 0, 1, "2019-01-01", false), ep("a", 1, 1, "2020-01-01", true)),
				Today:    today,
			},
			want: StatusWatching, wantDerive: StatusWatching,
		},
		{
			name: "partially watched is watching with next unwatched episode",
			in: Input{
				Type: "tv", SeriesStatus: "returning", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, "2026-01-01", true), ep("b", 1, 2, "2026-01-08", false), ep("c", 1, 3, "2026-01-15", false)),
				Today:    today,
			},
			want: StatusWatching, wantDerive: StatusWatching,
			check: func(t *testing.T, r Result) {
				if r.Next == nil || r.Next.EpisodeID != "b" {
					t.Errorf("next = %+v, want episode b", r.Next)
				}
				if r.Progress.WatchedEpisodes != 1 || r.Progress.ReleasedEpisodes != 3 {
					t.Errorf("progress = %+v", r.Progress)
				}
			},
		},
		{
			name: "today's air date counts as released",
			in: Input{
				Type: "tv", SeriesStatus: "returning", EpisodesHydrated: true, AnyActivity: true,
				Episodes: eps(ep("a", 1, 1, today, true)), Today: today,
			},
			want: StatusCaughtUp, wantDerive: StatusCaughtUp,
		},
		{
			name: "status_override paused wins",
			in: Input{
				Type: "tv", EpisodesHydrated: true, AnyActivity: true, StatusOverride: "paused",
				Episodes: eps(ep("a", 1, 1, "2026-01-01", false)), Today: today,
			},
			want: StatusPaused, wantDerive: StatusWatching,
		},
		{
			name: "status_override dropped on completed movie",
			in:   Input{Type: "movie", MovieWatched: true, AnyActivity: true, StatusOverride: "dropped", Today: today},
			want: StatusDropped, wantDerive: StatusCompleted,
		},
		{
			name: "dismissal does not change derived status",
			in:   Input{Type: "movie", Watchlist: true, Dismissed: true, Today: today},
			want: StatusWantToWatch, wantDerive: StatusWantToWatch,
			check: func(t *testing.T, r Result) {
				if !r.Dismissed {
					t.Error("Dismissed flag lost")
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := Derive(tc.in)
			if r.Status != tc.want {
				t.Errorf("Status = %q, want %q", r.Status, tc.want)
			}
			if r.DerivedStatus != tc.wantDerive {
				t.Errorf("DerivedStatus = %q, want %q", r.DerivedStatus, tc.wantDerive)
			}
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}
}

func TestValidateRating(t *testing.T) {
	ok := func(v int) *int { return &v }
	for _, tc := range []struct {
		name string
		in   *int
		bad  bool
	}{
		{"nil", nil, false}, {"1", ok(1), false}, {"10", ok(10), false}, {"5", ok(5), false},
		{"0", ok(0), true}, {"11", ok(11), true}, {"-3", ok(-3), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRating(tc.in)
			if (err != nil) != tc.bad {
				t.Errorf("ValidateRating err = %v, bad = %v", err, tc.bad)
			}
		})
	}
}

func TestValidateOverrideAndTab(t *testing.T) {
	for _, o := range []string{"", "paused", "dropped", "watching", "completed", "caught_up", "want_to_watch"} {
		if err := ValidateOverride(o); err != nil {
			t.Errorf("ValidateOverride(%q) = %v", o, err)
		}
	}
	if ValidateOverride("favorites") == nil || ValidateOverride("bogus") == nil {
		t.Error("expected invalid overrides to be rejected")
	}
	for _, tab := range Tabs {
		if err := ValidateTab(tab); err != nil {
			t.Errorf("ValidateTab(%q) = %v", tab, err)
		}
	}
	if ValidateTab("nope") == nil {
		t.Error("expected invalid tab")
	}
}

func TestMatchesTab(t *testing.T) {
	r := Result{Status: StatusWatching, Favorite: true}
	if !MatchesTab(r, TabWatching) || !MatchesTab(r, TabFavorites) || !MatchesTab(r, TabAll) {
		t.Error("expected watching favorite to match watching/favorites/all")
	}
	if MatchesTab(r, TabCompleted) || MatchesTab(r, TabDismissed) {
		t.Error("unexpected tab match")
	}
	d := Result{Status: StatusWatching, Favorite: true, Dismissed: true}
	if !MatchesTab(d, TabDismissed) || MatchesTab(d, TabWatching) || MatchesTab(d, TabFavorites) || MatchesTab(d, TabAll) {
		t.Error("dismissed titles must only appear on the dismissed tab")
	}
}
