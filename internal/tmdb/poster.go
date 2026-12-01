package tmdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	_ "golang.org/x/image/webp"
)

const (
	// DefaultMaxPosterBytes caps cached w342 poster downloads at 2 MiB (Design Doc 6.1).
	DefaultMaxPosterBytes int64 = 2 * 1024 * 1024
)

var (
	ErrPosterTooLarge      = errors.New("poster exceeds maximum allowed size")
	ErrInvalidPosterMIME   = errors.New("unsupported poster MIME type")
	ErrInvalidPosterImage  = errors.New("poster failed image header decode")
	ErrInvalidPosterPath   = errors.New("invalid poster path")
	ErrInvalidPosterFile   = errors.New("invalid poster filename")
	ErrPosterNotFound      = errors.New("poster file not found")
	ErrPosterCacheDisabled = errors.New("poster cache directory is not configured")
)

// PosterCache downloads, validates, and serves locally cached w342 poster thumbnails.
type PosterCache struct {
	dir      string
	client   *Client
	maxBytes int64
}

// NewPosterCache creates a PosterCache backed by dir (typically ./data/posters).
func NewPosterCache(dir string, client *Client, maxBytes int64) *PosterCache {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxPosterBytes
	}
	return &PosterCache{
		dir:      strings.TrimSpace(dir),
		client:   client,
		maxBytes: maxBytes,
	}
}

// Dir returns the configured poster cache directory.
func (p *PosterCache) Dir() string {
	if p == nil {
		return ""
	}
	return p.dir
}

// LookupCached checks whether a w342 poster for (mediaType, tmdbID, posterPath)
// is already cached on local disk without issuing any network request.
func (p *PosterCache) LookupCached(mediaType string, tmdbID int64, posterPath string) (string, bool) {
	if p == nil || p.dir == "" {
		return "", false
	}
	if err := validateTMDBPosterPath(posterPath); err != nil {
		return "", false
	}
	if (mediaType != "movie" && mediaType != "tv") || tmdbID <= 0 {
		return "", false
	}
	prefix := deterministicPosterStem(mediaType, tmdbID, posterPath)
	for _, ext := range []string{".jpg", ".webp", ".png"} {
		candidate := prefix + ext
		fullPath := filepath.Join(p.dir, candidate)
		if info, err := os.Stat(fullPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return candidate, true
		}
	}
	return "", false
}

// EnsureCached ensures the w342 poster for (mediaType, tmdbID, posterPath) is
// cached locally on disk and returns its safe relative filename (not a full path).
func (p *PosterCache) EnsureCached(ctx context.Context, mediaType string, tmdbID int64, posterPath string) (string, error) {
	if p == nil || p.dir == "" {
		return "", ErrPosterCacheDisabled
	}
	if err := validateTMDBPosterPath(posterPath); err != nil {
		return "", err
	}
	if mediaType != "movie" && mediaType != "tv" {
		return "", fmt.Errorf("%w: unsupported media type %q", ErrInvalidPosterPath, mediaType)
	}
	if tmdbID <= 0 {
		return "", fmt.Errorf("%w: invalid tmdb id %d", ErrInvalidPosterPath, tmdbID)
	}

	// Fast path: reuse already cached file if present for any allowed extension.
	if existing, ok := p.LookupCached(mediaType, tmdbID, posterPath); ok {
		return existing, nil
	}
	prefix := deterministicPosterStem(mediaType, tmdbID, posterPath)

	if p.client == nil {
		return "", ErrNotConfigured
	}

	data, _, err := p.client.FetchW342Poster(ctx, posterPath, p.maxBytes)
	if err != nil {
		return "", err
	}

	ext, err := validatePosterBytes(data, p.maxBytes)
	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return "", fmt.Errorf("create poster cache dir: %w", err)
	}
	_ = os.Chmod(p.dir, 0o700)

	filename := prefix + ext
	if !IsValidPosterFilename(filename) {
		return "", ErrInvalidPosterFile
	}
	finalPath := filepath.Join(p.dir, filename)

	if err := writeFileAtomic0600(p.dir, finalPath, data); err != nil {
		return "", err
	}

	return filename, nil
}

