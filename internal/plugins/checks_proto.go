// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cepalle/fushinban/internal/perfdata"
)

func checkJSON(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := newCheckFlagSet("check_json")
	host := fs.String("H", "", "hostname or base URL")
	urlFlag := fs.String("u", "", "full URL or path")
	port := fs.Int("p", 0, "port")
	useTLS := fs.Bool("S", false, "use HTTPS")
	insecure := fs.Bool("k", false, "skip TLS verification")
	method := fs.String("m", http.MethodGet, "HTTP method (GET, HEAD, POST)")
	expectedRaw := fs.String("e", "200", "expected HTTP status code(s), comma-separated")
	var headers multiStringFlag
	fs.Var(&headers, "header", "extra HTTP header 'Key: Value' (repeatable)")
	bearer := fs.String("bearer", "", "Bearer token")
	pathFlag := fs.String("path", "", "dot-path to JSON field (e.g. components.db.status or items.0.value); empty for the whole document")
	expect := fs.String("expect", "", "expected string representation at --path")
	contains := fs.String("contains", "", "expected substring at --path")
	warnRaw := fs.String("w", "", "warning numeric range for extracted value")
	critRaw := fs.String("c", "", "critical numeric range for extracted value")
	label := fs.String("l", "value", "perfdata metric label for extracted numeric value")
	timeWarnRaw := fs.String("time-warn", "", "warning HTTP latency range in seconds")
	timeCritRaw := fs.String("time-crit", "", "critical HTTP latency range in seconds")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_json args: %v", err)
	}

	httpMethod := strings.ToUpper(strings.TrimSpace(*method))
	switch httpMethod {
	case http.MethodGet, http.MethodHead, http.MethodPost:
	default:
		return probeResultf(3, "", "UNKNOWN - check_json invalid method %q (expected GET, HEAD, or POST)", *method)
	}
	expectedCodes, expectedLabel, err := parseExpectedHTTPStatuses(*expectedRaw)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_json -e: %v", err)
	}
	target, err := resolveHTTPTarget(*host, *urlFlag, *port, *useTLS)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_json %v", err)
	}

	hdrMap := map[string]string{"Accept": "application/json"}
	parsedHeaders, err := parseHeaderFlags(headers)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_json %v", err)
	}
	for _, kv := range parsedHeaders {
		hdrMap[kv.key] = kv.value
	}
	if tok := strings.TrimSpace(*bearer); tok != "" {
		hdrMap["Authorization"] = "Bearer " + tok
	}

	statusCode, _, body, elapsedMs, err := doPluginHTTPRequest(ctx, env, *insecure, httpMethod, target, hdrMap, nil)
	if err != nil {
		return probeResultf(2, "", "JSON CRITICAL - %v", err)
	}
	timeCode, basePerf, timeNote, err := evalLatency(elapsedMs, *timeWarnRaw, *timeCritRaw)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_json time threshold %v", err)
	}
	if !slices.Contains(expectedCodes, statusCode) {
		return probeResultf(2, basePerf, "JSON CRITICAL - HTTP %d (expected %s) in %.1fms", statusCode, expectedLabel, elapsedMs)
	}

	path := strings.TrimSpace(*pathFlag)
	hasThreshold := strings.TrimSpace(*warnRaw) != "" || strings.TrimSpace(*critRaw) != ""
	testsValue := hasThreshold || *expect != "" || *contains != ""
	if httpMethod == http.MethodHead {
		if testsValue || path != "" {
			return 3, "UNKNOWN - check_json -m HEAD has no body: --path, --expect, --contains, -w and -c need GET or POST"
		}
		return probeResultf(timeCode, basePerf, "JSON %s - HTTP %d in %.1fms%s", severityWord(timeCode), statusCode, elapsedMs, timeNote)
	}

	var doc any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return probeResultf(2, basePerf, "JSON CRITICAL - invalid JSON response (HTTP %d, %.1fms): %v", statusCode, elapsedMs, err)
	}
	if path == "" && !testsValue {
		return probeResultf(timeCode, basePerf, "JSON %s - valid JSON HTTP %d (%d bytes in %.1fms)%s", severityWord(timeCode), statusCode, len(body), elapsedMs, timeNote)
	}

	val, name := doc, "document"
	if path != "" {
		var found bool
		if val, found = lookupJSONPath(doc, path); !found {
			return probeResultf(2, basePerf, "JSON CRITICAL - path %q not found", path)
		}
		name = path
	}
	switch val.(type) {
	case map[string]any, []any:
		if hasThreshold || *expect != "" {
			return probeResultf(3, basePerf, "UNKNOWN - check_json %s is not a single value: --expect, -w and -c need a more precise --path", name)
		}
	}
	valStr := formatJSONScalar(val)
	if *expect != "" && valStr != *expect {
		return probeResultf(2, basePerf, "JSON CRITICAL - %s=%q (expected %q)", name, truncateSnippet(valStr, 80), *expect)
	}
	if *contains != "" && !strings.Contains(valStr, *contains) {
		return probeResultf(2, basePerf, "JSON CRITICAL - %s=%q does not contain %q", name, truncateSnippet(valStr, 80), *contains)
	}

	worst, note, perf := timeCode, timeNote, basePerf
	if num, ok := toJSONFloat(val); ok {
		valCode, wp, cp, wl, cl, err := evalNumericRanges(num, *warnRaw, *critRaw)
		if err != nil {
			return probeResultf(3, "", "UNKNOWN - check_json %v", err)
		}
		perf = fmt.Sprintf("%s=%s;%s;%s %s", sanitizeMetricLabel(*label), formatNumber(num), wp, cp, basePerf)
		if valCode > worst {
			worst, note = valCode, thresholdNote(valCode, wl, cl)
		}
	} else if hasThreshold {
		return probeResultf(3, basePerf, "UNKNOWN - check_json %s is non-numeric (%q) for -w/-c", name, truncateSnippet(valStr, 40))
	}
	return probeResultf(worst, perf, "JSON %s - %s=%s in %.1fms%s", severityWord(worst), name, truncateSnippet(valStr, 80), elapsedMs, note)
}

