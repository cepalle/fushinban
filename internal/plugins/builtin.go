// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/tls"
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

func checkHTTP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_http", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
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
		return 3, fmt.Sprintf("UNKNOWN - check_http args: %v", err)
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
	followMode := followFlag.mode
	followRedirects := followMode == "follow"

	tcpNet, err := forcedTCPNetwork(*useV4, *useV6)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_http %v", err)
	}
	maxAge, err := parseMaxAgeDuration(*maxAgeRaw)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_http -M: %v", err)
	}

	expectedCodes, expectedLabel, err := parseExpectedHTTPStatuses(*expectedRaw)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_http -e: %v", err)
	}
	warnRange, err := perfdata.ParseRange(*warnRaw)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_http -w: %v", err)
	}
	critRange, err := perfdata.ParseRange(*critRaw)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_http -c: %v", err)
	}

	var matchRe *regexp.Regexp
	if *regexRaw != "" || *regexIRaw != "" {
		if *regexRaw != "" && *regexIRaw != "" {
			return 3, "UNKNOWN - check_http cannot combine -r and -R"
		}
		pat := *regexRaw
		if *regexIRaw != "" {
			pat = "(?i)" + *regexIRaw
		}
		if len(pat) > maxHTTPRegexLen {
			return 3, fmt.Sprintf("UNKNOWN - check_http regex exceeds %d bytes", maxHTTPRegexLen)
		}
		matchRe, err = regexp.Compile(pat)
		if err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_http invalid regex: %v", err)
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
		return 3, fmt.Sprintf("UNKNOWN - check_http invalid method %q", httpMethod)
	}

	var headerHostOverride string
	target := strings.TrimSpace(*urlFlag)
	connectIP := strings.TrimSpace(*ipOverride)
	if !hasHTTPPrefix(target) {
		baseHost := strings.TrimSpace(*host)
		if baseHost == "" {
			baseHost = connectIP
		}
		if baseHost == "" {
			return 3, "UNKNOWN - check_http requires -H, -I, or full URL in -u"
		}
		if hasHTTPPrefix(baseHost) {
			if target != "" && !strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "?") && !strings.HasPrefix(target, "#") {
				target = "/" + target
			}
			target = strings.TrimRight(baseHost, "/") + target
		} else {
			scheme := "http"
			if *useTLS {
				scheme = "https"
			}
			authority := baseHost
			if *port > 0 {
				authority = net.JoinHostPort(baseHost, strconv.Itoa(*port))
			}
			if target != "" && !strings.HasPrefix(target, "/") {
				target = "/" + target
			}
			target = fmt.Sprintf("%s://%s%s", scheme, authority, target)
		}
	} else if strings.TrimSpace(*host) != "" && !hasHTTPPrefix(*host) {
		headerHostOverride = strings.TrimSpace(*host)
	}

	parsedURL, err := env.Policy.ValidateURL(target)
	safeTarget := sanitizeTargetURL(target)
	if err != nil {
		return 2, fmt.Sprintf("HTTP CRITICAL - %s: %s", safeTarget, sanitizeHTTPError(err))
	}

	var ipLiteral netip.Addr
	if connectIP != "" {
		ipLiteral, err = netip.ParseAddr(connectIP)
		if err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_http -I invalid IP %q: %v", connectIP, err)
		}
		if ipErr := env.Policy.ValidateIP(ipLiteral); ipErr != nil {
			return 2, fmt.Sprintf("HTTP CRITICAL - %s (-I %s): %s", safeTarget, connectIP, sanitizeHTTPError(ipErr))
		}
	}

	sniOverride := strings.TrimSpace(*sniName)
	var client *http.Client
	if connectIP != "" || sniOverride != "" || tcpNet != "tcp" {
		dialer := env.dialerOrDefault()
		tr := netguard.NewTransport(env.Policy, *insecure)
		if tr.TLSClientConfig != nil {
			tr.TLSClientConfig.ClientSessionCache = env.TLSSessionCache
		}
		initialHost := strings.ToLower(strings.TrimSuffix(parsedURL.Hostname(), "."))
		overrideHost := ""
		if connectIP != "" {
			overrideHost = ipLiteral.WithZone("").Unmap().String()
		}
		tr.DialContext = func(dCtx context.Context, network, addr string) (net.Conn, error) {
			dialNet := network
			if tcpNet != "tcp" && strings.HasPrefix(network, "tcp") {
				dialNet = tcpNet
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
		if overrideHost != "" || sniOverride != "" {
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
						InsecureSkipVerify: *insecure, // #nosec G402 -- explicit caller opt-in for probe -k flag
					}
				}
				// Apply --sni override only to the initial target host; reset SNI to the
				// redirected host on cross-host redirects.
				if sniOverride != "" && strings.EqualFold(strings.TrimSuffix(h, "."), initialHost) {
					tlsCfg.ServerName = sniOverride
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
		defer client.CloseIdleConnections()
	} else {
		client = env.HTTPClient
		if *insecure {
			client = env.InsecureHTTPClient
		}
		if client == nil {
			client = netguard.NewHTTPClient(env.Policy, 0, *insecure)
			client.Timeout = 0
			defer client.CloseIdleConnections()
		}
	}
	if !followRedirects {
		// Copy client value so disabling redirects never mutates the shared pooled client.
		copied := *client
		copied.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client = &copied
	}

	var bodyReader io.Reader
	if *postBody != "" {
		bodyReader = strings.NewReader(*postBody)
	}
	req, err := http.NewRequestWithContext(ctx, httpMethod, target, bodyReader)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - invalid URL %q: %s", safeTarget, sanitizeHTTPError(err))
	}
	if headerHostOverride != "" {
		req.Host = headerHostOverride
	}
	if *contentType != "" {
		req.Header.Set("Content-Type", strings.TrimSpace(*contentType))
	} else if *postBody != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if *basicAuth != "" {
		encoded := base64.StdEncoding.EncodeToString([]byte(*basicAuth))
		req.Header.Set("Authorization", "Basic "+encoded)
	}
	if *proxyAuth != "" {
		encoded := base64.StdEncoding.EncodeToString([]byte(*proxyAuth))
		req.Header.Set("Proxy-Authorization", "Basic "+encoded)
	}
	for _, h := range customHeaders {
		k, v, ok := strings.Cut(h, ":")
		if !ok || strings.TrimSpace(k) == "" {
			return 3, "UNKNOWN - check_http invalid --header format (expected Key: Value)"
		}
		hk := strings.TrimSpace(k)
		hv := strings.TrimSpace(v)
		if strings.EqualFold(hk, "Host") {
			req.Host = hv
			continue
		}
		req.Header.Add(hk, hv)
	}

	clk := env.clockOrReal()
	start := clk.Now()
	resp, err := client.Do(req)
	elapsed := max(clk.Now().Sub(start), 0)
	elapsedMs := float64(elapsed.Microseconds()) / 1000.0
	if err != nil {
		return 2, fmt.Sprintf("HTTP CRITICAL - %s: %s", safeTarget, sanitizeHTTPError(err))
	}
	defer func() {
		// Close drains the rest in the background, too late for the next check to reuse the
		// connection. With --no-body the rest may never come: do not wait for it.
		if !*noBody {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxHTTPDrainRemainBytes)) //nolint:errcheck // best-effort HTTP response drain for keep-alive reuse
		}
		_ = resp.Body.Close()
	}()

	var bodyLen int
	var decodedBody string
	needBody := !*noBody && (*substring != "" || matchRe != nil)
	if *noBody {
		// Do not wait for or read body; close response cleanly.
		bodyLen = 0
	} else if !needBody {
		n, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxHTTPCheckBodyBytes))
		if readErr != nil {
			return 2, fmt.Sprintf("HTTP CRITICAL - read body failed: %v", readErr)
		}
		bodyLen = int(n)
	} else {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHTTPCheckBodyBytes))
		if readErr != nil {
			return 2, fmt.Sprintf("HTTP CRITICAL - read body failed: %v", readErr)
		}
		bodyLen = len(body)
		decodedBody = textenc.DecodeHTTPBody(body, resp.Header.Get("Content-Type"))
	}

	verboseSuffix := ""
	if *verbose {
		loc := resp.Header.Get("Location")
		if loc != "" {
			verboseSuffix = fmt.Sprintf(" [%s %s -> %d Location=%s]", httpMethod, safeTarget, resp.StatusCode, sanitizeTargetURL(loc))
		} else {
			verboseSuffix = fmt.Sprintf(" [%s %s -> %d]", httpMethod, safeTarget, resp.StatusCode)
		}
	}

	perf := fmt.Sprintf("time=%.2fms;%s;%s;0 size=%dB;;;", elapsedMs, perfdata.FormatRangePerf(warnRange, 1000), perfdata.FormatRangePerf(critRange, 1000), bodyLen)
	isRedirect := resp.StatusCode >= 300 && resp.StatusCode < 400
	skipStatusCheck := false
	if isRedirect {
		switch followMode {
		case "ok":
			skipStatusCheck = true
		case "warning":
			return 1, fmt.Sprintf("HTTP WARNING - %d redirect%s | %s", resp.StatusCode, verboseSuffix, perf)
		case "critical":
			return 2, fmt.Sprintf("HTTP CRITICAL - %d redirect%s | %s", resp.StatusCode, verboseSuffix, perf)
		}
	}
	if !skipStatusCheck && !slices.Contains(expectedCodes, resp.StatusCode) {
		return 2, fmt.Sprintf("HTTP CRITICAL - %d (expected %s) in %.1fms%s | %s", resp.StatusCode, expectedLabel, elapsedMs, verboseSuffix, perf)
	}
	if maxAge > 0 {
		dateHdr := strings.TrimSpace(resp.Header.Get("Last-Modified"))
		if dateHdr == "" {
			dateHdr = strings.TrimSpace(resp.Header.Get("Date"))
		}
		if dateHdr == "" {
			return 2, fmt.Sprintf("HTTP CRITICAL - missing Last-Modified/Date header for -M check%s | %s", verboseSuffix, perf)
		}
		docTime, parseErr := http.ParseTime(dateHdr)
		if parseErr != nil {
			return 2, fmt.Sprintf("HTTP CRITICAL - invalid Last-Modified/Date header %q%s | %s", dateHdr, verboseSuffix, perf)
		}
		age := clk.Now().Sub(docTime)
		if age > maxAge {
			return 2, fmt.Sprintf("HTTP CRITICAL - document age %s exceeds max-age %s%s | %s", age.Truncate(time.Second), maxAge, verboseSuffix, perf)
		}
	}
	if !*noBody {
		if *substring != "" && !strings.Contains(decodedBody, *substring) {
			return 2, fmt.Sprintf("HTTP CRITICAL - substring %q not found%s | %s", *substring, verboseSuffix, perf)
		}
		if matchRe != nil {
			matched := matchRe.MatchString(decodedBody)
			if *invertRegex {
				if matched {
					return 2, fmt.Sprintf("HTTP CRITICAL - inverted pattern %q matched%s | %s", matchRe.String(), verboseSuffix, perf)
				}
			} else if !matched {
				return 2, fmt.Sprintf("HTTP CRITICAL - pattern %q not found%s | %s", matchRe.String(), verboseSuffix, perf)
			}
		}
	}
	elapsedSec := elapsed.Seconds()
	if critRange.AlertsScalarOrRange(elapsedSec, true) {
		return 2, fmt.Sprintf("HTTP CRITICAL - %d in %.1fms (threshold %s)%s | %s", resp.StatusCode, elapsedMs, critRange.Raw, verboseSuffix, perf)
	}
	if warnRange.AlertsScalarOrRange(elapsedSec, true) {
		return 1, fmt.Sprintf("HTTP WARNING - %d in %.1fms (threshold %s)%s | %s", resp.StatusCode, elapsedMs, warnRange.Raw, verboseSuffix, perf)
	}
	return 0, fmt.Sprintf("HTTP OK - %d %s (%d bytes in %.1fms)%s | %s", resp.StatusCode, http.StatusText(resp.StatusCode), bodyLen, elapsedMs, verboseSuffix, perf)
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

