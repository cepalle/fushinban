// SPDX-License-Identifier: AGPL-3.0-or-later

package discovery

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/textenc"
)

const (
	// MaxTargets caps expanded target addresses per discovery scan.
	MaxTargets = 256
	// MaxPorts caps probed TCP ports per discovery scan.
	MaxPorts = 32
	// DefaultTimeout is the per-probe TCP/HTTP dial timeout when ScanRequest.Timeout <= 0.
	DefaultTimeout = 500 * time.Millisecond
	// MaxProbeTimeout is the hard upper bound on per-probe TCP/HTTP timeout.
	MaxProbeTimeout = 5 * time.Second
	// MaxScanTimeout is the hard upper bound on total discovery scan wall-clock duration.
	MaxScanTimeout = 2 * time.Minute
	// DefaultMaxConcurrentScans bounds concurrent discovery scans per Scanner / globally.
	DefaultMaxConcurrentScans = 2
	// maxConcurrency bounds concurrent host/port network probes inside a single scan.
	maxConcurrency = 32
	// maxHTTPBodyBytes bounds HTTP body reads when extracting <title>.
	maxHTTPBodyBytes = 64 * 1024
	// maxBannerPatternLen caps regex compilation length for rule MatchesBanner patterns.
	maxBannerPatternLen = 256
)

// ErrScanConcurrencyLimit is returned when the bounded concurrent-scan semaphore is saturated.
var ErrScanConcurrencyLimit = errors.New("discovery: maximum concurrent scans reached")

// defaultPorts is immutable internal storage exposed only by defensive copy via DefaultPorts().
var defaultPorts = [...]int{22, 80, 443, 5432, 6379, 8090}

// DefaultPorts returns a fresh copy of the default TCP ports scanned when ScanRequest.Ports is empty.
func DefaultPorts() []int {
	out := make([]int, len(defaultPorts))
	copy(out, defaultPorts[:])
	return out
}

// DefaultPolicy returns the strict SSRF-safe network policy used by discovery scans by default.
// It blocks loopback (127.0.0.0/8, ::1), link-local/IMDS (169.254.0.0/16, fe80::/10),
// RFC1918/ULA (fc00::/7), multicast, and unspecified addresses unless explicitly allowlisted
// via ScannerOptions.Policy, and disables HTTP redirects.
func DefaultPolicy() netguard.Policy {
	p := netguard.DefaultStrictPolicy()
	p.MaxRedirects = 0
	return p
}

