// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"container/list"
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
	defaultRateLimit       = 10
	defaultRateWindow      = time.Minute
	defaultRateMaxBuckets  = 10000
	rateLimiterShards      = 64
	loginBackoffThreshold  = 5
	loginBackoffBase       = 2 * time.Second
	loginBackoffMax        = 5 * time.Minute
	loginBackoffMaxEntries = 10000
)

type rateBucket struct {
	key     string
	count   int
	hits    int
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
	limit          int
	window         time.Duration
	now            func() time.Time
	maxBuckets     int
	maxPerShard    int
	trustedMu      sync.RWMutex
	trustedProxies []netip.Prefix
	shards         [rateLimiterShards]rateShard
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

// SetTrustedProxies configures CIDR ranges whose X-Forwarded-For / X-Real-IP headers
// may be trusted when resolving client IPs. Empty means RemoteAddr only.
func (rl *RateLimiter) SetTrustedProxies(proxies []netip.Prefix) {
	if rl == nil {
		return
	}
	cp := append([]netip.Prefix(nil), proxies...)
	rl.trustedMu.Lock()
	rl.trustedProxies = cp
	rl.trustedMu.Unlock()
}

func (rl *RateLimiter) getTrustedProxies() []netip.Prefix {
	rl.trustedMu.RLock()
	p := rl.trustedProxies
	rl.trustedMu.RUnlock()
	return p
}

func (rl *RateLimiter) shardFor(ip string) *rateShard {
	var h uint32 = 2166136261
	for i := 0; i < len(ip); i++ {
		h ^= uint32(ip[i])
		h *= 16777619
	}
	return &rl.shards[h&(rateLimiterShards-1)]
}

func isCanonicalIPv4(s string) bool {
	if len(s) < 7 || len(s) > 15 {
		return false
	}
	octets := 0
	i := 0
	for i < len(s) {
		if octets == 4 {
			return false
		}
		start := i
		val := 0
		for i < len(s) && s[i] != '.' {
			c := s[i]
			if c < '0' || c > '9' {
				return false
			}
			val = val*10 + int(c-'0')
			if val > 255 {
				return false
			}
			i++
		}
		digits := i - start
		if digits == 0 || digits > 3 || (digits > 1 && s[start] == '0') {
			return false
		}
		octets++
		if i < len(s) {
			if s[i] != '.' || i == len(s)-1 {
				return false
			}
			i++
		}
	}
	return octets == 4
}

func normalizeRateLimitKey(raw string) string {
	if isCanonicalIPv4(raw) {
		return raw
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return "unknown"
	}
	if isCanonicalIPv4(s) {
		return s
	}
	if addr, ok := parseAddrCandidate(s); ok {
		if addr.Is6() {
			return netip.PrefixFrom(addr, 64).Masked().String()
		}
		return addr.String()
	}
	return s
}

// Allow checks whether ip is permitted to make a request right now in O(1) amortized time.
// IPv6 addresses are normalized to their /64 prefix so a single allocation cannot bypass limits.
// When denied, retryAfter reports the remaining duration until the current window resets.
func (rl *RateLimiter) Allow(ip string) (allowed bool, retryAfter time.Duration) {
	key := normalizeRateLimitKey(ip)
	sh := rl.shardFor(key)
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

	if elem, ok := sh.buckets[key]; ok {
		b := elem.Value.(*rateBucket)
		if !now.Before(b.resetAt) {
			b.count = 1
			b.hits = 1
			b.resetAt = now.Add(rl.window)
			sh.lru.MoveToFront(elem)
			return true, 0
		}
		b.hits++
		if b.count < rl.limit {
			b.count++
			return true, 0
		}
		return false, b.resetAt.Sub(now)
	}

	// Capacity cap: O(1) eviction keeping lru strictly ordered by resetAt.
	// When the tail is not expired, inspect up to 4 tail entries and prefer
	// evicting the coldest (lowest hits) bucket so 1-hit floods cannot evict hot targets.
	capShard := rl.maxPerShard
	if rl.maxBuckets < rateLimiterShards && rl.maxBuckets > 0 {
		capShard = 1
	}
	for len(sh.buckets) >= capShard {
		back := sh.lru.Back()
		if back == nil {
			break
		}
		victim := back
		vb := back.Value.(*rateBucket)
		if now.Before(vb.resetAt) {
			cur := back.Prev()
			for scanned := 1; cur != nil && scanned < 4; scanned++ {
				cb := cur.Value.(*rateBucket)
				if cb.hits < vb.hits {
					victim = cur
					vb = cb
				}
				cur = cur.Prev()
			}
		}
		delete(sh.buckets, vb.key)
		sh.lru.Remove(victim)
	}

	b := &rateBucket{
		key:     key,
		count:   1,
		hits:    1,
		resetAt: now.Add(rl.window),
	}
	elem := sh.lru.PushFront(b)
	sh.buckets[key] = elem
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
		ip := ClientIPWithTrustedProxies(r, rl.getTrustedProxies())
		allowed, retryAfter := rl.Allow(ip)
		if !allowed {
			retrySecs := int(math.Ceil(retryAfter.Seconds()))
			if retrySecs < 1 {
				retrySecs = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(retrySecs))
			writeProblemReq(w, r, http.StatusTooManyRequests, "rate_limit_exceeded", "rate limit exceeded; please retry later")
			return
		}
		next(w, r)
	}
}