func lookupJSONPath(doc any, rawPath string) (any, bool) {
	cur := doc
	for seg := range strings.SplitSeq(strings.TrimSpace(rawPath), ".") {
		if seg == "" {
			continue
		}
		switch node := cur.(type) {
		case map[string]any:
			v, ok := node[seg]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func formatJSONScalar(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

func toJSONFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

type smtpCheckConfig struct {
	host        string
	port        int
	startTLS    bool
	implicitTLS bool
	insecure    bool
	authMech    string
	authUser    string
	authPass    string
	customCmd   string
	mailFrom    string
	expect      string
	warnRange   perfdata.Range
	critRange   perfdata.Range
	certWarn    float64
	certCrit    float64
}

func parseSMTPCheckArgs(args []string) (smtpCheckConfig, error) {
	fs := newCheckFlagSet("check_smtp")
	host := fs.String("H", "", "SMTP hostname")
	port := fs.Int("p", 0, "SMTP port (default 25, or 465 with --implicit-tls)")
	startTLS := fs.Bool("starttls", false, "negotiate STARTTLS")
	implicitTLS := fs.Bool("implicit-tls", false, "use implicit TLS from connect")
	insecure := fs.Bool("k", false, "skip TLS certificate verification")
	authType := fs.String("A", "", "SMTP AUTH mechanism (PLAIN or LOGIN)")
	authUser := fs.String("U", "", "SMTP AUTH username")
	authPass := fs.String("P", "", "SMTP AUTH password")
	customCmd := fs.String("C", "", "custom SMTP command to send after greeting/auth")
	mailFrom := fs.String("f", "", "sender email address for MAIL FROM + RSET probe")
	fs.Bool("n", false, "accepted for compatibility: EHLO is only sent when TLS, auth, -f or -C need it")
	expect := fs.String("e", "220", "expected greeting substring")
	warnRaw := fs.String("w", "2.0", "warning seconds (or Nagios range)")
	critRaw := fs.String("c", "5.0", "critical seconds (or Nagios range)")
	certDaysRaw := fs.String("D", "", "TLS cert expiry threshold <warn>[,<crit>] days (alias for --cert-warn/--cert-crit)")
	certWarn := fs.Float64("cert-warn", 0, "warning days before TLS cert expiry (0 disables)")
	certCrit := fs.Float64("cert-crit", 0, "critical days before TLS cert expiry (0 disables)")
	if err := fs.Parse(args); err != nil {
		return smtpCheckConfig{}, fmt.Errorf("args: %w", err)
	}
	if strings.TrimSpace(*host) == "" {
		return smtpCheckConfig{}, errors.New("requires -H")
	}
	if *certDaysRaw != "" {
		dw, dc, err := parseCertExpiryDaysFlag(*certDaysRaw)
		if err != nil {
			return smtpCheckConfig{}, fmt.Errorf("-D: %w", err)
		}
		*certWarn, *certCrit = dw, dc
	}
	if *startTLS && *implicitTLS {
		return smtpCheckConfig{}, errors.New("cannot combine --starttls and --implicit-tls")
	}
	authMech := strings.ToUpper(strings.TrimSpace(*authType))
	if authMech != "" && authMech != "PLAIN" && authMech != "LOGIN" {
		return smtpCheckConfig{}, fmt.Errorf("unsupported -A auth mechanism %q (PLAIN|LOGIN)", *authType)
	}
	if (authMech != "" || *authUser != "" || *authPass != "") && (*authUser == "" || *authPass == "") {
		return smtpCheckConfig{}, errors.New("auth requires both -U and -P")
	}
	if strings.ContainsAny(*customCmd, "\r\n\x00") {
		return smtpCheckConfig{}, errors.New("-C must not contain CR, LF, or NUL")
	}
	if strings.ContainsAny(*mailFrom, "\r\n\x00<>") {
		return smtpCheckConfig{}, errors.New("-f must not contain CR, LF, NUL, or angle brackets")
	}
	if authMech == "" && *authUser != "" {
		authMech = "PLAIN"
	}
	p := *port
	if p == 0 {
		if *implicitTLS {
			p = 465
		} else {
			p = 25
		}
	}
	if p < 1 || p > 65535 {
		return smtpCheckConfig{}, errors.New("port must be 1..65535")
	}
	warnRange, err := perfdata.ParseRange(*warnRaw)
	if err != nil {
		return smtpCheckConfig{}, fmt.Errorf("-w: %w", err)
	}
	critRange, err := perfdata.ParseRange(*critRaw)
	if err != nil {
		return smtpCheckConfig{}, fmt.Errorf("-c: %w", err)
	}
	return smtpCheckConfig{
		host:        *host,
		port:        p,
		startTLS:    *startTLS,
		implicitTLS: *implicitTLS,
		insecure:    *insecure,
		authMech:    authMech,
		authUser:    *authUser,
		authPass:    *authPass,
		customCmd:   strings.TrimSpace(*customCmd),
		mailFrom:    strings.TrimSpace(*mailFrom),
		expect:      *expect,
		warnRange:   warnRange,
		critRange:   critRange,
		certWarn:    *certWarn,
		certCrit:    *certCrit,
	}, nil
}

func smtpSendEHLO(conn io.Writer, br *bufio.Reader, addr string) *probeFailure {
	if _, err := fmt.Fprintf(conn, "EHLO fushinban.local\r\n"); err != nil {
		return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s EHLO write failed: %v", addr, err))
	}
	ehloResp, err := readSMTPResponse(br)
	if err != nil || !strings.HasPrefix(ehloResp, "250") {
		return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s EHLO failed: %q", addr, truncateSnippet(ehloResp, 80)))
	}
	return nil
}

func smtpAuthenticate(conn io.Writer, br *bufio.Reader, addr, mech, user, pass string) *probeFailure {
	switch mech {
	case "PLAIN":
		tok := base64.StdEncoding.EncodeToString([]byte("\x00" + user + "\x00" + pass))
		if _, err := fmt.Fprintf(conn, "AUTH PLAIN %s\r\n", tok); err != nil {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s AUTH PLAIN write failed", addr))
		}
		authResp, err := readSMTPResponse(br)
		if err != nil || !strings.HasPrefix(authResp, "235") {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s AUTH PLAIN rejected: %q", addr, truncateSnippet(authResp, 80)))
		}
	case "LOGIN":
		if _, err := fmt.Fprintf(conn, "AUTH LOGIN\r\n"); err != nil {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s AUTH LOGIN write failed", addr))
		}
		uPrompt, err := readSMTPResponse(br)
		if err != nil || !strings.HasPrefix(uPrompt, "334") {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s AUTH LOGIN failed: %q", addr, truncateSnippet(uPrompt, 80)))
		}
		if _, err := fmt.Fprintf(conn, "%s\r\n", base64.StdEncoding.EncodeToString([]byte(user))); err != nil {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s AUTH LOGIN user write failed", addr))
		}
		pPrompt, err := readSMTPResponse(br)
		if err != nil || !strings.HasPrefix(pPrompt, "334") {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s AUTH LOGIN user rejected: %q", addr, truncateSnippet(pPrompt, 80)))
		}
		if _, err := fmt.Fprintf(conn, "%s\r\n", base64.StdEncoding.EncodeToString([]byte(pass))); err != nil {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s AUTH LOGIN pass write failed", addr))
		}
		authResp, err := readSMTPResponse(br)
		if err != nil || !strings.HasPrefix(authResp, "235") {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s AUTH LOGIN rejected: %q", addr, truncateSnippet(authResp, 80)))
		}
	}
	return nil
}

func smtpRunOptionalProbes(conn io.Writer, br *bufio.Reader, addr, mailFrom, customCmd string) *probeFailure {
	if mailFrom != "" {
		if _, err := fmt.Fprintf(conn, "MAIL FROM:<%s>\r\n", mailFrom); err != nil {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s MAIL FROM write failed: %v", addr, err))
		}
		mfResp, err := readSMTPResponse(br)
		if err != nil || !strings.HasPrefix(mfResp, "250") {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s MAIL FROM rejected: %q", addr, truncateSnippet(mfResp, 80)))
		}
		_, _ = fmt.Fprintf(conn, "RSET\r\n") //nolint:errcheck // best-effort SMTP reset after MAIL FROM probe
		_, _ = readSMTPResponse(br)          //nolint:errcheck // the answer to RSET changes nothing
	}
	if customCmd != "" {
		if _, err := fmt.Fprintf(conn, "%s\r\n", customCmd); err != nil {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s custom command write failed: %v", addr, err))
		}
		cmdResp, err := readSMTPResponse(br)
		if err != nil || (len(cmdResp) >= 1 && (cmdResp[0] == '4' || cmdResp[0] == '5')) {
			return newProbeFailure(probeResultf(2, "", "SMTP CRITICAL - %s command %q failed: %q", addr, customCmd, truncateSnippet(cmdResp, 80)))
		}
	}
	return nil
}

func evaluateSMTPResult(cfg smtpCheckConfig, addr, banner string, tlsState *tls.ConnectionState, elapsed time.Duration, now time.Time) (int, string) {
	elapsedMs := float64(elapsed.Microseconds()) / 1000.0
	perf := fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, perfdata.FormatRangePerf(cfg.warnRange, 1000), perfdata.FormatRangePerf(cfg.critRange, 1000))

	worst := 0
	var note string
	if cfg.certWarn > 0 || cfg.certCrit > 0 {
		if certCode, daysLeft, _, certPerf, ok := evalCertExpiry(tlsState, now, cfg.certWarn, cfg.certCrit, true); ok {
			perf += " " + certPerf
			if certCode > worst {
				worst = certCode
				note = fmt.Sprintf("cert expires in %.1f days", daysLeft)
			}
		}
	}

	elapsedSec := elapsed.Seconds()
	if cfg.critRange.AlertsScalarOrRange(elapsedSec, true) {
		worst = 2
		note = fmt.Sprintf("latency %.1fms (threshold %s)", elapsedMs, cfg.critRange.Raw)
	} else if cfg.warnRange.AlertsScalarOrRange(elapsedSec, true) && worst < 1 {
		worst = 1
		note = fmt.Sprintf("latency %.1fms (threshold %s)", elapsedMs, cfg.warnRange.Raw)
	}
	if note != "" {
		return probeResultf(worst, perf, "SMTP %s - %s (%s)", severityWord(worst), addr, note)
	}
	return probeResultf(0, perf, "SMTP OK - %s %.1fms (%s)", addr, elapsedMs, truncateSnippet(banner, 80))
}

func checkSMTP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	cfg, err := parseSMTPCheckArgs(args)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_smtp %v", err)
	}

	addr := net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port))
	clk := env.clockOrReal()
	start := clk.Now()

	// No TLS session cache here: a resumed session would report the certificate seen the first time.
	var (
		conn     net.Conn
		tlsState *tls.ConnectionState
	)
	if cfg.implicitTLS {
		tConn, st, tlsErr := dialTLSWithExpiry(ctx, env.dialerOrDefault(), "tcp", addr, cfg.host, cfg.insecure, nil)
		if tlsErr != nil {
			return probeResultf(2, "", "SMTP CRITICAL - %s TLS handshake failed: %v", addr, tlsErr)
		}
		tlsState = &st
		conn = tConn
	} else {
		rawConn, dialErr := env.dialerOrDefault().DialContext(ctx, "tcp", addr)
		if dialErr != nil {
			return probeResultf(2, "", "SMTP CRITICAL - %s connect failed: %v", addr, dialErr)
		}
		if deadline, ok := ctx.Deadline(); ok {
			_ = rawConn.SetDeadline(deadline)
		}
		conn = rawConn
	}
	defer func() { _ = conn.Close() }()

	br := bufio.NewReaderSize(io.LimitReader(conn, 16<<10), 4096)
	banner, err := readSMTPResponse(br)
	if err != nil {
		return probeResultf(2, "", "SMTP CRITICAL - %s greeting failed: %v", addr, err)
	}
	if cfg.expect != "" && !strings.Contains(banner, cfg.expect) {
		return probeResultf(2, "", "SMTP CRITICAL - %s unexpected greeting %q", addr, truncateSnippet(banner, 100))
	}

	if cfg.startTLS {
		if fail := smtpSendEHLO(conn, br, addr); fail != nil {
			return fail.code, fail.output
		}
		if _, err := fmt.Fprintf(conn, "STARTTLS\r\n"); err != nil {
			return probeResultf(2, "", "SMTP CRITICAL - %s STARTTLS write failed: %v", addr, err)
		}
		stResp, err := readSMTPResponse(br)
		if err != nil || !strings.HasPrefix(stResp, "220") {
			return probeResultf(2, "", "SMTP CRITICAL - %s STARTTLS rejected: %q", addr, truncateSnippet(stResp, 80))
		}
		tConn, st, tlsErr := handshakeTLS(ctx, conn, cfg.host, cfg.insecure, nil)
		if tlsErr != nil {
			return probeResultf(2, "", "SMTP CRITICAL - %s STARTTLS handshake failed: %v", addr, tlsErr)
		}
		tlsState = &st
		conn = tConn
		br = bufio.NewReaderSize(io.LimitReader(conn, 16<<10), 4096)
	} else if cfg.authMech != "" || cfg.customCmd != "" || cfg.mailFrom != "" {
		if fail := smtpSendEHLO(conn, br, addr); fail != nil {
			return fail.code, fail.output
		}
	}

	if fail := smtpAuthenticate(conn, br, addr, cfg.authMech, cfg.authUser, cfg.authPass); fail != nil {
		return fail.code, fail.output
	}
	if fail := smtpRunOptionalProbes(conn, br, addr, cfg.mailFrom, cfg.customCmd); fail != nil {
		return fail.code, fail.output
	}
	_, _ = fmt.Fprintf(conn, "QUIT\r\n") //nolint:errcheck // best-effort SMTP close
	return evaluateSMTPResult(cfg, addr, banner, tlsState, max(clk.Now().Sub(start), 0), clk.Now())
}

