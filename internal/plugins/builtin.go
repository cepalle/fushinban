// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/perfdata"
	"github.com/cepalle/fushinban/internal/textenc"
)

const (
	maxHTTPCheckBodyBytes   = 1 << 20 // 1 MiB body capture cap
	maxHTTPDrainRemainBytes = 64 << 10
	maxHTTPRegexLen         = 512
)

func registerBuiltins(r *HybridRunner) {
	r.RegisterWithEnv("check_http", checkHTTP)
	r.RegisterWithEnv("check_tcp", checkTCP)
	r.RegisterWithEnv("check_dns", checkDNS)
	r.RegisterWithEnv("check_tls", checkTLS)
	r.RegisterWithEnv("check_icmp", checkICMP)
	r.RegisterWithEnv("check_ping", checkICMP)
	r.RegisterWithEnv("check_snmp", checkSNMP)
	r.RegisterWithEnv("check_nrpe", checkNRPE)
	r.RegisterWithEnv("check_dummy", checkDummy)
	r.RegisterWithEnv("check_repeat", checkRepeat)
	r.RegisterWithEnv("check_self", checkSelf)
	r.RegisterWithEnv("check_sim", checkSim)
	r.RegisterWithEnv("check_json", checkJSON)
	r.RegisterWithEnv("check_smtp", checkSMTP)
	r.RegisterWithEnv("check_ssh", checkSSH)
	r.RegisterWithEnv("check_redis", checkRedis)
	r.RegisterWithEnv("check_postgres", checkPostgres)
	r.RegisterWithEnv("check_mysql", checkMySQL)
	r.RegisterWithEnv("check_vmware", checkVMware)
	r.RegisterWithEnv("check_winrm", checkWinRM)
	r.RegisterWithEnv("check_statuspage", checkStatuspage)
	r.RegisterWithEnv("check_aws", checkAWS)
	r.RegisterWithEnv("check_gcp", checkGCP)
	r.RegisterWithEnv("check_ovh", checkOVH)
	r.RegisterWithEnv("check_azure", checkAzure)
	r.RegisterWithEnv("check_scaleway", checkScaleway)
	r.RegisterWithEnv("check_cloudflare", checkCloudflare)
}

type httpFollowFlag struct {
	mode string // follow | nofol | ok | warning | critical
}

func (f *httpFollowFlag) String() string {
	if f.mode == "" {
		return "follow"
	}
	return f.mode
}

func (f *httpFollowFlag) Set(s string) error {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "true", "1", "follow":
		f.mode = "follow"
	case "false", "0":
		f.mode = "nofol"
	case "ok":
		f.mode = "ok"
	case "warning", "warn":
		f.mode = "warning"
	case "critical", "crit":
		f.mode = "critical"
	default:
		return fmt.Errorf("invalid -f mode %q (expected follow|ok|warning|critical|true|false)", s)
	}
	return nil
}

func (f *httpFollowFlag) IsBoolFlag() bool { return true }

// normalizeHTTPFollowArgs rewrites two-token `-f <mode>` (e.g. `-f warning`) into
// `-f=<mode>` before Go's flag package parses it, because IsBoolFlag() prevents
// flag.FlagSet from consuming the following token.
func normalizeHTTPFollowArgs(args []string) []string {
	out := make([]string, 0, len(args))
	stop := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if stop {
			out = append(out, a)
			continue
		}
		if a == "--" {
			stop = true
			out = append(out, a)
			continue
		}
		if a == "-f" && i+1 < len(args) {
			switch strings.ToLower(strings.TrimSpace(args[i+1])) {
			case "follow", "ok", "warning", "warn", "critical", "crit", "true", "false", "0", "1":
				out = append(out, "-f="+args[i+1])
				i++
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

func parseMaxAgeDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return 0, fmt.Errorf("max-age must be >= 0, got %q", raw)
		}
		return d, nil
	}
	secs, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(secs) || math.IsInf(secs, 0) || secs < 0 {
		return 0, fmt.Errorf("invalid max-age %q (expected seconds or Go duration)", raw)
	}
	return time.Duration(secs * float64(time.Second)), nil
}

func parseCertExpiryDaysFlag(raw string) (warnDays, critDays float64, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0, nil
	}
	parts := strings.Split(s, ",")
	if len(parts) > 2 {
		return 0, 0, fmt.Errorf("expected <warn>[,<crit>] days, got %q", raw)
	}
	w, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	if err != nil || math.IsNaN(w) || math.IsInf(w, 0) || w < 0 {
		return 0, 0, fmt.Errorf("invalid cert warning days %q", parts[0])
	}
	warnDays = w
	if len(parts) == 2 {
		c, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil || math.IsNaN(c) || math.IsInf(c, 0) || c < 0 {
			return 0, 0, fmt.Errorf("invalid cert critical days %q", parts[1])
		}
		critDays = c
	}
	return warnDays, critDays, nil
}

func forcedTCPNetwork(useV4, useV6 bool) (string, error) {
	if useV4 && useV6 {
		return "", errors.New("cannot combine -4 and -6")
	}
	if useV4 {
		return "tcp4", nil
	}
	if useV6 {
		return "tcp6", nil
	}
	return "tcp", nil
}

type httpCheckConfig struct {
	host            string
	urlFlag         string
	connectIP       string
	sniOverride     string
	port            int
	httpMethod      string
	postBody        string
	contentType     string
	basicAuth       string
	proxyAuth       string
	headers         []headerKV
	expectedCodes   []int
	expectedLabel   string
	substring       string
	matchRe         *regexp.Regexp
	invertRegex     bool
	noBody          bool
	maxAge          time.Duration
	verbose         bool
	tcpNet          string
	warnRange       perfdata.Range
	critRange       perfdata.Range
	insecure        bool
	useTLS          bool
	followMode      string
	followRedirects bool
}

