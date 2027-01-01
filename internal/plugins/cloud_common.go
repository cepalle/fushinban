// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/singleflight"

	"github.com/cepalle/fushinban/internal/lru"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/perfdata"
)

func newCheckFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

type headerKV struct {
	key   string
	value string
}

func parseHeaderFlags(raw []string) ([]headerKV, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]headerKV, 0, len(raw))
	for _, h := range raw {
		k, v, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, errors.New("invalid --header format (expected Key: Value)")
		}
		out = append(out, headerKV{key: strings.TrimSpace(k), value: strings.TrimSpace(v)})
	}
	return out, nil
}

const (
	maxOAuthCacheEntries     = 128
	maxGCPCredCacheEntries   = 64
	maxOVHClockCacheEntries  = 64
	oauthExpirySkew          = 60 * time.Second
	ovhClockCacheTTL         = 10 * time.Minute
	cloudTokenRefreshTimeout = 15 * time.Second
)

// cloudPluginCache holds per-PluginEnv OAuth token caches, parsed GCP SA credentials,
// OVH clock offsets, and singleflight groups (zero package-global mutable state).
type cloudPluginCache struct {
	gcpTokens   *oauthTokenCache
	azureTokens *oauthTokenCache
	// Sessions opened on vCenter and ESXi servers.
	vmwareSessions *oauthTokenCache
	gcpCreds       *gcpCredCache
	ovhClocks      *ovhClockCache
	tokenSF        singleflight.Group
	ovhClockSF     singleflight.Group
	vmwareSF       singleflight.Group
}

func newCloudPluginCache() *cloudPluginCache {
	return &cloudPluginCache{
		gcpTokens:      newOAuthTokenCache(),
		azureTokens:    newOAuthTokenCache(),
		vmwareSessions: newOAuthTokenCache(),
		gcpCreds:       &gcpCredCache{entries: lru.New[gcpCredCacheKey, parsedGCPServiceAccount](maxGCPCredCacheEntries)},
		ovhClocks:      newOVHClockCache(maxOVHClockCacheEntries),
	}
}

type gcpCredCacheKey struct {
	path        string
	modTimeNano int64
	size        int64
}

type parsedGCPServiceAccount struct {
	sa             gcpServiceAccount
	privKey        *rsa.PrivateKey
	keyFingerprint string
}

type gcpCredCache struct {
	mu      sync.Mutex
	entries *lru.Cache[gcpCredCacheKey, parsedGCPServiceAccount]
}

func (c *gcpCredCache) get(key gcpCredCacheKey) (parsedGCPServiceAccount, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries.Get(key)
}

func (c *gcpCredCache) put(key gcpCredCacheKey, val parsedGCPServiceAccount) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries.Put(key, val)
}

type ovhClock struct {
	delta     int64
	expiresAt time.Time
}

type ovhClockCache struct {
	mu     sync.Mutex
	clocks *lru.Cache[string, ovhClock]
}

func newOVHClockCache(size int) *ovhClockCache {
	return &ovhClockCache{clocks: lru.New[string, ovhClock](size)}
}

func (c *ovhClockCache) get(baseURL string, now time.Time) (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	clock, ok := c.clocks.Get(baseURL)
	if ok && !now.Before(clock.expiresAt) {
		c.clocks.Remove(baseURL)
		return 0, false
	}
	return clock.delta, ok
}

func (c *ovhClockCache) set(baseURL string, delta int64, expiresAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clocks.Put(baseURL, ovhClock{delta, expiresAt})
}

func singleflightDo[T any](ctx context.Context, sf *singleflight.Group, key string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, &cloudTransportError{err: err}
	}
	ch := sf.DoChan(key, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cloudTokenRefreshTimeout)
		defer cancel()
		return fn(sfCtx)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return zero, res.Err
		}
		return res.Val.(T), nil
	case <-ctx.Done():
		return zero, &cloudTransportError{err: ctx.Err()}
	}
}

