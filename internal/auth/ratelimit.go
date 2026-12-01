package auth

import (
	"sync"
	"time"
)

const (
	DefaultLoginPerIPLimit  = 10
	DefaultLoginGlobalLimit = 30
	DefaultLoginWindow      = time.Minute

	DefaultPINPerCallerLimit = 5
	DefaultPINGlobalLimit    = 20
	DefaultPINWindow         = 5 * time.Minute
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
		return false, retryAfterDuration(l.global[0], l.window, now)
	}

	// Prune per-IP timestamps and periodically clean stale IP buckets.
	ipTimes := pruneTimestamps(l.byIP[ip], cutoff)
	if len(ipTimes) >= l.perIPLimit {
		l.byIP[ip] = ipTimes
		return false, retryAfterDuration(ipTimes[0], l.window, now)
	}

	l.global = append(l.global, now)
	l.byIP[ip] = append(ipTimes, now)

	if len(l.byIP) > 1024 {
		pruneBucketMap(l.byIP, cutoff)
	}

	return true, 0
}

// PINRateLimiter throttles failed profile PIN verification attempts per
// (profile_id, session_id), per (profile_id, client_ip), and globally.
type PINRateLimiter struct {
	mu             sync.Mutex
	perCallerLimit int
	globalLimit    int
	window         time.Duration
	now            func() time.Time

	global  []time.Time
	byScope map[string][]time.Time
}

// NewPINRateLimiter constructs a PINRateLimiter with the given limits.
// Zero values fall back to safe defaults.
func NewPINRateLimiter(perCallerLimit, globalLimit int, window time.Duration) *PINRateLimiter {
	if perCallerLimit <= 0 {
		perCallerLimit = DefaultPINPerCallerLimit
	}
	if globalLimit <= 0 {
		globalLimit = DefaultPINGlobalLimit
	}
	if window <= 0 {
		window = DefaultPINWindow
	}
	return &PINRateLimiter{
		perCallerLimit: perCallerLimit,
		globalLimit:    globalLimit,
		window:         window,
		now:            time.Now,
		byScope:        make(map[string][]time.Time),
	}
}

// SetClock overrides the clock function (intended for deterministic tests).
func (p *PINRateLimiter) SetClock(fn func() time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if fn != nil {
		p.now = fn
	}
}

// Check reports whether a PIN verification attempt is permitted for the given
// (profileID, sessionID, clientIP) tuple without recording a failure.
func (p *PINRateLimiter) Check(profileID, sessionID, clientIP string) (bool, time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	cutoff := now.Add(-p.window)

	p.global = pruneTimestamps(p.global, cutoff)
	if len(p.global) >= p.globalLimit {
		return false, retryAfterDuration(p.global[0], p.window, now)
	}

	for _, key := range pinScopeKeys(profileID, sessionID, clientIP) {
		times := pruneTimestamps(p.byScope[key], cutoff)
		if len(times) == 0 {
			delete(p.byScope, key)
			continue
		}
		p.byScope[key] = times
		if len(times) >= p.perCallerLimit {
			return false, retryAfterDuration(times[0], p.window, now)
		}
	}

	return true, 0
}

// RecordFailure records a failed PIN verification attempt against the caller's
// scopes and the global ceiling.
func (p *PINRateLimiter) RecordFailure(profileID, sessionID, clientIP string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	cutoff := now.Add(-p.window)

	p.global = append(pruneTimestamps(p.global, cutoff), now)
	for _, key := range pinScopeKeys(profileID, sessionID, clientIP) {
		p.byScope[key] = append(pruneTimestamps(p.byScope[key], cutoff), now)
	}

	if len(p.byScope) > 1024 {
		pruneBucketMap(p.byScope, cutoff)
	}
}

// Reset clears per-caller failed PIN counters after a successful unlock.
func (p *PINRateLimiter) Reset(profileID, sessionID, clientIP string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	for _, key := range pinScopeKeys(profileID, sessionID, clientIP) {
		delete(p.byScope, key)
	}
}

func pinScopeKeys(profileID, sessionID, clientIP string) []string {
	keys := make([]string, 0, 2)
	if sessionID != "" {
		keys = append(keys, "sess:"+profileID+":"+sessionID)
	}
	if clientIP != "" {
		keys = append(keys, "ip:"+profileID+":"+clientIP)
	}
	if len(keys) == 0 {
		keys = append(keys, "prof:"+profileID)
	}
	return keys
}

func retryAfterDuration(oldest time.Time, window time.Duration, now time.Time) time.Duration {
	retry := oldest.Add(window).Sub(now)
	if retry < time.Second {
		return time.Second
	}
	return retry
}

func pruneBucketMap(buckets map[string][]time.Time, cutoff time.Time) {
	for k, times := range buckets {
		pruned := pruneTimestamps(times, cutoff)
		if len(pruned) == 0 {
			delete(buckets, k)
		} else {
			buckets[k] = pruned
		}
	}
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
