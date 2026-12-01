package auth

import (
	"sync"
	"time"
)

const (
	DefaultLoginPerIPLimit  = 10
	DefaultLoginGlobalLimit = 30
	DefaultLoginWindow      = time.Minute
)

// LoginRateLimiter enforces both per-client-IP and global sliding-window rate
// limits on POST /api/auth/login.
type LoginRateLimiter struct {
	mu          sync.Mutex
	perIPLimit  int
	globalLimit int
	window      time.Duration
	now         func() time.Time

	global []time.Time
	byIP   map[string][]time.Time
}

// NewLoginRateLimiter constructs a LoginRateLimiter with the given limits.
// Zero values fall back to safe defaults.
func NewLoginRateLimiter(perIPLimit, globalLimit int, window time.Duration) *LoginRateLimiter {
	if perIPLimit <= 0 {
		perIPLimit = DefaultLoginPerIPLimit
	}
	if globalLimit <= 0 {
		globalLimit = DefaultLoginGlobalLimit
	}
	if window <= 0 {
		window = DefaultLoginWindow
	}
	return &LoginRateLimiter{
		perIPLimit:  perIPLimit,
		globalLimit: globalLimit,
		window:      window,
		now:         time.Now,
		byIP:        make(map[string][]time.Time),
	}
}

// Allow checks and records a login attempt for ip. Returns (true, 0) when
// permitted, or (false, retryAfter) when either the per-IP or global limit is
// exceeded.
func (l *LoginRateLimiter) Allow(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	cutoff := now.Add(-l.window)

	// Prune global timestamps.
	l.global = pruneTimestamps(l.global, cutoff)
	if len(l.global) >= l.globalLimit {
		retry := l.global[0].Add(l.window).Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}

	// Prune per-IP timestamps and periodically clean stale IP buckets.
	ipTimes := pruneTimestamps(l.byIP[ip], cutoff)
	if len(ipTimes) >= l.perIPLimit {
		l.byIP[ip] = ipTimes
		retry := ipTimes[0].Add(l.window).Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return false, retry
	}

	l.global = append(l.global, now)
	l.byIP[ip] = append(ipTimes, now)

	if len(l.byIP) > 1024 {
		for k, times := range l.byIP {
			pruned := pruneTimestamps(times, cutoff)
			if len(pruned) == 0 {
				delete(l.byIP, k)
			} else {
				l.byIP[k] = pruned
			}
		}
	}

	return true, 0
}

func pruneTimestamps(times []time.Time, cutoff time.Time) []time.Time {
	idx := 0
	for idx < len(times) && !times[idx].After(cutoff) {
		idx++
	}
	if idx == 0 {
		return times
	}
	return append([]time.Time(nil), times[idx:]...)
}
