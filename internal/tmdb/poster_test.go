package tmdb

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 10, G: 200, B: 90, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestPosterCacheValidationAndPermissions(t *testing.T) {
	validJPG := makeTestJPEG(t, 16, 24)
	validPNG := makeTestPNG(t, 16, 24)
	var jpgHits atomic.Int32

	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/w342/valid.jpg":
			jpgHits.Add(1)
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(validJPG)
		case "/w342/valid.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG)
		case "/w342/oversized.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(bytes.Repeat([]byte{0xff}, int(DefaultMaxPosterBytes)+1024))
		case "/w342/html.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("<html><body>not an image</body></html>"))
		case "/w342/corrupt.jpg":
			// Valid JPEG magic header bytes (so DetectContentType returns image/jpeg),
			// but truncated/invalid body so image.DecodeConfig fails.
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01})
		default:
			http.NotFound(w, r)
		}
	}))
	defer imgSrv.Close()

	client := NewClient(ClientOptions{
		ReadToken:    "test-token",
		ImageBaseURL: imgSrv.URL,
	})
	posterDir := filepath.Join(t.TempDir(), "posters")
	cache := NewPosterCache(posterDir, client, DefaultMaxPosterBytes)

	t.Run("caches valid JPEG atomically with 0600 perms and reuses cache", func(t *testing.T) {
		fname, err := cache.EnsureCached(context.Background(), "tv", 93405, "/valid.jpg")
		if err != nil {
			t.Fatalf("EnsureCached() error: %v", err)
		}
		if !IsValidPosterFilename(fname) {
			t.Fatalf("invalid filename returned: %q", fname)
		}

		fullPath, ct, err := cache.ResolveFile(fname)
		if err != nil {
			t.Fatalf("ResolveFile() error: %v", err)
		}
		if ct != "image/jpeg" {
			t.Errorf("Content-Type = %q, want image/jpeg", ct)
		}
		info, err := os.Stat(fullPath)
		if err != nil {
			t.Fatalf("stat cached poster: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("poster file perms = %04o, want 0600", perm)
		}

		// Second call hits local disk cache without issuing another HTTP request.
		fname2, err := cache.EnsureCached(context.Background(), "tv", 93405, "/valid.jpg")
		if err != nil {
			t.Fatalf("second EnsureCached() error: %v", err)
		}
		if fname2 != fname {
			t.Errorf("second filename = %q, want %q", fname2, fname)
		}
		if jpgHits.Load() != 1 {
			t.Errorf("expected 1 upstream fetch, got %d", jpgHits.Load())
		}
	})

	t.Run("caches valid PNG", func(t *testing.T) {
		fname, err := cache.EnsureCached(context.Background(), "movie", 14160, "/valid.png")
		if err != nil {
			t.Fatalf("EnsureCached(png) error: %v", err)
		}
		_, ct, err := cache.ResolveFile(fname)
		if err != nil || ct != "image/png" {
			t.Fatalf("ResolveFile(png) ct=%q err=%v", ct, err)
		}
	})

	t.Run("enforces <= 2 MiB cap", func(t *testing.T) {
		_, err := cache.EnsureCached(context.Background(), "movie", 1, "/oversized.jpg")
		if !errors.Is(err, ErrPosterTooLarge) {
			t.Fatalf("err = %v, want ErrPosterTooLarge", err)
		}
	})

	t.Run("rejects non-image MIME type", func(t *testing.T) {
		_, err := cache.EnsureCached(context.Background(), "movie", 2, "/html.jpg")
		if !errors.Is(err, ErrInvalidPosterMIME) {
			t.Fatalf("err = %v, want ErrInvalidPosterMIME", err)
		}
	})

	t.Run("rejects corrupt image failing DecodeConfig", func(t *testing.T) {
		_, err := cache.EnsureCached(context.Background(), "movie", 3, "/corrupt.jpg")
		if !errors.Is(err, ErrInvalidPosterImage) {
			t.Fatalf("err = %v, want ErrInvalidPosterImage", err)
		}
	})

	t.Run("rejects path traversal in ResolveFile", func(t *testing.T) {
		badNames := []string{
			"",
			"..",
			"../media.sqlite",
			"../../etc/passwd",
			"sub/file.jpg",
			`sub\file.jpg`,
			".hidden.jpg",
			"script.html",
			"file\x00.jpg",
		}
		for _, bad := range badNames {
			if _, _, err := cache.ResolveFile(bad); !errors.Is(err, ErrInvalidPosterFile) {
				t.Errorf("ResolveFile(%q) err = %v, want ErrInvalidPosterFile", bad, err)
			}
		}
	})
}
