package sync

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	// HeaderSyncTimestamp carries the UTC Unix timestamp (seconds) for HMAC replay protection.
	HeaderSyncTimestamp = "X-MediaHub-Timestamp"
	// HeaderSyncSignature carries "sha256=<hex>" HMAC-SHA256 over timestamp, method, path, and body.
	HeaderSyncSignature = "X-MediaHub-Signature"

	// DefaultHMACReplayWindow bounds acceptable clock skew and replay lifetime.
	DefaultHMACReplayWindow = 5 * time.Minute

	hmacSigPrefix = "sha256="
)

var (
	// ErrIngestUnconfigured indicates SYNC_INGEST_TOKEN is empty/disabled.
	ErrIngestUnconfigured = errors.New("sync ingest token is not configured")
	// ErrInvalidSignature indicates missing, malformed, or mismatched HMAC signature.
	ErrInvalidSignature = errors.New("invalid sync ingest HMAC signature")
	// ErrExpiredTimestamp indicates X-MediaHub-Timestamp is outside the replay window.
	ErrExpiredTimestamp = errors.New("sync ingest timestamp outside replay window")
)

// SignSyncRequest computes the X-MediaHub-Timestamp and X-MediaHub-Signature header values
// for a POST /api/internal/sync-results request.
func SignSyncRequest(token string, ts time.Time, method, path string, body []byte) (timestamp string, signature string, err error) {
	if strings.TrimSpace(token) == "" {
		return "", "", ErrIngestUnconfigured
	}
	timestamp = strconv.FormatInt(ts.UTC().Unix(), 10)
	mac := computeSyncHMAC(token, timestamp, method, path, body)
	return timestamp, hmacSigPrefix + hex.EncodeToString(mac), nil
}

// VerifySyncRequest validates X-MediaHub-Timestamp (within replayWindow of now) and
// X-MediaHub-Signature using constant-time HMAC-SHA256 comparison.
func VerifySyncRequest(token string, now time.Time, replayWindow time.Duration, timestamp, signature, method, path string, body []byte) error {
	if strings.TrimSpace(token) == "" {
		return ErrIngestUnconfigured
	}
	if replayWindow <= 0 {
		replayWindow = DefaultHMACReplayWindow
	}

	tsStr := strings.TrimSpace(timestamp)
	if tsStr == "" {
		return ErrInvalidSignature
	}
	unixSec, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return ErrInvalidSignature
	}

	reqTime := time.Unix(unixSec, 0).UTC()
	delta := now.UTC().Sub(reqTime)
	if delta < 0 {
		delta = -delta
	}
	if delta > replayWindow {
		return ErrExpiredTimestamp
	}

	sigStr := strings.TrimSpace(signature)
	if !strings.HasPrefix(sigStr, hmacSigPrefix) {
		return ErrInvalidSignature
	}
	providedMAC, err := hex.DecodeString(strings.TrimPrefix(sigStr, hmacSigPrefix))
	if err != nil || len(providedMAC) != sha256.Size {
		return ErrInvalidSignature
	}

	expectedMAC := computeSyncHMAC(token, tsStr, method, path, body)
	if !hmac.Equal(providedMAC, expectedMAC) {
		return ErrInvalidSignature
	}
	return nil
}

func computeSyncHMAC(token, timestamp, method, path string, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("\n"))
	mac.Write([]byte(strings.ToUpper(strings.TrimSpace(method))))
	mac.Write([]byte("\n"))
	mac.Write([]byte(path))
	mac.Write([]byte("\n"))
	mac.Write(body)
	return mac.Sum(nil)
}
