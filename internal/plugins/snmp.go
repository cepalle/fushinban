// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/fushinban/internal/perfdata"
	"github.com/cepalle/fushinban/internal/wire/ber"
)

var snmpBufPool = sync.Pool{
	New: func() any {
		return new([65535]byte)
	},
}

const (
	snmpVersion1          = ber.SNMPVersion1
	snmpVersion2c         = ber.SNMPVersion2c
	snmpDefaultRetries    = 2
	snmpMaxRetries        = 5
	snmpMaxReadPackets    = 32
	snmpMaxVarBinds       = 64
	snmpBaseRetryBackoff  = 100 * time.Millisecond
	snmpDefaultTotalDelay = 5 * time.Second

	asn1Integer        = ber.TagInteger
	asn1OctetString    = ber.TagOctetString
	asn1Null           = ber.TagNull
	asn1ObjectID       = ber.TagObjectID
	asn1Sequence       = ber.TagSequence
	asn1IPAddress      = ber.TagIPAddress
	asn1Counter32      = ber.TagCounter32
	asn1Gauge32        = ber.TagGauge32
	asn1TimeTicks      = ber.TagTimeTicks
	asn1Counter64      = ber.TagCounter64
	asn1NoSuchObject   = ber.TagNoSuchObject
	asn1NoSuchInstance = ber.TagNoSuchInstance
	asn1EndOfMibView   = ber.TagEndOfMibView

	snmpPDUGetRequest  = ber.PDUGetRequest
	snmpPDUGetResponse = ber.PDUGetResponse
)

type (
	snmpValue    = ber.SNMPValue
	snmpVarBind  = ber.SNMPVarBind
	snmpResponse = ber.SNMPResponse
)

type snmpCheckConfig struct {
	host      string
	port      int
	version   int64
	community string
	oid       string
	oids      []string
	substring string
	regex     *regexp.Regexp
	regexRaw  string
	unit      string
	mib       string
	label     string
	retries   int
	hasWarn   bool
	hasCrit   bool
	warnRange perfdata.Range
	critRange perfdata.Range
	warnPerf  string
	critPerf  string
	v3        snmpV3Config
}