// exchangeOAuthToken fetches and caches an OAuth2 bearer token using singleflight
// deduplication so concurrent cold checks share one token-endpoint round-trip.
func exchangeOAuthToken(
	ctx context.Context,
	env PluginEnv,
	insecure bool,
	tokCache *oauthTokenCache,
	sf *singleflight.Group,
	cacheKey string,
	tokURL string,
	buildForm func(now time.Time) (url.Values, error),
) (string, error) {
	now := env.clockOrReal().Now().UTC()
	if cached, ok := tokCache.get(cacheKey, now); ok {
		return cached, nil
	}
	sfKey := cacheKey + ":" + strconv.FormatBool(insecure)
	return singleflightDo(ctx, sf, sfKey, func(sfCtx context.Context) (string, error) {
		reqNow := env.clockOrReal().Now().UTC()
		if cached, ok := tokCache.get(cacheKey, reqNow); ok {
			return cached, nil
		}
		formVals, formErr := buildForm(reqNow)
		if formErr != nil {
			return "", formErr
		}
		code, _, body, _, reqErr := doCloudRequest(sfCtx, env, insecure, http.MethodPost, tokURL, map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Accept":       "application/json",
		}, []byte(formVals.Encode()))
		if reqErr != nil {
			return "", fmt.Errorf("token exchange: %w", reqErr)
		}
		if code != http.StatusOK {
			return "", fmt.Errorf("token endpoint HTTP %d: %s", code, shortHTTPBodyMsg(body))
		}
		var tokResp struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int64  `json:"expires_in"`
		}
		if uErr := json.Unmarshal(body, &tokResp); uErr != nil || tokResp.AccessToken == "" {
			return "", fmt.Errorf("token response missing access_token")
		}
		if tokResp.ExpiresIn <= 0 {
			tokResp.ExpiresIn = 3600
		}
		tokCache.set(cacheKey, tokResp.AccessToken, reqNow.Add(time.Duration(tokResp.ExpiresIn)*time.Second), reqNow)
		return tokResp.AccessToken, nil
	})
}

// checkCustomEndpointCredGuard prevents ambient OS environment credentials from
// being sent to a non-default custom endpoint or auth URL.
func checkCustomEndpointCredGuard(checkName string, fromEnv, isCustomEndpoint bool, flagDesc string) error {
	if !fromEnv || !isCustomEndpoint {
		return nil
	}
	if flagDesc == "" {
		flagDesc = "--endpoint"
	}
	if checkName != "" {
		return fmt.Errorf("%s refuses custom %s when using ambient environment credentials", checkName, flagDesc)
	}
	return fmt.Errorf("custom %s forbidden when using ambient environment credentials", flagDesc)
}

type multiStringFlag []string

func (m *multiStringFlag) String() string {
	return strings.Join(*m, ",")
}

func (m *multiStringFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func envFallback(val string, keys ...string) string {
	resolved, _ := envFallbackWithSource(val, keys...)
	return resolved
}

func envFallbackWithSource(val string, keys ...string) (resolved string, fromEnv bool) {
	if s := strings.TrimSpace(val); s != "" {
		return s, false
	}
	for _, k := range keys {
		if s := strings.TrimSpace(os.Getenv(k)); s != "" {
			return s, true
		}
	}
	return "", false
}

// cloudLoopbackSchemeTransport routes HTTPS cloud traffic through httpsTr and
// permits plain HTTP strictly for loopback targets via a loopback-only dialer.
type cloudLoopbackSchemeTransport struct {
	httpsPolicy    netguard.Policy
	httpsTr        *http.Transport
	loopbackHTTPTr *http.Transport
}

func (t *cloudLoopbackSchemeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("%w: empty request URL", netguard.ErrBlockedAddress)
	}
	scheme := strings.ToLower(req.URL.Scheme)
	switch scheme {
	case "https":
		if _, err := t.httpsPolicy.ValidateURL(req.URL.String()); err != nil {
			return nil, err
		}
		return t.httpsTr.RoundTrip(req)
	case "http":
		if !isLoopbackHost(req.URL.Hostname()) {
			return nil, fmt.Errorf("%w: scheme %q forbidden (https required for non-loopback cloud endpoints)", netguard.ErrBlockedAddress, scheme)
		}
		return t.loopbackHTTPTr.RoundTrip(req)
	default:
		return nil, fmt.Errorf("%w: scheme %q forbidden (https required)", netguard.ErrBlockedAddress, scheme)
	}
}

func (t *cloudLoopbackSchemeTransport) CloseIdleConnections() {
	t.httpsTr.CloseIdleConnections()
	t.loopbackHTTPTr.CloseIdleConnections()
}

