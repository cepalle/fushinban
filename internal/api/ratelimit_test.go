// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRateLimit_AllowsNormalTrafficAndBlocksBurst(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	rl := NewRateLimiterWithClock(3, time.Minute, clock)
	var hits atomic.Int32
	handler := rl.Middleware(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	// First 3 requests within the window must pass.
	for i := range 3 {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.RemoteAddr = "192.0.2.10:54321"
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: expected 200, got %d", i+1, rec.Code)
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("expected 3 handler invocations, got %d", hits.Load())
	}

	// Advance 15 seconds; 4th request must be rejected with 429 + Retry-After + RFC 7807 JSON.
	advance(15 * time.Second)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = "192.0.2.10:54322"
	rec := httptest.NewRecorder()
	handler(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests, got %d", rec.Code)
	}
	if hits.Load() != 3 {
		t.Fatalf("blocked request must not reach next handler; hits=%d", hits.Load())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("expected Content-Type application/problem+json, got %q", ct)
	}
	retryHeader := rec.Header().Get("Retry-After")
	retrySecs, err := strconv.Atoi(retryHeader)
	if err != nil || retrySecs != 45 {
		t.Fatalf("expected Retry-After=45, got %q (err=%v)", retryHeader, err)
	}
	var problem struct {
		Status int    `json:"status"`
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("invalid RFC 7807 JSON body: %v (body=%s)", err, rec.Body.String())
	}
	if problem.Status != http.StatusTooManyRequests || problem.Title != "Too Many Requests" || problem.Detail == "" {
		t.Fatalf("unexpected RFC 7807 payload: %+v", problem)
	}
}

func TestRateLimit_IndependentPerIPBucketsAndHeaders(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	rl := NewRateLimiterWithClock(2, time.Minute, func() time.Time { return now })
	// Explicitly trust 10.0.0.0/8 proxy tier; untrusted peers must NOT be able to spoof headers.
	rl.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	handler := rl.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	do := func(remoteAddr, xRealIP, xff string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.RemoteAddr = remoteAddr
		if xRealIP != "" {
			req.Header.Set("X-Real-IP", xRealIP)
		}
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec.Code
	}

	// Exhaust IP A via trusted proxy X-Real-IP (when XFF not present).
	if code := do("10.0.0.1:1000", "198.51.100.1", ""); code != http.StatusOK {
		t.Fatalf("IP A req 1: got %d", code)
	}
	if code := do("10.0.0.2:2000", "198.51.100.1", ""); code != http.StatusOK {
		t.Fatalf("IP A req 2: got %d", code)
	}
	if code := do("10.0.0.3:3000", "198.51.100.1", ""); code != http.StatusTooManyRequests {
		t.Fatalf("IP A req 3: expected 429, got %d", code)
	}

	// IP B via trusted proxy X-Forwarded-For walked right-to-left (skipping trusted 10.0.0.x hops,
	// ignoring spoofed leftmost attacker entry 198.51.100.99).
	if code := do("10.0.0.1:1000", "", "198.51.100.99, 203.0.113.7, 10.0.0.5"); code != http.StatusOK {
		t.Fatalf("IP B req 1: got %d", code)
	}
	if code := do("10.0.0.1:1001", "", "198.51.100.88, 203.0.113.7, 10.0.0.6"); code != http.StatusOK {
		t.Fatalf("IP B req 2: got %d", code)
	}
	if code := do("10.0.0.1:1002", "", "198.51.100.77, 203.0.113.7"); code != http.StatusTooManyRequests {
		t.Fatalf("IP B req 3: expected 429 (same real client 203.0.113.7 despite rotating spoofed leftmost XFF), got %d", code)
	}

	// Untrusted direct peer CANNOT spoof X-Real-IP or X-Forwarded-For.
	if code := do("198.51.100.55:4000", "192.0.2.1", "192.0.2.2"); code != http.StatusOK {
		t.Fatalf("untrusted peer req 1: got %d", code)
	}
	if code := do("198.51.100.55:4001", "192.0.2.3", "192.0.2.4"); code != http.StatusOK {
		t.Fatalf("untrusted peer req 2: got %d", code)
	}
	if code := do("198.51.100.55:4002", "192.0.2.5", "192.0.2.6"); code != http.StatusTooManyRequests {
		t.Fatalf("untrusted peer req 3: expected 429 (spoofed headers ignored), got %d", code)
	}

	// IPv6 RemoteAddr & invalid header fallback.
	if code := do("[2001:db8::1]:45000", "not-an-ip", "also-invalid"); code != http.StatusOK {
		t.Fatalf("IPv6 req 1: got %d", code)
	}
	if code := do("[2001:db8::1]:45001", "", ""); code != http.StatusOK {
		t.Fatalf("IPv6 req 2: got %d", code)
	}
	if code := do("[2001:db8::1]:45002", "", ""); code != http.StatusTooManyRequests {
		t.Fatalf("IPv6 req 3: expected 429, got %d", code)
	}

	// IPv4-mapped IPv6 maps to the same canonical bucket as IPv4 (198.51.100.1 already exhausted).
	if code := do("10.0.0.1:1000", "::ffff:198.51.100.1", ""); code != http.StatusTooManyRequests {
		t.Fatalf("IPv4-mapped IPv6 should share bucket with IPv4: expected 429, got %d", code)
	}
}

