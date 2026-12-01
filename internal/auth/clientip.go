package auth

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// TrustedProxyList holds parsed IP addresses and CIDR prefixes of reverse proxies
// allowed to supply X-Forwarded-For / X-Real-IP headers.
type TrustedProxyList struct {
	prefixes []netip.Prefix
}

// ParseTrustedProxies parses a list of IP addresses or CIDR ranges.
func ParseTrustedProxies(entries []string) (*TrustedProxyList, error) {
	list := &TrustedProxyList{
		prefixes: make([]netip.Prefix, 0, len(entries)),
	}
	for _, raw := range entries {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if addr, err := netip.ParseAddr(raw); err == nil {
			addr = addr.Unmap()
			list.prefixes = append(list.prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		if prefix, err := netip.ParsePrefix(raw); err == nil {
			list.prefixes = append(list.prefixes, prefix.Masked())
			continue
		}
		return nil, fmt.Errorf("invalid trusted proxy %q", raw)
	}
	return list, nil
}

// IsTrusted reports whether addr belongs to the trusted proxy list.
func (t *TrustedProxyList) IsTrusted(addr netip.Addr) bool {
	if t == nil || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, p := range t.prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// ClientIP extracts the real client IP for rate limiting and session metadata.
// X-Forwarded-For and X-Real-IP are ONLY consulted when the direct peer
// (r.RemoteAddr) matches TrustedProxyList, preventing header spoofing.
func (t *TrustedProxyList) ClientIP(r *http.Request) string {
	peerAddr, ok := parseRemoteAddr(r.RemoteAddr)
	if !ok {
		return strings.TrimSpace(r.RemoteAddr)
	}

	if !t.IsTrusted(peerAddr) {
		return peerAddr.String()
	}

	// Walk X-Forwarded-For from right to left, skipping trusted proxies, and
	// return the first untrusted IP.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(parts[i])
			if candidate == "" {
				continue
			}
			addr, err := netip.ParseAddr(candidate)
			if err != nil {
				// Malformed header from proxy: fall back to direct peer.
				return peerAddr.String()
			}
			addr = addr.Unmap()
			if !t.IsTrusted(addr) {
				return addr.String()
			}
		}
	}

	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if addr, err := netip.ParseAddr(xri); err == nil {
			return addr.Unmap().String()
		}
	}

	return peerAddr.String()
}

func parseRemoteAddr(remoteAddr string) (netip.Addr, bool) {
	remoteAddr = strings.TrimSpace(remoteAddr)
	if remoteAddr == "" {
		return netip.Addr{}, false
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}