func parseSNMPCheckArgs(args []string) (snmpCheckConfig, error) {
	fs := newCheckFlagSet("check_snmp")
	host := fs.String("H", "", "SNMP agent host")
	port := fs.Int("p", 161, "SNMP UDP port")
	proto := fs.String("P", "2c", "SNMP protocol version: 1, 2c, or 3")
	community := fs.String("C", "public", "SNMP community string")
	var oidFlags multiStringFlag
	fs.Var(&oidFlags, "o", "OID(s) to query (repeatable or comma-separated, e.g. 1.3.6.1.2.1.1.3.0)")
	warnRaw := fs.String("w", "", "warning threshold (numeric or Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (numeric or Nagios range)")
	substring := fs.String("s", "", "expected substring match")
	regexRaw := fs.String("regex", "", "case-sensitive regex match on varbind string value")
	eregexRaw := fs.String("eregex", "", "case-insensitive regex match on varbind string value")
	unit := fs.String("u", "", "unit string appended to numeric perfdata values")
	mib := fs.String("m", "", "MIB name(s) (accepted for Nagios compatibility; numeric OIDs are required)")
	label := fs.String("l", "snmp", "metric label")
	retries := fs.Int("r", snmpDefaultRetries, "number of UDP retries on timeout (0..5)")
	v3User := fs.String("U", "", "SNMPv3 USM security name (username)")
	fs.StringVar(v3User, "username", "", "SNMPv3 USM security name (username)")
	v3Level := fs.String("L", "noAuthNoPriv", "SNMPv3 security level: noAuthNoPriv, authNoPriv, authPriv")
	v3AuthProto := fs.String("a", "SHA", "SNMPv3 auth protocol: MD5, SHA, SHA256")
	v3AuthPass := fs.String("A", "", "SNMPv3 auth passphrase")
	v3PrivProto := fs.String("x", "AES", "SNMPv3 privacy protocol: AES, DES")
	v3PrivPass := fs.String("X", "", "SNMPv3 privacy passphrase")
	v3CtxEngine := fs.String("E", "", "SNMPv3 contextEngineID (hex)")
	v3CtxName := fs.String("n", "", "SNMPv3 contextName")
	if err := fs.Parse(args); err != nil {
		return snmpCheckConfig{}, fmt.Errorf("invalid args: %w", err)
	}

	var snmpVer int64
	switch strings.ToLower(strings.TrimSpace(*proto)) {
	case "1", "v1":
		snmpVer = snmpVersion1
	case "", "2", "2c", "v2c":
		snmpVer = snmpVersion2c
	case "3", "v3":
		snmpVer = snmpVersion3
	default:
		return snmpCheckConfig{}, fmt.Errorf("unsupported SNMP protocol version %q (supported: 1, 2c, 3)", *proto)
	}

	var oids []string
	for _, raw := range oidFlags {
		for part := range strings.SplitSeq(raw, ",") {
			if s := strings.TrimSpace(part); s != "" {
				oids = append(oids, s)
			}
		}
	}
	targetHost := strings.TrimSpace(*host)
	if targetHost == "" || len(oids) == 0 {
		return snmpCheckConfig{}, errors.New("check_snmp requires -H <host> and -o <oid>")
	}
	if len(oids) > snmpMaxVarBinds {
		return snmpCheckConfig{}, fmt.Errorf("too many OIDs (%d, max %d)", len(oids), snmpMaxVarBinds)
	}
	if *port <= 0 || *port > 65535 {
		return snmpCheckConfig{}, fmt.Errorf("invalid port %d", *port)
	}
	if *retries < 0 {
		return snmpCheckConfig{}, fmt.Errorf("invalid -r retries %d (must be >= 0)", *retries)
	}
	if *regexRaw != "" && *eregexRaw != "" {
		return snmpCheckConfig{}, errors.New("check_snmp cannot combine --regex and --eregex")
	}
	var compiledRe *regexp.Regexp
	rePattern := ""
	if *regexRaw != "" || *eregexRaw != "" {
		rePattern = *regexRaw
		compilePat := *regexRaw
		if *eregexRaw != "" {
			rePattern = *eregexRaw
			compilePat = "(?i)" + *eregexRaw
		}
		if len(compilePat) > maxHTTPRegexLen {
			return snmpCheckConfig{}, fmt.Errorf("regex exceeds %d bytes", maxHTTPRegexLen)
		}
		var err error
		compiledRe, err = regexp.Compile(compilePat)
		if err != nil {
			return snmpCheckConfig{}, fmt.Errorf("invalid regex %q: %w", rePattern, err)
		}
	}
	retryCount := min(*retries, snmpMaxRetries)
	metricLabel := strings.TrimSpace(*label)
	if metricLabel == "" {
		metricLabel = "snmp"
	}

	cfg := snmpCheckConfig{
		host:      targetHost,
		port:      *port,
		version:   snmpVer,
		community: *community,
		oid:       oids[0],
		oids:      oids,
		substring: *substring,
		regex:     compiledRe,
		regexRaw:  rePattern,
		unit:      strings.TrimSpace(*unit),
		mib:       strings.TrimSpace(*mib),
		label:     metricLabel,
		retries:   retryCount,
	}
	if snmpVer == snmpVersion3 {
		secLevel, err := normalizeSNMPv3SecLevel(*v3Level)
		if err != nil {
			return snmpCheckConfig{}, err
		}
		authProto, err := normalizeSNMPv3AuthProto(*v3AuthProto)
		if err != nil {
			return snmpCheckConfig{}, err
		}
		privProto, err := normalizeSNMPv3PrivProto(*v3PrivProto)
		if err != nil {
			return snmpCheckConfig{}, err
		}
		ctxEng, err := parseHexEngineID(*v3CtxEngine)
		if err != nil {
			return snmpCheckConfig{}, err
		}
		cfg.v3 = snmpV3Config{
			User:            strings.TrimSpace(*v3User),
			SecLevel:        secLevel,
			AuthProto:       authProto,
			AuthPass:        *v3AuthPass,
			PrivProto:       privProto,
			PrivPass:        *v3PrivPass,
			ContextEngineID: ctxEng,
			ContextName:     *v3CtxName,
		}
		if err := cfg.v3.validate(); err != nil {
			return snmpCheckConfig{}, err
		}
	}
	if s := strings.TrimSpace(*warnRaw); s != "" {
		r, err := perfdata.ParseRange(s)
		if err != nil {
			return snmpCheckConfig{}, fmt.Errorf("invalid -w threshold %q: %w", s, err)
		}
		cfg.hasWarn = true
		cfg.warnRange = r
		cfg.warnPerf = s
	}
	if s := strings.TrimSpace(*critRaw); s != "" {
		r, err := perfdata.ParseRange(s)
		if err != nil {
			return snmpCheckConfig{}, fmt.Errorf("invalid -c threshold %q: %w", s, err)
		}
		cfg.hasCrit = true
		cfg.critRange = r
		cfg.critPerf = s
	}
	return cfg, nil
}