// ClientIP extracts the canonical client IP strictly from r.RemoteAddr.
// Forwarded headers are NEVER trusted unless explicitly configured via
// ClientIPWithTrustedProxies / Options.TrustedProxies.
func ClientIP(r *http.Request) string {
	return ClientIPWithTrustedProxies(r, nil)
}

// ClientIPWithTrustedProxies resolves the client IP from r.RemoteAddr, walking
// X-Forwarded-For from right-to-left skipping ONLY explicitly configured trusted proxies.
func ClientIPWithTrustedProxies(r *http.Request, trusted []netip.Prefix) string {
	remote := strings.TrimSpace(r.RemoteAddr)
	remoteAddr, remoteOK := parseAddrCandidate(remote)
	if !remoteOK {
		if host, _, err := net.SplitHostPort(remote); err == nil && host != "" {
			return host
		}
		if remote != "" {
			return remote
		}
		return "unknown"
	}

	if len(trusted) == 0 || !ipInPrefixes(remoteAddr, trusted) {
		return remoteAddr.String()
	}

	// Direct peer is a trusted proxy: walk X-Forwarded-For from right-to-left,
	// skipping trusted proxy hops to find the rightmost untrusted client IP.
	// When X-Forwarded-For is present (even if malformed), do NOT fall back to X-Real-IP.
	if xffVals := r.Header.Values("X-Forwarded-For"); len(xffVals) > 0 {
		xff := strings.TrimSpace(strings.Join(xffVals, ","))
		if xff != "" {
			parts := strings.Split(xff, ",")
			var leftmostValid netip.Addr
			for i := len(parts) - 1; i >= 0; i-- {
				addr, ok := parseAddrCandidate(parts[i])
				if !ok {
					continue
				}
				leftmostValid = addr
				if !ipInPrefixes(addr, trusted) {
					return addr.String()
				}
			}
			if leftmostValid.IsValid() {
				return leftmostValid.String()
			}
			return remoteAddr.String()
		}
	}

	if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
		if addr, ok := parseAddrCandidate(realIP); ok {
			return addr.String()
		}
	}

	return remoteAddr.String()
}

func ipInPrefixes(addr netip.Addr, prefixes []netip.Prefix) bool {
	addr = addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func parseAddrCandidate(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

type loginBackoffEntry struct {
	key         string
	failures    int
	lockedUntil time.Time
	lastSeen    time.Time
}

// loginBackoff enforces per-(username, clientIP) exponential backoff after
// consecutive failed logins, preventing global admin lockout DoS from spoofed/hostile IPs.
type loginBackoff struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]*list.Element
	lru     *list.List
}