func parseHTTPCheckArgs(args []string) (httpCheckConfig, error) {
	fs := newCheckFlagSet("check_http")
	host := fs.String("H", "", "hostname, base URL, or Host header override when -I is set")
	urlFlag := fs.String("u", "", "full URL or path")
	ipOverride := fs.String("I", "", "connect IP override (validated by netguard; preserves Host & SNI)")
	sniName := fs.String("sni", "", "TLS Server Name Indication (SNI) override")
	port := fs.Int("p", 0, "port")
	methodFlag := fs.String("j", "", "HTTP method (GET, HEAD, POST, PUT, DELETE, PATCH, OPTIONS)")
	postBody := fs.String("P", "", "HTTP POST request body")
	contentType := fs.String("T", "", "Content-Type header for request body")
	basicAuth := fs.String("a", "", "HTTP Basic Auth credentials user:password")
	proxyAuth := fs.String("b", "", "HTTP Proxy-Authorization Basic credentials user:password")
	var customHeaders multiStringFlag
	fs.Var(&customHeaders, "header", "extra HTTP header 'Key: Value' (repeatable)")
	expectedRaw := fs.String("e", "200", "expected HTTP status code(s), comma-separated")
	substring := fs.String("s", "", "expected response substring")
	regexRaw := fs.String("r", "", "expected regex match on response body")
	regexIRaw := fs.String("R", "", "expected case-insensitive regex match on response body")
	invertRegex := fs.Bool("invert-regex", false, "invert -r/-R regex match result")
	noBody := fs.Bool("N", false, "do not wait for/read document body (uses HEAD if -j unset)")
	fs.BoolVar(noBody, "no-body", false, "do not wait for/read document body (uses HEAD if -j unset)")
	maxAgeRaw := fs.String("M", "", "max document age based on Last-Modified/Date header (seconds or Go duration)")
	fs.StringVar(maxAgeRaw, "max-age", "", "max document age based on Last-Modified/Date header (seconds or Go duration)")
	verbose := fs.Bool("v", false, "include verbose request/response info in output")
	useV4 := fs.Bool("4", false, "force IPv4")
	useV6 := fs.Bool("6", false, "force IPv6")
	warnRaw := fs.String("w", "1.0", "warning response seconds (or Nagios range)")
	critRaw := fs.String("c", "5.0", "critical response seconds (or Nagios range)")
	insecure := fs.Bool("k", false, "skip TLS verification")
	useTLS := fs.Bool("S", false, "use HTTPS")
	followFlag := httpFollowFlag{mode: "follow"}
	fs.Var(&followFlag, "f", "redirect policy: follow|ok|warning|critical (or bool)")
	followLong := fs.Bool("follow-redirects", true, "follow HTTP redirects")
	if err := fs.Parse(normalizeHTTPFollowArgs(args)); err != nil {
		return httpCheckConfig{}, fmt.Errorf("args: %w", err)
	}
	followLongSet := false
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "follow-redirects" {
			followLongSet = true
		}
	})
	if followLongSet {
		if *followLong {
			followFlag.mode = "follow"
		} else {
			followFlag.mode = "nofol"
		}
	}

	tcpNet, err := forcedTCPNetwork(*useV4, *useV6)
	if err != nil {
		return httpCheckConfig{}, err
	}
	maxAge, err := parseMaxAgeDuration(*maxAgeRaw)
	if err != nil {
		return httpCheckConfig{}, fmt.Errorf("-M: %w", err)
	}
	expectedCodes, expectedLabel, err := parseExpectedHTTPStatuses(*expectedRaw)
	if err != nil {
		return httpCheckConfig{}, fmt.Errorf("-e: %w", err)
	}
	warnRange, err := perfdata.ParseRange(*warnRaw)
	if err != nil {
		return httpCheckConfig{}, fmt.Errorf("-w: %w", err)
	}
	critRange, err := perfdata.ParseRange(*critRaw)
	if err != nil {
		return httpCheckConfig{}, fmt.Errorf("-c: %w", err)
	}
	headers, err := parseHeaderFlags(customHeaders)
	if err != nil {
		return httpCheckConfig{}, err
	}

	var matchRe *regexp.Regexp
	if *regexRaw != "" || *regexIRaw != "" {
		if *regexRaw != "" && *regexIRaw != "" {
			return httpCheckConfig{}, errors.New("cannot combine -r and -R")
		}
		pat := *regexRaw
		if *regexIRaw != "" {
			pat = "(?i)" + *regexIRaw
		}
		if len(pat) > maxHTTPRegexLen {
			return httpCheckConfig{}, fmt.Errorf("regex exceeds %d bytes", maxHTTPRegexLen)
		}
		matchRe, err = regexp.Compile(pat)
		if err != nil {
			return httpCheckConfig{}, fmt.Errorf("invalid regex: %w", err)
		}
	}

	httpMethod := strings.ToUpper(strings.TrimSpace(*methodFlag))
	if httpMethod == "" {
		if *postBody != "" {
			httpMethod = http.MethodPost
		} else if *noBody {
			httpMethod = http.MethodHead
		} else {
			httpMethod = http.MethodGet
		}
	}
	switch httpMethod {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions:
	default:
		return httpCheckConfig{}, fmt.Errorf("invalid method %q", httpMethod)
	}

	return httpCheckConfig{
		host:            strings.TrimSpace(*host),
		urlFlag:         strings.TrimSpace(*urlFlag),
		connectIP:       strings.TrimSpace(*ipOverride),
		sniOverride:     strings.TrimSpace(*sniName),
		port:            *port,
		httpMethod:      httpMethod,
		postBody:        *postBody,
		contentType:     strings.TrimSpace(*contentType),
		basicAuth:       *basicAuth,
		proxyAuth:       *proxyAuth,
		headers:         headers,
		expectedCodes:   expectedCodes,
		expectedLabel:   expectedLabel,
		substring:       *substring,
		matchRe:         matchRe,
		invertRegex:     *invertRegex,
		noBody:          *noBody,
		maxAge:          maxAge,
		verbose:         *verbose,
		tcpNet:          tcpNet,
		warnRange:       warnRange,
		critRange:       critRange,
		insecure:        *insecure,
		useTLS:          *useTLS,
		followMode:      followFlag.mode,
		followRedirects: followFlag.mode == "follow",
	}, nil
}