func newLoopbackOnlyDialContext(sd *netguard.SafeDialer) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if ip.Zone() != "" || !ip.WithZone("").Unmap().IsLoopback() {
				return nil, fmt.Errorf("%w: plain HTTP cloud endpoint restricted to loopback (got %s)", netguard.ErrBlockedAddress, host)
			}
			return sd.DialContext(ctx, network, address)
		}
		resolver := sd.Resolver
		if resolver == nil {
			resolver = net.DefaultResolver
		}
		ips, err := resolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("netguard: no IPs resolved for %q", host)
		}
		for _, ip := range ips {
			if ip.Zone() != "" || !ip.WithZone("").Unmap().IsLoopback() {
				return nil, fmt.Errorf("%w: plain HTTP cloud host %q resolved to non-loopback IP %s", netguard.ErrBlockedAddress, host, ip)
			}
		}
		var lastErr error
		for _, ip := range ips {
			conn, dErr := sd.DialContext(ctx, network, net.JoinHostPort(ip.WithZone("").Unmap().String(), port))
			if dErr == nil {
				return conn, nil
			}
			lastErr = dErr
		}
		return nil, lastErr
	}
}

func validateCloudURL(policy netguard.Policy, rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	cloudPolicy := policy
	cloudPolicy.DisableRedirects = true
	if scheme == "http" && policy.AllowLoopback && isLoopbackHost(u.Hostname()) {
		cloudPolicy.RequireHTTPS = false
		return cloudPolicy.ValidateURL(rawURL)
	}
	cloudPolicy.RequireHTTPS = true
	return cloudPolicy.ValidateURL(rawURL)
}

func cloudHTTPClient(env PluginEnv, insecure bool) (*http.Client, bool) {
	client := env.CloudHTTPClient
	if insecure {
		client = env.InsecureCloudHTTPClient
	}
	if client == nil {
		return buildCloudHTTPClient(env.Policy, env.dialerOrDefault(), env.TLSSessionCache, insecure), true
	}
	return client, false
}

func pluginHTTPClient(env PluginEnv, insecure bool) (*http.Client, bool) {
	client := env.HTTPClient
	if insecure {
		client = env.InsecureHTTPClient
	}
	if client == nil {
		return buildPluginHTTPClient(env.Policy, env.dialerOrDefault(), env.TLSSessionCache, insecure), true
	}
	return client, false
}

func resolveHTTPTarget(host, urlFlag string, port int, useTLS bool) (string, error) {
	target := strings.TrimSpace(urlFlag)
	if hasHTTPPrefix(target) {
		return target, nil
	}
	if strings.TrimSpace(host) == "" {
		return "", fmt.Errorf("requires -H or full URL in -u")
	}
	if hasHTTPPrefix(host) {
		if target != "" && !strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "?") && !strings.HasPrefix(target, "#") {
			target = "/" + target
		}
		return strings.TrimRight(host, "/") + target, nil
	}
	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	authority := host
	if port > 0 {
		authority = net.JoinHostPort(host, strconv.Itoa(port))
	}
	if target != "" && !strings.HasPrefix(target, "/") {
		target = "/" + target
	}
	return fmt.Sprintf("%s://%s%s", scheme, authority, target), nil
}

type cloudTransportError struct {
	err error
}

func (e *cloudTransportError) Error() string { return e.err.Error() }
func (e *cloudTransportError) Unwrap() error { return e.err }

func isCloudTransportErr(err error) bool {
	var te *cloudTransportError
	return errors.As(err, &te)
}

func doCloudRequest(
	ctx context.Context,
	env PluginEnv,
	insecure bool,
	method string,
	rawURL string,
	headers map[string]string,
	body []byte,
) (statusCode int, respHeaders http.Header, respBody []byte, elapsedMs float64, err error) {
	return doHTTPRequest(ctx, env, insecure, true, method, rawURL, headers, body)
}

func doPluginHTTPRequest(
	ctx context.Context,
	env PluginEnv,
	insecure bool,
	method string,
	rawURL string,
	headers map[string]string,
	body []byte,
) (statusCode int, respHeaders http.Header, respBody []byte, elapsedMs float64, err error) {
	return doHTTPRequest(ctx, env, insecure, false, method, rawURL, headers, body)
}