func newLoginBackoff(clock func() time.Time) *loginBackoff {
	if clock == nil {
		clock = time.Now
	}
	return &loginBackoff{
		now:     clock,
		entries: make(map[string]*list.Element),
		lru:     list.New(),
	}
}

func loginBackoffKey(username, clientIP string) string {
	u := strings.ToLower(strings.TrimSpace(username))
	if u == "" {
		return ""
	}
	return u + "\x00" + normalizeRateLimitKey(clientIP)
}

func (lb *loginBackoff) Check(username, clientIP string) (blocked bool, retryAfter time.Duration) {
	key := loginBackoffKey(username, clientIP)
	if key == "" {
		return false, 0
	}
	lb.mu.Lock()
	defer lb.mu.Unlock()
	elem, ok := lb.entries[key]
	if !ok {
		return false, 0
	}
	now := lb.now()
	e := elem.Value.(*loginBackoffEntry)
	if now.Before(e.lockedUntil) {
		return true, e.lockedUntil.Sub(now)
	}
	return false, 0
}

func (lb *loginBackoff) RecordFailure(username, clientIP string) {
	key := loginBackoffKey(username, clientIP)
	if key == "" {
		return
	}
	lb.mu.Lock()
	defer lb.mu.Unlock()
	now := lb.now()

	if elem, ok := lb.entries[key]; ok {
		e := elem.Value.(*loginBackoffEntry)
		if now.Sub(e.lastSeen) > 15*time.Minute {
			e.failures = 0
		}
		e.failures++
		e.lastSeen = now
		if e.failures >= loginBackoffThreshold {
			shift := e.failures - loginBackoffThreshold
			if shift > 10 {
				shift = 10
			}
			delay := loginBackoffBase << shift
			if delay > loginBackoffMax {
				delay = loginBackoffMax
			}
			e.lockedUntil = now.Add(delay)
		}
		lb.lru.MoveToFront(elem)
		return
	}

	if len(lb.entries) >= loginBackoffMaxEntries {
		// First reap expired/stale entries (>15m idle and not locked).
		for back := lb.lru.Back(); back != nil && len(lb.entries) >= loginBackoffMaxEntries; {
			prev := back.Prev()
			old := back.Value.(*loginBackoffEntry)
			if !now.Before(old.lockedUntil) && now.Sub(old.lastSeen) > 15*time.Minute {
				delete(lb.entries, old.key)
				lb.lru.Remove(back)
			}
			back = prev
		}
		// If still full, prefer evicting the oldest unlocked entry over an actively locked one.
		for len(lb.entries) >= loginBackoffMaxEntries {
			var victim *list.Element
			for cur := lb.lru.Back(); cur != nil; cur = cur.Prev() {
				e := cur.Value.(*loginBackoffEntry)
				if !now.Before(e.lockedUntil) {
					victim = cur
					break
				}
			}
			if victim == nil {
				victim = lb.lru.Back()
			}
			if victim == nil {
				break
			}
			old := victim.Value.(*loginBackoffEntry)
			delete(lb.entries, old.key)
			lb.lru.Remove(victim)
		}
	}

	e := &loginBackoffEntry{
		key:      key,
		failures: 1,
		lastSeen: now,
	}
	lb.entries[key] = lb.lru.PushFront(e)
}

func (lb *loginBackoff) RecordSuccess(username, clientIP string) {
	key := loginBackoffKey(username, clientIP)
	if key == "" {
		return
	}
	lb.mu.Lock()
	defer lb.mu.Unlock()
	if elem, ok := lb.entries[key]; ok {
		delete(lb.entries, key)
		lb.lru.Remove(elem)
	}
}