func resolveCheckHTTPTarget(cfg httpCheckConfig) (target, headerHostOverride string, err error) {
	if hasHTTPPrefix(cfg.urlFlag) {
		if cfg.host != "" && !hasHTTPPrefix(cfg.host) {
			headerHostOverride = cfg.host
		}
		return cfg.urlFlag, headerHostOverride, nil
	}
	baseHost := firstNonEmpty(cfg.host, cfg.connectIP)
	if baseHost == "" {
		return "", "", errors.New("requires -H, -I, or full URL in -u")
	}
	target, err = resolveHTTPTarget(baseHost, cfg.urlFlag, cfg.port, cfg.useTLS)
	return target, "", err
}

func buildCheckHTTPClient(env PluginEnv, cfg httpCheckConfig, parsedURL *url.URL, ipLiteral netip.Addr) (*http.Client, func()) {
	var (
		client  *http.Client
		cleanup = func() {}
	)
	if cfg.connectIP != "" || cfg.sniOverride != "" || cfg.tcpNet != "tcp" {
		dialer := env.dialerOrDefault()
		tr := netguard.NewTransport(env.Policy, cfg.insecure)
		if tr.TLSClientConfig != nil {
			tr.TLSClientConfig.ClientSessionCache = env.TLSSessionCache
		}
		initialHost := strings.ToLower(strings.TrimSuffix(parsedURL.Hostname(), "."))
		overrideHost := ""
		if cfg.connectIP != "" {
			overrideHost = ipLiteral.WithZone("").Unmap().String()
		}
		tr.DialContext = func(dCtx context.Context, network, addr string) (net.Conn, error) {
			dialNet := network
			if cfg.tcpNet != "tcp" && strings.HasPrefix(network, "tcp") {
				dialNet = cfg.tcpNet
			}
			if overrideHost != "" {
				h, p, spErr := net.SplitHostPort(addr)
				if spErr != nil {
					return nil, spErr
				}
				if strings.EqualFold(strings.TrimSuffix(h, "."), initialHost) {
					return dialer.DialContext(dCtx, dialNet, net.JoinHostPort(overrideHost, p))
				}
			}
			return dialer.DialContext(dCtx, dialNet, addr)
		}
		if overrideHost != "" || cfg.sniOverride != "" {
			baseTLSCfg := tr.TLSClientConfig
			tr.DialTLSContext = func(dCtx context.Context, network, addr string) (net.Conn, error) {
				h, _, spErr := net.SplitHostPort(addr)
				if spErr != nil {
					return nil, spErr
				}
				rawConn, dErr := tr.DialContext(dCtx, network, addr)
				if dErr != nil {
					return nil, dErr
				}
				var tlsCfg *tls.Config
				if baseTLSCfg != nil {
					tlsCfg = baseTLSCfg.Clone()
				} else {
					tlsCfg = &tls.Config{
						MinVersion:         tls.VersionTLS12,
						InsecureSkipVerify: cfg.insecure, // #nosec G402 -- explicit caller opt-in for probe -k flag
					}
				}
				// Apply --sni override only to the initial target host; reset SNI to the
				// redirected host on cross-host redirects.
				if cfg.sniOverride != "" && strings.EqualFold(strings.TrimSuffix(h, "."), initialHost) {
					tlsCfg.ServerName = cfg.sniOverride
				} else {
					tlsCfg.ServerName = h
				}
				tlsConn := tls.Client(rawConn, tlsCfg)
				if hsErr := tlsConn.HandshakeContext(dCtx); hsErr != nil {
					_ = rawConn.Close()
					return nil, hsErr
				}
				return tlsConn, nil
			}
		}
		client = netguard.NewHTTPClientWithTransport(env.Policy, tr, 0)
		client.Timeout = 0
		cleanup = client.CloseIdleConnections
	} else {
		client = env.HTTPClient
		if cfg.insecure {
			client = env.InsecureHTTPClient
		}
		if client == nil {
			client = netguard.NewHTTPClient(env.Policy, 0, cfg.insecure)
			client.Timeout = 0
			cleanup = client.CloseIdleConnections
		}
	}
	if !cfg.followRedirects {
		// Copy client value so disabling redirects never mutates the shared pooled client.
		copied := *client
		copied.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client = &copied
	}
	return client, cleanup
}

