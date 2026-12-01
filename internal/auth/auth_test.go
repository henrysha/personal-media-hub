package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var fastTestArgon2 = Argon2Params{
	Memory:      8 * 1024,
	Iterations:  1,
	Parallelism: 1,
	SaltLength:  16,
	KeyLength:   32,
}

func TestArgon2PasswordAndPIN(t *testing.T) {
	hash, err := HashPasswordWithParams("correct-horse-battery", fastTestArgon2)
	if err != nil {
		t.Fatalf("HashPasswordWithParams() error: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("unexpected PHC prefix: %q", hash)
	}
	if err := ValidatePHCHash(hash); err != nil {
		t.Fatalf("ValidatePHCHash() error: %v", err)
	}

	ok, err := VerifyPassword("correct-horse-battery", hash)
	if err != nil || !ok {
		t.Fatalf("VerifyPassword(correct) = (%v, %v), want (true, nil)", ok, err)
	}

	ok, err = VerifyPassword("wrong-password", hash)
	if err != nil || ok {
		t.Fatalf("VerifyPassword(wrong) = (%v, %v), want (false, nil)", ok, err)
	}

	for _, bad := range []string{
		"",
		"plain-text",
		"$bcrypt$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=18$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=0,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=65536,t=3,p=2$short$short",
	} {
		if err := ValidatePHCHash(bad); err == nil {
			t.Errorf("ValidatePHCHash(%q) = nil, want error", bad)
		}
	}

	// PIN validation and hashing
	for _, validPIN := range []string{"0000", "1234", "12345", "987654"} {
		if err := ValidatePIN(validPIN); err != nil {
			t.Errorf("ValidatePIN(%q) unexpected error: %v", validPIN, err)
		}
	}
	for _, invalidPIN := range []string{"", "123", "1234567", "12ab", " 1234", "1234 "} {
		if err := ValidatePIN(invalidPIN); err == nil {
			t.Errorf("ValidatePIN(%q) = nil, want error", invalidPIN)
		}
	}

	pinHash, err := HashPINWithParams("4242", fastTestArgon2)
	if err != nil {
		t.Fatalf("HashPINWithParams() error: %v", err)
	}
	if ok, err := VerifyPIN("4242", pinHash); err != nil || !ok {
		t.Fatalf("VerifyPIN(4242) = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := VerifyPIN("9999", pinHash); err != nil || ok {
		t.Fatalf("VerifyPIN(9999) = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestValidateHTTPSURL(t *testing.T) {
	valid := []string{
		"https://www.themoviedb.org/movie/550",
		"https://www.netflix.com/title/81040344?trkid=123",
		"https://example.com:8443/path",
		"HTTPS://disneyplus.com/home",
	}
	for _, raw := range valid {
		u, err := ValidateHTTPSURL(raw)
		if err != nil {
			t.Errorf("ValidateHTTPSURL(%q) unexpected error: %v", raw, err)
		}
		if u == nil || u.Scheme != "https" {
			t.Errorf("ValidateHTTPSURL(%q) returned %v", raw, u)
		}
	}

	invalid := []string{
		"",
		"   ",
		"http://www.netflix.com/title/1",
		"javascript:alert(1)",
		"JAVASCRIPT:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/passwd",
		"//www.netflix.com/title/1",
		"/relative/path",
		"https://",
		"https://user:pass@example.com/secret",
		"https://example.com/\x00bad",
	}
	for _, raw := range invalid {
		if u, err := ValidateHTTPSURL(raw); err == nil {
			t.Errorf("ValidateHTTPSURL(%q) = %v, want error", raw, u)
		}
	}
}

func TestTrustedProxyClientIP(t *testing.T) {
	proxies, err := ParseTrustedProxies([]string{"127.0.0.1", "10.0.0.0/8"})
	if err != nil {
		t.Fatalf("ParseTrustedProxies() error: %v", err)
	}

	t.Run("untrusted peer cannot spoof X-Forwarded-For", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		req.RemoteAddr = "192.168.1.50:54321"
		req.Header.Set("X-Forwarded-For", "1.2.3.4")
		req.Header.Set("X-Real-IP", "5.6.7.8")

		if got := proxies.ClientIP(req); got != "192.168.1.50" {
			t.Errorf("ClientIP() = %q, want 192.168.1.50", got)
		}
	})

	t.Run("trusted proxy uses right-most untrusted X-Forwarded-For entry", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		req.RemoteAddr = "127.0.0.1:40000"
		req.Header.Set("X-Forwarded-For", "9.9.9.9, 198.51.100.25, 10.0.1.5")

		if got := proxies.ClientIP(req); got != "198.51.100.25" {
			t.Errorf("ClientIP() = %q, want 198.51.100.25", got)
		}
	})

	t.Run("trusted proxy falls back to X-Real-IP when XFF absent", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
		req.RemoteAddr = "10.1.2.3:12345"
		req.Header.Set("X-Real-IP", "203.0.113.7")

		if got := proxies.ClientIP(req); got != "203.0.113.7" {
			t.Errorf("ClientIP() = %q, want 203.0.113.7", got)
		}
	})
}

func TestLoginRateLimiter(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	limiter := NewLoginRateLimiter(2, 3, time.Minute)
	limiter.now = func() time.Time { return now }

	if ok, _ := limiter.Allow("10.0.0.1"); !ok {
		t.Fatal("attempt 1 for IP1 should succeed")
	}
	if ok, _ := limiter.Allow("10.0.0.1"); !ok {
		t.Fatal("attempt 2 for IP1 should succeed")
	}
	if ok, retry := limiter.Allow("10.0.0.1"); ok || retry <= 0 {
		t.Fatalf("attempt 3 for IP1 should be rate-limited, got ok=%v retry=%v", ok, retry)
	}

	// Different IP still allowed until global limit (3) is reached.
	if ok, _ := limiter.Allow("10.0.0.2"); !ok {
		t.Fatal("attempt 1 for IP2 should succeed under global limit")
	}
	if ok, retry := limiter.Allow("10.0.0.3"); ok || retry <= 0 {
		t.Fatalf("attempt 1 for IP3 should hit global limit, got ok=%v retry=%v", ok, retry)
	}

	// Advancing clock past window resets limits.
	now = now.Add(time.Minute + time.Second)
	if ok, _ := limiter.Allow("10.0.0.1"); !ok {
		t.Fatal("attempt after window expiry should succeed")
	}
}

func TestPINRateLimiter_ConcurrentAdmissionCap(t *testing.T) {
	t.Run("strict per-caller admission cap under concurrency", func(t *testing.T) {
		limiter := NewPINRateLimiter(3, 10, 5*time.Minute)
		var admitted atomic.Int32
		var denied atomic.Int32

		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, ok, retry := limiter.Reserve("prof-1", "sess-1", "10.0.0.1")
				if ok {
					admitted.Add(1)
				} else {
					if retry <= 0 {
						t.Errorf("expected positive retryAfter on denied reservation")
					}
					denied.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()

		if admitted.Load() != 3 || denied.Load() != 17 {
			t.Fatalf("admitted=%d denied=%d, want admitted=3 denied=17", admitted.Load(), denied.Load())
		}
	})

	t.Run("strict global admission cap across distinct callers under concurrency", func(t *testing.T) {
		limiter := NewPINRateLimiter(5, 7, 5*time.Minute)
		var admitted atomic.Int32
		var denied atomic.Int32

		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				_, ok, _ := limiter.Reserve("prof-1", fmt.Sprintf("sess-%d", idx), fmt.Sprintf("10.0.0.%d", idx+1))
				if ok {
					admitted.Add(1)
				} else {
					denied.Add(1)
				}
			}(i)
		}
		close(start)
		wg.Wait()

		if admitted.Load() != 7 || denied.Load() != 13 {
			t.Fatalf("admitted=%d denied=%d, want admitted=7 denied=13", admitted.Load(), denied.Load())
		}
	})
}