func readSMTPResponse(br *bufio.Reader) (string, error) {
	var lines []string
	for range 64 {
		line, err := br.ReadString('\n')
		if err != nil {
			return "", err
		}
		line = strings.TrimRight(line, "\r\n")
		lines = append(lines, line)
		if len(line) >= 4 && line[3] == ' ' {
			break
		}
		if len(line) < 4 {
			break
		}
	}
	return strings.Join(lines, " / "), nil
}

func checkSSH(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := newCheckFlagSet("check_ssh")
	host := fs.String("H", "", "SSH hostname")
	port := fs.Int("p", 22, "SSH port")
	expect := fs.String("e", "SSH-2.0", "expected banner prefix")
	remoteVer := fs.String("r", "", "expected remote SSH software/version substring (e.g. OpenSSH_9.6)")
	timeoutSec := fs.Float64("t", 0, "timeout in seconds (0 = inherit runner timeout)")
	useV4 := fs.Bool("4", false, "force IPv4")
	useV6 := fs.Bool("6", false, "force IPv6")
	warnRaw := fs.String("w", "2.0", "warning seconds (or Nagios range)")
	critRaw := fs.String("c", "5.0", "critical seconds (or Nagios range)")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_ssh args: %v", err)
	}
	if strings.TrimSpace(*host) == "" || *port < 1 || *port > 65535 {
		return 3, "UNKNOWN - check_ssh requires -H and -p (1..65535)"
	}
	tcpNet, err := forcedTCPNetwork(*useV4, *useV6)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_ssh %v", err)
	}
	if *timeoutSec < 0 {
		return probeResultf(3, "", "UNKNOWN - check_ssh invalid -t timeout %g", *timeoutSec)
	}
	if *timeoutSec > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*timeoutSec*float64(time.Second)))
		defer cancel()
	}
	warnRange, err := perfdata.ParseRange(*warnRaw)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_ssh -w: %v", err)
	}
	critRange, err := perfdata.ParseRange(*critRaw)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_ssh -c: %v", err)
	}

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	clk := env.clockOrReal()
	start := clk.Now()
	conn, err := env.dialerOrDefault().DialContext(ctx, tcpNet, addr)
	if err != nil {
		return probeResultf(2, "", "SSH CRITICAL - %s connect failed: %v", addr, err)
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	br := bufio.NewReaderSize(io.LimitReader(conn, 512), 512)
	banner, err := br.ReadString('\n')
	elapsed := max(clk.Now().Sub(start), 0)
	elapsedMs := float64(elapsed.Microseconds()) / 1000.0
	if err != nil && banner == "" {
		return probeResultf(2, "", "SSH CRITICAL - %s banner read failed: %v", addr, err)
	}
	banner = truncateSnippet(banner, 120)
	perf := fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, perfdata.FormatRangePerf(warnRange, 1000), perfdata.FormatRangePerf(critRange, 1000))
	if *expect != "" && !strings.HasPrefix(banner, *expect) {
		return probeResultf(2, perf, "SSH CRITICAL - %s unexpected banner %q (expected prefix %q)", addr, banner, *expect)
	}
	if rv := strings.TrimSpace(*remoteVer); rv != "" {
		parts := strings.SplitN(banner, "-", 3)
		versionPart := banner
		if len(parts) == 3 {
			versionPart = parts[2]
		}
		if versionPart != rv && !strings.HasPrefix(versionPart, rv) {
			return probeResultf(2, perf, "SSH CRITICAL - %s remote version %q (expected %q)", addr, versionPart, rv)
		}
	}
	elapsedSec := elapsed.Seconds()
	if critRange.AlertsScalarOrRange(elapsedSec, true) {
		return probeResultf(2, perf, "SSH CRITICAL - %s %.1fms (threshold %s) %s", addr, elapsedMs, critRange.Raw, banner)
	}
	if warnRange.AlertsScalarOrRange(elapsedSec, true) {
		return probeResultf(1, perf, "SSH WARNING - %s %.1fms (threshold %s) %s", addr, elapsedMs, warnRange.Raw, banner)
	}
	return probeResultf(0, perf, "SSH OK - %s %s (%.1fms)", addr, banner, elapsedMs)
}