func checkTCP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_tcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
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
		return 3, fmt.Sprintf("UNKNOWN - check_tcp args: %v", err)
	}
	if *host == "" || *port < 1 || *port > 65535 {
		return 3, "UNKNOWN - check_tcp requires -H and -p (1..65535)"
	}
	tcpNet, err := forcedTCPNetwork(*useV4, *useV6)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_tcp %v", err)
	}
	if *maxBytes < 1 {
		return 3, fmt.Sprintf("UNKNOWN - check_tcp -m must be >= 1, got %d", *maxBytes)
	}
	readLimit := min(*maxBytes, maxHTTPCheckBodyBytes)
	certWarnDays, certCritDays, err := parseCertExpiryDaysFlag(*certDaysRaw)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_tcp -D: %v", err)
	}
	warnRange, err := perfdata.ParseRange(*warnRaw)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_tcp -w: %v", err)
	}
	critRange, err := perfdata.ParseRange(*critRaw)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_tcp -c: %v", err)
	}

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	clk := env.clockOrReal()
	start := clk.Now()
	conn, err := env.dialerOrDefault().DialContext(ctx, tcpNet, addr)
	if err != nil {
		return 2, fmt.Sprintf("TCP CRITICAL - %s unreachable: %v", addr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	var tlsState *tls.ConnectionState
	if *useTLS {
		// Skip session cache when checking cert expiry (-D) so we always inspect the live leaf cert.
		var sessCache tls.ClientSessionCache
		if *certDaysRaw == "" {
			sessCache = env.TLSSessionCache
		}
		tConn := tls.Client(conn, &tls.Config{
			ServerName:         *host,
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: *insecure, // #nosec G402 -- explicit -k opt-in
			ClientSessionCache: sessCache,
		})
		if err := tConn.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return 2, fmt.Sprintf("TCP CRITICAL - %s TLS handshake failed: %v", addr, err)
		}
		st := tConn.ConnectionState()
		tlsState = &st
		conn = tConn
	}
	defer func() { _ = conn.Close() }()

	if *sendStr != "" {
		if _, err := io.WriteString(conn, expandEscapes(*sendStr)); err != nil {
			return 2, fmt.Sprintf("TCP CRITICAL - %s send failed: %v", addr, err)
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
					return 2, fmt.Sprintf("TCP CRITICAL - %s read failed: %v", addr, readErr)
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
		return 2, fmt.Sprintf("TCP CRITICAL - %s unexpected response (missing %q) | %s", addr, *expectStr, perf)
	}
	if tlsState != nil && len(tlsState.PeerCertificates) > 0 && *certDaysRaw != "" {
		daysLeft := tlsState.PeerCertificates[0].NotAfter.Sub(clk.Now()).Hours() / 24.0
		perf += fmt.Sprintf(" cert_days_left=%.1f;%.0f;%.0f;0", daysLeft, certWarnDays, certCritDays)
		if certCritDays > 0 && daysLeft <= certCritDays {
			return 2, fmt.Sprintf("TCP CRITICAL - %s cert expires in %.1f days | %s", addr, daysLeft, perf)
		}
		if certWarnDays > 0 && daysLeft <= certWarnDays {
			return 1, fmt.Sprintf("TCP WARNING - %s cert expires in %.1f days | %s", addr, daysLeft, perf)
		}
	}
	if critRange.AlertsScalarOrRange(elapsedMs, true) {
		return 2, fmt.Sprintf("TCP CRITICAL - %s connect %.2fms (threshold %s) | %s", addr, elapsedMs, critRange.Raw, perf)
	}
	if warnRange.AlertsScalarOrRange(elapsedMs, true) {
		return 1, fmt.Sprintf("TCP WARNING - %s connect %.2fms (threshold %s) | %s", addr, elapsedMs, warnRange.Raw, perf)
	}
	return 0, fmt.Sprintf("TCP OK - %s connected in %.2fms | %s", addr, elapsedMs, perf)
}

func checkDNS(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_dns", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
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
		return 3, fmt.Sprintf("UNKNOWN - check_dns args: %v", err)
	}
	if *host == "" {
		return 3, "UNKNOWN - check_dns requires -H"
	}
	if *useV4 && *useV6 {
		return 3, "UNKNOWN - check_dns cannot combine -4 and -6"
	}
	if math.IsNaN(*timeoutSec) || math.IsInf(*timeoutSec, 0) || *timeoutSec < 0 {
		return 3, fmt.Sprintf("UNKNOWN - check_dns invalid -t timeout %g", *timeoutSec)
	}
	if *timeoutSec > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*timeoutSec*float64(time.Second)))
		defer cancel()
	}
	qtype, qtypeName, err := parseDNSRecordType(*qtypeFlag)
	if err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_dns -q: %v", err)
	}
	var (
		hasWarn, hasCrit     bool
		warnRange, critRange perfdata.Range
		warnPerf, critPerf   string
	)
	if s := strings.TrimSpace(*warnRaw); s != "" {
		r, err := perfdata.ParseRange(s)
		if err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_dns -w: %v", err)
		}
		hasWarn = true
		warnRange = r
		warnPerf = perfdata.FormatRangePerf(r, 1000)
	}
	if s := strings.TrimSpace(*critRaw); s != "" {
		r, err := perfdata.ParseRange(s)
		if err != nil {
			return 3, fmt.Sprintf("UNKNOWN - check_dns -c: %v", err)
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
		return 2, fmt.Sprintf("DNS CRITICAL - %s (%s) lookup failed: %v", *host, qtypeName, lookupErr)
	}
	if len(addrs) == 0 {
		return 2, fmt.Sprintf("DNS CRITICAL - %s (%s) returned no records", *host, qtypeName)
	}
	perf := fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, warnPerf, critPerf)
	if *expectAuth && !authoritative {
		return 2, fmt.Sprintf("DNS CRITICAL - %s (%s) answer is not authoritative | %s", *host, qtypeName, perf)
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
			return 2, fmt.Sprintf("DNS CRITICAL - %s resolved %v (expected %s) | %s", *host, addrs, *expected, perf)
		}
	}
	elapsedSec := elapsed.Seconds()
	if hasCrit && critRange.AlertsScalarOrRange(elapsedSec, true) {
		return 2, fmt.Sprintf("DNS CRITICAL - %s (%s) resolves to %s (%.2fms, threshold %s) | %s", *host, qtypeName, strings.Join(addrs, ","), elapsedMs, critRange.Raw, perf)
	}
	if hasWarn && warnRange.AlertsScalarOrRange(elapsedSec, true) {
		return 1, fmt.Sprintf("DNS WARNING - %s (%s) resolves to %s (%.2fms, threshold %s) | %s", *host, qtypeName, strings.Join(addrs, ","), elapsedMs, warnRange.Raw, perf)
	}
	return 0, fmt.Sprintf("DNS OK - %s (%s) resolves to %s (%.2fms) | %s", *host, qtypeName, strings.Join(addrs, ","), elapsedMs, perf)
}