// ResolveFile validates filename strictly against path traversal and returns
// the safe absolute path on disk and its Content-Type.
func (p *PosterCache) ResolveFile(filename string) (string, string, error) {
	if p == nil || p.dir == "" {
		return "", "", ErrPosterCacheDisabled
	}
	if !IsValidPosterFilename(filename) {
		return "", "", ErrInvalidPosterFile
	}

	cleanDir, err := filepath.Abs(p.dir)
	if err != nil {
		return "", "", fmt.Errorf("resolve poster cache dir: %w", err)
	}
	fullPath := filepath.Join(cleanDir, filename)

	// Defense-in-depth containment check.
	rel, err := filepath.Rel(cleanDir, fullPath)
	if err != nil || rel != filename || strings.Contains(rel, string(filepath.Separator)) || strings.HasPrefix(rel, "..") {
		return "", "", ErrInvalidPosterFile
	}

	info, err := os.Lstat(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", ErrPosterNotFound
		}
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", ErrInvalidPosterFile
	}

	ct := contentTypeForPosterExt(strings.ToLower(filepath.Ext(filename)))
	if ct == "" {
		return "", "", ErrInvalidPosterFile
	}
	return fullPath, ct, nil
}

// IsValidPosterFilename validates a cached poster filename against a strict allowlist.
// Rejects path separators, "..", hidden files, control chars, and non-image extensions.
func IsValidPosterFilename(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	if name != filepath.Base(name) || name != filepath.Clean(name) {
		return false
	}
	if strings.HasPrefix(name, ".") || strings.Contains(name, "..") {
		return false
	}
	if strings.ContainsAny(name, "/\\\x00") {
		return false
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		valid := (ch >= 'a' && ch <= 'z') ||
			(ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') ||
			ch == '_' || ch == '-' || ch == '.'
		if !valid {
			return false
		}
	}
	ext := strings.ToLower(filepath.Ext(name))
	return contentTypeForPosterExt(ext) != ""
}

// PosterAPIURL returns the authenticated local API path for a cached poster filename.
func PosterAPIURL(filename string) string {
	if !IsValidPosterFilename(filename) {
		return ""
	}
	return "/api/posters/" + filename
}

func validateTMDBPosterPath(posterPath string) error {
	if posterPath == "" || !strings.HasPrefix(posterPath, "/") {
		return fmt.Errorf("%w: must start with '/'", ErrInvalidPosterPath)
	}
	if strings.Contains(posterPath, "..") || strings.ContainsAny(posterPath, "\\\x00 \t\r\n?#") {
		return fmt.Errorf("%w: contains disallowed characters", ErrInvalidPosterPath)
	}
	if len(posterPath) > 256 {
		return fmt.Errorf("%w: path too long", ErrInvalidPosterPath)
	}
	return nil
}

func deterministicPosterStem(mediaType string, tmdbID int64, posterPath string) string {
	sum := sha256.Sum256([]byte(posterPath))
	return fmt.Sprintf("tmdb_%s_%d_%s", mediaType, tmdbID, hex.EncodeToString(sum[:8]))
}

func validatePosterBytes(data []byte, maxBytes int64) (string, error) {
	if len(data) == 0 {
		return "", ErrInvalidPosterImage
	}
	if int64(len(data)) > maxBytes {
		return "", ErrPosterTooLarge
	}

	mimeType := http.DetectContentType(data)
	var expectedFormat, ext string
	switch mimeType {
	case "image/jpeg":
		expectedFormat = "jpeg"
		ext = ".jpg"
	case "image/png":
		expectedFormat = "png"
		ext = ".png"
	case "image/webp":
		expectedFormat = "webp"
		ext = ".webp"
	default:
		return "", fmt.Errorf("%w: %s", ErrInvalidPosterMIME, mimeType)
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidPosterImage, err)
	}
	if format != expectedFormat || cfg.Width <= 0 || cfg.Height <= 0 {
		return "", fmt.Errorf("%w: decoded format %q (%dx%d)", ErrInvalidPosterImage, format, cfg.Width, cfg.Height)
	}

	return ext, nil
}

func contentTypeForPosterExt(ext string) string {
	switch ext {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	default:
		return ""
	}
}

func writeFileAtomic0600(dir, finalPath string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".poster-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp poster file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp poster file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp poster file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp poster file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp poster file: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return fmt.Errorf("rename temp poster file: %w", err)
	}
	cleanup = false
	if err := os.Chmod(finalPath, 0o600); err != nil {
		return fmt.Errorf("chmod final poster file: %w", err)
	}
	return nil
}