func writeRESPCommand(w io.Writer, parts ...string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(parts))
	for _, p := range parts {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(p), p)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

const maxRESPLineBytes = 64 << 10 // 64 KiB cap on a single RESP status/header line

func readRESPLine(br *bufio.Reader, maxLen int) (string, error) {
	var line []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(line)+len(frag) > maxLen {
			return "", fmt.Errorf("RESP reply line exceeds %d bytes", maxLen)
		}
		line = append(line, frag...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(line), "\r\n"), nil
	}
}

func readRESPReply(br *bufio.Reader) (kind byte, val string, err error) {
	line, err := readRESPLine(br, maxRESPLineBytes)
	if err != nil {
		return 0, "", err
	}
	if len(line) == 0 {
		return 0, "", fmt.Errorf("empty RESP reply")
	}
	kind = line[0]
	rest := line[1:]
	if kind != '$' {
		return kind, rest, nil
	}
	n, err := strconv.Atoi(rest)
	if err != nil {
		return 0, "", fmt.Errorf("invalid RESP bulk length %q", rest)
	}
	if n < 0 {
		return '$', "", nil
	}
	if n > maxHTTPCheckBodyBytes {
		return 0, "", fmt.Errorf("RESP bulk reply exceeds %d bytes", maxHTTPCheckBodyBytes)
	}
	buf := make([]byte, n+2)
	if _, err := io.ReadFull(br, buf); err != nil {
		return 0, "", err
	}
	return '$', string(buf[:n]), nil
}

