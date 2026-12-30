// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/perfdata"
)

const (
	maxOAuthCacheEntries = 128
	oauthExpirySkew      = 60 * time.Second
	ovhClockCacheTTL     = 10 * time.Minute
)

type multiStringFlag []string

func (m *multiStringFlag) String() string {
	return strings.Join(*m, ",")
}

func (m *multiStringFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func envFallback(val string, keys ...string) string {
	if s := strings.TrimSpace(val); s != "" {
		return s
	}
	for _, k := range keys {
		if s := strings.TrimSpace(os.Getenv(k)); s != "" {
			return s
		}
	}
	return ""
}

func cloudHTTPClient(env PluginEnv, insecure bool) *http.Client {
	client := env.HTTPClient
	if insecure {
		client = env.InsecureHTTPClient
	}
	if client == nil {
		client = netguard.NewHTTPClient(env.Policy, 0, insecure)
		client.Timeout = 0
	}
	return client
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
	safeTarget := sanitizeTargetURL(rawURL)
	if _, err := env.Policy.ValidateURL(rawURL); err != nil {
		return 0, nil, nil, 0, &cloudTransportError{err: fmt.Errorf("%s: %s", safeTarget, sanitizeHTTPError(err))}
	}
	client := cloudHTTPClient(env, insecure)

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
	elapsed := clk.Now().Sub(start)
	if elapsed < 0 {
		elapsed = 0
	}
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
		warnPerf = perfdata.FormatRangePerf(r, 1)
		warnLabel = r.Raw
	}
	if s := strings.TrimSpace(critRaw); s != "" {
		r, rErr := perfdata.ParseRange(s)
		if rErr != nil {
			return 3, "", "", "", "", fmt.Errorf("-c: %w", rErr)
		}
		hasCrit = true
		critRange = r
		critPerf = perfdata.FormatRangePerf(r, 1)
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

type statuspageSummary struct {
	Status struct {
		Indicator   string `json:"indicator"`
		Description string `json:"description"`
	} `json:"status"`
	Components []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Group  bool   `json:"group"`
	} `json:"components"`
	Incidents []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Impact string `json:"impact"`
	} `json:"incidents"`
}

func statuspageSeverity(s string) int {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "none", "operational":
		return 0
	case "minor", "degraded_performance", "partial_outage", "under_maintenance":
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

func evalStatuspageV2(ctx context.Context, env PluginEnv, insecure bool, rawURL, componentFilter, label string) (int, string) {
	target, err := statuspageSummaryURL(rawURL)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - %s: %v", label, err)
	}
	statusCode, _, body, elapsedMs, err := doCloudRequest(ctx, env, insecure, http.MethodGet, target, map[string]string{
		"Accept": "application/json",
	}, nil)
	if err != nil {
		return 2, fmt.Sprintf("%s CRITICAL - %v", label, err)
	}
	if statusCode != http.StatusOK {
		return 2, fmt.Sprintf("%s CRITICAL - HTTP %d from %s (%.1fms)", label, statusCode, sanitizeTargetURL(target), elapsedMs)
	}
	var sum statuspageSummary
	if err := json.Unmarshal(body, &sum); err != nil {
		return 3, fmt.Sprintf("UNKNOWN - %s invalid summary JSON: %v", label, err)
	}

	filter := strings.ToLower(strings.TrimSpace(componentFilter))
	total := 0
	degraded := 0
	outage := 0
	worst := 0
	var badNames []string

	for _, c := range sum.Components {
		if c.Group {
			continue
		}
		if filter != "" && !strings.Contains(strings.ToLower(c.Name), filter) {
			continue
		}
		total++
		sev := statuspageSeverity(c.Status)
		if sev == 1 {
			degraded++
			if len(badNames) < 5 {
				badNames = append(badNames, fmt.Sprintf("%s=%s", c.Name, c.Status))
			}
		} else if sev >= 2 {
			outage++
			if len(badNames) < 5 {
				badNames = append(badNames, fmt.Sprintf("%s=%s", c.Name, c.Status))
			}
		}
		if sev > worst {
			worst = sev
		}
	}

	if filter != "" && total == 0 {
		return 3, fmt.Sprintf("UNKNOWN - %s no component matches %q", label, componentFilter)
	}

	activeIncidents := 0
	if filter == "" {
		indSev := statuspageSeverity(sum.Status.Indicator)
		if indSev > worst {
			worst = indSev
		}
	}
	for _, inc := range sum.Incidents {
		if strings.EqualFold(inc.Status, "resolved") || strings.EqualFold(inc.Status, "postmortem") {
			continue
		}
		if filter != "" && !strings.Contains(strings.ToLower(inc.Name), filter) {
			continue
		}
		activeIncidents++
		if sev := statuspageSeverity(inc.Impact); sev > worst {
			worst = sev
		}
	}

	perf := fmt.Sprintf("components_total=%d degraded=%d outage=%d incidents=%d time=%.2fms", total, degraded, outage, activeIncidents, elapsedMs)
	desc := strings.TrimSpace(sum.Status.Description)
	if desc == "" {
		desc = "status=" + sum.Status.Indicator
	}
	if len(badNames) > 0 {
		return worst, fmt.Sprintf("%s %s - %s (%s) | %s", label, severityWord(worst), desc, strings.Join(badNames, ", "), perf)
	}
	if activeIncidents > 0 {
		return worst, fmt.Sprintf("%s %s - %s (%d active incident(s)) | %s", label, severityWord(worst), desc, activeIncidents, perf)
	}
	return worst, fmt.Sprintf("%s %s - %s (%d component(s) operational, %.1fms) | %s", label, severityWord(worst), desc, total, elapsedMs, perf)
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
	return clean[:maxLen] + "..."
}

func shortHTTPBodyMsg(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	return truncateSnippet(string(body), 160)
}