func evaluateHTTPResponse(cfg httpCheckConfig, resp *http.Response, bodyLen int, decodedBody string, elapsed time.Duration, safeTarget string, now time.Time) (int, string) {
	elapsedMs := float64(elapsed.Microseconds()) / 1000.0
	verboseSuffix := ""
	if cfg.verbose {
		if loc := resp.Header.Get("Location"); loc != "" {
			verboseSuffix = fmt.Sprintf(" [%s %s -> %d Location=%s]", cfg.httpMethod, safeTarget, resp.StatusCode, sanitizeTargetURL(loc))
		} else {
			verboseSuffix = fmt.Sprintf(" [%s %s -> %d]", cfg.httpMethod, safeTarget, resp.StatusCode)
		}
	}

	perf := fmt.Sprintf("time=%.2fms;%s;%s;0 size=%dB;;;", elapsedMs, perfdata.FormatRangePerf(cfg.warnRange, 1000), perfdata.FormatRangePerf(cfg.critRange, 1000), bodyLen)
	isRedirect := resp.StatusCode >= 300 && resp.StatusCode < 400
	skipStatusCheck := false
	if isRedirect {
		switch cfg.followMode {
		case "ok":
			skipStatusCheck = true
		case "warning":
			return probeResultf(1, perf, "HTTP WARNING - %d redirect%s", resp.StatusCode, verboseSuffix)
		case "critical":
			return probeResultf(2, perf, "HTTP CRITICAL - %d redirect%s", resp.StatusCode, verboseSuffix)
		}
	}
	if !skipStatusCheck && !slices.Contains(cfg.expectedCodes, resp.StatusCode) {
		return probeResultf(2, perf, "HTTP CRITICAL - %d (expected %s) in %.1fms%s", resp.StatusCode, cfg.expectedLabel, elapsedMs, verboseSuffix)
	}
	if cfg.maxAge > 0 {
		dateHdr := strings.TrimSpace(resp.Header.Get("Last-Modified"))
		if dateHdr == "" {
			dateHdr = strings.TrimSpace(resp.Header.Get("Date"))
		}
		if dateHdr == "" {
			return probeResultf(2, perf, "HTTP CRITICAL - missing Last-Modified/Date header for -M check%s", verboseSuffix)
		}
		docTime, parseErr := http.ParseTime(dateHdr)
		if parseErr != nil {
			return probeResultf(2, perf, "HTTP CRITICAL - invalid Last-Modified/Date header %q%s", dateHdr, verboseSuffix)
		}
		age := now.Sub(docTime)
		if age > cfg.maxAge {
			return probeResultf(2, perf, "HTTP CRITICAL - document age %s exceeds max-age %s%s", age.Truncate(time.Second), cfg.maxAge, verboseSuffix)
		}
	}
	if !cfg.noBody {
		if cfg.substring != "" && !strings.Contains(decodedBody, cfg.substring) {
			return probeResultf(2, perf, "HTTP CRITICAL - substring %q not found%s", cfg.substring, verboseSuffix)
		}
		if cfg.matchRe != nil {
			matched := cfg.matchRe.MatchString(decodedBody)
			if cfg.invertRegex {
				if matched {
					return probeResultf(2, perf, "HTTP CRITICAL - inverted pattern %q matched%s", cfg.matchRe.String(), verboseSuffix)
				}
			} else if !matched {
				return probeResultf(2, perf, "HTTP CRITICAL - pattern %q not found%s", cfg.matchRe.String(), verboseSuffix)
			}
		}
	}
	elapsedSec := elapsed.Seconds()
	if cfg.critRange.AlertsScalarOrRange(elapsedSec, true) {
		return probeResultf(2, perf, "HTTP CRITICAL - %d in %.1fms (threshold %s)%s", resp.StatusCode, elapsedMs, cfg.critRange.Raw, verboseSuffix)
	}
	if cfg.warnRange.AlertsScalarOrRange(elapsedSec, true) {
		return probeResultf(1, perf, "HTTP WARNING - %d in %.1fms (threshold %s)%s", resp.StatusCode, elapsedMs, cfg.warnRange.Raw, verboseSuffix)
	}
	return probeResultf(0, perf, "HTTP OK - %d %s (%d bytes in %.1fms)%s", resp.StatusCode, http.StatusText(resp.StatusCode), bodyLen, elapsedMs, verboseSuffix)
}

func checkHTTP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	cfg, err := parseHTTPCheckArgs(args)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_http %v", err)
	}
	target, headerHostOverride, err := resolveCheckHTTPTarget(cfg)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_http %v", err)
	}

	parsedURL, err := env.Policy.ValidateURL(target)
	safeTarget := sanitizeTargetURL(target)
	if err != nil {
		return probeResultf(2, "", "HTTP CRITICAL - %s: %s", safeTarget, sanitizeHTTPError(err))
	}

	var ipLiteral netip.Addr
	if cfg.connectIP != "" {
		ipLiteral, err = netip.ParseAddr(cfg.connectIP)
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_http -I invalid IP %q: %v", cfg.connectIP, err)
		}
		if ipErr := env.Policy.ValidateIP(ipLiteral); ipErr != nil {
			return probeResultf(2, "", "HTTP CRITICAL - %s (-I %s): %s", safeTarget, cfg.connectIP, sanitizeHTTPError(ipErr))
		}
	}

	client, cleanup := buildCheckHTTPClient(env, cfg, parsedURL, ipLiteral)
	defer cleanup()

	var bodyReader io.Reader
	if cfg.postBody != "" {
		bodyReader = strings.NewReader(cfg.postBody)
	}
	req, err := http.NewRequestWithContext(ctx, cfg.httpMethod, target, bodyReader)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - invalid URL %q: %s", safeTarget, sanitizeHTTPError(err))
	}
	if headerHostOverride != "" {
		req.Host = headerHostOverride
	}
	if cfg.contentType != "" {
		req.Header.Set("Content-Type", cfg.contentType)
	} else if cfg.postBody != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if cfg.basicAuth != "" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(cfg.basicAuth)))
	}
	if cfg.proxyAuth != "" {
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(cfg.proxyAuth)))
	}
	for _, kv := range cfg.headers {
		if strings.EqualFold(kv.key, "Host") {
			req.Host = kv.value
			continue
		}
		req.Header.Add(kv.key, kv.value)
	}

	clk := env.clockOrReal()
	start := clk.Now()
	resp, err := client.Do(req)
	elapsed := max(clk.Now().Sub(start), 0)
	if err != nil {
		return probeResultf(2, "", "HTTP CRITICAL - %s: %s", safeTarget, sanitizeHTTPError(err))
	}
	defer func() {
		// Close drains the rest in the background, too late for the next check to reuse the
		// connection. With --no-body the rest may never come: do not wait for it.
		if !cfg.noBody {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxHTTPDrainRemainBytes)) //nolint:errcheck // best-effort HTTP response drain for keep-alive reuse
		}
		_ = resp.Body.Close()
	}()

	var bodyLen int
	var decodedBody string
	needBody := !cfg.noBody && (cfg.substring != "" || cfg.matchRe != nil)
	if !cfg.noBody {
		if !needBody {
			n, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxHTTPCheckBodyBytes))
			if readErr != nil {
				return probeResultf(2, "", "HTTP CRITICAL - read body failed: %v", readErr)
			}
			bodyLen = int(n)
		} else {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPCheckBodyBytes))
			if readErr != nil {
				return probeResultf(2, "", "HTTP CRITICAL - read body failed: %v", readErr)
			}
			bodyLen = len(body)
			decodedBody = textenc.DecodeHTTPBody(body, resp.Header.Get("Content-Type"))
		}
	}

	return evaluateHTTPResponse(cfg, resp, bodyLen, decodedBody, elapsed, safeTarget, clk.Now())
}