func checkRedis(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := newCheckFlagSet("check_redis")
	host := fs.String("H", "", "Redis hostname")
	port := fs.Int("p", 6379, "Redis port")
	useTLS := fs.Bool("S", false, "use TLS")
	insecure := fs.Bool("k", false, "skip TLS verification")
	user := fs.String("user", "", "Redis ACL username")
	password := fs.String("password", "", "Redis password")
	mode := fs.String("mode", "ping", "ping|info")
	metric := fs.String("metric", "", "INFO field name for --mode info")
	expect := fs.String("expect", "", "expected value for --mode info")
	warnRaw := fs.String("w", "", "warning threshold (ms for ping, value for info)")
	critRaw := fs.String("c", "", "critical threshold (ms for ping, value for info)")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_redis args: %v", err)
	}
	if strings.TrimSpace(*host) == "" || *port < 1 || *port > 65535 {
		return 3, "UNKNOWN - check_redis requires -H and -p (1..65535)"
	}

	addr := net.JoinHostPort(*host, strconv.Itoa(*port))
	clk := env.clockOrReal()
	start := clk.Now()
	conn, err := env.dialerOrDefault().DialContext(ctx, "tcp", addr)
	if err != nil {
		return probeResultf(2, "", "REDIS CRITICAL - %s connect failed: %v", addr, err)
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if *useTLS {
		tConn := tls.Client(conn, &tls.Config{
			ServerName:         *host,
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: *insecure, // #nosec G402 -- explicit -k opt-in
			ClientSessionCache: env.TLSSessionCache,
		})
		if err := tConn.HandshakeContext(ctx); err != nil {
			return probeResultf(2, "", "REDIS CRITICAL - %s TLS handshake failed: %v", addr, err)
		}
		conn = tConn
	}
	br := bufio.NewReaderSize(io.LimitReader(conn, maxHTTPCheckBodyBytes+64<<10), 8192)
	if *password != "" {
		var authErr error
		if *user != "" {
			authErr = writeRESPCommand(conn, "AUTH", *user, *password)
		} else {
			authErr = writeRESPCommand(conn, "AUTH", *password)
		}
		if authErr != nil {
			return probeResultf(2, "", "REDIS CRITICAL - %s AUTH write failed", addr)
		}
		k, v, err := readRESPReply(br)
		if err != nil || k == '-' {
			return probeResultf(2, "", "REDIS CRITICAL - %s AUTH failed: %s", addr, truncateSnippet(v, 80))
		}
	}

	switch strings.ToLower(strings.TrimSpace(*mode)) {
	case "ping":
		if err := writeRESPCommand(conn, "PING"); err != nil {
			return probeResultf(2, "", "REDIS CRITICAL - %s PING write failed: %v", addr, err)
		}
		k, v, err := readRESPReply(br)
		elapsed := max(clk.Now().Sub(start), 0)
		elapsedMs := float64(elapsed.Microseconds()) / 1000.0
		if err != nil || k == '-' || !strings.EqualFold(v, "PONG") {
			return probeResultf(2, "", "REDIS CRITICAL - %s PING unexpected reply %q", addr, truncateSnippet(v, 80))
		}
		code, wp, cp, wl, cl, rErr := evalNumericRanges(elapsedMs, *warnRaw, *critRaw)
		if rErr != nil {
			return probeResultf(3, "", "UNKNOWN - check_redis %v", rErr)
		}
		perf := fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, wp, cp)
		if code == 2 {
			return probeResultf(2, perf, "REDIS CRITICAL - %s PONG in %.2fms (threshold %s)", addr, elapsedMs, cl)
		}
		if code == 1 {
			return probeResultf(1, perf, "REDIS WARNING - %s PONG in %.2fms (threshold %s)", addr, elapsedMs, wl)
		}
		return probeResultf(0, perf, "REDIS OK - %s PONG in %.2fms", addr, elapsedMs)

	case "info":
		if strings.TrimSpace(*metric) == "" {
			return 3, "UNKNOWN - check_redis --mode info requires --metric"
		}
		if err := writeRESPCommand(conn, "INFO"); err != nil {
			return probeResultf(2, "", "REDIS CRITICAL - %s INFO write failed: %v", addr, err)
		}
		k, v, err := readRESPReply(br)
		elapsed := max(clk.Now().Sub(start), 0)
		elapsedMs := float64(elapsed.Microseconds()) / 1000.0
		if err != nil || k != '$' {
			return probeResultf(2, "", "REDIS CRITICAL - %s INFO failed: %v", addr, err)
		}
		wantKey := strings.TrimSpace(*metric)
		var rawVal string
		var found bool
		for line := range strings.SplitSeq(v, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fk, fv, ok := strings.Cut(line, ":")
			if ok && fk == wantKey {
				rawVal = fv
				found = true
				break
			}
		}
		if !found {
			return probeResultf(2, "", "REDIS CRITICAL - %s INFO metric %q not found", addr, wantKey)
		}
		if *expect != "" && rawVal != *expect {
			return probeResultf(2, timePerf(elapsedMs), "REDIS CRITICAL - %s %s=%q (expected %q)", addr, wantKey, rawVal, *expect)
		}
		ml := sanitizeMetricLabel(wantKey)
		if num, parseErr := strconv.ParseFloat(rawVal, 64); parseErr == nil {
			code, wp, cp, wl, cl, rErr := evalNumericRanges(num, *warnRaw, *critRaw)
			if rErr != nil {
				return probeResultf(3, "", "UNKNOWN - check_redis %v", rErr)
			}
			shown := formatNumber(num)
			perf := fmt.Sprintf("%s=%s;%s;%s time=%.2fms", ml, shown, wp, cp, elapsedMs)
			if code == 2 {
				return probeResultf(2, perf, "REDIS CRITICAL - %s %s=%s (threshold %s)", addr, wantKey, shown, cl)
			}
			if code == 1 {
				return probeResultf(1, perf, "REDIS WARNING - %s %s=%s (threshold %s)", addr, wantKey, shown, wl)
			}
			return probeResultf(0, perf, "REDIS OK - %s %s=%s", addr, wantKey, shown)
		} else if strings.TrimSpace(*warnRaw) != "" || strings.TrimSpace(*critRaw) != "" {
			return probeResultf(3, "", "UNKNOWN - check_redis INFO metric %q is non-numeric (%q)", wantKey, truncateSnippet(rawVal, 40))
		}
		return probeResultf(0, timePerf(elapsedMs), "REDIS OK - %s %s=%s", addr, wantKey, truncateSnippet(rawVal, 80))
	default:
		return probeResultf(3, "", "UNKNOWN - check_redis unsupported mode %q (ping|info)", *mode)
	}
}