func doHTTPRequest(
	ctx context.Context,
	env PluginEnv,
	insecure bool,
	cloudStrict bool,
	method string,
	rawURL string,
	headers map[string]string,
	body []byte,
) (statusCode int, respHeaders http.Header, respBody []byte, elapsedMs float64, err error) {
	safeTarget := sanitizeTargetURL(rawURL)
	var client *http.Client
	var ephemeralClient bool
	if cloudStrict {
		if _, err := validateCloudURL(env.Policy, rawURL); err != nil {
			return 0, nil, nil, 0, &cloudTransportError{err: fmt.Errorf("%s: %s", safeTarget, sanitizeHTTPError(err))}
		}
		client, ephemeralClient = cloudHTTPClient(env, insecure)
	} else {
		if _, err := env.Policy.ValidateURL(rawURL); err != nil {
			return 0, nil, nil, 0, &cloudTransportError{err: fmt.Errorf("%s: %s", safeTarget, sanitizeHTTPError(err))}
		}
		client, ephemeralClient = pluginHTTPClient(env, insecure)
	}
	if ephemeralClient {
		defer client.CloseIdleConnections()
	}

	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, nil, 0, fmt.Errorf("invalid URL %q: %s", safeTarget, sanitizeHTTPError(err))
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	clk := env.clockOrReal()
	start := clk.Now()
	resp, err := client.Do(req)
	elapsed := max(clk.Now().Sub(start), 0)
	elapsedMs = float64(elapsed.Microseconds()) / 1000.0
	if err != nil {
		return 0, nil, nil, elapsedMs, &cloudTransportError{err: fmt.Errorf("%s: %s", safeTarget, sanitizeHTTPError(err))}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxHTTPDrainRemainBytes)) //nolint:errcheck // best-effort keep-alive drain
		_ = resp.Body.Close()
	}()

	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPCheckBodyBytes))
	if readErr != nil {
		return resp.StatusCode, resp.Header, nil, elapsedMs, &cloudTransportError{err: fmt.Errorf("read body from %s: %w", safeTarget, readErr)}
	}
	return resp.StatusCode, resp.Header, data, elapsedMs, nil
}

// probeResultf builds a probe answer. The text is cleaned so that names, banners and API
// messages can never be mistaken for performance data.
func probeResultf(code int, perf, format string, args ...any) (int, string) {
	text := cleanProbeText(fmt.Sprintf(format, args...))
	if perf != "" {
		text += " | " + perf
	}
	return code, text
}

func cleanProbeText(s string) string {
	return strings.TrimSpace(probeTextReplacer.Replace(s))
}

var probeTextReplacer = strings.NewReplacer("|", "¦", "\r\n", " ", "\n", " ", "\r", " ", "\t", " ")

func timePerf(elapsedMs float64) string {
	return fmt.Sprintf("time=%.2fms", elapsedMs)
}