type udpPacketOutcome int

const (
	udpPacketAccept udpPacketOutcome = iota
	udpPacketIgnore
	udpPacketFatal
)

func snmpOverallDeadline(ctx context.Context) (deadline time.Time, hasCtxDeadline bool) {
	if dl, ok := ctx.Deadline(); ok {
		return dl, true
	}
	return time.Now().Add(snmpDefaultTotalDelay), false
}

// udpExchangeWithRetries sends reqPacket over conn with bounded per-attempt
// deadlines and exponential backoff, shared by SNMPv1/v2c and SNMPv3 exchanges.
func udpExchangeWithRetries[T any](
	ctx context.Context,
	env PluginEnv,
	conn net.Conn,
	buf []byte,
	addr string,
	reqPacket []byte,
	retries int,
	overallDeadline time.Time,
	hasCtxDeadline bool,
	parse func(raw []byte) (T, udpPacketOutcome, error),
) (T, error) {
	var zero T
	clk := env.clockOrReal()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	totalAttempts := 1 + max(retries, 0)
	var lastErr error
	for attempt := range totalAttempts {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		now := time.Now()
		remaining := overallDeadline.Sub(now)
		if remaining <= 0 {
			lastErr = context.DeadlineExceeded
			break
		}

		attemptsLeft := totalAttempts - attempt
		attemptTimeout := remaining / time.Duration(attemptsLeft)
		if attemptTimeout < 50*time.Millisecond {
			attemptTimeout = remaining
		}
		attemptDeadline := now.Add(attemptTimeout)
		if hasCtxDeadline && overallDeadline.Before(attemptDeadline) {
			attemptDeadline = overallDeadline
		}
		_ = conn.SetDeadline(attemptDeadline)

		if _, err := conn.Write(reqPacket); err != nil {
			return zero, fmt.Errorf("send to %s failed: %w", addr, err)
		}

		for pktCount := range snmpMaxReadPackets {
			if ctx.Err() != nil {
				return zero, ctx.Err()
			}
			n, readErr := conn.Read(buf)
			if readErr != nil {
				lastErr = readErr
				break
			}
			val, outcome, parseErr := parse(buf[:n])
			switch outcome {
			case udpPacketAccept:
				return val, nil
			case udpPacketFatal:
				return zero, parseErr
			default:
				if parseErr != nil {
					lastErr = parseErr
				}
				if pktCount == snmpMaxReadPackets-1 {
					return zero, fmt.Errorf("exceeded max mismatched UDP packets (%d) from %s", snmpMaxReadPackets, addr)
				}
			}
		}

		if attempt < totalAttempts-1 {
			backoff := snmpBaseRetryBackoff << attempt
			rem := time.Until(overallDeadline)
			if rem <= 0 {
				break
			}
			if backoff > rem/2 {
				backoff = rem / 2
			}
			select {
			case <-ctx.Done():
				lastErr = ctx.Err()
			case <-clk.After(backoff):
			}
		}
	}
	return zero, fmt.Errorf("no response from %s: %w", addr, lastErr)
}