// buildDBTLSConfig translates libpq/MySQL --sslmode values into a *tls.Config
// and plaintext-fallback flag shared by check_postgres and check_mysql.
func buildDBTLSConfig(mode, host string, allowVerifyCA bool) (cfg *tls.Config, fallback bool, err error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "disable":
		return nil, false, nil
	case "prefer":
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}, true, nil // #nosec G402 -- prefer semantics
	case "require":
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}, false, nil // #nosec G402 -- require semantics
	case "verify-full":
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}, false, nil
	case "verify-ca":
		if allowVerifyCA {
			return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}, false, nil
		}
		return nil, false, fmt.Errorf("unsupported --sslmode %q (disable|prefer|require|verify-full)", mode)
	default:
		if allowVerifyCA {
			return nil, false, fmt.Errorf("unsupported --sslmode %q", mode)
		}
		return nil, false, fmt.Errorf("unsupported --sslmode %q (disable|prefer|require|verify-full)", mode)
	}
}

type pgCheckConfig struct {
	host     string
	port     int
	dbName   string
	user     string
	password string
	sslMode  string
	mode     string
	warnRaw  string
	critRaw  string
}

func parsePostgresCheckArgs(args []string) (pgCheckConfig, error) {
	fs := newCheckFlagSet("check_postgres")
	host := fs.String("H", "", "PostgreSQL hostname")
	port := fs.Int("p", 5432, "PostgreSQL port")
	dbName := fs.String("d", "postgres", "database name")
	fs.StringVar(dbName, "database", "postgres", "database name")
	user := fs.String("U", "postgres", "database user")
	fs.StringVar(user, "user", "postgres", "database user")
	password := fs.String("password", "", "database password")
	sslMode := fs.String("sslmode", "prefer", "disable|prefer|require|verify-ca|verify-full")
	mode := fs.String("mode", "ping", "ping|connections|replication-lag|database-size|tx-age")
	warnRaw := fs.String("w", "", "warning threshold (Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (Nagios range)")
	if err := fs.Parse(args); err != nil {
		return pgCheckConfig{}, fmt.Errorf("args: %w", err)
	}
	if strings.TrimSpace(*host) == "" || *port < 1 || *port > 65535 {
		return pgCheckConfig{}, errors.New("requires -H and -p (1..65535)")
	}
	return pgCheckConfig{
		host:     *host,
		port:     *port,
		dbName:   *dbName,
		user:     *user,
		password: *password,
		sslMode:  *sslMode,
		mode:     strings.ToLower(strings.TrimSpace(*mode)),
		warnRaw:  *warnRaw,
		critRaw:  *critRaw,
	}, nil
}