// formatNumber prints large values in full (1038720, not 1.03872e+06).
func formatNumber(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

type probeFailure struct {
	code   int
	output string
}

func newProbeFailure(code int, output string) *probeFailure {
	return &probeFailure{code: code, output: output}
}

// cloudAPI queries the API of one provider.
type cloudAPI struct {
	env      PluginEnv
	label    string
	insecure bool
	headers  func(rawURL string) map[string]string
	// identity marks the modes whose purpose is to check the credentials: a refusal is then CRITICAL.
	identity bool
}

// failure classifies an HTTP answer other than 200. Only a missing resource is CRITICAL: refused
// credentials, quotas and provider errors say nothing about the resource, hence UNKNOWN.
func (a cloudAPI) failure(what string, status int, message string, elapsedMs float64) *probeFailure {
	code := 3
	if status == http.StatusNotFound || (a.identity && (status == http.StatusUnauthorized || status == http.StatusForbidden)) {
		code = 2
	}
	return newProbeFailure(probeResultf(code, timePerf(elapsedMs), "%s %s - %s HTTP %d: %s", a.label, severityWord(code), what, status, message))
}

func (a cloudAPI) getJSON(ctx context.Context, what, rawURL string, out any) (elapsedMs float64, fail *probeFailure) {
	var hdrs map[string]string
	if a.headers != nil {
		hdrs = a.headers(rawURL)
	}
	status, _, body, elapsedMs, err := doCloudRequest(ctx, a.env, a.insecure, http.MethodGet, rawURL, hdrs, nil)
	if err != nil {
		return elapsedMs, newProbeFailure(probeResultf(2, "", "%s CRITICAL - %s %v", a.label, what, err))
	}
	if status != http.StatusOK {
		return elapsedMs, a.failure(what, status, shortHTTPBodyMsg(body), elapsedMs)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return elapsedMs, newProbeFailure(probeResultf(3, timePerf(elapsedMs), "%s UNKNOWN - %s invalid JSON: %v", a.label, what, err))
	}
	return elapsedMs, nil
}

// reachable reports whether the provider API answers, without credentials. Any answer below
// HTTP 500 proves that it does.
func (a cloudAPI) reachable(ctx context.Context, rawURL, warnRaw, critRaw string) (int, string) {
	status, _, _, elapsedMs, err := doCloudRequest(ctx, a.env, a.insecure, http.MethodGet, rawURL, map[string]string{"Accept": "application/json"}, nil)
	if err != nil {
		return probeResultf(2, "", "%s CRITICAL - API %v", a.label, err)
	}
	if status >= http.StatusInternalServerError {
		return probeResultf(2, timePerf(elapsedMs), "%s CRITICAL - API HTTP %d", a.label, status)
	}
	rc, perf, note, err := evalLatency(elapsedMs, warnRaw, critRaw)
	if err != nil {
		return probeResultf(3, "", "%s UNKNOWN - %v", a.label, err)
	}
	return probeResultf(rc, perf, "%s %s - API reachable in %.1fms%s", a.label, severityWord(rc), elapsedMs, note)
}

// evalLatency compares a duration in milliseconds with thresholds in seconds.
func evalLatency(elapsedMs float64, warnRaw, critRaw string) (code int, perf, note string, err error) {
	code, wp, cp, wl, cl, err := evalScaledRanges(elapsedMs/1000.0, 1000, warnRaw, critRaw)
	if err != nil {
		return 3, "", "", err
	}
	return code, fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, wp, cp), thresholdNote(code, wl, cl), nil
}

func thresholdNote(code int, warnLabel, critLabel string) string {
	switch code {
	case 1:
		return fmt.Sprintf(" (threshold %s)", warnLabel)
	case 2:
		return fmt.Sprintf(" (threshold %s)", critLabel)
	default:
		return ""
	}
}

// stateSeverity looks up a resource state. A state the table does not know is CRITICAL.
func stateSeverity(states map[string]int, state string) int {
	if sev, ok := states[strings.ToLower(strings.TrimSpace(state))]; ok {
		return sev
	}
	return 2
}

type cachedToken struct {
	token     string
	expiresAt time.Time
}

type oauthTokenCache struct {
	mu      sync.Mutex
	entries map[string]cachedToken
}

func newOAuthTokenCache() *oauthTokenCache {
	return &oauthTokenCache{entries: make(map[string]cachedToken)}
}

func tokenCacheKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (c *oauthTokenCache) get(key string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.entries[key]
	if !ok {
		return "", false
	}
	if !now.Add(oauthExpirySkew).Before(ent.expiresAt) {
		delete(c.entries, key)
		return "", false
	}
	return ent.token, true
}