func hasHTTPPrefix(s string) bool {
	ls := strings.ToLower(s)
	return strings.HasPrefix(ls, "http://") || strings.HasPrefix(ls, "https://")
}

func parseExpectedHTTPStatuses(raw string) ([]int, string, error) {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	codes := make([]int, 0, len(parts))
	labels := make([]string, 0, len(parts))
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" {
			return nil, "", fmt.Errorf("empty status code in %q", raw)
		}
		code, err := strconv.Atoi(s)
		if err != nil || code < 100 || code > 599 {
			return nil, "", fmt.Errorf("invalid HTTP status code %q", s)
		}
		codes = append(codes, code)
		labels = append(labels, strconv.Itoa(code))
	}
	if len(codes) == 0 {
		return nil, "", fmt.Errorf("no expected status codes provided")
	}
	return codes, strings.Join(labels, ","), nil
}

func sanitizeTargetURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "<invalid-url>"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func sanitizeHTTPError(err error) string {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Sprintf("%s %q: %v", urlErr.Op, sanitizeTargetURL(urlErr.URL), urlErr.Err)
	}
	return err.Error()
}

func expandEscapes(s string) string {
	r := strings.NewReplacer(`\r`, "\r", `\n`, "\n", `\t`, "\t")
	return r.Replace(s)
}

func handshakeTLS(ctx context.Context, conn net.Conn, serverName string, insecure bool, sessCache tls.ClientSessionCache) (*tls.Conn, tls.ConnectionState, error) {
	tConn := tls.Client(conn, &tls.Config{
		ServerName:         serverName,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: insecure, // #nosec G402 -- explicit -k opt-in
		ClientSessionCache: sessCache,
	})
	if err := tConn.HandshakeContext(ctx); err != nil {
		return nil, tls.ConnectionState{}, err
	}
	return tConn, tConn.ConnectionState(), nil
}

// dialTLSWithExpiry dials addr over network via dialer and completes a TLS handshake,
// returning the live TLS connection and state for certificate expiry inspection.
func dialTLSWithExpiry(ctx context.Context, dialer *netguard.SafeDialer, network, addr, serverName string, insecure bool, sessCache tls.ClientSessionCache) (*tls.Conn, tls.ConnectionState, error) {
	rawConn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		return nil, tls.ConnectionState{}, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	}
	tConn, state, err := handshakeTLS(ctx, rawConn, serverName, insecure, sessCache)
	if err != nil {
		_ = rawConn.Close()
		return nil, tls.ConnectionState{}, err
	}
	return tConn, state, nil
}

func evalCertExpiry(state *tls.ConnectionState, now time.Time, warnDays, critDays float64, zeroDisables bool) (code int, daysLeft float64, leaf *x509.Certificate, perf string, ok bool) {
	if state == nil || len(state.PeerCertificates) == 0 {
		return 0, 0, nil, "", false
	}
	leaf = state.PeerCertificates[0]
	daysLeft = leaf.NotAfter.Sub(now).Hours() / 24.0
	perf = fmt.Sprintf("cert_days_left=%.1f;%.0f;%.0f;0", daysLeft, warnDays, critDays)
	if (!zeroDisables || critDays > 0) && daysLeft <= critDays {
		return 2, daysLeft, leaf, perf, true
	}
	if (!zeroDisables || warnDays > 0) && daysLeft <= warnDays {
		return 1, daysLeft, leaf, perf, true
	}
	return 0, daysLeft, leaf, perf, true
}