func checkPostgresPing(ctx context.Context, conn *pgx.Conn, cfg pgCheckConfig, env PluginEnv, start time.Time) (int, string) {
	var one int
	if err := conn.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
		return probeResultf(2, "", "POSTGRES CRITICAL - SELECT 1 failed: %v", err)
	}
	elapsed := max(env.clockOrReal().Now().Sub(start), 0)
	elapsedMs := float64(elapsed.Microseconds()) / 1000.0
	code, wp, cp, wl, cl, rErr := evalNumericRanges(elapsedMs, cfg.warnRaw, cfg.critRaw)
	if rErr != nil {
		return probeResultf(3, "", "UNKNOWN - check_postgres %v", rErr)
	}
	perf := fmt.Sprintf("time=%.2fms;%s;%s;0", elapsedMs, wp, cp)
	if code == 2 {
		return probeResultf(2, perf, "POSTGRES CRITICAL - %s:%d ping %.2fms (threshold %s)", cfg.host, cfg.port, elapsedMs, cl)
	}
	if code == 1 {
		return probeResultf(1, perf, "POSTGRES WARNING - %s:%d ping %.2fms (threshold %s)", cfg.host, cfg.port, elapsedMs, wl)
	}
	return probeResultf(0, perf, "POSTGRES OK - %s:%d/%s %.2fms", cfg.host, cfg.port, cfg.dbName, elapsedMs)
}

func checkPostgresConnections(ctx context.Context, conn *pgx.Conn, cfg pgCheckConfig) (int, string) {
	wRaw, cRaw := orDefault(cfg.warnRaw, "80"), orDefault(cfg.critRaw, "95")
	var activeConns, maxConns int
	if err := conn.QueryRow(ctx, `
			SELECT
				(SELECT COALESCE(SUM(numbackends), 0)::INT FROM pg_stat_database),
				current_setting('max_connections')::INT
		`).Scan(&activeConns, &maxConns); err != nil {
		return probeResultf(2, "", "POSTGRES CRITICAL - connections query failed: %v", err)
	}
	if maxConns <= 0 {
		return 3, "UNKNOWN - check_postgres max_connections <= 0"
	}
	pct := float64(activeConns) * 100.0 / float64(maxConns)
	code, wp, cp, wl, cl, rErr := evalNumericRanges(pct, wRaw, cRaw)
	if rErr != nil {
		return probeResultf(3, "", "UNKNOWN - check_postgres %v", rErr)
	}
	perf := fmt.Sprintf("conn_pct=%.2f%%;%s;%s;0;100 connections=%d;;;0;%d", pct, wp, cp, activeConns, maxConns)
	if code == 2 {
		return probeResultf(2, perf, "POSTGRES CRITICAL - %d/%d connections (%.1f%%, threshold %s)", activeConns, maxConns, pct, cl)
	}
	if code == 1 {
		return probeResultf(1, perf, "POSTGRES WARNING - %d/%d connections (%.1f%%, threshold %s)", activeConns, maxConns, pct, wl)
	}
	return probeResultf(0, perf, "POSTGRES OK - %d/%d connections (%.1f%%)", activeConns, maxConns, pct)
}

func checkPostgresReplicationLag(ctx context.Context, conn *pgx.Conn, cfg pgCheckConfig) (int, string) {
	wRaw, cRaw := orDefault(cfg.warnRaw, "30"), orDefault(cfg.critRaw, "120")
	// When every received WAL record is replayed and the receiver still runs, the replica is up to
	// date, however old the last transaction is. Otherwise the age of that transaction is the lag.
	var standby, upToDate bool
	var lagSec *float64
	if err := conn.QueryRow(ctx, `
			SELECT
				pg_is_in_recovery(),
				pg_is_in_recovery()
					AND EXISTS (SELECT 1 FROM pg_stat_wal_receiver)
					AND COALESCE(pg_last_wal_receive_lsn() <= pg_last_wal_replay_lsn(), false),
				EXTRACT(EPOCH FROM (clock_timestamp() - pg_last_xact_replay_timestamp()))::double precision
		`).Scan(&standby, &upToDate, &lagSec); err != nil {
		return probeResultf(2, "", "POSTGRES CRITICAL - replication-lag query failed: %v", err)
	}
	lag, text := 0.0, "replication lag"
	switch {
	case !standby:
		text = "not a replica, replication lag"
	case upToDate:
	case lagSec == nil:
		return 3, "UNKNOWN - check_postgres replication-lag: the replica is not streaming and has not replayed any transaction since its start"
	default:
		lag = max(*lagSec, 0)
	}
	code, wp, cp, wl, cl, rErr := evalNumericRanges(lag, wRaw, cRaw)
	if rErr != nil {
		return probeResultf(3, "", "UNKNOWN - check_postgres %v", rErr)
	}
	return probeResultf(code, fmt.Sprintf("lag_s=%.2fs;%s;%s;0", lag, wp, cp), "POSTGRES %s - %s %.2fs%s", severityWord(code), text, lag, thresholdNote(code, wl, cl))
}

