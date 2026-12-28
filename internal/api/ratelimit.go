// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultRateLimit      = 10
	defaultRateWindow     = time.Minute
	defaultRateMaxBuckets = 10000
)

type rateBucket struct {
	count   int
	resetAt time.Time
}

// RateLimiter enforces a thread-safe per-IP fixed-window request rate limit
// with automatic stale-bucket eviction to keep memory bounded.
type RateLimiter struct {
	mu          sync.Mutex
	limit       int
	window      time.Duration
	now         func() time.Time
	buckets     map[string]*rateBucket
	lastCleanup time.Time
	maxBuckets  int
}

// NewRateLimiter constructs a per-IP RateLimiter allowing up to limit requests
// per window. Non-positive values default to 10 requests per minute.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	if limit <= 0 {
		limit = defaultRateLimit
	}
	if window <= 0 {
		window = defaultRateWindow
	}
	return &RateLimiter{
		limit:      limit,
		window:     window,
		now:        time.Now,
		buckets:    make(map[string]*rateBucket),
		maxBuckets: defaultRateMaxBuckets,
	}
}

// NewRateLimiterWithClock constructs a per-IP RateLimiter with an injectable
// clock function (primarily for deterministic testing).
func NewRateLimiterWithClock(limit int, window time.Duration, clock func() time.Time) *RateLimiter {
	rl := NewRateLimiter(limit, window)
	if clock != nil {
		rl.now = clock
	}
	return rl
}

// Allow checks whether ip is permitted to make a request right now.
// When denied, retryAfter reports the remaining duration until the current window resets.
func (rl *RateLimiter) Allow(ip string) (allowed bool, retryAfter time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := rl.now()
	if rl.lastCleanup.IsZero() {
		rl.lastCleanup = now
	}
	if now.Sub(rl.lastCleanup) >= rl.window || len(rl.buckets) >= rl.maxBuckets {
		rl.cleanupLocked(now)
	}

	b, ok := rl.buckets[ip]
	if !ok || !now.Before(b.resetAt) {
		// If still at capacity after expiring stale entries, evict the oldest bucket.
		if !ok && len(rl.buckets) >= rl.maxBuckets {
			rl.evictOldestLocked()
		}
		rl.buckets[ip] = &rateBucket{
			count:   1,
			resetAt: now.Add(rl.window),
		}
		return true, 0
	}

	if b.count < rl.limit {
		b.count++
		return true, 0
	}

	return false, b.resetAt.Sub(now)
}

// BucketCount returns the current number of tracked IP buckets.
func (rl *RateLimiter) BucketCount() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.buckets)
}

// Middleware wraps an http.HandlerFunc with per-IP rate limiting.
// Requests exceeding the limit receive HTTP 429 Too Many Requests in RFC 7807
// problem+json format along with a Retry-After header.
func (rl *RateLimiter) Middleware(next http.HandlerFunc) http.HandlerFunc {
	if rl == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		ip := ClientIP(r)
		allowed, retryAfter := rl.Allow(ip)
		if !allowed {
			retrySecs := int(math.Ceil(retryAfter.Seconds()))
			if retrySecs < 1 {
				retrySecs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(retrySecs))
			writeProblem(w, http.StatusTooManyRequests, "rate limit exceeded; please retry later")
			return
		}
		next(w, r)
	}
}

func (rl *RateLimiter) cleanupLocked(now time.Time) {
	for k, b := range rl.buckets {
		if !now.Before(b.resetAt) {
			delete(rl.buckets, k)
		}
	}
	rl.lastCleanup = now
}

func (rl *RateLimiter) evictOldestLocked() {
	var oldestKey string
	var oldestTime time.Time
	for k, b := range rl.buckets {
		if oldestKey == "" || b.resetAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = b.resetAt
		}
	}
	if oldestKey != "" {
		delete(rl.buckets, oldestKey)
	}
}

// ClientIP extracts the canonical client IP from X-Real-IP, X-Forwarded-For, or RemoteAddr.
func ClientIP(r *http.Request) string {
	if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
		if ip, ok := parseIPCandidate(realIP); ok {
			return ip
		}
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		for _, part := range strings.Split(xff, ",") {
			if ip, ok := parseIPCandidate(part); ok {
				return ip
			}
		}
	}
	remote := strings.TrimSpace(r.RemoteAddr)
	if ip, ok := parseIPCandidate(remote); ok {
		return ip
	}
	if host, _, err := net.SplitHostPort(remote); err == nil && host != "" {
		return host
	}
	if remote != "" {
		return remote
	}
	return "unknown"
}

func parseIPCandidate(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return "", false
	}
	return addr.Unmap().String(), true
}