func checkTCP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := newCheckFlagSet("check_tcp")
	host := fs.String("H", "", "host")
	port := fs.Int("p", 0, "port")
	sendStr := fs.String("s", "", "string to send after connecting (supports \\r, \\n, \\t)")
	expectStr := fs.String("e", "", "substring expected in response")
	quitStr := fs.String("q", "", "string to send before closing (supports \\r, \\n, \\t)")
	maxBytes := fs.Int("m", 8192, "max bytes to read when -e is set (1..1048576)")
	certDaysRaw := fs.String("D", "", "TLS certificate expiry threshold <warn>[,<crit>] days (requires -S)")
	useV4 := fs.Bool("4", false, "force IPv4")
	useV6 := fs.Bool("6", false, "force IPv6")
	useTLS := fs.Bool("S", false, "use TLS")
	insecure := fs.Bool("k", false, "skip TLS verification when -S is set")
	warnRaw := fs.String("w", "200", "warning ms (or Nagios range)")
	critRaw := fs.String("c", "1000", "critical ms (or Nagios range)")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_tcp args: %v", err)
	}
	if *host == "" || *port < 1 || *port > 65535 {
		return probeResultf(3, "", "UNKNOWN - check_tcp requires -H and -p (1..65535)")
	}
	tcpNet, err := forcedTCPNetwork(*useV4, *useV6)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_tcp %v", err)
	}
	if *maxBytes < 1 {
		return probeResultf(3, "", "UNKNOWN - check_tcp -m must be >= 1, got %d", *maxBytes)
	}
	readLimit := min(*maxBytes, maxHTTPCheckBodyBytes)
	certWarnDays, certCritDays, err := parseCertExpiryDaysFlag(*certDaysRaw)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_tcp -D: %v", err)
	}
	warnRange, err := perfdata.ParseRange(*warnRaw)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_tcp -w: %v", err)
	}
	critRange, err := perfdata.ParseRange(*critRaw)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_tcp -c: %v", err)
	}

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	clk := env.clockOrReal()
	start := clk.Now()
	var (
		conn     net.Conn
		tlsState *tls.ConnectionState
	)
	if *useTLS {
		// Skip session cache when checking cert expiry (-D) so we always inspect the live leaf cert.
		var sessCache tls.ClientSessionCache
		if *certDaysRaw == "" {
			sessCache = env.TLSSessionCache
		}
		tConn, st, tlsErr := dialTLSWithExpiry(ctx, env.dialerOrDefault(), tcpNet, addr, *host, *insecure, sessCache)
		if tlsErr != nil {
			return probeResultf(2, "", "TCP CRITICAL - %s TLS handshake failed: %v", addr, tlsErr)
		}
		tlsState = &st
		conn = tConn
	} else {
		rawConn, dialErr := env.dialerOrDefault().DialContext(ctx, tcpNet, addr)
		if dialErr != nil {
			return probeResultf(2, "", "TCP CRITICAL - %s unreachable: %v", addr, dialErr)
		}
		if dl, ok := ctx.Deadline(); ok {
			_ = rawConn.SetDeadline(dl)
		}
		conn = rawConn
	}
	defer func() { _ = conn.Close() }()

	if *sendStr != "" {
		if _, err := io.WriteString(conn, expandEscapes(*sendStr)); err != nil {
			return probeResultf(2, "", "TCP CRITICAL - %s send failed: %v", addr, err)
		}
	}

	var respText string
	if *expectStr != "" {
		acc := make([]byte, 0, min(readLimit, 4096))
		tmp := make([]byte, min(readLimit, 4096))
		for len(acc) < readLimit {
			want := min(len(tmp), readLimit-len(acc))
			n, readErr := conn.Read(tmp[:want])
			if n > 0 {
				acc = append(acc, tmp[:n]...)
				respText = textenc.DecodeBytes(acc)
				if strings.Contains(respText, *expectStr) {
					break
				}
			}
			if readErr != nil {
				if len(acc) == 0 {
					return probeResultf(2, "", "TCP CRITICAL - %s read failed: %v", addr, readErr)
				}
				break
			}
		}
	}

	if *quitStr != "" {
		_, _ = io.WriteString(conn, expandEscapes(*quitStr)) //nolint:errcheck // best-effort quit string
	}

	elapsed := max(clk.Now().Sub(start), 0)
	elapsedMs := float64(elapsed.Microseconds()) / 1000.0
	perf := fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, perfdata.FormatRangePerf(warnRange, 1), perfdata.FormatRangePerf(critRange, 1))
	if *expectStr != "" && !strings.Contains(respText, *expectStr) {
		return probeResultf(2, perf, "TCP CRITICAL - %s unexpected response (missing %q)", addr, *expectStr)
	}
	if *certDaysRaw != "" {
		if certCode, daysLeft, _, certPerf, ok := evalCertExpiry(tlsState, clk.Now(), certWarnDays, certCritDays, true); ok {
			perf += " " + certPerf
			if certCode > 0 {
				return probeResultf(certCode, perf, "TCP %s - %s cert expires in %.1f days", severityWord(certCode), addr, daysLeft)
			}
		}
	}
	if critRange.AlertsScalarOrRange(elapsedMs, true) {
		return probeResultf(2, perf, "TCP CRITICAL - %s connect %.2fms (threshold %s)", addr, elapsedMs, critRange.Raw)
	}
	if warnRange.AlertsScalarOrRange(elapsedMs, true) {
		return probeResultf(1, perf, "TCP WARNING - %s connect %.2fms (threshold %s)", addr, elapsedMs, warnRange.Raw)
	}
	return probeResultf(0, perf, "TCP OK - %s connected in %.2fms", addr, elapsedMs)
}

