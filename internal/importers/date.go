package importers

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParsedShortDate represents a tokenized calendar date from a 2-column Netflix CSV
// before MDY/DMY disambiguation.
type ParsedShortDate struct {
	Raw   string
	IsISO bool
	Year  int
	A     int // first numeric component (month in MDY, day in DMY)
	B     int // second numeric component (day in MDY, month in DMY)
}

// ParseShortDate parses a date token from Netflix 2-column ViewingActivity.csv.
// Supports:
//   - ISO: YYYY-MM-DD, YYYY/MM/DD
//   - Locale short/full: M/D/YY, M/D/YYYY, D/M/YY, D/M/YYYY (with '/', '.', or '-')
func ParseShortDate(raw string) (ParsedShortDate, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedShortDate{}, fmt.Errorf("%w: empty date", ErrInvalidDate)
	}
	if err := checkFieldLen(s); err != nil {
		return ParsedShortDate{}, err
	}

	sep := byte(0)
	for _, candidate := range []byte{'/', '-', '.'} {
		if strings.IndexByte(s, candidate) >= 0 {
			sep = candidate
			break
		}
	}
	if sep == 0 {
		return ParsedShortDate{}, fmt.Errorf("%w: %q", ErrInvalidDate, s)
	}

	parts := strings.Split(s, string(sep))
	if len(parts) != 3 {
		return ParsedShortDate{}, fmt.Errorf("%w: %q", ErrInvalidDate, s)
	}

	p0, err0 := strconv.Atoi(strings.TrimSpace(parts[0]))
	p1, err1 := strconv.Atoi(strings.TrimSpace(parts[1]))
	p2, err2 := strconv.Atoi(strings.TrimSpace(parts[2]))
	if err0 != nil || err1 != nil || err2 != nil {
		return ParsedShortDate{}, fmt.Errorf("%w: %q", ErrInvalidDate, s)
	}

	// ISO YMD: 4-digit year first.
	if len(strings.TrimSpace(parts[0])) == 4 && p0 >= 1900 && p0 <= 2100 {
		if !validCalendarDate(p0, p1, p2) {
			return ParsedShortDate{}, fmt.Errorf("%w: %q", ErrInvalidDate, s)
		}
		return ParsedShortDate{
			Raw:   s,
			IsISO: true,
			Year:  p0,
			A:     p1,
			B:     p2,
		}, nil
	}

	year, err := expandYear(strings.TrimSpace(parts[2]), p2)
	if err != nil {
		return ParsedShortDate{}, fmt.Errorf("%w: %q", ErrInvalidDate, s)
	}
	if p0 < 1 || p0 > 31 || p1 < 1 || p1 > 31 {
		return ParsedShortDate{}, fmt.Errorf("%w: %q", ErrInvalidDate, s)
	}
	// At least one of (MDY, DMY) must be a valid calendar date.
	if !validCalendarDate(year, p0, p1) && !validCalendarDate(year, p1, p0) {
		return ParsedShortDate{}, fmt.Errorf("%w: %q", ErrInvalidDate, s)
	}

	return ParsedShortDate{
		Raw:   s,
		IsISO: false,
		Year:  year,
		A:     p0,
		B:     p1,
	}, nil
}

// Resolve formats a ParsedShortDate as YYYY-MM-DD under the given dateOrder
// (MDY, DMY, or YMD).
func (d ParsedShortDate) Resolve(dateOrder string) (string, error) {
	if d.IsISO {
		return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.A, d.B), nil
	}
	var month, day int
	switch dateOrder {
	case DateOrderMDY:
		month, day = d.A, d.B
	case DateOrderDMY:
		day, month = d.A, d.B
	default:
		return "", fmt.Errorf("%w: cannot resolve %q without MDY or DMY", ErrInvalidDateOrder, d.Raw)
	}
	if !validCalendarDate(d.Year, month, day) {
		return "", fmt.Errorf("%w: %q is not a valid %s date", ErrInvalidDate, d.Raw, dateOrder)
	}
	return fmt.Sprintf("%04d-%02d-%02d", d.Year, month, day), nil
}

