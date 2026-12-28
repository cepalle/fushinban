// SPDX-License-Identifier: AGPL-3.0-or-later

package discovery

import (
	"context"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	// MaxTargets caps expanded target addresses per discovery scan.
	MaxTargets = 256
	// MaxPorts caps probed TCP ports per discovery scan.
	MaxPorts = 32
	// DefaultTimeout is the per-probe TCP/HTTP dial timeout when ScanRequest.Timeout <= 0.
	DefaultTimeout = 500 * time.Millisecond
	// maxConcurrency bounds concurrent host/port network probes.
	maxConcurrency = 32
	// maxHTTPBodyBytes bounds HTTP body reads when extracting <title>.
	maxHTTPBodyBytes = 64 * 1024
)

// DefaultPorts is used when ScanRequest.Ports is empty.
var DefaultPorts = []int{22, 80, 443, 5432, 6379, 8090}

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
		9092:  true,
		27017: true,
	}
	titleTagRe   = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	whitespaceRe = regexp.MustCompile(`\s+`)
	hostnameRe   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,252}$`)
)

// ScanRequest configures a network discovery scan.
type ScanRequest struct {
	Targets     string                 `json:"targets"`
	Ports       []int                  `json:"ports,omitempty"`
	Timeout     time.Duration          `json:"timeout,omitempty"`
	Rules       []domain.DiscoveryRule `json:"rules,omitempty"`
	TriggeredBy string                 `json:"triggered_by,omitempty"`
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
				if len(out)+(total-2) > MaxTargets {
					return nil, fmt.Errorf("target count exceeds maximum of %d", MaxTargets)
				}
				cur := prefix.Addr().Next()
				for i := 1; i < total-1; i++ {
					if err := addTarget(cur.String()); err != nil {
						return nil, err
					}
					cur = cur.Next()
				}
			} else {
				if len(out)+total > MaxTargets {
					return nil, fmt.Errorf("target count exceeds maximum of %d", MaxTargets)
				}
				cur := prefix.Addr()
				for i := 0; i < total; i++ {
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

		if !hostnameRe.MatchString(tok) {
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
		src = DefaultPorts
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

// Scan probes the requested targets and TCP ports concurrently, grabs HTTP titles/banners,
// evaluates DiscoveryRules, and renders valid Nagios/Shinken .cfg definitions.
func Scan(ctx context.Context, req ScanRequest) (domain.DiscoveryRun, error) {
	started := time.Now().UTC()

	targets, err := ExpandTargets(req.Targets)
	if err != nil {
		return domain.DiscoveryRun{}, err
	}
	ports, customPorts, err := normalizePorts(req.Ports)
	if err != nil {
		return domain.DiscoveryRun{}, err
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	// Bounded worker pool across (target, port) probes.
	type probeJob struct {
		targetIdx int
		target    string
		port      int
	}
	jobs := make(chan probeJob)
	openByTarget := make([][]int, len(targets))
	var openMu sync.Mutex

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
		wg.Add(1)
		go func() {
			defer wg.Done()
			dialer := net.Dialer{Timeout: timeout}
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				conn, dialErr := dialer.DialContext(ctx, "tcp", net.JoinHostPort(job.target, strconv.Itoa(job.port)))
				if dialErr == nil {
					_ = conn.Close()
					openMu.Lock()
					openByTarget[job.targetIdx] = append(openByTarget[job.targetIdx], job.port)
					openMu.Unlock()
				}
			}
		}()
	}

enqueue:
	for idx, tgt := range targets {
		for _, port := range ports {
			select {
			case <-ctx.Done():
				break enqueue
			case jobs <- probeJob{targetIdx: idx, target: tgt, port: port}:
			}
		}
	}
	close(jobs)
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return domain.DiscoveryRun{}, err
	}

	// Post-process discovered hosts: HTTP title/Server banner probe + rule matching.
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

			title, banner, httpPort := probeHostHTTP(ctx, tgt, open, customPorts, timeout)
			hostName := resolveHostname(ctx, tgt)

			res := domain.DiscoveryHostResult{
				Address:   tgt,
				Hostname:  hostName,
				OpenPorts: open,
				HTTPTitle: title,
			}
			realm := applyRules(&res, banner, req.Rules)

			discMu.Lock()
			discovered = append(discovered, discoveredHost{result: res, realm: realm, httpPort: httpPort})
			discMu.Unlock()
		}(target, openPorts)
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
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

	completed := time.Now().UTC()
	return domain.DiscoveryRun{
		ID:           uuid.NewString(),
		Targets:      req.Targets,
		Ports:        ports,
		TriggeredBy:  req.TriggeredBy,
		StartedAt:    started,
		CompletedAt:  completed,
		HostsFound:   len(results),
		Results:      results,
		GeneratedCfg: renderNagiosCfg(req.Targets, discovered),
	}, nil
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

func probeHostHTTP(ctx context.Context, target string, openPorts []int, customPorts bool, timeout time.Duration) (httpTitle string, banner string, httpPort int) {
	var fallbackServer string
	var fallbackPort int
	var bannerParts []string

	for _, port := range openPorts {
		if !shouldProbeHTTP(port, customPorts) {
			continue
		}
		title, server, ok := fetchHTTPMetadata(ctx, target, port, timeout)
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

func fetchHTTPMetadata(ctx context.Context, host string, port int, timeout time.Duration) (title string, server string, ok bool) {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: (&net.Dialer{
			Timeout: timeout,
		}).DialContext,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 2 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}

	reqURL := fmt.Sprintf("http://%s/", net.JoinHostPort(host, strconv.Itoa(port)))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", "", false
	}
	httpReq.Header.Set("User-Agent", "Shinken-Go-Discovery/2.0")

	resp, err := client.Do(httpReq)
	if err != nil {
		return "", "", false
	}
	defer resp.Body.Close()

	server = sanitizeCfgValue(resp.Header.Get("Server"), 120)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHTTPBodyBytes))
	if err != nil && len(body) == 0 {
		return "", server, true
	}
	if m := titleTagRe.FindSubmatch(body); len(m) == 2 {
		rawTitle := html.UnescapeString(string(m[1]))
		title = sanitizeCfgValue(rawTitle, 120)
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
	replacer := strings.NewReplacer(".", "-", ":", "-")
	return "host-" + replacer.Replace(target)
}

func applyRules(res *domain.DiscoveryHostResult, banner string, rules []domain.DiscoveryRule) string {
	openSet := make(map[int]bool, len(res.OpenPorts))
	for _, p := range res.OpenPorts {
		openSet[p] = true
	}
	lowerBanner := strings.ToLower(banner)

	seenRules := make(map[string]bool)
	seenGroups := make(map[string]bool)
	seenSvcs := make(map[string]bool)
	var realm string

	for _, rule := range rules {
		if len(rule.MatchesPorts) == 0 && strings.TrimSpace(rule.MatchesBanner) == "" {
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
		if wantBanner := strings.TrimSpace(rule.MatchesBanner); wantBanner != "" {
			if !strings.Contains(lowerBanner, strings.ToLower(wantBanner)) {
				continue
			}
		}

		if rule.Name != "" && !seenRules[rule.Name] {
			seenRules[rule.Name] = true
			res.MatchedRules = append(res.MatchedRules, rule.Name)
		}
		if rule.HostTemplate != "" && res.HostTemplate == "" {
			res.HostTemplate = rule.HostTemplate
		}
		for _, g := range rule.AddHostGroups {
			g = sanitizeCfgValue(g, 80)
			if g != "" && !seenGroups[g] {
				seenGroups[g] = true
				res.SuggestedGroups = append(res.SuggestedGroups, g)
			}
		}
		for _, svc := range rule.AddServices {
			svc = sanitizeCfgValue(svc, 80)
			if svc != "" && !seenSvcs[svc] {
				seenSvcs[svc] = true
				res.SuggestedService = append(res.SuggestedService, svc)
			}
		}
		if rule.Realm != "" && realm == "" {
			realm = sanitizeCfgValue(rule.Realm, 80)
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

func renderNagiosCfg(targets string, hosts []discoveredHost) string {
	var sb strings.Builder
	sb.WriteString("# Generated by Shinken-Go Network Discovery\n")
	sb.WriteString(fmt.Sprintf("# Targets: %s\n", sanitizeCfgValue(targets, 200)))
	sb.WriteString(fmt.Sprintf("# Discovered hosts: %d\n\n", len(hosts)))

	if len(hosts) == 0 {
		return sb.String()
	}

	// Collect referenced realms, hostgroups, templates, and commands so the
	// generated .cfg is self-contained and validates cleanly in config.ValidateText.
	realmSet := make(map[string]bool)
	groupSet := make(map[string]bool)
	hostTplSet := make(map[string]bool)
	cmdSet := make(map[string]bool)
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
		hostTplSet[tpl] = true

		hostName := sanitizeHostName(h.Hostname)
		if hostName == "" {
			hostName = "host-" + strings.NewReplacer(".", "-", ":", "-").Replace(h.Address)
		}
		alias := sanitizeCfgValue(h.HTTPTitle, 120)
		if alias == "" {
			alias = fmt.Sprintf("Discovered host %s", h.Address)
		}
		for _, g := range h.SuggestedGroups {
			groupSet[g] = true
		}
		if item.realm != "" && !strings.EqualFold(item.realm, "All") {
			realmSet[item.realm] = true
		}

		hostCmd := "check_host_alive!80"
		if len(h.OpenPorts) > 0 {
			hostCmd = fmt.Sprintf("check_host_alive!%d", h.OpenPorts[0])
		}
		cmdSet["check_host_alive"] = true

		var svcs []preparedService
		for _, svc := range h.SuggestedService {
			svcName := sanitizeCfgValue(svc, 80)
			if svcName == "" {
				continue
			}
			hasServices = true
			cmdCall := suggestCheckCommand(svcName, h.OpenPorts, item.httpPort)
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
			groups:   h.SuggestedGroups,
			realm:    item.realm,
			hostCmd:  hostCmd,
			services: svcs,
		})
	}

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

	for _, r := range sortedKeys(realmSet) {
		sb.WriteString("define realm {\n")
		sb.WriteString(fmt.Sprintf("    realm_name %s\n", r))
		sb.WriteString("}\n\n")
	}

	for _, g := range sortedKeys(groupSet) {
		sb.WriteString("define hostgroup {\n")
		sb.WriteString(fmt.Sprintf("    hostgroup_name %s\n", g))
		sb.WriteString(fmt.Sprintf("    alias          %s\n", g))
		sb.WriteString("}\n\n")
	}

	for _, cmd := range sortedKeys(cmdSet) {
		sb.WriteString("define command {\n")
		sb.WriteString(fmt.Sprintf("    command_name %s\n", cmd))
		sb.WriteString(fmt.Sprintf("    command_line %s\n", commandLineFor(cmd)))
		sb.WriteString("}\n\n")
	}

	for _, tpl := range sortedKeys(hostTplSet) {
		sb.WriteString("define host {\n")
		sb.WriteString(fmt.Sprintf("    name               %s\n", tpl))
		sb.WriteString("    register           0\n")
		sb.WriteString("    check_interval     30\n")
		sb.WriteString("    retry_interval     10\n")
		sb.WriteString("    max_check_attempts 3\n")
		sb.WriteString("}\n\n")
	}

	if hasServices {
		sb.WriteString("define service {\n")
		sb.WriteString("    name               generic-service\n")
		sb.WriteString("    register           0\n")
		sb.WriteString("    check_interval     30\n")
		sb.WriteString("    retry_interval     10\n")
		sb.WriteString("    max_check_attempts 3\n")
		sb.WriteString("}\n\n")
	}

	for _, h := range prepared {
		sb.WriteString("define host {\n")
		sb.WriteString(fmt.Sprintf("    use             %s\n", h.tpl))
		sb.WriteString(fmt.Sprintf("    host_name       %s\n", h.hostName))
		sb.WriteString(fmt.Sprintf("    alias           %s\n", h.alias))
		sb.WriteString(fmt.Sprintf("    address         %s\n", h.address))
		if len(h.groups) > 0 {
			sb.WriteString(fmt.Sprintf("    hostgroups      %s\n", strings.Join(h.groups, ",")))
		}
		if h.realm != "" {
			sb.WriteString(fmt.Sprintf("    realm           %s\n", h.realm))
		}
		sb.WriteString(fmt.Sprintf("    check_command   %s\n", h.hostCmd))
		sb.WriteString("}\n\n")

		for _, svc := range h.services {
			sb.WriteString("define service {\n")
			sb.WriteString("    use                 generic-service\n")
			sb.WriteString(fmt.Sprintf("    host_name           %s\n", h.hostName))
			sb.WriteString(fmt.Sprintf("    service_description %s\n", svc.desc))
			sb.WriteString(fmt.Sprintf("    check_command       %s\n", svc.cmdCall))
			sb.WriteString("}\n\n")
		}
	}

	return sb.String()
}

func commandLineFor(cmd string) string {
	switch cmd {
	case "check_http_url":
		return "builtin://check_http -u $ARG1$ -e $ARG2$ -w 1.0 -c 3.0"
	case "check_dummy":
		return "builtin://check_dummy $ARG1$ $ARG2$"
	default:
		return "builtin://check_tcp -H $HOSTADDRESS$ -p $ARG1$"
	}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func suggestCheckCommand(svcName string, openPorts []int, httpPort int) string {
	lower := strings.ToLower(svcName)
	switch {
	case strings.Contains(lower, "https"):
		return "check_tcp!443"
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

func sanitizeCfgValue(s string, maxLen int) string {
	s = whitespaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
	// Strip characters that carry syntactic meaning in Nagios .cfg files.
	replacer := strings.NewReplacer(";", "", "#", "", "{", "", "}", "", "\r", "", "\n", "")
	s = strings.TrimSpace(replacer.Replace(s))
	if maxLen > 0 && len(s) > maxLen {
		s = strings.TrimSpace(s[:maxLen])
	}
	return s
}