func checkDNS(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := newCheckFlagSet("check_dns")
	host := fs.String("H", "", "hostname")
	serverFlag := fs.String("s", "", "custom DNS server (host or host:port, validated by netguard)")
	qtypeFlag := fs.String("q", "", "DNS record type (A, AAAA, MX, TXT, SRV, CNAME, PTR)")
	expectAuth := fs.Bool("A", false, "require authoritative answer (AA bit set)")
	expected := fs.String("a", "", "expected IP or record value")
	timeoutSec := fs.Float64("t", 0, "timeout in seconds (0 = inherit runner timeout)")
	useV4 := fs.Bool("4", false, "force IPv4 transport/records")
	useV6 := fs.Bool("6", false, "force IPv6 transport/records")
	warnRaw := fs.String("w", "", "warning response seconds (or Nagios range)")
	critRaw := fs.String("c", "", "critical response seconds (or Nagios range)")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_dns args: %v", err)
	}
	if *host == "" {
		return probeResultf(3, "", "UNKNOWN - check_dns requires -H")
	}
	if *useV4 && *useV6 {
		return probeResultf(3, "", "UNKNOWN - check_dns cannot combine -4 and -6")
	}
	if math.IsNaN(*timeoutSec) || math.IsInf(*timeoutSec, 0) || *timeoutSec < 0 {
		return probeResultf(3, "", "UNKNOWN - check_dns invalid -t timeout %g", *timeoutSec)
	}
	if *timeoutSec > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*timeoutSec*float64(time.Second)))
		defer cancel()
	}
	qtype, qtypeName, err := parseDNSRecordType(*qtypeFlag)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_dns -q: %v", err)
	}
	var (
		hasWarn, hasCrit     bool
		warnRange, critRange perfdata.Range
		warnPerf, critPerf   string
	)
	if s := strings.TrimSpace(*warnRaw); s != "" {
		r, err := perfdata.ParseRange(s)
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_dns -w: %v", err)
		}
		hasWarn = true
		warnRange = r
		warnPerf = perfdata.FormatRangePerf(r, 1000)
	}
	if s := strings.TrimSpace(*critRaw); s != "" {
		r, err := perfdata.ParseRange(s)
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_dns -c: %v", err)
		}
		hasCrit = true
		critRange = r
		critPerf = perfdata.FormatRangePerf(r, 1000)
	}

	udpNet, tcpNet := "udp", "tcp"
	if *useV4 {
		udpNet, tcpNet = "udp4", "tcp4"
	} else if *useV6 {
		udpNet, tcpNet = "udp6", "tcp6"
	}

	useWire := strings.TrimSpace(*serverFlag) != "" || *expectAuth || (strings.TrimSpace(*qtypeFlag) != "" && qtype != dnsTypeA && qtype != dnsTypeAAAA)
	clk := env.clockOrReal()
	start := clk.Now()

	var (
		addrs         []string
		authoritative bool
		lookupErr     error
	)
	if useWire {
		var srvAddr string
		if strings.TrimSpace(*serverFlag) != "" {
			srvAddr, lookupErr = normalizeDNSServer(*serverFlag)
		} else {
			lookupErr = errors.New("custom server (-s) is required for -A or non-A/AAAA DNS queries")
		}
		if lookupErr == nil {
			wireRes, wErr := queryDNSWireNet(ctx, env.dialerOrDefault(), udpNet, tcpNet, srvAddr, *host, qtype)
			lookupErr = wErr
			addrs = wireRes.answers
			authoritative = wireRes.authoritative
		}
	} else {
		resolver := net.DefaultResolver
		if env.Dialer != nil && env.Dialer.Resolver != nil {
			resolver = env.Dialer.Resolver
		}
		if *useV4 || *useV6 {
			netFamily := "ip4"
			if *useV6 {
				netFamily = "ip6"
			}
			ips, ipErr := resolver.LookupIP(ctx, netFamily, *host)
			lookupErr = ipErr
			for _, ip := range ips {
				addrs = append(addrs, ip.String())
			}
		} else {
			addrs, lookupErr = resolver.LookupHost(ctx, *host)
		}
	}

	elapsed := max(clk.Now().Sub(start), 0)
	elapsedMs := float64(elapsed.Microseconds()) / 1000.0
	if lookupErr != nil {
		return probeResultf(2, "", "DNS CRITICAL - %s (%s) lookup failed: %v", *host, qtypeName, lookupErr)
	}
	if len(addrs) == 0 {
		return probeResultf(2, "", "DNS CRITICAL - %s (%s) returned no records", *host, qtypeName)
	}
	perf := fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, warnPerf, critPerf)
	if *expectAuth && !authoritative {
		return probeResultf(2, perf, "DNS CRITICAL - %s (%s) answer is not authoritative", *host, qtypeName)
	}
	if *expected != "" {
		want := strings.TrimSpace(*expected)
		wantAddr, wantErr := netip.ParseAddr(want)
		wantIsIP := wantErr == nil
		found := false
		for _, a := range addrs {
			if strings.EqualFold(a, want) || (qtype == dnsTypeTXT && strings.Contains(a, want)) {
				found = true
				break
			}
			if wantIsIP {
				if gotAddr, parseErr := netip.ParseAddr(a); parseErr == nil && gotAddr.Unmap() == wantAddr.Unmap() {
					found = true
					break
				}
			}
		}
		if !found {
			return probeResultf(2, perf, "DNS CRITICAL - %s resolved %v (expected %s)", *host, addrs, *expected)
		}
	}
	elapsedSec := elapsed.Seconds()
	if hasCrit && critRange.AlertsScalarOrRange(elapsedSec, true) {
		return probeResultf(2, perf, "DNS CRITICAL - %s (%s) resolves to %s (%.2fms, threshold %s)", *host, qtypeName, strings.Join(addrs, ","), elapsedMs, critRange.Raw)
	}
	if hasWarn && warnRange.AlertsScalarOrRange(elapsedSec, true) {
		return probeResultf(1, perf, "DNS WARNING - %s (%s) resolves to %s (%.2fms, threshold %s)", *host, qtypeName, strings.Join(addrs, ","), elapsedMs, warnRange.Raw)
	}
	return probeResultf(0, perf, "DNS OK - %s (%s) resolves to %s (%.2fms)", *host, qtypeName, strings.Join(addrs, ","), elapsedMs)
}

func checkTLS(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := newCheckFlagSet("check_tls")
	host := fs.String("H", "", "host")
	port := fs.Int("p", 443, "port")
	warnDays := fs.Float64("w", 30, "warning days before expiry")
	critDays := fs.Float64("c", 7, "critical days before expiry")
	insecure := fs.Bool("k", false, "skip CA verification (still measures expiry)")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_tls args: %v", err)
	}
	if *host == "" || *port < 1 || *port > 65535 {
		return probeResultf(3, "", "UNKNOWN - check_tls requires -H and -p (1..65535)")
	}

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	// No session cache here: a resumed session would report the certificate seen the first time.
	tlsConn, state, err := dialTLSWithExpiry(ctx, env.dialerOrDefault(), "tcp", addr, *host, *insecure, nil)
	if err != nil {
		return probeResultf(2, "", "TLS CRITICAL - %s handshake failed: %v", addr, err)
	}
	defer func() { _ = tlsConn.Close() }()

	code, daysLeft, leaf, perf, ok := evalCertExpiry(&state, env.clockOrReal().Now(), *warnDays, *critDays, false)
	if !ok {
		return probeResultf(2, "", "TLS CRITICAL - %s presented no certificates", addr)
	}
	if code > 0 {
		return probeResultf(code, perf, "TLS %s - %s expires in %.1f days (%s)", severityWord(code), addr, daysLeft, leaf.NotAfter.Format("2006-01-02"))
	}
	return probeResultf(0, perf, "TLS OK - %s valid for %.1f days (CN=%s)", addr, daysLeft, leaf.Subject.CommonName)
}

