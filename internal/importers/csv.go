package importers

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// limitedHashReader streams up to MaxUploadBytes while computing SHA-256 over
// the raw uploaded bytes. If more than MaxUploadBytes are present, Read returns
// ErrPayloadTooLarge.
type limitedHashReader struct {
	src  io.Reader
	hash io.Writer
	n    int64
	max  int64
}

func newLimitedHashReader(r io.Reader, maxBytes int64) (*limitedHashReader, func() string) {
	h := sha256.New()
	lr := &limitedHashReader{
		src:  r,
		hash: h,
		max:  maxBytes,
	}
	return lr, func() string {
		return hex.EncodeToString(h.Sum(nil))
	}
}

func (l *limitedHashReader) Read(p []byte) (int, error) {
	if l.n > l.max {
		return 0, ErrPayloadTooLarge
	}
	n, err := l.src.Read(p)
	if n > 0 {
		l.n += int64(n)
		if l.n > l.max {
			return 0, ErrPayloadTooLarge
		}
		_, _ = l.hash.Write(p[:n])
	}
	return n, err
}

// DrainRemaining ensures the entire stream is hashed and checked against the
// byte limit (e.g. if a JSON decoder stops after the closing brace).
func (l *limitedHashReader) DrainRemaining() error {
	_, err := io.Copy(io.Discard, l)
	return err
}

// stripUTF8BOM consumes a leading UTF-8 BOM from br if present.
func stripUTF8BOM(br *bufio.Reader) error {
	b, err := br.Peek(3)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return err
	}
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		_, _ = br.Discard(3)
	}
	return nil
}

// detectStreamFormat peeks the start of br (after stripping any UTF-8 BOM)
// to determine whether the payload is generic_json, netflix_csv_basic, or
// netflix_csv_gdpr.
func detectStreamFormat(br *bufio.Reader) (string, error) {
	if err := stripUTF8BOM(br); err != nil {
		return "", err
	}
	peeked, err := br.Peek(4096)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return "", err
	}
	trimmed := bytes.TrimSpace(peeked)
	if len(trimmed) == 0 {
		return "", ErrEmptyImport
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return FormatGenericJSON, nil
	}

	// Parse first CSV line from the peeked slice to inspect headers.
	firstLine := trimmed
	if idx := bytes.IndexAny(trimmed, "\r\n"); idx >= 0 {
		firstLine = trimmed[:idx]
	}
	cr := csv.NewReader(bytes.NewReader(firstLine))
	cr.FieldsPerRecord = -1
	headers, csvErr := cr.Read()
	if csvErr != nil || len(headers) == 0 {
		return "", fmt.Errorf("%w: could not read CSV header", ErrInvalidCSV)
	}
	hmap := headerIndexMap(headers)
	if _, hasProfile := hmap["profile name"]; hasProfile {
		if _, hasStart := hmap["start time"]; hasStart {
			if _, hasTitle := hmap["title"]; hasTitle {
				return FormatNetflixCSVGDPR, nil
			}
		}
	}
	if _, hasTitle := hmap["title"]; hasTitle {
		if _, hasDate := hmap["date"]; hasDate {
			return FormatNetflixCSVBasic, nil
		}
	}
	return "", fmt.Errorf("%w: unrecognized CSV header columns", ErrInvalidFormat)
}

func headerIndexMap(headers []string) map[string]int {
	m := make(map[string]int, len(headers))
	for i, h := range headers {
		key := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF")))
		if key != "" {
			if _, exists := m[key]; !exists {
				m[key] = i
			}
		}
	}
	return m
}

// BasicCSVRow is one parsed row from a 2-column Netflix ViewingActivity.csv.
type BasicCSVRow struct {
	RowNumber int
	RawTitle  string
	RawDate   string
	Date      ParsedShortDate
}

// ParseNetflixBasicCSV streams a 2-column Netflix ViewingActivity.csv (Title,Date).
func ParseNetflixBasicCSV(br *bufio.Reader) ([]BasicCSVRow, error) {
	if err := stripUTF8BOM(br); err != nil {
		return nil, err
	}
	cr := csv.NewReader(br)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true

	headers, err := cr.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, ErrEmptyImport
		}
		if errors.Is(err, ErrPayloadTooLarge) {
			return nil, ErrPayloadTooLarge
		}
		return nil, fmt.Errorf("%w: %v", ErrInvalidCSV, err)
	}

	hmap := headerIndexMap(headers)
	titleIdx, hasTitle := hmap["title"]
	dateIdx, hasDate := hmap["date"]
	if !hasTitle || !hasDate {
		return nil, fmt.Errorf("%w: expected Title and Date columns", ErrInvalidCSV)
	}

	var rows []BasicCSVRow
	rowNum := 1
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if errors.Is(err, ErrPayloadTooLarge) {
				return nil, ErrPayloadTooLarge
			}
			return nil, fmt.Errorf("%w: row %d: %v", ErrInvalidCSV, rowNum+1, err)
		}
		rowNum++
		if isBlankCSVRow(rec) {
			continue
		}
		if len(rows) >= MaxRows {
			return nil, ErrTooManyRows
		}
		if titleIdx >= len(rec) || dateIdx >= len(rec) {
			return nil, fmt.Errorf("%w: row %d missing required columns", ErrInvalidCSV, rowNum)
		}
		rawTitle := strings.TrimSpace(rec[titleIdx])
		rawDate := strings.TrimSpace(rec[dateIdx])
		if err := checkFieldLen(rawTitle); err != nil {
			return nil, fmt.Errorf("%w: row %d title", err, rowNum)
		}
		if err := checkFieldLen(rawDate); err != nil {
			return nil, fmt.Errorf("%w: row %d date", err, rowNum)
		}
		if rawTitle == "" {
			return nil, fmt.Errorf("%w: row %d has empty Title", ErrInvalidCSV, rowNum)
		}
		parsedDate, err := ParseShortDate(rawDate)
		if err != nil {
			return nil, fmt.Errorf("row %d: %w", rowNum, err)
		}
		rows = append(rows, BasicCSVRow{
			RowNumber: rowNum,
			RawTitle:  rawTitle,
			RawDate:   rawDate,
			Date:      parsedDate,
		})
	}
	if len(rows) == 0 {
		return nil, ErrEmptyImport
	}
	return rows, nil
}