func TestPINRateLimiter_ReleasePreservesOtherReservationsAndEqualTimestamps(t *testing.T) {
	fixedNow := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	limiter := NewPINRateLimiter(2, 3, 5*time.Minute)
	limiter.SetClock(func() time.Time { return fixedNow })

	// Reserve two in-flight slots for caller A and one for caller B with identical timestamps.
	r1, ok, _ := limiter.Reserve("prof-1", "sess-A", "10.0.0.1")
	if !ok {
		t.Fatal("r1 should be admitted")
	}
	r2, ok, _ := limiter.Reserve("prof-1", "sess-A", "10.0.0.1")
	if !ok {
		t.Fatal("r2 should be admitted")
	}
	r3, ok, _ := limiter.Reserve("prof-1", "sess-B", "10.0.0.2")
	if !ok {
		t.Fatal("r3 should be admitted")
	}
	if r1.id == r2.id || r2.id == r3.id || r1.id == r3.id {
		t.Fatalf("expected unique reservation IDs, got %d, %d, %d", r1.id, r2.id, r3.id)
	}

	// Both caller A (2/2) and global (3/3) are now saturated.
	if _, ok, _ := limiter.Reserve("prof-1", "sess-A", "10.0.0.1"); ok {
		t.Fatal("caller A should be blocked at per-caller cap")
	}
	if _, ok, _ := limiter.Reserve("prof-1", "sess-C", "10.0.0.3"); ok {
		t.Fatal("caller C should be blocked at global cap")
	}

	// r2 succeeds while r1 (same caller, same timestamp) and r3 (other caller, same timestamp) fail.
	limiter.ReleaseSuccess(r2)
	// Releasing r2 a second time must be a no-op and must not remove r1 or r3.
	limiter.ReleaseSuccess(r2)

	// Caller A must still have r1 counted (1/2 used), so exactly 1 more attempt is allowed.
	r4, ok, _ := limiter.Reserve("prof-1", "sess-A", "10.0.0.1")
	if !ok {
		t.Fatal("caller A should have exactly 1 slot freed by releasing r2")
	}
	if r4.id == r1.id || r4.id == r2.id || r4.id == r3.id {
		t.Fatalf("expected fresh reservation ID for r4, got %d", r4.id)
	}

	// Now caller A is back at 2/2 (r1 + r4) and global is back at 3/3 (r1 + r3 + r4).
	if _, ok, _ := limiter.Reserve("prof-1", "sess-A", "10.0.0.1"); ok {
		t.Fatal("caller A should be blocked again (r1 must still be counted)")
	}
	if _, ok, _ := limiter.Reserve("prof-1", "sess-C", "10.0.0.3"); ok {
		t.Fatal("global should be blocked again (r1, r3, r4 must all be counted)")
	}
}