func checkDummy(_ context.Context, _ PluginEnv, args []string) (int, string) {
	if len(args) == 0 {
		return 0, "OK - dummy"
	}
	code, err := strconv.Atoi(args[0])
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_dummy invalid code %q", args[0])
	}
	if code < 0 || code > 3 {
		code = 3
	}
	msg := "dummy"
	if len(args) > 1 {
		msg = strings.Join(args[1:], " ")
	}
	return code, msg
}

// checkRepeat gives again the last state and output, as the _echo command of Shinken does. Its
// arguments are the macros HOSTSTATE, SERVICESTATE, HOSTOUTPUT and SERVICEOUTPUT: those of the
// service are empty for a host.
func checkRepeat(_ context.Context, _ PluginEnv, args []string) (int, string) {
	arg := func(i int) string {
		if i < len(args) && !strings.HasPrefix(args[i], "$") {
			return args[i]
		}
		return ""
	}
	state, output := arg(1), arg(3)
	if state == "" {
		state, output = arg(0), arg(2)
	}
	code := 0
	switch strings.ToUpper(state) {
	case "WARNING":
		code = 1
	case "CRITICAL", "DOWN", "UNREACHABLE":
		code = 2
	case "UNKNOWN":
		code = 3
	}
	if output == "" {
		output = "No result yet"
	}
	return code, output
}

func checkSelf(_ context.Context, _ PluginEnv, _ []string) (int, string) {
	// Lock-free runtime/metrics avoids Stop-The-World pauses caused by runtime.ReadMemStats.
	samples := [2]metrics.Sample{
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/gc/pauses:seconds"},
	}
	metrics.Read(samples[:])

	var heapBytes uint64
	if samples[0].Value.Kind() == metrics.KindUint64 {
		heapBytes = samples[0].Value.Uint64()
	}
	var gcPauseMs float64
	if samples[1].Value.Kind() == metrics.KindFloat64Histogram {
		h := samples[1].Value.Float64Histogram()
		for i, v := range slices.Backward(h.Counts) {
			if v > 0 && i < len(h.Buckets) {
				b := h.Buckets[i]
				if !math.IsInf(b, 0) && !math.IsNaN(b) {
					gcPauseMs = b * 1000.0
				}
				break
			}
		}
	}
	goroutines := runtime.NumGoroutine()
	heapMB := float64(heapBytes) / (1024 * 1024)
	return 0, fmt.Sprintf(
		"SELF OK - %d goroutines, %.2fMB heap, %.3fms max GC pause | goroutines=%d;1000;5000;0 heap_mb=%.2fMB;256;512;0 gc_pause_ms=%.3fms;50;200;0",
		goroutines, heapMB, gcPauseMs, goroutines, heapMB, gcPauseMs,
	)
}

// checkSim emits realistic deterministic waveforms for local demos without
// relying on external internet connectivity.
func checkSim(_ context.Context, env PluginEnv, args []string) (int, string) {
	fs := newCheckFlagSet("check_sim")
	mode := fs.String("mode", "wave", "ok|warn|crit|flaky|wave")
	metric := fs.String("metric", "latency", "perfdata metric name")
	base := fs.Float64("base", 25, "baseline value")
	amp := fs.Float64("amp", 8, "wave amplitude")
	warn := fs.Float64("warn", 80, "warning threshold")
	crit := fs.Float64("crit", 120, "critical threshold")
	uom := fs.String("uom", "ms", "unit of measure")
	phase := fs.Float64("phase", 0, "phase offset in radians")
	msg := fs.String("msg", "", "custom status message prefix")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_sim args: %v", err)
	}

	nowUnix := env.clockOrReal().Now().Unix()
	nowSec := float64(nowUnix)
	wave := math.Sin(nowSec/35.0+*phase)*0.65 + math.Cos(nowSec/13.0+*phase)*0.35
	val := *base + *amp*wave
	if val < 0 {
		val = 0
	}

	code := 0
	switch strings.ToLower(*mode) {
	case "ok":
		code = 0
	case "warn":
		code = 1
		if val < *warn {
			val = *warn + math.Abs(*amp)*0.25 + 1
		}
	case "crit":
		code = 2
		if val < *crit {
			val = *crit + math.Abs(*amp)*0.35 + 1
		}
	case "flaky":
		if int(nowUnix/12)%2 == 0 {
			code = 2
			val = *crit + math.Abs(*amp)*0.4
		}
	case "wave":
		if *crit > 0 && val >= *crit {
			code = 2
		} else if *warn > 0 && val >= *warn {
			code = 1
		}
	default:
		return probeResultf(3, "", "UNKNOWN - unsupported check_sim mode %q", *mode)
	}

	statusWord := severityWord(code)
	prefix := *msg
	if prefix == "" {
		prefix = fmt.Sprintf("%s %s", strings.ToUpper(*metric), statusWord)
	} else {
		prefix = fmt.Sprintf("%s %s", prefix, statusWord)
	}
	perf := fmt.Sprintf("%s=%.2f%s;%.2f;%.2f;0;", *metric, val, *uom, *warn, *crit)
	return probeResultf(code, perf, "%s - %s=%.2f%s", prefix, *metric, val, *uom)
}
