package auth

import (
	"errors"
	"net/url"
	"strings"
)

// ValidateHTTPSURL parses raw via net/url and ensures it is a valid external
// https: URL with a non-empty host and no embedded credentials or control chars.
// Rejects javascript:, data:, http:, file:, and relative URLs (Design Doc 12.3).
func ValidateHTTPSURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("URL must not be empty")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return nil, errors.New("URL must not contain control characters")
		}
	}

	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, errors.New("URL scheme must be https")
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("URL must include a non-empty host")
	}
	if u.User != nil {
		return nil, errors.New("URL must not contain userinfo")
	}
	return u, nil
}
