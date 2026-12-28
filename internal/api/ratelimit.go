// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"container/list"
	"hash/fnv"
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
	rateLimiterShards     = 64
)

type rateBucket struct {
	key     string
	count   int
	resetAt time.Time
}

type rateShard struct {
	mu      sync.Mutex
	buckets map[string]*list.Element
	lru     *list.List // front = newest, back = oldest (O(1) eviction & tail expiration)
}

// RateLimiter enforces a thread-safe, 64-way sharded per-IP fixed-window request
// rate limit with O(1) LRU eviction and bounded incremental expiration so high
// request rates or IP-flooding never cause O(M) lock storms.
type RateLimiter struct {
	limit       int
	window      time.Duration
	now         func() time.Time
	maxBuckets  int
	maxPerShard int
	shards      [rateLimiterShards]rateShard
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
	rl := &RateLimiter{
		limit:       limit,
		window:      window,
		now:         time.Now,
		maxBuckets:  defaultRateMaxBuckets,
		maxPerShard: (defaultRateMaxBuckets + rateLimiterShards - 1) / rateLimiterShards,
	}
	for i := range rl.shards {
		rl.shards[i].buckets = make(map[string]*list.Element)
		rl.shards[i].lru = list.New()
	}
	return rl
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

func (rl *RateLimiter) shardFor(ip string) *rateShard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(ip))
	return &rl.shards[h.Sum32()%rateLimiterShards]
}

// Allow checks whether ip is permitted to make a request right now in O(1) amortized time.
// When denied, retryAfter reports the remaining duration until the current window resets.
func (rl *RateLimiter) Allow(ip string) (allowed bool, retryAfter time.Duration) {
	sh := rl.shardFor(ip)
	sh.mu.Lock()
	defer sh.mu.Unlock()

	now := rl.now()

	// Bounded O(1) incremental expiration: prune up to 4 expired buckets from the LRU tail.
	for range 4 {
		back := sh.lru.Back()
		if back == nil {
			break
		}
		eb := back.Value.(*rateBucket)
		if now.Before(eb.resetAt) {
			break
		}
		delete(sh.buckets, eb.key)
		sh.lru.Remove(back)
	}

	if elem, ok := sh.buckets[ip]; ok {
		b := elem.Value.(*rateBucket)
		if !now.Before(b.resetAt) {
			b.count = 1
			b.resetAt = now.Add(rl.window)
			sh.lru.MoveToFront(elem)
			return true, 0
		}
		if b.count < rl.limit {
			b.count++
			return true, 0
		}
		return false, b.resetAt.Sub(now)
	}

	// Capacity cap: O(1) eviction of the oldest entry on this shard.
	capShard := rl.maxPerShard
	if rl.maxBuckets < rateLimiterShards && rl.maxBuckets > 0 {
		capShard = 1
	}
	for len(sh.buckets) >= capShard {
		back := sh.lru.Back()
		if back == nil {
			break
		}
		eb := back.Value.(*rateBucket)
		delete(sh.buckets, eb.key)
		sh.lru.Remove(back)
	}

	b := &rateBucket{
		key:     ip,
		count:   1,
		resetAt: now.Add(rl.window),
	}
	elem := sh.lru.PushFront(b)
	sh.buckets[ip] = elem
	return true, 0
}

// BucketCount returns the current number of active tracked IP buckets across all shards.
func (rl *RateLimiter) BucketCount() int {
	now := rl.now()
	total := 0
	for i := range rl.shards {
		sh := &rl.shards[i]
		sh.mu.Lock()
		// Reap expired tail entries so BucketCount accurately reflects live buckets.
		for back := sh.lru.Back(); back != nil; {
			prev := back.Prev()
			eb := back.Value.(*rateBucket)
			if !now.Before(eb.resetAt) {
				delete(sh.buckets, eb.key)
				sh.lru.Remove(back)
			} else {
				break
			}
			back = prev
		}
		total += len(sh.buckets)
		sh.mu.Unlock()
	}
	return total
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
