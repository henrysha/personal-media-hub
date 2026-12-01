package tmdb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientUnconfigured(t *testing.T) {
	c := NewClient(ClientOptions{})
	if c.Configured() {
		t.Fatal("expected Configured() == false")
	}
	if _, err := c.SearchMulti(context.Background(), "Squid Game", "en-US", 1); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("SearchMulti() err = %v, want ErrNotConfigured", err)
	}
}

func TestClientSearchMultiFiltersPerson(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q, want Bearer test-token", got)
		}
		if r.URL.Path != "/3/search/multi" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"page": 1,
			"total_pages": 1,
			"total_results": 3,
			"results": [
				{"id": 93405, "media_type": "tv", "name": "Squid Game", "original_name": "오징어 게임", "original_language": "ko", "first_air_date": "2021-09-17"},
				{"id": 99999, "media_type": "person", "name": "Hwang Dong-hyuk"},
				{"id": 14160, "media_type": "movie", "title": "Up", "original_title": "Up", "original_language": "en", "release_date": "2009-05-29"}
			]
		}`))
	}))
	defer srv.Close()

	c := NewClient(ClientOptions{
		ReadToken: "test-token",
		BaseURL:   srv.URL,
	})

	resp, err := c.SearchMulti(context.Background(), "Squid Game", "en-US", 1)
	if err != nil {
		t.Fatalf("SearchMulti() error: %v", err)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("got %d results, want 2 (person filtered out)", len(resp.Results))
	}
	if resp.Results[0].MediaType != "tv" || resp.Results[1].MediaType != "movie" {
		t.Errorf("unexpected result types: %+v", resp.Results)
	}
}

func TestClient429RetryAfterAndContextCancellation(t *testing.T) {
	t.Run("retries after 429 integer Retry-After and succeeds", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := attempts.Add(1)
			if n == 1 {
				w.Header().Set("Retry-After", "3")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"page":1,"results":[],"total_pages":1,"total_results":0}`))
		}))
		defer srv.Close()

		var slept []time.Duration
		c := NewClient(ClientOptions{
			ReadToken: "test-token",
			BaseURL:   srv.URL,
			Sleep: func(_ context.Context, d time.Duration) error {
				slept = append(slept, d)
				return nil
			},
		})

		if _, err := c.SearchMulti(context.Background(), "Up", "en-US", 1); err != nil {
			t.Fatalf("SearchMulti() error: %v", err)
		}
		if attempts.Load() != 2 {
			t.Errorf("attempts = %d, want 2", attempts.Load())
		}
		if len(slept) != 1 || slept[0] != 3*time.Second {
			t.Errorf("slept = %v, want [3s]", slept)
		}
	})

	t.Run("retries after 429 HTTP-date Retry-After", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) == 1 {
				w.Header().Set("Retry-After", fixedNow.Add(5*time.Second).Format(http.TimeFormat))
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"page":1,"results":[],"total_pages":1,"total_results":0}`))
		}))
		defer srv.Close()

		var slept []time.Duration
		c := NewClient(ClientOptions{
			ReadToken: "test-token",
			BaseURL:   srv.URL,
			Now:       func() time.Time { return fixedNow },
			Sleep: func(_ context.Context, d time.Duration) error {
				slept = append(slept, d)
				return nil
			},
		})

		if _, err := c.SearchMulti(context.Background(), "Up", "en-US", 1); err != nil {
			t.Fatalf("SearchMulti() error: %v", err)
		}
		if len(slept) != 1 || slept[0] != 5*time.Second {
			t.Errorf("slept = %v, want [5s]", slept)
		}
	})

	t.Run("respects context cancellation during Retry-After wait", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "25")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		c := NewClient(ClientOptions{
			ReadToken: "test-token",
			BaseURL:   srv.URL,
		})

		go func() {
			time.Sleep(30 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		_, err := c.SearchMulti(ctx, "Up", "en-US", 1)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("cancellation took %v, expected immediate abort", elapsed)
		}
	})

	t.Run("returns ErrRateLimited after exhausting retries", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		c := NewClient(ClientOptions{
			ReadToken:  "test-token",
			BaseURL:    srv.URL,
			MaxRetries: 1,
			Sleep:      func(_ context.Context, _ time.Duration) error { return nil },
		})

		_, err := c.SearchMulti(context.Background(), "Up", "en-US", 1)
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v, want ErrRateLimited", err)
		}
	})

	t.Run("fails fast without early retry when delta-seconds Retry-After exceeds budget", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		sleepCalled := false
		c := NewClient(ClientOptions{
			ReadToken:     "test-token",
			BaseURL:       srv.URL,
			MaxRetries:    2,
			MaxRetryAfter: 10 * time.Second,
			Sleep: func(_ context.Context, _ time.Duration) error {
				sleepCalled = true
				return nil
			},
		})

		_, err := c.SearchMulti(context.Background(), "Up", "en-US", 1)
		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) {
			t.Fatalf("err = %v, want *RateLimitError", err)
		}
		if rlErr.RetryAfter != 120*time.Second {
			t.Errorf("RetryAfter = %v, want 120s", rlErr.RetryAfter)
		}
		if attempts.Load() != 1 {
			t.Errorf("attempts = %d, want 1 (must not retry early)", attempts.Load())
		}
		if sleepCalled {
			t.Error("sleep was called when Retry-After exceeded budget")
		}
	})

	t.Run("fails fast without early retry when HTTP-date Retry-After exceeds budget", func(t *testing.T) {
		fixedNow := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.Header().Set("Retry-After", fixedNow.Add(90*time.Second).Format(http.TimeFormat))
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		sleepCalled := false
		c := NewClient(ClientOptions{
			ReadToken:     "test-token",
			BaseURL:       srv.URL,
			MaxRetries:    2,
			MaxRetryAfter: 15 * time.Second,
			Now:           func() time.Time { return fixedNow },
			Sleep: func(_ context.Context, _ time.Duration) error {
				sleepCalled = true
				return nil
			},
		})

		_, err := c.SearchMulti(context.Background(), "Up", "en-US", 1)
		var rlErr *RateLimitError
		if !errors.As(err, &rlErr) {
			t.Fatalf("err = %v, want *RateLimitError", err)
		}
		if rlErr.RetryAfter != 90*time.Second {
			t.Errorf("RetryAfter = %v, want 90s", rlErr.RetryAfter)
		}
		if attempts.Load() != 1 {
			t.Errorf("attempts = %d, want 1 (must not retry early)", attempts.Load())
		}
		if sleepCalled {
			t.Error("sleep was called when HTTP-date Retry-After exceeded budget")
		}
	})
}

func TestClientRequestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(500 * time.Millisecond):
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	c := NewClient(ClientOptions{
		ReadToken:      "test-token",
		BaseURL:        srv.URL,
		RequestTimeout: 50 * time.Millisecond,
	})

	_, err := c.SearchMulti(context.Background(), "Slow", "en-US", 1)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}