func sendSNMPGetWithRetries(ctx context.Context, env PluginEnv, cfg snmpCheckConfig, addr string, reqID int32, reqPacket []byte) (snmpResponse, error) {
	conn, err := env.dialerOrDefault().DialContext(ctx, "udp", addr)
	if err != nil {
		return snmpResponse{}, fmt.Errorf("dial %s failed: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	// Socket deadlines always compare against OS wall time, never an injected fake clock.
	overallDeadline, hasCtxDeadline := snmpOverallDeadline(ctx)

	bufPtr := snmpBufPool.Get().(*[65535]byte)
	defer snmpBufPool.Put(bufPtr)
	buf := bufPtr[:]

	return udpExchangeWithRetries(ctx, env, conn, buf, addr, reqPacket, cfg.retries, overallDeadline, hasCtxDeadline, func(raw []byte) (snmpResponse, udpPacketOutcome, error) {
		decoded, decErr := decodeSNMPv2cResponse(raw)
		if decErr != nil {
			return snmpResponse{}, udpPacketIgnore, decErr
		}
		if decoded.RequestID != int64(reqID) || decoded.Version != cfg.version || decoded.Community != cfg.community {
			if decoded.RequestID == int64(reqID) {
				if decoded.Version != cfg.version {
					return snmpResponse{}, udpPacketIgnore, fmt.Errorf("unexpected response version %d", decoded.Version)
				}
				// Never echo decoded.Community in errors to avoid leaking credentials/secrets.
				return snmpResponse{}, udpPacketIgnore, errors.New("response community mismatch")
			}
			return snmpResponse{}, udpPacketIgnore, nil
		}
		return decoded, udpPacketAccept, nil
	})
}

func (c snmpCheckConfig) targetOIDs() []string {
	if len(c.oids) > 0 {
		return c.oids
	}
	if c.oid != "" {
		return []string{c.oid}
	}
	return nil
}

func evaluateSNMPResponse(cfg snmpCheckConfig, resp snmpResponse) (int, string) {
	wantOIDs := cfg.targetOIDs()
	if resp.ErrorStatus != 0 {
		return probeResultf(3, "", "SNMP UNKNOWN - agent error %s(%d) at index %d for OID %s",
			snmpErrorStatusName(resp.ErrorStatus), resp.ErrorStatus, resp.ErrorIndex, strings.Join(wantOIDs, ","))
	}
	if len(resp.VarBinds) == 0 {
		return probeResultf(3, "", "SNMP UNKNOWN - empty varbind list for OID %s", strings.Join(wantOIDs, ","))
	}

	byOID := make(map[string]snmpVarBind, len(resp.VarBinds))
	for _, vb := range resp.VarBinds {
		byOID[strings.TrimPrefix(strings.TrimSpace(vb.OID), ".")] = vb
	}

	multi := len(wantOIDs) > 1
	worst := 0
	var summaryParts []string
	var perfParts []string
	var notes []string

	for idx, rawWant := range wantOIDs {
		wantOID := strings.TrimPrefix(strings.TrimSpace(rawWant), ".")
		itemLabel := cfg.label
		if multi {
			itemLabel = fmt.Sprintf("%s_%d", cfg.label, idx+1)
		}

		vb, ok := byOID[wantOID]
		if !ok {
			if !multi && len(resp.VarBinds) > 0 {
				return probeResultf(3, "", "SNMP UNKNOWN - response OID %s does not match requested OID %s", resp.VarBinds[0].OID, wantOID)
			}
			worst = worseSeverity(worst, 3)
			notes = append(notes, fmt.Sprintf("missing OID %s", wantOID))
			continue
		}

		val := vb.Value
		if val.Missing {
			if !multi {
				return probeResultf(3, "", "SNMP UNKNOWN - OID %s: %s", vb.OID, val.TypeName)
			}
			worst = worseSeverity(worst, 3)
			notes = append(notes, fmt.Sprintf("OID %s: %s", vb.OID, val.TypeName))
			continue
		}

		isNum := val.IsNumeric
		numVal := val.NumValue
		if !isNum && (cfg.hasWarn || cfg.hasCrit) {
			parsed, parseErr := strconv.ParseFloat(strings.TrimSpace(val.StrValue), 64)
			if parseErr != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
				mibHint := ""
				if cfg.mib != "" {
					mibHint = fmt.Sprintf(" (MIB %q is not loaded; use numeric values for thresholds)", cfg.mib)
				}
				if !multi {
					return probeResultf(3, "", "SNMP UNKNOWN - %s=%q is not numeric for threshold comparison%s", itemLabel, val.StrValue, mibHint)
				}
				worst = worseSeverity(worst, 3)
				notes = append(notes, fmt.Sprintf("%s=%q is not numeric%s", itemLabel, val.StrValue, mibHint))
				continue
			}
			isNum = true
			numVal = parsed
		}

		if isNum {
			perfParts = append(perfParts, fmt.Sprintf("%s=%s%s;%s;%s;;", formatPerfLabel(itemLabel), strings.TrimSpace(val.StrValue), cleanProbeText(cfg.unit), cfg.warnPerf, cfg.critPerf))
		}
		summaryParts = append(summaryParts, fmt.Sprintf("%s=%s%s", itemLabel, val.StrValue, func() string {
			if isNum {
				return cfg.unit
			}
			return ""
		}()))

		if cfg.substring != "" && !strings.Contains(val.StrValue, cfg.substring) {
			worst = worseSeverity(worst, 2)
			notes = append(notes, fmt.Sprintf("%s=%q (expected substring %q)", itemLabel, val.StrValue, cfg.substring))
			continue
		}
		if cfg.regex != nil && !cfg.regex.MatchString(val.StrValue) {
			worst = worseSeverity(worst, 2)
			notes = append(notes, fmt.Sprintf("%s=%q (does not match regex %q)", itemLabel, val.StrValue, cfg.regexRaw))
			continue
		}
		if isNum {
			if code, note, alerted := evalSNMPThresholdsNote(cfg, itemLabel, val, numVal); alerted {
				worst = worseSeverity(worst, code)
				notes = append(notes, note)
			}
		}
	}

	statusWord := severityWord(worst)
	perf := strings.Join(perfParts, " ")
	if len(notes) > 0 && !multi {
		return probeResultf(worst, perf, "SNMP %s - %s", statusWord, notes[0])
	}
	if len(notes) > 0 {
		return probeResultf(worst, perf, "SNMP %s - %s (%s)", statusWord, strings.Join(summaryParts, ", "), strings.Join(notes, "; "))
	}
	return probeResultf(worst, perf, "SNMP %s - %s", statusWord, strings.Join(summaryParts, ", "))
}

func evalSNMPThresholdsNote(cfg snmpCheckConfig, label string, val snmpValue, numVal float64) (int, string, bool) {
	if cfg.hasCrit && snmpValueAlertsRange(val, numVal, cfg.critRange) {
		if cfg.critRange.IsSimple {
			return 2, fmt.Sprintf("%s=%s%s (threshold >= %s)", label, val.StrValue, cfg.unit, cfg.critPerf), true
		}
		return 2, fmt.Sprintf("%s=%s%s (threshold %s)", label, val.StrValue, cfg.unit, cfg.critPerf), true
	}
	if cfg.hasWarn && snmpValueAlertsRange(val, numVal, cfg.warnRange) {
		if cfg.warnRange.IsSimple {
			return 1, fmt.Sprintf("%s=%s%s (threshold >= %s)", label, val.StrValue, cfg.unit, cfg.warnPerf), true
		}
		return 1, fmt.Sprintf("%s=%s%s (threshold %s)", label, val.StrValue, cfg.unit, cfg.warnPerf), true
	}
	return 0, "", false
}

func checkSNMP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	cfg, err := parseSNMPCheckArgs(args)
	if err != nil {
		return probeResultf(3, "", "SNMP UNKNOWN - %v", err)
	}
	if cfg.version == snmpVersion3 {
		resp, err := runSNMPv3Get(ctx, env, cfg)
		if err != nil {
			return probeResultf(2, "", "SNMP CRITICAL - %v", err)
		}
		return evaluateSNMPResponse(cfg, resp)
	}
	reqID, err := randomSNMPRequestID()
	if err != nil {
		return probeResultf(3, "", "SNMP UNKNOWN - failed to generate request ID: %v", err)
	}
	reqPacket, err := ber.EncodeSNMPGetRequestMulti(cfg.version, cfg.community, reqID, cfg.targetOIDs())
	if err != nil {
		return probeResultf(3, "", "SNMP UNKNOWN - encode request failed: %v", err)
	}
	addr := net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port))
	resp, err := sendSNMPGetWithRetries(ctx, env, cfg, addr, reqID, reqPacket)
	if err != nil {
		return probeResultf(2, "", "SNMP CRITICAL - %v", err)
	}
	return evaluateSNMPResponse(cfg, resp)
}

