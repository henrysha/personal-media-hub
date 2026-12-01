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

// PINReservation identifies an atomically reserved PIN verification slot.
type PINReservation struct {
	profileID string
	sessionID string
	clientIP  string
	ts        time.Time
}

// PINRateLimiter atomically reserves capacity for profile PIN verification
// attempts across per-(profile_id, session_id), per-(profile_id, client_ip),
// and a shared global ceiling BEFORE Argon2id runs.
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

// Reserve atomically checks and reserves a PIN verification slot across the
// global ceiling and all caller scopes under a single mutex before Argon2id
// runs. Returns (reservation, true, 0) when admitted, or (_, false, retryAfter)
// when either the global or per-caller limit would be exceeded.
func (p *PINRateLimiter) Reserve(profileID, sessionID, clientIP string) (PINReservation, bool, time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	cutoff := now.Add(-p.window)

	p.global = pruneTimestamps(p.global, cutoff)
	if len(p.global) >= p.globalLimit {
		return PINReservation{}, false, retryAfterDuration(p.global[0], p.window, now)
	}

	keys := pinScopeKeys(profileID, sessionID, clientIP)
	prunedByKey := make([][]time.Time, len(keys))
	for i, key := range keys {
		times := pruneTimestamps(p.byScope[key], cutoff)
		if len(times) >= p.perCallerLimit {
			p.byScope[key] = times
			return PINReservation{}, false, retryAfterDuration(times[0], p.window, now)
		}
		prunedByKey[i] = times
	}

	// Atomically commit reservation to both global and per-caller scopes.
	p.global = append(p.global, now)
	for i, key := range keys {
		p.byScope[key] = append(prunedByKey[i], now)
	}

	if len(p.byScope) > 1024 {
		pruneBucketMap(p.byScope, cutoff)
	}

	return PINReservation{
		profileID: profileID,
		sessionID: sessionID,
		clientIP:  clientIP,
		ts:        now,
	}, true, 0
}

// ReleaseSuccess clears per-caller counters and refunds this reservation's
// global slot after a successful PIN verification.
func (p *PINRateLimiter) ReleaseSuccess(res PINReservation) {
	p.mu.Lock()
	defer p.mu.Unlock()

	for _, key := range pinScopeKeys(res.profileID, res.sessionID, res.clientIP) {
		delete(p.byScope, key)
	}
	for i, ts := range p.global {
		if ts.Equal(res.ts) {
			p.global = append(p.global[:i], p.global[i+1:]...)
			break
		}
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