func (c *oauthTokenCache) set(key, token string, expiresAt, now time.Time) {
	if token == "" || !now.Add(oauthExpirySkew).Before(expiresAt) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= maxOAuthCacheEntries {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range c.entries {
			if !now.Before(v.expiresAt) {
				delete(c.entries, k)
				continue
			}
			if oldestKey == "" || v.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expiresAt
			}
		}
		if len(c.entries) >= maxOAuthCacheEntries && oldestKey != "" {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = cachedToken{token: token, expiresAt: expiresAt}
}

func evalNumericRanges(val float64, warnRaw, critRaw string) (code int, warnPerf, critPerf string, warnLabel, critLabel string, err error) {
	return evalScaledRanges(val, 1, warnRaw, critRaw)
}

// evalScaledRanges also converts the thresholds to the unit of the performance data (seconds to
// milliseconds with a scale of 1000).
func evalScaledRanges(val, scale float64, warnRaw, critRaw string) (code int, warnPerf, critPerf string, warnLabel, critLabel string, err error) {
	var (
		hasWarn, hasCrit     bool
		warnRange, critRange perfdata.Range
	)
	if s := strings.TrimSpace(warnRaw); s != "" {
		r, rErr := perfdata.ParseRange(s)
		if rErr != nil {
			return 3, "", "", "", "", fmt.Errorf("-w: %w", rErr)
		}
		hasWarn = true
		warnRange = r
		warnPerf = perfdata.FormatRangePerf(r, scale)
		warnLabel = r.Raw
	}
	if s := strings.TrimSpace(critRaw); s != "" {
		r, rErr := perfdata.ParseRange(s)
		if rErr != nil {
			return 3, "", "", "", "", fmt.Errorf("-c: %w", rErr)
		}
		hasCrit = true
		critRange = r
		critPerf = perfdata.FormatRangePerf(r, scale)
		critLabel = r.Raw
	}
	if hasCrit && critRange.AlertsScalarOrRange(val, true) {
		return 2, warnPerf, critPerf, warnLabel, critLabel, nil
	}
	if hasWarn && warnRange.AlertsScalarOrRange(val, true) {
		return 1, warnPerf, critPerf, warnLabel, critLabel, nil
	}
	return 0, warnPerf, critPerf, warnLabel, critLabel, nil
}

func statuspageSummaryURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("statuspage URL is required")
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid statuspage URL %q", sanitizeTargetURL(s))
	}
	lowerPath := strings.ToLower(u.Path)
	if !strings.HasSuffix(lowerPath, ".json") && !strings.Contains(lowerPath, "/api/v2/") {
		u.Path = strings.TrimRight(u.Path, "/") + "/api/v2/summary.json"
	}
	return u.String(), nil
}

type statuspageComponent struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Group   bool   `json:"group"`
	GroupID string `json:"group_id"`
}

type statuspageSummary struct {
	Status struct {
		Indicator   string `json:"indicator"`
		Description string `json:"description"`
	} `json:"status"`
	Components []statuspageComponent `json:"components"`
	Incidents  []struct {
		Name       string                `json:"name"`
		Status     string                `json:"status"`
		Impact     string                `json:"impact"`
		Components []statuspageComponent `json:"components"`
	} `json:"incidents"`
}

// statuspageScope limits what a status page check looks at.
type statuspageScope struct {
	// component is the filter typed by the user, compared with "group / component".
	component string
	// mainGroup is the group that matters when the user gives no filter.
	mainGroup string
}

func statuspageSeverity(s string) int {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "none", "operational", "maintenance": // a page in maintenance is planned
		return 0
	case "minor", "degraded_performance", "partial_outage":
		return 1
	case "major", "critical", "major_outage":
		return 2
	default:
		return 1
	}
}

func severityWord(code int) string {
	switch code {
	case 0:
		return "OK"
	case 1:
		return "WARNING"
	case 2:
		return "CRITICAL"
	default:
		return "UNKNOWN"
	}
}