func snmpValueAlertsRange(val snmpValue, numVal float64, r perfdata.Range) bool {
	if r.IsSimple {
		return snmpValueExceedsThreshold(val, numVal, r.Raw, r.SimpleVal)
	}
	if val.IsUnsigned {
		return r.AlertsUint(val.UintValue)
	}
	return r.Alerts(numVal)
}

// snmpValueExceedsThreshold compares val >= threshold without float64 precision loss
// for full-range 64-bit unsigned counters (Counter64 > 2^53).
func snmpValueExceedsThreshold(val snmpValue, numVal float64, rawThr string, thrFloat float64) bool {
	if val.IsUnsigned {
		if thrUint, err := strconv.ParseUint(strings.TrimSpace(rawThr), 10, 64); err == nil {
			return val.UintValue >= thrUint
		}
		if thrRat, ok := new(big.Rat).SetString(strings.TrimSpace(rawThr)); ok {
			valRat := new(big.Rat).SetInt(new(big.Int).SetUint64(val.UintValue))
			return valRat.Cmp(thrRat) >= 0
		}
	}
	return numVal >= thrFloat
}

func formatPerfLabel(label string) string {
	if strings.ContainsAny(label, " \t='") {
		return "'" + strings.ReplaceAll(label, "'", "''") + "'"
	}
	return label
}