func TestRateLimit_WindowResetAndStaleCleanup(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	rl := NewRateLimiterWithClock(2, time.Minute, func() time.Time { return now })
	handler := rl.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// Populate 50 distinct IPs and exhaust IP #0.
	for i := range 50 {
		ip := fmt.Sprintf("198.51.100.%d:1234", i+1)
		for range 2 {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
			req.RemoteAddr = ip
			rec := httptest.NewRecorder()
			handler(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200 for %s, got %d", ip, rec.Code)
			}
		}
	}
	if got := rl.BucketCount(); got != 50 {
		t.Fatalf("expected 50 buckets, got %d", got)
	}

	// IP #1 should be blocked right before window expiry.
	now = now.Add(59 * time.Second)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = "198.51.100.1:1234"
	rec := httptest.NewRecorder()
	handler(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 before window reset, got %d", rec.Code)
	}

	// Advance past full window: traffic allowed again and stale buckets evicted.
	now = now.Add(2 * time.Second)
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req2.RemoteAddr = "198.51.100.1:1234"
	rec2 := httptest.NewRecorder()
	handler(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 after window reset, got %d", rec2.Code)
	}
	if got := rl.BucketCount(); got != 1 {
		t.Fatalf("expected stale buckets cleaned up leaving 1 active bucket, got %d", got)
	}
}

func TestRateLimit_ConcurrentRaceSafety(t *testing.T) {
	rl := NewRateLimiter(10, time.Minute)
	handler := rl.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	const workers = 20
	const reqsPerWorker = 10
	var okCount atomic.Int32
	var limitedCount atomic.Int32
	var wg sync.WaitGroup

	// Concurrent burst from one shared IP: exactly 10 must pass.
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range reqsPerWorker {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
				req.RemoteAddr = "203.0.113.42:9999"
				rec := httptest.NewRecorder()
				handler(rec, req)
				switch rec.Code {
				case http.StatusOK:
					okCount.Add(1)
				case http.StatusTooManyRequests:
					if rec.Header().Get("Retry-After") == "" {
						t.Errorf("missing Retry-After header on 429")
					}
					limitedCount.Add(1)
				default:
					t.Errorf("unexpected HTTP status: %d", rec.Code)
				}
			}
		}()
	}

	// Concurrent traffic from distinct IPs at the same time.
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
			req.RemoteAddr = fmt.Sprintf("192.0.2.%d:12345", id+1)
			rec := httptest.NewRecorder()
			handler(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("distinct IP %d: expected 200, got %d", id, rec.Code)
			}
		}(i)
	}

	wg.Wait()

	if got := okCount.Load(); got != 10 {
		t.Fatalf("expected exactly 10 allowed requests for shared IP, got %d", got)
	}
	if got := limitedCount.Load(); got != workers*reqsPerWorker-10 {
		t.Fatalf("expected %d rate-limited requests, got %d", workers*reqsPerWorker-10, got)
	}
}

func TestRateLimit_DefaultsAndNilSafety(t *testing.T) {
	var nilRL *RateLimiter
	called := false
	h := nilRL.Middleware(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !called || rec.Code != http.StatusOK {
		t.Fatalf("nil RateLimiter should pass through, called=%v code=%d", called, rec.Code)
	}

	rl := NewRateLimiter(0, 0)
	if rl.limit != defaultRateLimit || rl.window != defaultRateWindow {
		t.Fatalf("expected default limit/window (%d/%v), got (%d/%v)", defaultRateLimit, defaultRateWindow, rl.limit, rl.window)
	}
}