var (
	httpLikePorts = map[int]bool{
		80:   true,
		3000: true,
		5000: true,
		8080: true,
		8085: true,
		8090: true,
	}
	nonHTTPPorts = map[int]bool{
		21:    true,
		22:    true,
		23:    true,
		25:    true,
		53:    true,
		110:   true,
		143:   true,
		443:   true,
		465:   true,
		587:   true,
		993:   true,
		995:   true,
		1433:  true,
		3306:  true,
		3389:  true,
		5432:  true,
		5672:  true,
		6379:  true,
		6443:  true,
		8443:  true,
		9092:  true,
		9443:  true,
		10250: true,
		27017: true,
	}
	titleTagRe       = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	whitespaceRe     = regexp.MustCompile(`\s+`)
	hostnameRe       = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)
	hostAddrReplacer = strings.NewReplacer(".", "-", ":", "-")
	cfgTextReplacer  = strings.NewReplacer(";", "", "#", "", "{", "", "}", "", "\r", "", "\n", "", `\`, "")

	defaultScanner = NewScanner(ScannerOptions{})
)

// ScannerOptions configures a discovery Scanner.
type ScannerOptions struct {
	// Policy defines the netguard SSRF policy enforced for TCP and HTTP discovery probes.
	// Defaults to DefaultPolicy() when nil.
	Policy *netguard.Policy
	// MaxConcurrentScans bounds concurrent Scan calls (default 2).
	MaxConcurrentScans int
	// MaxScanTimeout caps total scan wall-clock time (default & hard cap: 2m).
	MaxScanTimeout time.Duration
	// MaxProbeTimeout caps per-probe TCP/HTTP timeout (default & hard cap: 5s).
	MaxProbeTimeout time.Duration
	// Clock supplies timestamps (defaults to clock.RealClock{}).
	Clock clock.Clock
}

// Scanner executes SSRF-safe, concurrency-bounded, timeout-capped network discovery scans.
type Scanner struct {
	policy          netguard.Policy
	sem             chan struct{}
	maxScanTimeout  time.Duration
	maxProbeTimeout time.Duration
	clk             clock.Clock
}

// NewScanner constructs a Scanner with the provided options and safe defaults.
func NewScanner(opts ScannerOptions) *Scanner {
	policy := DefaultPolicy()
	if opts.Policy != nil {
		policy = *opts.Policy
	}
	maxConc := opts.MaxConcurrentScans
	if maxConc <= 0 {
		maxConc = DefaultMaxConcurrentScans
	}
	maxScan := opts.MaxScanTimeout
	if maxScan <= 0 || maxScan > MaxScanTimeout {
		maxScan = MaxScanTimeout
	}
	maxProbe := opts.MaxProbeTimeout
	if maxProbe <= 0 || maxProbe > MaxProbeTimeout {
		maxProbe = MaxProbeTimeout
	}
	clk := opts.Clock
	if clk == nil {
		clk = clock.RealClock{}
	}
	return &Scanner{
		policy:          policy,
		sem:             make(chan struct{}, maxConc),
		maxScanTimeout:  maxScan,
		maxProbeTimeout: maxProbe,
		clk:             clk,
	}
}

// ScanRequest configures a network discovery scan.
type ScanRequest struct {
	Targets      string                 `json:"targets"`
	Ports        []int                  `json:"ports,omitempty"`
	Timeout      time.Duration          `json:"timeout,omitempty"`
	MaxDuration  time.Duration          `json:"max_duration,omitempty"`
	AllowedCIDRs []string               `json:"allowed_cidrs,omitempty"`
	Rules        []domain.DiscoveryRule `json:"rules,omitempty"`
	TriggeredBy  string                 `json:"triggered_by,omitempty"`
	OmitDefaults bool                   `json:"omit_defaults,omitempty"` // Omit base definitions (24x7, generic-host, generic-service, check_host_alive, check_http_url, check_dummy) when merging into existing configs.
}

// ExpandTargets parses comma/whitespace-separated IPs, hostnames, and CIDR blocks,
// enforcing MaxTargets (256) before allocating large address ranges.
func ExpandTargets(raw string) ([]string, error) {
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
	if len(tokens) == 0 {
		return nil, fmt.Errorf("at least one target is required")
	}

	seen := make(map[string]bool)
	out := make([]string, 0, len(tokens))
	addTarget := func(t string) error {
		if seen[t] {
			return nil
		}
		if len(out)+1 > MaxTargets {
			return fmt.Errorf("target count exceeds maximum of %d", MaxTargets)
		}
		seen[t] = true
		out = append(out, t)
		return nil
	}

	for _, tok := range tokens {
		if strings.Contains(tok, "/") {
			prefix, err := netip.ParsePrefix(tok)
			if err != nil {
				return nil, fmt.Errorf("invalid CIDR %q: %w", tok, err)
			}
			prefix = prefix.Masked()
			bits := prefix.Bits()
			addrBits := prefix.Addr().BitLen()
			hostBits := addrBits - bits
			// Reject ranges larger than 256 addresses up front.
			if hostBits > 8 {
				return nil, fmt.Errorf("CIDR %q exceeds maximum of %d targets", tok, MaxTargets)
			}
			total := 1 << hostBits
			if prefix.Addr().Is4() && hostBits >= 2 {
				// Skip network (.0) and broadcast (.255) for IPv4 /30../24.
				// Deduplicate in addTarget before enforcing MaxTargets.
				cur := prefix.Addr().Next()
				for i := 1; i < total-1; i++ {
					if err := addTarget(cur.String()); err != nil {
						return nil, err
					}
					cur = cur.Next()
				}
			} else {
				cur := prefix.Addr()
				for range total {
					if err := addTarget(cur.String()); err != nil {
						return nil, err
					}
					cur = cur.Next()
				}
			}
			continue
		}

		if addr, err := netip.ParseAddr(tok); err == nil {
			if err := addTarget(addr.String()); err != nil {
				return nil, err
			}
			continue
		}

		if len(tok) > 253 || !hostnameRe.MatchString(tok) {
			return nil, fmt.Errorf("invalid target hostname or address %q", tok)
		}
		if err := addTarget(tok); err != nil {
			return nil, err
		}
	}

	return out, nil
}

func normalizePorts(in []int) ([]int, bool, error) {
	customPorts := len(in) > 0
	src := in
	if !customPorts {
		src = DefaultPorts()
	}
	seen := make(map[int]bool, len(src))
	out := make([]int, 0, len(src))
	for _, p := range src {
		if p < 1 || p > 65535 {
			return nil, customPorts, fmt.Errorf("invalid port %d (must be 1..65535)", p)
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
		if len(out) > MaxPorts {
			return nil, customPorts, fmt.Errorf("port count exceeds maximum of %d", MaxPorts)
		}
	}
	sort.Ints(out)
	return out, customPorts, nil
}

type discoveredHost struct {
	result   domain.DiscoveryHostResult
	realm    string
	httpPort int
}

// Scan probes the requested targets and TCP ports concurrently using the default
// SSRF-safe, concurrency-bounded Scanner.
func Scan(ctx context.Context, req ScanRequest) (domain.DiscoveryRun, error) {
	return defaultScanner.Scan(ctx, req)
}

// Scan probes the requested targets and TCP ports concurrently under s.policy,
// enforcing bounded global scan concurrency and hard scan/probe timeout caps.
func (s *Scanner) Scan(ctx context.Context, req ScanRequest) (domain.DiscoveryRun, error) {
	started := s.clk.Now().UTC()

	targets, err := ExpandTargets(req.Targets)
	if err != nil {
		return domain.DiscoveryRun{}, err
	}
	ports, customPorts, err := normalizePorts(req.Ports)
	if err != nil {
		return domain.DiscoveryRun{}, err
	}

	effectivePolicy, err := s.effectivePolicy(req)
	if err != nil {
		return domain.DiscoveryRun{}, err
	}

	// Pre-validate literal IP targets against effectivePolicy before acquiring scan slots.
	for _, tgt := range targets {
		if addr, parseErr := netip.ParseAddr(tgt); parseErr == nil {
			if polErr := effectivePolicy.ValidateIP(addr); polErr != nil {
				return domain.DiscoveryRun{}, fmt.Errorf("target %q blocked: %w", tgt, polErr)
			}
		}
	}

	// Acquire bounded scan concurrency semaphore (fail fast when saturated).
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		return domain.DiscoveryRun{}, ErrScanConcurrencyLimit
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if timeout > s.maxProbeTimeout {
		timeout = s.maxProbeTimeout
	}
	effectivePolicy.DialTimeout = timeout

	scanTimeout := s.maxScanTimeout
	if req.MaxDuration > 0 && req.MaxDuration < scanTimeout {
		scanTimeout = req.MaxDuration
	}
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()

	safeDialer := netguard.NewSafeDialer(effectivePolicy)
	httpClient := netguard.NewHTTPClient(effectivePolicy, timeout, false)
	defer httpClient.CloseIdleConnections()

	// Bounded worker pool across (target, port) probes.
	type probeJob struct {
		targetIdx int
		target    string
		port      int
	}
	jobs := make(chan probeJob)
	openByTarget := make([][]int, len(targets))
	var (
		openMu     sync.Mutex
		blockedErr error
		blockedMu  sync.Mutex
	)
	recordBlocked := func(err error) {
		blockedMu.Lock()
		if blockedErr == nil {
			blockedErr = err
		}
		blockedMu.Unlock()
		cancel()
	}

	workers := maxConcurrency
	totalProbes := len(targets) * len(ports)
	if totalProbes < workers {
		workers = totalProbes
	}
	if workers < 1 {
		workers = 1
	}

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Go(func() {
			for job := range jobs {
				if scanCtx.Err() != nil {
					return
				}
				probeCtx, probeCancel := context.WithTimeout(scanCtx, timeout)
				conn, dialErr := safeDialer.DialContext(probeCtx, "tcp", net.JoinHostPort(job.target, strconv.Itoa(job.port)))
				probeCancel()
				if dialErr == nil {
					_ = conn.Close()
					openMu.Lock()
					openByTarget[job.targetIdx] = append(openByTarget[job.targetIdx], job.port)
					openMu.Unlock()
				} else if errors.Is(dialErr, netguard.ErrBlockedAddress) {
					recordBlocked(fmt.Errorf("target %q blocked: %w", job.target, dialErr))
					return
				}
			}
		})
	}

enqueue:
	for idx, tgt := range targets {
		for _, port := range ports {
			select {
			case <-scanCtx.Done():
				break enqueue
			case jobs <- probeJob{targetIdx: idx, target: tgt, port: port}:
			}
		}
	}
	close(jobs)
	wg.Wait()

	blockedMu.Lock()
	bErr := blockedErr
	blockedMu.Unlock()
	if bErr != nil {
		return domain.DiscoveryRun{}, bErr
	}
	if err := scanCtx.Err(); err != nil {
		return domain.DiscoveryRun{}, err
	}

	// Post-process discovered hosts: HTTP title/Server banner probe + rule matching.
	compiledRules := compileDiscoveryRules(req.Rules)
	discovered := make([]discoveredHost, 0)
	var discMu sync.Mutex
	sem := make(chan struct{}, maxConcurrency)

	for idx, openPorts := range openByTarget {
		if len(openPorts) == 0 {
			continue
		}
		sort.Ints(openPorts)
		target := targets[idx]

		wg.Add(1)
		sem <- struct{}{}
		go func(tgt string, open []int) {
			defer wg.Done()
			defer func() { <-sem }()

			title, banner, httpPort := probeHostHTTP(scanCtx, httpClient, effectivePolicy, tgt, open, customPorts)
			hostName := resolveHostname(scanCtx, tgt)

			res := domain.DiscoveryHostResult{
				Address:   tgt,
				Hostname:  hostName,
				OpenPorts: open,
				HTTPTitle: title,
			}
			realm := applyCompiledRules(&res, banner, compiledRules)

			discMu.Lock()
			discovered = append(discovered, discoveredHost{result: res, realm: realm, httpPort: httpPort})
			discMu.Unlock()
		}(target, openPorts)
	}
	wg.Wait()

	if err := scanCtx.Err(); err != nil {
		return domain.DiscoveryRun{}, err
	}

	sort.Slice(discovered, func(i, j int) bool {
		if discovered[i].result.Address != discovered[j].result.Address {
			return discovered[i].result.Address < discovered[j].result.Address
		}
		return discovered[i].result.Hostname < discovered[j].result.Hostname
	})

	results := make([]domain.DiscoveryHostResult, len(discovered))
	for i, d := range discovered {
		results[i] = d.result
	}

	completed := s.clk.Now().UTC()
	return domain.DiscoveryRun{
		ID:           uuid.New().String(),
		Targets:      req.Targets,
		Ports:        ports,
		TriggeredBy:  req.TriggeredBy,
		StartedAt:    started,
		CompletedAt:  completed,
		HostsFound:   len(results),
		Results:      results,
		GeneratedCfg: renderNagiosCfg(req.Targets, discovered, req.OmitDefaults),
	}, nil
}

func prefixPermittedByPolicy(base netguard.Policy, reqPfx netip.Prefix) bool {
	return base.AllowsPrefix(reqPfx) == nil
}

func (s *Scanner) effectivePolicy(req ScanRequest) (netguard.Policy, error) {
	p := s.policy
	if len(p.AllowedCIDRs) > 0 {
		p.AllowedCIDRs = append([]netip.Prefix(nil), p.AllowedCIDRs...)
	}
	if len(p.DeniedCIDRs) > 0 {
		p.DeniedCIDRs = append([]netip.Prefix(nil), p.DeniedCIDRs...)
	}
	if len(req.AllowedCIDRs) > 0 {
		parsed, err := netguard.ParseCIDRs(strings.Join(req.AllowedCIDRs, ","))
		if err != nil {
			return p, fmt.Errorf("invalid allowed_cidrs: %w", err)
		}
		narrowed := make([]netip.Prefix, 0, len(parsed))
		for _, pfx := range parsed {
			norm := pfx.Masked()
			if a := norm.Addr().WithZone(""); a.Is4In6() {
				bits := max(norm.Bits()-96, 0)
				norm = netip.PrefixFrom(a.Unmap(), bits).Masked()
			}
			if !prefixPermittedByPolicy(s.policy, norm) {
				return p, fmt.Errorf("allowed_cidr %q exceeds scanner policy: %w", norm, netguard.ErrBlockedAddress)
			}
			narrowed = append(narrowed, norm)
		}
		// Narrow strictly: never allow ScanRequest.AllowedCIDRs to widen s.policy.
		p.AllowLoopback = false
		p.AllowPrivate = false
		p.AllowLinkLocal = false
		p.AllowedCIDRs = narrowed
	}
	return p, nil
}

func shouldProbeHTTP(port int, customPorts bool) bool {
	if httpLikePorts[port] {
		return true
	}
	if customPorts && !nonHTTPPorts[port] {
		return true
	}
	return false
}

func probeHostHTTP(ctx context.Context, client *http.Client, policy netguard.Policy, target string, openPorts []int, customPorts bool) (httpTitle string, banner string, httpPort int) {
	var fallbackServer string
	var fallbackPort int
	var bannerParts []string

	for _, port := range openPorts {
		if !shouldProbeHTTP(port, customPorts) {
			continue
		}
		title, server, ok := fetchHTTPMetadata(ctx, client, policy, target, port)
		if ok && fallbackPort == 0 {
			fallbackPort = port
		}
		if title != "" {
			bannerParts = append(bannerParts, title)
			if httpTitle == "" {
				httpTitle = title
				httpPort = port
			}
		}
		if server != "" {
			bannerParts = append(bannerParts, server)
			if fallbackServer == "" {
				fallbackServer = server
				if fallbackPort == 0 {
					fallbackPort = port
				}
			}
		}
	}
	if httpTitle == "" {
		httpTitle = fallbackServer
	}
	if httpPort == 0 {
		httpPort = fallbackPort
	}
	return httpTitle, strings.Join(bannerParts, " "), httpPort
}

func fetchHTTPMetadata(ctx context.Context, client *http.Client, policy netguard.Policy, host string, port int) (title string, server string, ok bool) {
	reqURL := fmt.Sprintf("http://%s/", net.JoinHostPort(host, strconv.Itoa(port)))
	if _, err := policy.ValidateURL(reqURL); err != nil {
		return "", "", false
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", "", false
	}
	httpReq.Header.Set("User-Agent", "Shinken-Go-Discovery/2.0")

	resp, err := client.Do(httpReq)
	if err != nil {
		return "", "", false
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10)) //nolint:errcheck // best-effort HTTP response drain for keep-alive reuse
		_ = resp.Body.Close()
	}()

	server = cleanDisplayText(textenc.SanitizeUTF8(resp.Header.Get("Server")), 120)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil && len(body) == 0 {
		return "", server, true
	}
	decodedBody := textenc.DecodeHTTPBody(body, resp.Header.Get("Content-Type"))
	if m := titleTagRe.FindStringSubmatch(decodedBody); len(m) == 2 {
		rawTitle := html.UnescapeString(m[1])
		title = cleanDisplayText(rawTitle, 120)
	}
	return title, server, true
}

func resolveHostname(ctx context.Context, target string) string {
	// If target is already a hostname, sanitize and use it directly.
	if _, err := netip.ParseAddr(target); err != nil {
		return sanitizeHostName(target)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	names, err := (&net.Resolver{}).LookupAddr(lookupCtx, target)
	if err == nil && len(names) > 0 {
		clean := sanitizeHostName(strings.TrimSuffix(names[0], "."))
		if clean != "" {
			return clean
		}
	}
	return "host-" + hostAddrReplacer.Replace(target)
}

type compiledDiscoveryRule struct {
	rule        domain.DiscoveryRule
	bannerLower string
	bannerRe    *regexp.Regexp
	portsRe     *regexp.Regexp
}

func compileDiscoveryRules(rules []domain.DiscoveryRule) []compiledDiscoveryRule {
	if len(rules) == 0 {
		return nil
	}
	compiled := make([]compiledDiscoveryRule, 0, len(rules))
	for _, rule := range rules {
		wantBanner := strings.TrimSpace(rule.MatchesBanner)
		wantOS := strings.TrimSpace(rule.OS)
		if len(rule.MatchesPorts) == 0 && rule.PortsPattern == "" && rule.NotOS == "" && wantBanner == "" && wantOS == "" && rule.IsUp == nil && strings.TrimSpace(rule.CreationType) == "" {
			continue
		}
		cr := compiledDiscoveryRule{
			rule:        rule,
			bannerLower: strings.ToLower(wantBanner),
		}
		if wantBanner != "" && len(wantBanner) <= maxBannerPatternLen {
			if re, err := regexp.Compile("(?i)" + wantBanner); err == nil {
				cr.bannerRe = re
			}
		}
		if rule.PortsPattern != "" {
			re, err := regexp.Compile(rule.PortsPattern)
			if err != nil {
				continue // refused by the configuration
			}
			cr.portsRe = re
		}
		compiled = append(compiled, cr)
	}
	return compiled
}

func detectOSHeuristic(openPorts []int, banner string) string {
	lb := strings.ToLower(banner)
	switch {
	case strings.Contains(lb, "windows") || strings.Contains(lb, "iis") || strings.Contains(lb, "microsoft"):
		return "windows"
	case strings.Contains(lb, "ubuntu") || strings.Contains(lb, "debian") || strings.Contains(lb, "centos") ||
		strings.Contains(lb, "rhel") || strings.Contains(lb, "openssh") || strings.Contains(lb, "linux") ||
		strings.Contains(lb, "nginx") || strings.Contains(lb, "apache"):
		return "linux"
	case strings.Contains(lb, "freebsd") || strings.Contains(lb, "openbsd"):
		return "bsd"
	}
	has := func(p int) bool {
		return slices.Contains(openPorts, p)
	}
	if has(3389) || has(445) || has(1433) {
		return "windows"
	}
	if has(22) {
		return "linux"
	}
	if has(161) {
		return "network"
	}
	return ""
}

func applyRules(res *domain.DiscoveryHostResult, banner string, rules []domain.DiscoveryRule) string {
	return applyCompiledRules(res, banner, compileDiscoveryRules(rules))
}

func applyCompiledRules(res *domain.DiscoveryHostResult, banner string, rules []compiledDiscoveryRule) string {
	openSet := make(map[int]bool, len(res.OpenPorts))
	for _, p := range res.OpenPorts {
		openSet[p] = true
	}

	var bannerLower string
	if banner != "" {
		bannerLower = strings.ToLower(banner)
	}
	detectedOS := detectOSHeuristic(res.OpenPorts, banner)
	isUp := len(res.OpenPorts) > 0

	seenRules := make(map[string]bool)
	seenGroups := make(map[string]bool)
	seenSvcs := make(map[string]bool)
	var realm string

	for _, cr := range rules {
		rule := cr.rule
		if rule.IsUp != nil && *rule.IsUp != isUp {
			continue
		}
		if rule.OS != "" {
			wantOS := strings.ToLower(strings.TrimSpace(rule.OS))
			if detectedOS == "" || !strings.Contains(detectedOS, wantOS) {
				continue
			}
		}
		if not := strings.ToLower(strings.TrimSpace(rule.NotOS)); not != "" && strings.Contains(detectedOS, not) {
			continue
		}
		if cr.portsRe != nil && !slices.ContainsFunc(res.OpenPorts, func(p int) bool { return cr.portsRe.MatchString(strconv.Itoa(p)) }) {
			continue
		}
		if len(rule.MatchesPorts) > 0 {
			portMatched := false
			for _, p := range rule.MatchesPorts {
				if openSet[p] {
					portMatched = true
					break
				}
			}
			if !portMatched {
				continue
			}
		}
		if cr.bannerLower != "" {
			if !strings.Contains(bannerLower, cr.bannerLower) && (cr.bannerRe == nil || !cr.bannerRe.MatchString(banner)) {
				continue
			}
		}

		if rule.Name != "" && !seenRules[rule.Name] {
			seenRules[rule.Name] = true
			res.MatchedRules = append(res.MatchedRules, rule.Name)
		}
		if strings.EqualFold(rule.CreationType, "service") {
			for _, svc := range rule.AddServices {
				svc = cleanDisplayText(svc, 80)
				if svc != "" && !seenSvcs[svc] {
					seenSvcs[svc] = true
					res.SuggestedService = append(res.SuggestedService, svc)
				}
			}
			continue
		}
		if rule.HostTemplate != "" && res.HostTemplate == "" {
			res.HostTemplate = rule.HostTemplate
		}
		if len(rule.UseTemplates) > 0 && res.HostTemplate == "" {
			var tpls []string
			for _, tpl := range rule.UseTemplates {
				ct := cleanDisplayText(tpl, 80)
				if ct != "" {
					tpls = append(tpls, ct)
				}
			}
			if len(tpls) > 0 {
				res.HostTemplate = strings.Join(tpls, ",")
			}
		}
		for _, g := range rule.AddHostGroups {
			g = cleanDisplayText(g, 80)
			if g != "" && !seenGroups[g] {
				seenGroups[g] = true
				res.SuggestedGroups = append(res.SuggestedGroups, g)
			}
		}
		for _, svc := range rule.AddServices {
			svc = cleanDisplayText(svc, 80)
			if svc != "" && !seenSvcs[svc] {
				seenSvcs[svc] = true
				res.SuggestedService = append(res.SuggestedService, svc)
			}
		}
		if rule.Realm != "" && realm == "" {
			realm = cleanDisplayText(rule.Realm, 80)
		}
	}

	if res.HostTemplate == "" {
		res.HostTemplate = "generic-host"
	}
	if len(res.SuggestedService) == 0 {
		for _, p := range res.OpenPorts {
			svc := defaultServiceName(p)
			if !seenSvcs[svc] {
				seenSvcs[svc] = true
				res.SuggestedService = append(res.SuggestedService, svc)
			}
		}
	}
	return realm
}

func defaultServiceName(port int) string {
	switch port {
	case 22:
		return "SSH"
	case 80:
		return "HTTP"
	case 443:
		return "HTTPS"
	case 5432:
		return "PostgreSQL"
	case 6379:
		return "Redis"
	default:
		return fmt.Sprintf("TCP-%d", port)
	}
}

func renderNagiosCfg(targets string, hosts []discoveredHost, omitDefaults bool) string {
	var sb strings.Builder
	sb.WriteString("# Generated by Shinken-Go Network Discovery\n")
	fmt.Fprintf(&sb, "# Targets: %s\n", sanitizeCfgValue(targets, 200))
	fmt.Fprintf(&sb, "# Discovered hosts: %d\n\n", len(hosts))

	if len(hosts) == 0 {
		return sb.String()
	}

	// Collect referenced realms, hostgroups, templates, and commands so the
	// generated .cfg is self-contained and validates cleanly in config.ValidateText.
	realmSet := make(map[string]bool)
	groupSet := make(map[string]bool)
	hostTplSet := make(map[string]bool)
	cmdSet := make(map[string]bool)
	usedHostNames := make(map[string]bool, len(hosts))
	hasServices := false

	type preparedService struct {
		desc    string
		cmdCall string
	}
	type preparedHost struct {
		tpl      string
		hostName string
		alias    string
		address  string
		groups   []string
		realm    string
		hostCmd  string
		services []preparedService
	}

	prepared := make([]preparedHost, 0, len(hosts))
	for _, item := range hosts {
		h := item.result
		tpl := sanitizeCfgValue(h.HostTemplate, 80)
		if tpl == "" {
			tpl = "generic-host"
		}
		for part := range strings.SplitSeq(tpl, ",") {
			if pt := strings.TrimSpace(part); pt != "" {
				hostTplSet[pt] = true
			}
		}

		ipSuffix := hostAddrReplacer.Replace(h.Address)
		hostName := sanitizeHostName(h.Hostname)
		if hostName == "" {
			hostName = "host-" + ipSuffix
		}
		if usedHostNames[hostName] {
			candidate := hostName + "-" + ipSuffix
			if !usedHostNames[candidate] {
				hostName = candidate
			} else {
				for n := 2; ; n++ {
					cand := fmt.Sprintf("%s-%d", candidate, n)
					if !usedHostNames[cand] {
						hostName = cand
						break
					}
				}
			}
		}
		usedHostNames[hostName] = true
		alias := sanitizeCfgValue(h.HTTPTitle, 120)
		if alias == "" {
			alias = fmt.Sprintf("Discovered host %s", h.Address)
		}
		groups := make([]string, 0, len(h.SuggestedGroups))
		for _, g := range h.SuggestedGroups {
			sg := sanitizeCfgValue(g, 80)
			if sg != "" {
				groupSet[sg] = true
				groups = append(groups, sg)
			}
		}
		realm := sanitizeCfgValue(item.realm, 80)
		if realm != "" && !strings.EqualFold(realm, "All") {
			realmSet[realm] = true
		}

		hostCmd := "check_host_alive!80"
		if len(h.OpenPorts) > 0 {
			hostCmd = fmt.Sprintf("check_host_alive!%d", h.OpenPorts[0])
		}
		cmdSet["check_host_alive"] = true

		var svcs []preparedService
		seenSvcDesc := make(map[string]bool, len(h.SuggestedService))
		for _, svc := range h.SuggestedService {
			svcName := sanitizeCfgValue(svc, 80)
			if svcName == "" || seenSvcDesc[svcName] {
				continue
			}
			seenSvcDesc[svcName] = true
			hasServices = true
			cmdCall := SuggestCheckCommand(svcName, h.OpenPorts, item.httpPort)
			cmdName := cmdCall
			if bang := strings.IndexByte(cmdCall, '!'); bang > 0 {
				cmdName = cmdCall[:bang]
			}
			cmdSet[cmdName] = true
			svcs = append(svcs, preparedService{desc: svcName, cmdCall: cmdCall})
		}

		prepared = append(prepared, preparedHost{
			tpl:      tpl,
			hostName: hostName,
			alias:    alias,
			address:  h.Address,
			groups:   groups,
			realm:    realm,
			hostCmd:  hostCmd,
			services: svcs,
		})
	}

	if !omitDefaults {
		sb.WriteString("define timeperiod {\n")
		sb.WriteString("    timeperiod_name 24x7\n")
		sb.WriteString("    alias           24 Hours A Day, 7 Days A Week\n")
		sb.WriteString("    sunday          00:00-24:00\n")
		sb.WriteString("    monday          00:00-24:00\n")
		sb.WriteString("    tuesday         00:00-24:00\n")
		sb.WriteString("    wednesday       00:00-24:00\n")
		sb.WriteString("    thursday        00:00-24:00\n")
		sb.WriteString("    friday          00:00-24:00\n")
		sb.WriteString("    saturday        00:00-24:00\n")
		sb.WriteString("}\n\n")
	}

	for _, r := range sortedKeys(realmSet) {
		sb.WriteString("define realm {\n")
		fmt.Fprintf(&sb, "    realm_name %s\n", r)
		sb.WriteString("}\n\n")
	}

	for _, g := range sortedKeys(groupSet) {
		sb.WriteString("define hostgroup {\n")
		fmt.Fprintf(&sb, "    hostgroup_name %s\n", g)
		fmt.Fprintf(&sb, "    alias          %s\n", g)
		sb.WriteString("}\n\n")
	}

	baseCommands := map[string]bool{
		"check_host_alive": true,
		"check_http_url":   true,
		"check_dummy":      true,
	}
	for _, cmd := range sortedKeys(cmdSet) {
		if omitDefaults && baseCommands[cmd] {
			continue
		}
		sb.WriteString("define command {\n")
		fmt.Fprintf(&sb, "    command_name %s\n", cmd)
		fmt.Fprintf(&sb, "    command_line %s\n", CommandLineFor(cmd))
		sb.WriteString("}\n\n")
	}

	for _, tpl := range sortedKeys(hostTplSet) {
		if omitDefaults && tpl == "generic-host" {
			continue
		}
		sb.WriteString("define host {\n")
		fmt.Fprintf(&sb, "    name               %s\n", tpl)
		sb.WriteString("    register           0\n")
		sb.WriteString("    check_interval     30s\n")
		sb.WriteString("    retry_interval     10\n")
		sb.WriteString("    max_check_attempts 3\n")
		sb.WriteString("}\n\n")
	}

	if hasServices && !omitDefaults {
		sb.WriteString("define service {\n")
		sb.WriteString("    name               generic-service\n")
		sb.WriteString("    register           0\n")
		sb.WriteString("    check_interval     30s\n")
		sb.WriteString("    retry_interval     10\n")
		sb.WriteString("    max_check_attempts 3\n")
		sb.WriteString("}\n\n")
	}

	for _, h := range prepared {
		sb.WriteString("define host {\n")
		fmt.Fprintf(&sb, "    use             %s\n", h.tpl)
		fmt.Fprintf(&sb, "    host_name       %s\n", h.hostName)
		fmt.Fprintf(&sb, "    alias           %s\n", h.alias)
		fmt.Fprintf(&sb, "    address         %s\n", h.address)
		if len(h.groups) > 0 {
			fmt.Fprintf(&sb, "    hostgroups      %s\n", strings.Join(h.groups, ","))
		}
		if h.realm != "" {
			fmt.Fprintf(&sb, "    realm           %s\n", h.realm)
		}
		fmt.Fprintf(&sb, "    check_command   %s\n", h.hostCmd)
		sb.WriteString("}\n\n")

		for _, svc := range h.services {
			sb.WriteString("define service {\n")
			sb.WriteString("    use                 generic-service\n")
			fmt.Fprintf(&sb, "    host_name           %s\n", h.hostName)
			fmt.Fprintf(&sb, "    service_description %s\n", svc.desc)
			fmt.Fprintf(&sb, "    check_command       %s\n", svc.cmdCall)
			sb.WriteString("}\n\n")
		}
	}

	return sb.String()
}

// CommandLineFor returns the command line of a command that SuggestCheckCommand names.
func CommandLineFor(cmd string) string {
	switch cmd {
	case "check_http_url":
		return "builtin://check_http -u $ARG1$ -e $ARG2$ -w 1.0 -c 3.0"
	case "check_https_url":
		return "builtin://check_http -S -u $ARG1$ -e $ARG2$ -w 1.0 -c 3.0"
	case "check_tls":
		return "builtin://check_tls -H $HOSTADDRESS$ -p $ARG1$ -w 30 -c 7"
	case "check_dummy":
		return "builtin://check_dummy $ARG1$ $ARG2$"
	default:
		return "builtin://check_tcp -H $HOSTADDRESS$ -p $ARG1$"
	}
}

func findTLSPort(openPorts []int) int {
	tlsPorts := []int{443, 8443, 6443, 9443, 10250, 465, 993, 995}
	for _, want := range tlsPorts {
		for _, p := range openPorts {
			if p == want {
				return p
			}
		}
	}
	return 443
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SuggestCheckCommand chooses a check for a service from its name and the open ports of its host.
func SuggestCheckCommand(svcName string, openPorts []int, httpPort int) string {
	lower := strings.ToLower(svcName)
	switch {
	case strings.Contains(lower, "tls certificate") || strings.Contains(lower, "tls"):
		return fmt.Sprintf("check_tls!%d", findTLSPort(openPorts))
	case strings.Contains(lower, "https"):
		return fmt.Sprintf("check_https_url!https://$HOSTADDRESS$:%d/!200", findTLSPort(openPorts))
	case strings.Contains(lower, "http") || strings.Contains(lower, "web"):
		if httpPort > 0 {
			return fmt.Sprintf("check_http_url!http://$HOSTADDRESS$:%d/!200", httpPort)
		}
		for _, p := range openPorts {
			if httpLikePorts[p] || !nonHTTPPorts[p] {
				return fmt.Sprintf("check_http_url!http://$HOSTADDRESS$:%d/!200", p)
			}
		}
		return "check_http_url!http://$HOSTADDRESS$:80/!200"
	case strings.Contains(lower, "ssh"):
		return "check_tcp!22"
	case strings.Contains(lower, "postgres"):
		return "check_tcp!5432"
	case strings.Contains(lower, "redis"):
		return "check_tcp!6379"
	case strings.HasPrefix(lower, "tcp-"):
		if p, err := strconv.Atoi(strings.TrimPrefix(lower, "tcp-")); err == nil && p > 0 {
			return fmt.Sprintf("check_tcp!%d", p)
		}
	}
	if len(openPorts) > 0 {
		return fmt.Sprintf("check_tcp!%d", openPorts[0])
	}
	return "check_dummy!0!OK"
}

func sanitizeHostName(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func cleanDisplayText(s string, maxLen int) string {
	s = whitespaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
	// Strip characters that carry syntactic meaning in Nagios .cfg files
	// (comments, blocks, newlines, and backslash line continuations).
	s = strings.TrimSpace(cfgTextReplacer.Replace(s))
	if maxLen > 0 && len(s) > maxLen {
		cut := maxLen
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}

func sanitizeCfgValue(s string, maxLen int) string {
	cleaned := cleanDisplayText(s, maxLen)
	// Escape '$' as '$$' after truncation so a pair is never split across maxLen.
	return strings.ReplaceAll(cleaned, "$", "$$")
}