func checkPostgresDatabaseSize(ctx context.Context, conn *pgx.Conn, cfg pgCheckConfig) (int, string) {
	var sizeBytes int64
	if err := conn.QueryRow(ctx, "SELECT pg_database_size(current_database())").Scan(&sizeBytes); err != nil {
		return probeResultf(2, "", "POSTGRES CRITICAL - database-size query failed: %v", err)
	}
	code, wp, cp, wl, cl, rErr := evalNumericRanges(float64(sizeBytes), cfg.warnRaw, cfg.critRaw)
	if rErr != nil {
		return probeResultf(3, "", "UNKNOWN - check_postgres %v", rErr)
	}
	perf := fmt.Sprintf("db_size_bytes=%dB;%s;%s;0", sizeBytes, wp, cp)
	if code == 2 {
		return probeResultf(2, perf, "POSTGRES CRITICAL - %s size %dB (threshold %s)", cfg.dbName, sizeBytes, cl)
	}
	if code == 1 {
		return probeResultf(1, perf, "POSTGRES WARNING - %s size %dB (threshold %s)", cfg.dbName, sizeBytes, wl)
	}
	return probeResultf(0, perf, "POSTGRES OK - %s size %dB", cfg.dbName, sizeBytes)
}

func checkPostgresTxAge(ctx context.Context, conn *pgx.Conn, cfg pgCheckConfig) (int, string) {
	wRaw, cRaw := orDefault(cfg.warnRaw, "60"), orDefault(cfg.critRaw, "300")
	// Without pg_read_all_stats, PostgreSQL hides the transactions of the other users.
	var maxAge float64
	var seesAll bool
	if err := conn.QueryRow(ctx, `
			SELECT
				COALESCE(MAX(EXTRACT(EPOCH FROM (clock_timestamp() - xact_start))), 0)::double precision,
				pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')
			FROM pg_stat_activity
			WHERE xact_start IS NOT NULL AND pid <> pg_backend_pid() AND backend_type = 'client backend'
		`).Scan(&maxAge, &seesAll); err != nil {
		return probeResultf(2, "", "POSTGRES CRITICAL - tx-age query failed: %v", err)
	}
	if !seesAll {
		return probeResultf(3, "", "UNKNOWN - check_postgres tx-age: %s cannot see the transactions of other users (GRANT pg_monitor TO %s)", cfg.user, cfg.user)
	}
	maxAge = max(maxAge, 0)
	code, wp, cp, wl, cl, rErr := evalNumericRanges(maxAge, wRaw, cRaw)
	if rErr != nil {
		return probeResultf(3, "", "UNKNOWN - check_postgres %v", rErr)
	}
	perf := fmt.Sprintf("max_tx_age_s=%.2fs;%s;%s;0", maxAge, wp, cp)
	if code == 2 {
		return probeResultf(2, perf, "POSTGRES CRITICAL - max active tx age %.2fs (threshold %s)", maxAge, cl)
	}
	if code == 1 {
		return probeResultf(1, perf, "POSTGRES WARNING - max active tx age %.2fs (threshold %s)", maxAge, wl)
	}
	return probeResultf(0, perf, "POSTGRES OK - max active tx age %.2fs", maxAge)
}

func checkPostgres(ctx context.Context, env PluginEnv, args []string) (int, string) {
	cfg, err := parsePostgresCheckArgs(args)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_postgres %v", err)
	}
	tlsCfg, fallback, err := buildDBTLSConfig(cfg.sslMode, cfg.host, true)
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_postgres %v", err)
	}

	pgCfg, err := pgx.ParseConfig("")
	if err != nil {
		return probeResultf(3, "", "UNKNOWN - check_postgres init config: %v", err)
	}
	pgCfg.Host = cfg.host
	pgCfg.Port = uint16(cfg.port)
	pgCfg.Database = cfg.dbName
	pgCfg.User = cfg.user
	pgCfg.Password = cfg.password
	pgCfg.TLSConfig = tlsCfg
	if fallback {
		// pgx does not copy the target into a fallback: without it, the plain-text attempt goes nowhere.
		pgCfg.Fallbacks = []*pgconn.FallbackConfig{{Host: cfg.host, Port: uint16(cfg.port)}}
	}
	// Enforce netguard SafeDialer so check_postgres cannot bypass SSRF/IMDS/loopback policy.
	pgCfg.DialFunc = env.dialerOrDefault().DialContext

	start := env.clockOrReal().Now()
	conn, err := pgx.ConnectConfig(ctx, pgCfg)
	if err != nil {
		return probeResultf(2, "", "POSTGRES CRITICAL - %s:%d connect failed: %v", cfg.host, cfg.port, err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(closeCtx) //nolint:errcheck // best-effort pgx connection close
	}()

	switch cfg.mode {
	case "ping":
		return checkPostgresPing(ctx, conn, cfg, env, start)
	case "connections":
		return checkPostgresConnections(ctx, conn, cfg)
	case "replication-lag":
		return checkPostgresReplicationLag(ctx, conn, cfg)
	case "database-size":
		return checkPostgresDatabaseSize(ctx, conn, cfg)
	case "tx-age":
		return checkPostgresTxAge(ctx, conn, cfg)
	default:
		return probeResultf(3, "", "UNKNOWN - check_postgres unsupported mode %q", cfg.mode)
	}
}

func checkStatuspage(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := newCheckFlagSet("check_statuspage")
	urlFlag := fs.String("u", "", "Statuspage base URL or /api/v2/summary.json URL")
	component := fs.String("component", "", "optional case-insensitive filter, compared with 'group / component'")
	insecure := fs.Bool("k", false, "skip TLS verification")
	if err := fs.Parse(args); err != nil {
		return probeResultf(3, "", "UNKNOWN - check_statuspage args: %v", err)
	}
	return evalStatuspageV2(ctx, env, *insecure, *urlFlag, statuspageScope{component: *component}, "STATUSPAGE")
}