func randomSNMPRequestID() (int32, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	id := int32(binary.BigEndian.Uint32(b[:]) & 0x7fffffff)
	if id == 0 {
		id = 1
	}
	return id, nil
}

func snmpErrorStatusName(code int64) string {
	switch code {
	case 0:
		return "noError"
	case 1:
		return "tooBig"
	case 2:
		return "noSuchName"
	case 3:
		return "badValue"
	case 4:
		return "readOnly"
	case 5:
		return "genErr"
	case 6:
		return "noAccess"
	case 7:
		return "wrongType"
	case 8:
		return "wrongLength"
	case 9:
		return "wrongEncoding"
	case 10:
		return "wrongValue"
	case 11:
		return "noCreation"
	case 12:
		return "inconsistentValue"
	case 13:
		return "resourceUnavailable"
	case 14:
		return "commitFailed"
	case 15:
		return "undoFailed"
	case 16:
		return "authorizationError"
	default:
		return "unknownError"
	}
}

// decodeSNMPv2cResponse decodes an SNMPv1/v2c GetResponse via internal/wire/ber
// while enforcing the plugin's snmpMaxVarBinds cap.
func decodeSNMPv2cResponse(data []byte) (snmpResponse, error) {
	resp, err := ber.DecodeSNMPResponse(data)
	if err != nil {
		return resp, err
	}
	if len(resp.VarBinds) > snmpMaxVarBinds {
		return resp, fmt.Errorf("SNMP response exceeds max varbind count (%d)", snmpMaxVarBinds)
	}
	return resp, nil
}