func checkTLS(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_tls", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	host := fs.String("H", "", "host")
	port := fs.Int("p", 443, "port")
	warnDays := fs.Float64("w", 30, "warning days before expiry")
	critDays := fs.Float64("c", 7, "critical days before expiry")
	insecure := fs.Bool("k", false, "skip CA verification (still measures expiry)")
	if err := fs.Parse(args); err != nil {
		return 3, fmt.Sprintf("UNKNOWN - check_tls args: %v", err)
	}
	if *host == "" || *port < 1 || *port > 65535 {
		return 3, "UNKNOWN - check_tls requires -H and -p (1..65535)"
	}

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	rawConn, err := env.dialerOrDefault().DialContext(ctx, "tcp", addr)
	if err != nil {
		return 2, fmt.Sprintf("TLS CRITICAL - %s handshake failed: %v", addr, err)
	}

	// No session cache here: a resumed session would report the certificate seen the first time.
	tlsCfg := &tls.Config{
		ServerName:         *host,
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: *insecure, // #nosec G402 -- explicit -k opt-in for expiry checks on self-signed certs
	}
	tlsConn := tls.Client(rawConn, tlsCfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return 2, fmt.Sprintf("TLS CRITICAL - %s handshake failed: %v", addr, err)
	}
	defer func() { _ = tlsConn.Close() }()

	state := tlsConn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return 2, fmt.Sprintf("TLS CRITICAL - %s presented no certificates", addr)
	}
	leaf := state.PeerCertificates[0]
	clk := env.clockOrReal()
	daysLeft := leaf.NotAfter.Sub(clk.Now()).Hours() / 24.0
	perf := fmt.Sprintf("cert_days_left=%.1f;%.0f;%.0f;0", daysLeft, *warnDays, *critDays)
	if daysLeft <= *critDays {
		return 2, fmt.Sprintf("TLS CRITICAL - %s expires in %.1f days (%s) | %s", addr, daysLeft, leaf.NotAfter.Format("2006-01-02"), perf)
	}
	if daysLeft <= *warnDays {
		return 1, fmt.Sprintf("TLS WARNING - %s expires in %.1f days (%s) | %s", addr, daysLeft, leaf.NotAfter.Format("2006-01-02"), perf)
	}
	return 0, fmt.Sprintf("TLS OK - %s valid for %.1f days (CN=%s) | %s", addr, daysLeft, leaf.Subject.CommonName, perf)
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
	fs := flag.NewFlagSet("check_sim", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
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
		return 3, fmt.Sprintf("UNKNOWN - check_sim args: %v", err)
	}

	nowUnix := env.clockOrReal().Now().Unix()
	nowSec := float64(nowUnix)
	wave := math.Sin(nowSec/35.0+*phase)*0.65 + math.Cos(nowSec/13.0+*phase)*0.35
	val := *base + *amp*wave
	if val < 0 {
		val = 0
	}

	code := 0
	statusWord := "OK"
	switch strings.ToLower(*mode) {
	case "ok":
		code, statusWord = 0, "OK"
	case "warn":
		code, statusWord = 1, "WARNING"
		if val < *warn {
			val = *warn + math.Abs(*amp)*0.25 + 1
		}
	case "crit":
		code, statusWord = 2, "CRITICAL"
		if val < *crit {
			val = *crit + math.Abs(*amp)*0.35 + 1
		}
	case "flaky":
		if int(nowUnix/12)%2 == 0 {
			code, statusWord = 2, "CRITICAL"
			val = *crit + math.Abs(*amp)*0.4
		} else {
			code, statusWord = 0, "OK"
		}
	case "wave":
		if *crit > 0 && val >= *crit {
			code, statusWord = 2, "CRITICAL"
		} else if *warn > 0 && val >= *warn {
			code, statusWord = 1, "WARNING"
		}
	default:
		return 3, fmt.Sprintf("UNKNOWN - unsupported check_sim mode %q", *mode)
	}

	prefix := *msg
	if prefix == "" {
		prefix = fmt.Sprintf("%s %s", strings.ToUpper(*metric), statusWord)
	} else {
		prefix = fmt.Sprintf("%s %s", prefix, statusWord)
	}
	return code, fmt.Sprintf("%s - %s=%.2f%s | %s=%.2f%s;%.2f;%.2f;0;",
		prefix, *metric, val, *uom, *metric, val, *uom, *warn, *crit)
}
