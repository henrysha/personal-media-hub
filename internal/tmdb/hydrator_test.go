package tmdb

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/henrysha/personal-media-hub/internal/db"
	"github.com/henrysha/personal-media-hub/internal/db/sqlc"
)

func openTestDB(t *testing.T) *db.DB {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "data")
	d, err := db.Open(context.Background(), db.Options{
		DataDir:      dataDir,
		DatabasePath: filepath.Join(dataDir, "db", "media.sqlite"),
		AutoMigrate:  true,
	})
	if err != nil {
		t.Fatalf("db.Open() error: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestSeasonHydrator_SuccessAndPartialFailure(t *testing.T) {
	t.Run("populates regular seasons and stamps episodes_fetched_at atomically", func(t *testing.T) {
		database := openTestDB(t)
		now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)

		var season0Called atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/3/tv/93405":
				_, _ = w.Write([]byte(`{
					"id": 93405,
					"name": "Squid Game",
					"status": "Ended",
					"number_of_seasons": 2,
					"seasons": [
						{"id": 100, "season_number": 0, "name": "Specials", "episode_count": 1},
						{"id": 101, "season_number": 1, "name": "Season 1", "episode_count": 2},
						{"id": 102, "season_number": 2, "name": "Season 2", "episode_count": 1}
					]
				}`))
			case "/3/tv/93405/season/0":
				season0Called.Store(true)
				w.WriteHeader(http.StatusInternalServerError)
			case "/3/tv/93405/season/1":
				_, _ = w.Write([]byte(`{
					"id": 101,
					"season_number": 1,
					"episodes": [
						{"id": 1001, "season_number": 1, "episode_number": 1, "name": "Red Light, Green Light", "air_date": "2021-09-17", "runtime": 60},
						{"id": 1002, "season_number": 1, "episode_number": 2, "name": "Hell", "air_date": "2021-09-17", "runtime": 63}
					]
				}`))
			case "/3/tv/93405/season/2":
				_, _ = w.Write([]byte(`{
					"id": 102,
					"season_number": 2,
					"episodes": [
						{"id": 2001, "season_number": 2, "episode_number": 1, "name": "Bread and Lottery", "air_date": "2024-12-26", "runtime": 65}
					]
				}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		ctx := context.Background()
		_, err := database.WriteQueries().UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID:           "title-squid",
			Type:         "tv",
			TmdbID:       sql.NullInt64{Int64: 93405, Valid: true},
			Title:        "Squid Game",
			MetadataJson: "{}",
			FetchedAt:    now.Format(time.RFC3339),
		})
		if err != nil {
			t.Fatalf("seed title: %v", err)
		}

		doneCh := make(chan error, 1)
		client := NewClient(ClientOptions{ReadToken: "tok", BaseURL: srv.URL})
		hydrator := NewSeasonHydrator(SeasonHydratorOptions{
			DB:      database,
			Client:  client,
			Workers: 1,
			Now:     func() time.Time { return now },
			OnComplete: func(_ string, err error) {
				doneCh <- err
			},
		})
		hydrator.Start(ctx)
		defer hydrator.Stop()

		if !hydrator.Enqueue("title-squid", 93405, "en-US") {
			t.Fatal("expected first Enqueue to succeed")
		}
		// Duplicate enqueue while active is deduplicated.
		if hydrator.Enqueue("title-squid", 93405, "en-US") {
			t.Error("expected duplicate Enqueue for same titleID to be deduplicated")
		}

		select {
		case err := <-doneCh:
			if err != nil {
				t.Fatalf("hydration failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for hydration")
		}

		if season0Called.Load() {
			t.Error("season 0 specials should not be fetched by regular season hydrator")
		}

		updated, err := database.ReadQueries().GetMediaTitle(ctx, "title-squid")
		if err != nil {
			t.Fatalf("GetMediaTitle: %v", err)
		}
		if !updated.EpisodesFetchedAt.Valid || updated.EpisodesFetchedAt.String != now.Format(time.RFC3339) {
			t.Errorf("episodes_fetched_at = %+v, want %s", updated.EpisodesFetchedAt, now.Format(time.RFC3339))
		}
		if updated.SeriesStatus.String != "ended" || updated.SeasonCount.Int64 != 2 {
			t.Errorf("unexpected status/seasons: status=%q count=%d", updated.SeriesStatus.String, updated.SeasonCount.Int64)
		}

		eps, err := database.ReadQueries().ListEpisodesByTitle(ctx, "title-squid")
		if err != nil {
			t.Fatalf("ListEpisodesByTitle: %v", err)
		}
		if len(eps) != 3 {
			t.Fatalf("got %d episodes, want 3", len(eps))
		}
	})

	t.Run("does NOT stamp episodes_fetched_at on partial season failure", func(t *testing.T) {
		database := openTestDB(t)
		now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/3/tv/70593":
				_, _ = w.Write([]byte(`{
					"id": 70593,
					"name": "Kingdom",
					"status": "Returning Series",
					"number_of_seasons": 2,
					"seasons": [
						{"id": 201, "season_number": 1, "name": "Season 1", "episode_count": 1},
						{"id": 202, "season_number": 2, "name": "Season 2", "episode_count": 1}
					]
				}`))
			case "/3/tv/70593/season/1":
				_, _ = w.Write([]byte(`{
					"id": 201,
					"season_number": 1,
					"episodes": [
						{"id": 3001, "season_number": 1, "episode_number": 1, "name": "Episode 1", "air_date": "2019-01-25", "runtime": 50}
					]
				}`))
			case "/3/tv/70593/season/2":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		ctx := context.Background()
		_, err := database.WriteQueries().UpsertMediaTitle(ctx, sqlc.UpsertMediaTitleParams{
			ID:           "title-kingdom",
			Type:         "tv",
			TmdbID:       sql.NullInt64{Int64: 70593, Valid: true},
			Title:        "Kingdom",
			MetadataJson: "{}",
			FetchedAt:    now.Format(time.RFC3339),
		})
		if err != nil {
			t.Fatalf("seed title: %v", err)
		}

		client := NewClient(ClientOptions{ReadToken: "tok", BaseURL: srv.URL})
		hydrator := NewSeasonHydrator(SeasonHydratorOptions{
			DB:     database,
			Client: client,
			Now:    func() time.Time { return now },
		})

		if err := hydrator.HydrateNow(ctx, "title-kingdom", 70593, "en-US"); err == nil {
			t.Fatal("expected error when season 2 fails, got nil")
		}

		title, err := database.ReadQueries().GetMediaTitle(ctx, "title-kingdom")
		if err != nil {
			t.Fatalf("GetMediaTitle: %v", err)
		}
		if title.EpisodesFetchedAt.Valid {
			t.Errorf("episodes_fetched_at was stamped on partial failure: %q", title.EpisodesFetchedAt.String)
		}

		eps, err := database.ReadQueries().ListEpisodesByTitle(ctx, "title-kingdom")
		if err != nil {
			t.Fatalf("ListEpisodesByTitle: %v", err)
		}
		if len(eps) != 0 {
			t.Errorf("expected 0 episodes committed on partial failure, got %d", len(eps))
		}
	})
}
