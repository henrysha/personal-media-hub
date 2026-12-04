package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// InternalSyncResultsPath is the split-host fenced ingest endpoint path.
	InternalSyncResultsPath = "/api/internal/sync-results"
)

// SyncIngestRequest is the JSON wire payload posted to POST /api/internal/sync-results.
type SyncIngestRequest struct {
	Fence LeaseFence     `json:"fence"`
	Batch ValidatedBatch `json:"batch"`
}

// HTTPSyncSinkOptions configures HTTPSyncSink for split-host collector deployments.
type HTTPSyncSinkOptions struct {
	// EndpointURL is either the full endpoint URL (e.g. https://media.internal/api/internal/sync-results)
	// or a server base URL (e.g. http://127.0.0.1:8080), in which case InternalSyncResultsPath is appended.
	EndpointURL string
	IngestToken string
	HTTPClient  *http.Client
	Now         func() time.Time
	MaxBytes    int64
}

// HTTPSyncSink implements SyncSink by posting HMAC-SHA256 signed fenced batches
// to POST /api/internal/sync-results.
type HTTPSyncSink struct {
	endpointURL string
	ingestToken string
	client      *http.Client
	now         func() time.Time
	maxBytes    int64
}

// NewHTTPSyncSink constructs an HTTPSyncSink with safe defaults.
func NewHTTPSyncSink(opts HTTPSyncSinkOptions) (*HTTPSyncSink, error) {
	rawURL := strings.TrimSpace(opts.EndpointURL)
	if rawURL == "" {
		return nil, errors.New("HTTP sync sink endpoint URL is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid HTTP sync sink endpoint URL %q", rawURL)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = InternalSyncResultsPath
	}

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxOutputBytes
	}

	return &HTTPSyncSink{
		endpointURL: u.String(),
		ingestToken: opts.IngestToken,
		client:      client,
		now:         nowFn,
		maxBytes:    maxBytes,
	}, nil
}

// Commit posts a fenced ValidatedBatch to POST /api/internal/sync-results authenticated
// with HMAC-SHA256 (X-MediaHub-Timestamp + X-MediaHub-Signature).
func (s *HTTPSyncSink) Commit(ctx context.Context, fence LeaseFence, batch ValidatedBatch) (CommitSummary, error) {
	if err := fence.Validate(); err != nil {
		return CommitSummary{}, err
	}
	if err := batch.Validate(); err != nil {
		return CommitSummary{}, err
	}

	payload, err := json.Marshal(SyncIngestRequest{
		Fence: fence,
		Batch: batch,
	})
	if err != nil {
		return CommitSummary{}, fmt.Errorf("marshal sync ingest request: %w", err)
	}
	if int64(len(payload)) > s.maxBytes {
		return CommitSummary{}, fmt.Errorf("sync ingest payload exceeds %d byte limit", s.maxBytes)
	}

	u, err := url.Parse(s.endpointURL)
	if err != nil {
		return CommitSummary{}, fmt.Errorf("parse endpoint URL: %w", err)
	}

	tsHeader, sigHeader, err := SignSyncRequest(s.ingestToken, s.now(), http.MethodPost, u.Path, payload)
	if err != nil {
		return CommitSummary{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpointURL, bytes.NewReader(payload))
	if err != nil {
		return CommitSummary{}, fmt.Errorf("create sync ingest request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderSyncTimestamp, tsHeader)
	req.Header.Set(HeaderSyncSignature, sigHeader)

	resp, err := s.client.Do(req)
	if err != nil {
		return CommitSummary{}, fmt.Errorf("post sync ingest request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return CommitSummary{}, fmt.Errorf("read sync ingest response: %w", err)
	}

	switch resp.StatusCode {
	case http.StatusOK:
		var summary CommitSummary
		if err := json.Unmarshal(respBody, &summary); err != nil {
			return CommitSummary{}, fmt.Errorf("decode sync ingest response: %w", err)
		}
		return summary, nil
	case http.StatusConflict:
		var problem struct {
			Detail string `json:"detail"`
		}
		if json.Unmarshal(respBody, &problem) == nil && problem.Detail == ErrSyncRunConflict.Error() {
			return CommitSummary{}, ErrSyncRunConflict
		}
		return CommitSummary{}, fmt.Errorf("%w: %s", ErrLeaseFenced, sanitizeDiagnostic(string(respBody), 256))
	case http.StatusNotFound:
		return CommitSummary{}, fmt.Errorf("%w: %s", ErrConnectionNotFound, sanitizeDiagnostic(string(respBody), 256))
	case http.StatusUnauthorized:
		return CommitSummary{}, fmt.Errorf("%w: %s", ErrInvalidSignature, sanitizeDiagnostic(string(respBody), 256))
	default:
		return CommitSummary{}, fmt.Errorf("sync ingest failed with HTTP %d: %s", resp.StatusCode, sanitizeDiagnostic(string(respBody), 256))
	}
}