func evalStatuspageV2(ctx context.Context, env PluginEnv, insecure bool, rawURL string, scope statuspageScope, label string) (int, string) {
	target, err := statuspageSummaryURL(rawURL)
	if err != nil {
		return probeResultf(3, "", "%s UNKNOWN - %v", label, err)
	}
	statusCode, _, body, elapsedMs, err := doCloudRequest(ctx, env, insecure, http.MethodGet, target, map[string]string{
		"Accept": "application/json",
	}, nil)
	if err != nil {
		return probeResultf(2, "", "%s CRITICAL - %v", label, err)
	}
	if statusCode != http.StatusOK {
		return probeResultf(3, timePerf(elapsedMs), "%s UNKNOWN - status page HTTP %d from %s", label, statusCode, sanitizeTargetURL(target))
	}
	var sum statuspageSummary
	if err := json.Unmarshal(body, &sum); err != nil {
		return probeResultf(3, timePerf(elapsedMs), "%s UNKNOWN - invalid status page JSON: %v", label, err)
	}

	groups := make(map[string]string)
	mainGroupID := ""
	for _, c := range sum.Components {
		if !c.Group {
			continue
		}
		groups[c.ID] = c.Name
		if scope.mainGroup != "" && strings.EqualFold(c.Name, scope.mainGroup) {
			mainGroupID = c.ID
		}
	}

	filter := strings.ToLower(strings.TrimSpace(scope.component))
	wholePage := filter == "" && mainGroupID == ""
	selected := make(map[string]bool)
	total, degraded, outage, maintenance, worst := 0, 0, 0, 0, 0
	var affected []string
	for _, c := range sum.Components {
		if c.Group {
			continue
		}
		name := statuspageComponentName(groups[c.GroupID], c.Name)
		if filter != "" {
			if !strings.Contains(strings.ToLower(name), filter) {
				continue
			}
		} else if mainGroupID != "" && c.GroupID != mainGroupID {
			continue
		}
		total++
		selected[c.ID] = true
		sev := 0
		if strings.EqualFold(c.Status, "under_maintenance") {
			maintenance++
			// A planned maintenance only matters on a component the user asked for.
			if filter != "" {
				sev = 1
			}
		} else {
			switch sev = statuspageSeverity(c.Status); sev {
			case 0:
			case 1:
				degraded++
			default:
				outage++
			}
		}
		if sev > 0 {
			affected = append(affected, fmt.Sprintf("%s=%s", name, c.Status))
		}
		worst = max(worst, sev)
	}
	if filter != "" && total == 0 {
		return probeResultf(3, timePerf(elapsedMs), "%s UNKNOWN - no component matches %q", label, scope.component)
	}
	if wholePage {
		worst = max(worst, statuspageSeverity(sum.Status.Indicator))
	}

	var incidents []string
	for _, inc := range sum.Incidents {
		if strings.EqualFold(inc.Status, "resolved") || strings.EqualFold(inc.Status, "postmortem") {
			continue
		}
		if !wholePage {
			concerned := filter != "" && strings.Contains(strings.ToLower(inc.Name), filter)
			for _, c := range inc.Components {
				concerned = concerned || selected[c.ID]
			}
			if !concerned {
				continue
			}
		}
		incidents = append(incidents, inc.Name)
		// The state of the components sets the severity. An incident alone is at most a WARNING:
		// providers grade the impact of an incident for the product it hits, not for the whole page.
		if statuspageSeverity(inc.Impact) >= 2 {
			worst = max(worst, 1)
		}
	}

	perf := fmt.Sprintf("components_total=%d degraded=%d outage=%d maintenance=%d incidents=%d time=%.2fms",
		total, degraded, outage, maintenance, len(incidents), elapsedMs)
	text := fmt.Sprintf("%d of %d component(s) affected: %s", len(affected), total, joinFirst(affected, 5))
	if len(affected) == 0 {
		text = fmt.Sprintf("%d component(s) operational", total-maintenance)
		if maintenance > 0 {
			text += fmt.Sprintf(", %d in maintenance", maintenance)
		}
	}
	if desc := strings.TrimSpace(sum.Status.Description); wholePage && desc != "" {
		text = desc + ", " + text
	}
	if len(incidents) > 0 {
		text += fmt.Sprintf(", %d incident(s): %s", len(incidents), truncateSnippet(joinFirst(incidents, 2), 160))
	}
	return probeResultf(worst, perf, "%s %s - %s", label, severityWord(worst), text)
}

// statuspageComponentName includes the group: names such as "GRA" repeat from one product to another.
func statuspageComponentName(group, name string) string {
	full := name
	if group != "" {
		full = group + " / " + name
	}
	return strings.ReplaceAll(full, "||", "/")
}

func joinFirst(items []string, limit int) string {
	if len(items) <= limit {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:limit], ", "), len(items)-limit)
}

func sanitizeMetricLabel(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_':
			b.WriteByte(c)
		case c == '-' || c == '.' || c == '/' || c == ' ':
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		return "value"
	}
	return strings.ToLower(s)
}

func truncateSnippet(s string, maxLen int) string {
	clean := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(s), "\r", " "), "\n", " ")
	if len(clean) <= maxLen {
		return clean
	}
	for maxLen > 0 && !utf8.RuneStart(clean[maxLen]) {
		maxLen--
	}
	return clean[:maxLen] + "..."
}

func shortHTTPBodyMsg(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	return truncateSnippet(string(body), 160)
}
