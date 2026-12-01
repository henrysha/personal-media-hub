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

type pinSlot struct {
	id uint64
	at time.Time
}

// PINReservation identifies an atomically reserved PIN verification slot.
type PINReservation struct {
	id        uint64
	profileID string
	sessionID string
	clientIP  string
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

	nextID  uint64
	global  []pinSlot
	byScope map[string][]pinSlot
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
		byScope:        make(map[string][]pinSlot),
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

	p.global = prunePINSlots(p.global, cutoff)
	if len(p.global) >= p.globalLimit {
		return PINReservation{}, false, retryAfterDuration(p.global[0].at, p.window, now)
	}

	keys := pinScopeKeys(profileID, sessionID, clientIP)
	prunedByKey := make([][]pinSlot, len(keys))
	for i, key := range keys {
		slots := prunePINSlots(p.byScope[key], cutoff)
		if len(slots) >= p.perCallerLimit {
			p.byScope[key] = slots
			return PINReservation{}, false, retryAfterDuration(slots[0].at, p.window, now)
		}
		prunedByKey[i] = slots
	}

	p.nextID++
	slot := pinSlot{id: p.nextID, at: now}

	// Atomically commit reservation to both global and per-caller scopes.
	p.global = append(p.global, slot)
	for i, key := range keys {
		p.byScope[key] = append(prunedByKey[i], slot)
	}

	if len(p.byScope) > 1024 {
		prunePINBucketMap(p.byScope, cutoff)
	}

	return PINReservation{
		id:        slot.id,
		profileID: profileID,
		sessionID: sessionID,
		clientIP:  clientIP,
	}, true, 0
}

// ReleaseSuccess removes only the specific reservation entry identified by
// res.id from the per-session, per-IP, and global slices, leaving all other
// in-flight and previously failed reservations intact.
func (p *PINRateLimiter) ReleaseSuccess(res PINReservation) {
	if res.id == 0 {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.global = removePINSlotByID(p.global, res.id)
	for _, key := range pinScopeKeys(res.profileID, res.sessionID, res.clientIP) {
		remaining := removePINSlotByID(p.byScope[key], res.id)
		if len(remaining) == 0 {
			delete(p.byScope, key)
		} else {
			p.byScope[key] = remaining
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

func prunePINBucketMap(buckets map[string][]pinSlot, cutoff time.Time) {
	for k, slots := range buckets {
		pruned := prunePINSlots(slots, cutoff)
		if len(pruned) == 0 {
			delete(buckets, k)
		} else {
			buckets[k] = pruned
		}
	}
}

func prunePINSlots(slots []pinSlot, cutoff time.Time) []pinSlot {
	idx := 0
	for idx < len(slots) && !slots[idx].at.After(cutoff) {
		idx++
	}
	if idx == 0 {
		return slots
	}
	return append([]pinSlot(nil), slots[idx:]...)
}

func removePINSlotByID(slots []pinSlot, id uint64) []pinSlot {
	for i, s := range slots {
		if s.id == id {
			return append(slots[:i], slots[i+1:]...)
		}
	}
	return slots
}