// GDPRCSVRow is one parsed row from Netflix CONTENT_INTERACTION/ViewingActivity.csv.
type GDPRCSVRow struct {
	RowNumber             int
	ProfileName           string
	StartTimeRaw          string
	WatchedAtUTC          string
	WatchedDate           string
	ProgressSeconds       *int64
	RawTitle              string
	SupplementalVideoType string
}

// ParseNetflixGDPRCSV streams a Netflix GDPR CONTENT_INTERACTION/ViewingActivity.csv.
func ParseNetflixGDPRCSV(br *bufio.Reader, loc *time.Location) ([]GDPRCSVRow, error) {
	if err := stripUTF8BOM(br); err != nil {
		return nil, err
	}
	cr := csv.NewReader(br)
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true

	headers, err := cr.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, ErrEmptyImport
		}
		if errors.Is(err, ErrPayloadTooLarge) {
			return nil, ErrPayloadTooLarge
		}
		return nil, fmt.Errorf("%w: %v", ErrInvalidCSV, err)
	}

	hmap := headerIndexMap(headers)
	profileIdx, hasProfile := hmap["profile name"]
	startIdx, hasStart := hmap["start time"]
	titleIdx, hasTitle := hmap["title"]
	if !hasProfile || !hasStart || !hasTitle {
		return nil, fmt.Errorf("%w: expected Profile Name, Start Time, and Title columns", ErrInvalidCSV)
	}
	durationIdx, hasDuration := hmap["duration"]
	suppIdx, hasSupp := hmap["supplemental video type"]

	var rows []GDPRCSVRow
	rowNum := 1
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if errors.Is(err, ErrPayloadTooLarge) {
				return nil, ErrPayloadTooLarge
			}
			return nil, fmt.Errorf("%w: row %d: %v", ErrInvalidCSV, rowNum+1, err)
		}
		rowNum++
		if isBlankCSVRow(rec) {
			continue
		}
		if len(rows) >= MaxRows {
			return nil, ErrTooManyRows
		}
		if profileIdx >= len(rec) || startIdx >= len(rec) || titleIdx >= len(rec) {
			return nil, fmt.Errorf("%w: row %d missing required columns", ErrInvalidCSV, rowNum)
		}

		profileName := strings.TrimSpace(rec[profileIdx])
		startRaw := strings.TrimSpace(rec[startIdx])
		rawTitle := strings.TrimSpace(rec[titleIdx])
		var durationRaw, suppRaw string
		if hasDuration && durationIdx < len(rec) {
			durationRaw = strings.TrimSpace(rec[durationIdx])
		}
		if hasSupp && suppIdx < len(rec) {
			suppRaw = strings.TrimSpace(rec[suppIdx])
		}

		for _, field := range []string{profileName, startRaw, rawTitle, durationRaw, suppRaw} {
			if err := checkFieldLen(field); err != nil {
				return nil, fmt.Errorf("%w: row %d", err, rowNum)
			}
		}
		if rawTitle == "" {
			return nil, fmt.Errorf("%w: row %d has empty Title", ErrInvalidCSV, rowNum)
		}

		watchedAtUTC, watchedDate, err := ParseGDPRStartTime(startRaw, loc)
		if err != nil {
			return nil, fmt.Errorf("row %d: %w", rowNum, err)
		}
		progSec, err := ParseDurationSeconds(durationRaw)
		if err != nil {
			return nil, fmt.Errorf("row %d: %w", rowNum, err)
		}

		rows = append(rows, GDPRCSVRow{
			RowNumber:             rowNum,
			ProfileName:           profileName,
			StartTimeRaw:          startRaw,
			WatchedAtUTC:          watchedAtUTC,
			WatchedDate:           watchedDate,
			ProgressSeconds:       progSec,
			RawTitle:              rawTitle,
			SupplementalVideoType: suppRaw,
		})
	}
	if len(rows) == 0 {
		return nil, ErrEmptyImport
	}
	return rows, nil
}

func isBlankCSVRow(rec []string) bool {
	for _, cell := range rec {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}