// InferDateOrder pre-scans all dates in a 2-column Netflix CSV.
// Returns:
//   - order: "YMD", "MDY", "DMY", or "" if ambiguous
//   - ambiguousSamples: up to 5 sample ambiguous raw date strings when ambiguous
//   - err: if dates contradict each other (some require MDY and others require DMY)
func InferDateOrder(dates []ParsedShortDate) (order string, ambiguousSamples []string, err error) {
	hasISO := false
	hasNonISO := false
	sawAgt12 := false
	sawBgt12 := false
	var samples []string
	seenSample := make(map[string]struct{})

	for _, d := range dates {
		if d.IsISO {
			hasISO = true
			continue
		}
		hasNonISO = true
		if d.A > 12 {
			sawAgt12 = true
		}
		if d.B > 12 {
			sawBgt12 = true
		}
		if d.A <= 12 && d.B <= 12 && d.A != d.B {
			if _, ok := seenSample[d.Raw]; !ok && len(samples) < 5 {
				seenSample[d.Raw] = struct{}{}
				samples = append(samples, d.Raw)
			}
		}
	}

	if !hasNonISO {
		if hasISO {
			return DateOrderYMD, nil, nil
		}
		return DateOrderYMD, nil, nil
	}

	if sawAgt12 && sawBgt12 {
		return "", nil, fmt.Errorf("%w: mixed MDY and DMY dates in same file", ErrInvalidDate)
	}
	if sawAgt12 {
		return DateOrderDMY, nil, nil
	}
	if sawBgt12 {
		return DateOrderMDY, nil, nil
	}

	// No component > 12. If any date has A != B (e.g. 01/02/2025), MDY and DMY differ.
	if len(samples) > 0 {
		return "", samples, nil
	}

	// All dates have A == B (e.g. 03/03/2025) so MDY and DMY produce the exact same date.
	return DateOrderMDY, nil, nil
}

func expandYear(raw string, y int) (int, error) {
	if len(raw) == 4 && y >= 1900 && y <= 2100 {
		return y, nil
	}
	if len(raw) == 2 && y >= 0 && y <= 99 {
		if y <= 69 {
			return 2000 + y, nil
		}
		return 1900 + y, nil
	}
	return 0, fmt.Errorf("invalid year %q", raw)
}

func validCalendarDate(year, month, day int) bool {
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return false
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	return t.Year() == year && int(t.Month()) == month && t.Day() == day
}

// ParseGDPRStartTime parses Netflix GDPR UTC Start Time values (e.g.
// "2025-03-14 02:15:30", "2025-03-14 02:15:30 UTC", or RFC3339) into UTC
// RFC3339 watched_at and projects watched_date in loc (household timezone).
func ParseGDPRStartTime(raw string, loc *time.Location) (watchedAtUTC string, watchedDate string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", fmt.Errorf("%w: empty start time", ErrInvalidDate)
	}
	if err := checkFieldLen(s); err != nil {
		return "", "", err
	}
	if loc == nil {
		loc = time.UTC
	}

	layouts := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02 15:04:05",
		"2006-01-02 15:04:05 UTC",
		"2006-01-02 15:04",
		"2006-01-02T15:04:05",
	}
	var parsed time.Time
	var parseErr error
	for _, layout := range layouts {
		parsed, parseErr = time.Parse(layout, s)
		if parseErr == nil {
			break
		}
	}
	if parseErr != nil {
		return "", "", fmt.Errorf("%w: invalid start time %q", ErrInvalidDate, s)
	}

	utc := parsed.UTC()
	return utc.Format(time.RFC3339), utc.In(loc).Format("2006-01-02"), nil
}

// ParseDurationSeconds parses a Netflix GDPR Duration string ("HH:MM:SS" or "MM:SS")
// into non-negative seconds. Returns nil when raw is empty.
func ParseDurationSeconds(raw string) (*int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if err := checkFieldLen(s); err != nil {
		return nil, err
	}
	parts := strings.Split(s, ":")
	if len(parts) != 3 && len(parts) != 2 {
		return nil, fmt.Errorf("%w: invalid duration %q", ErrInvalidCSV, s)
	}
	nums := make([]int64, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%w: invalid duration %q", ErrInvalidCSV, s)
		}
		nums[i] = n
	}
	var total int64
	if len(nums) == 3 {
		if nums[1] >= 60 || nums[2] >= 60 {
			return nil, fmt.Errorf("%w: invalid duration %q", ErrInvalidCSV, s)
		}
		total = nums[0]*3600 + nums[1]*60 + nums[2]
	} else {
		if nums[1] >= 60 {
			return nil, fmt.Errorf("%w: invalid duration %q", ErrInvalidCSV, s)
		}
		total = nums[0]*60 + nums[1]
	}
	return &total, nil
}
