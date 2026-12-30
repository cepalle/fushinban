// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cepalle/shinken-go/internal/perfdata"
	"github.com/cepalle/shinken-go/internal/textenc"
)

var snmpBufPool = sync.Pool{
	New: func() any {
		return new([65535]byte)
	},
}

const (
	snmpVersion1          = 0
	snmpVersion2c         = 1
	snmpDefaultRetries    = 2
	snmpMaxRetries        = 5
	snmpMaxReadPackets    = 32
	snmpMaxVarBinds       = 64
	snmpBaseRetryBackoff  = 100 * time.Millisecond
	snmpDefaultTotalDelay = 5 * time.Second

	asn1Integer        = 0x02
	asn1OctetString    = 0x04
	asn1Null           = 0x05
	asn1ObjectID       = 0x06
	asn1Sequence       = 0x30
	asn1IPAddress      = 0x40
	asn1Counter32      = 0x41
	asn1Gauge32        = 0x42
	asn1TimeTicks      = 0x43
	asn1Counter64      = 0x46
	asn1NoSuchObject   = 0x80
	asn1NoSuchInstance = 0x81
	asn1EndOfMibView   = 0x82

	snmpPDUGetRequest  = 0xA0
	snmpPDUGetResponse = 0xA2
)

type snmpValue struct {
	TypeName   string
	IsNumeric  bool
	IsUnsigned bool
	UintValue  uint64
	NumValue   float64
	StrValue   string
	Missing    bool
}

type snmpVarBind struct {
	OID   string
	Value snmpValue
}

type snmpResponse struct {
	Version     int64
	Community   string
	RequestID   int64
	ErrorStatus int64
	ErrorIndex  int64
	VarBinds    []snmpVarBind
}

type snmpCheckConfig struct {
	host      string
	port      int
	version   int64
	community string
	oid       string
	substring string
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
	fs := flag.NewFlagSet("check_snmp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	host := fs.String("H", "", "SNMP agent host")
	port := fs.Int("p", 161, "SNMP UDP port")
	proto := fs.String("P", "2c", "SNMP protocol version: 1, 2c, or 3")
	community := fs.String("C", "public", "SNMP community string")
	oid := fs.String("o", "", "OID to query (e.g. 1.3.6.1.2.1.1.3.0)")
	warnRaw := fs.String("w", "", "warning threshold (numeric or Nagios range)")
	critRaw := fs.String("c", "", "critical threshold (numeric or Nagios range)")
	substring := fs.String("s", "", "expected substring match")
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

	targetHost := strings.TrimSpace(*host)
	targetOID := strings.TrimSpace(*oid)
	if targetHost == "" || targetOID == "" {
		return snmpCheckConfig{}, errors.New("check_snmp requires -H <host> and -o <oid>")
	}
	if *port <= 0 || *port > 65535 {
		return snmpCheckConfig{}, fmt.Errorf("invalid port %d", *port)
	}
	if *retries < 0 {
		return snmpCheckConfig{}, fmt.Errorf("invalid -r retries %d (must be >= 0)", *retries)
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
		oid:       targetOID,
		substring: *substring,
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

func readMatchingSNMPResponse(conn net.Conn, buf []byte, addr string, wantVersion int64, community string, reqID int32) (snmpResponse, bool, error) {
	var lastErr error
	for pktCount := 0; pktCount < snmpMaxReadPackets; pktCount++ {
		n, readErr := conn.Read(buf)
		if readErr != nil {
			return snmpResponse{}, false, readErr
		}
		decoded, decErr := decodeSNMPv2cResponse(buf[:n])
		if decErr != nil {
			lastErr = decErr
		} else if decoded.RequestID != int64(reqID) || decoded.Version != wantVersion || decoded.Community != community {
			if decoded.RequestID == int64(reqID) {
				if decoded.Version != wantVersion {
					lastErr = fmt.Errorf("unexpected response version %d", decoded.Version)
				} else {
					// Never echo decoded.Community in errors to avoid leaking credentials/secrets.
					lastErr = errors.New("response community mismatch")
				}
			}
		} else {
			return decoded, true, nil
		}
		if pktCount == snmpMaxReadPackets-1 {
			return snmpResponse{}, true, fmt.Errorf("exceeded max mismatched UDP packets (%d) from %s", snmpMaxReadPackets, addr)
		}
	}
	return snmpResponse{}, false, lastErr
}

func sendSNMPGetWithRetries(ctx context.Context, env PluginEnv, cfg snmpCheckConfig, addr string, reqID int32, reqPacket []byte) (snmpResponse, error) {
	conn, err := env.dialerOrDefault().DialContext(ctx, "udp", addr)
	if err != nil {
		return snmpResponse{}, fmt.Errorf("dial %s failed: %w", addr, err)
	}
	defer func() { _ = conn.Close() }()

	clk := env.clockOrReal()
	// Socket deadlines always compare against OS wall time, never an injected fake clock.
	overallDeadline := time.Now().Add(snmpDefaultTotalDelay)
	hasCtxDeadline := false
	if dl, ok := ctx.Deadline(); ok {
		overallDeadline = dl
		hasCtxDeadline = true
	}

	bufPtr := snmpBufPool.Get().(*[65535]byte)
	defer snmpBufPool.Put(bufPtr)
	buf := bufPtr[:]

	totalAttempts := 1 + cfg.retries
	var lastErr error
	for attempt := 0; attempt < totalAttempts; attempt++ {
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
			return snmpResponse{}, fmt.Errorf("send to %s failed: %w", addr, err)
		}

		resp, fatal, readErr := readMatchingSNMPResponse(conn, buf, addr, cfg.version, cfg.community, reqID)
		if readErr == nil {
			return resp, nil
		}
		if fatal {
			return snmpResponse{}, readErr
		}
		lastErr = readErr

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
	return snmpResponse{}, fmt.Errorf("no response from %s: %w", addr, lastErr)
}

func evaluateSNMPResponse(cfg snmpCheckConfig, resp snmpResponse) (int, string) {
	if resp.ErrorStatus != 0 {
		return 3, fmt.Sprintf("SNMP UNKNOWN - agent error %s(%d) at index %d for OID %s",
			snmpErrorStatusName(resp.ErrorStatus), resp.ErrorStatus, resp.ErrorIndex, cfg.oid)
	}
	if len(resp.VarBinds) == 0 {
		return 3, fmt.Sprintf("SNMP UNKNOWN - empty varbind list for OID %s", cfg.oid)
	}

	vb := resp.VarBinds[0]
	wantOID := strings.TrimPrefix(cfg.oid, ".")
	gotOID := strings.TrimPrefix(strings.TrimSpace(vb.OID), ".")
	if gotOID != wantOID {
		return 3, fmt.Sprintf("SNMP UNKNOWN - response OID %s does not match requested OID %s", vb.OID, wantOID)
	}

	val := vb.Value
	if val.Missing {
		return 3, fmt.Sprintf("SNMP UNKNOWN - OID %s: %s", vb.OID, val.TypeName)
	}

	isNum := val.IsNumeric
	numVal := val.NumValue
	if !isNum && (cfg.hasWarn || cfg.hasCrit) {
		parsed, parseErr := strconv.ParseFloat(strings.TrimSpace(val.StrValue), 64)
		if parseErr != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return 3, fmt.Sprintf("SNMP UNKNOWN - %s=%q is not numeric for threshold comparison", cfg.label, val.StrValue)
		}
		isNum = true
		numVal = parsed
	}

	perf := ""
	if isNum {
		perf = fmt.Sprintf("%s=%s;%s;%s;;", formatPerfLabel(cfg.label), val.StrValue, cfg.warnPerf, cfg.critPerf)
	}
	withPerf := func(msg string) string {
		if perf != "" {
			return msg + " | " + perf
		}
		return msg
	}

	if cfg.substring != "" && !strings.Contains(val.StrValue, cfg.substring) {
		return 2, withPerf(fmt.Sprintf("SNMP CRITICAL - %s=%q (expected substring %q)", cfg.label, val.StrValue, cfg.substring))
	}
	if isNum {
		if code, msg, alerted := evalSNMPThresholds(cfg, val, numVal, withPerf); alerted {
			return code, msg
		}
	}
	return 0, withPerf(fmt.Sprintf("SNMP OK - %s=%s", cfg.label, val.StrValue))
}

func evalSNMPThresholds(cfg snmpCheckConfig, val snmpValue, numVal float64, withPerf func(string) string) (int, string, bool) {
	if cfg.hasCrit && snmpValueAlertsRange(val, numVal, cfg.critRange) {
		if cfg.critRange.IsSimple {
			return 2, withPerf(fmt.Sprintf("SNMP CRITICAL - %s=%s (threshold >= %s)", cfg.label, val.StrValue, cfg.critPerf)), true
		}
		return 2, withPerf(fmt.Sprintf("SNMP CRITICAL - %s=%s (threshold %s)", cfg.label, val.StrValue, cfg.critPerf)), true
	}
	if cfg.hasWarn && snmpValueAlertsRange(val, numVal, cfg.warnRange) {
		if cfg.warnRange.IsSimple {
			return 1, withPerf(fmt.Sprintf("SNMP WARNING - %s=%s (threshold >= %s)", cfg.label, val.StrValue, cfg.warnPerf)), true
		}
		return 1, withPerf(fmt.Sprintf("SNMP WARNING - %s=%s (threshold %s)", cfg.label, val.StrValue, cfg.warnPerf)), true
	}
	return 0, "", false
}

func checkSNMP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	cfg, err := parseSNMPCheckArgs(args)
	if err != nil {
		return 3, fmt.Sprintf("SNMP UNKNOWN - %v", err)
	}
	if cfg.version == snmpVersion3 {
		resp, err := runSNMPv3Get(ctx, env, cfg)
		if err != nil {
			return 2, fmt.Sprintf("SNMP CRITICAL - %v", err)
		}
		return evaluateSNMPResponse(cfg, resp)
	}
	reqID, err := randomSNMPRequestID()
	if err != nil {
		return 3, fmt.Sprintf("SNMP UNKNOWN - failed to generate request ID: %v", err)
	}
	reqPacket, err := encodeSNMPGetRequest(cfg.version, cfg.community, reqID, cfg.oid)
	if err != nil {
		return 3, fmt.Sprintf("SNMP UNKNOWN - encode request failed: %v", err)
	}
	addr := net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port))
	resp, err := sendSNMPGetWithRetries(ctx, env, cfg, addr, reqID, reqPacket)
	if err != nil {
		return 2, fmt.Sprintf("SNMP CRITICAL - %v", err)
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

// --- Pure-Go ASN.1 / BER SNMPv2c Encoder & Decoder ---

func encodeBERTLV(tag byte, value []byte) []byte {
	lenBytes := encodeBERLength(len(value))
	out := make([]byte, 0, 1+len(lenBytes)+len(value))
	out = append(out, tag)
	out = append(out, lenBytes...)
	out = append(out, value...)
	return out
}

func encodeBERLength(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	var tmp [4]byte
	i := 4
	v := n
	for v > 0 {
		i--
		tmp[i] = byte(v & 0xff)
		v >>= 8
	}
	count := 4 - i
	out := make([]byte, 1+count)
	out[0] = byte(0x80 | count)
	copy(out[1:], tmp[i:])
	return out
}

func decodeBERTLV(data []byte) (tag byte, value, rest []byte, err error) {
	if len(data) < 2 {
		return 0, nil, nil, errors.New("truncated BER TLV")
	}
	tag = data[0]
	lenByte := data[1]
	pos := 2
	var length int
	if lenByte&0x80 == 0 {
		length = int(lenByte)
	} else {
		numOctets := int(lenByte & 0x7f)
		if numOctets == 0 {
			return 0, nil, nil, errors.New("indefinite BER length unsupported")
		}
		if numOctets > 4 || pos+numOctets > len(data) {
			return 0, nil, nil, errors.New("invalid BER long length")
		}
		for _, octet := range data[pos : pos+numOctets] {
			length = (length << 8) | int(octet)
		}
		pos += numOctets
	}
	if length < 0 || pos+length > len(data) {
		return 0, nil, nil, fmt.Errorf("BER value length %d exceeds buffer (%d)", length, len(data)-pos)
	}
	return tag, data[pos : pos+length], data[pos+length:], nil
}

func encodeBERInt(v int64) []byte {
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], uint64(v))
	start := 0
	if v >= 0 {
		for start < 7 && raw[start] == 0x00 && raw[start+1]&0x80 == 0 {
			start++
		}
	} else {
		for start < 7 && raw[start] == 0xff && raw[start+1]&0x80 != 0 {
			start++
		}
	}
	return encodeBERTLV(asn1Integer, raw[start:])
}

func decodeBERInt(b []byte) (int64, error) {
	if len(b) == 0 || len(b) > 8 {
		return 0, fmt.Errorf("invalid BER integer length %d", len(b))
	}
	var val int64
	if b[0]&0x80 != 0 {
		val = -1
	}
	for _, octet := range b {
		val = (val << 8) | int64(octet)
	}
	return val, nil
}

func decodeBERUint(b []byte) (uint64, error) {
	if len(b) == 0 || len(b) > 9 {
		return 0, fmt.Errorf("invalid BER unsigned integer length %d", len(b))
	}
	if len(b) == 9 {
		if b[0] != 0x00 {
			return 0, errors.New("BER unsigned integer overflows uint64")
		}
		b = b[1:]
	}
	var val uint64
	for _, octet := range b {
		val = (val << 8) | uint64(octet)
	}
	return val, nil
}

func encodeBEROID(oid string) ([]byte, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(oid), ".")
	if trimmed == "" {
		return nil, errors.New("empty OID")
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("OID %q must have at least 2 arcs", oid)
	}
	arcs := make([]uint64, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid OID arc %q in %q", p, oid)
		}
		arcs[i] = n
	}
	if arcs[0] > 2 {
		return nil, fmt.Errorf("invalid first OID arc %d in %q", arcs[0], oid)
	}
	if arcs[0] < 2 && arcs[1] >= 40 {
		return nil, fmt.Errorf("invalid second OID arc %d in %q", arcs[1], oid)
	}

	var body []byte
	body = appendBase128(body, arcs[0]*40+arcs[1])
	for _, arc := range arcs[2:] {
		body = appendBase128(body, arc)
	}
	return encodeBERTLV(asn1ObjectID, body), nil
}

func appendBase128(dst []byte, v uint64) []byte {
	var tmp [10]byte
	n := 0
	for {
		tmp[n] = byte(v & 0x7f)
		n++
		v >>= 7
		if v == 0 {
			break
		}
	}
	for i := n - 1; i >= 0; i-- {
		b := tmp[i]
		if i > 0 {
			b |= 0x80
		}
		dst = append(dst, b)
	}
	return dst
}

func decodeBEROID(b []byte) (string, error) {
	if len(b) == 0 {
		return "", errors.New("empty BER OID")
	}
	pos := 0
	first, nextPos, err := readBase128(b, pos)
	if err != nil {
		return "", err
	}
	pos = nextPos

	var arcs []uint64
	switch {
	case first < 40:
		arcs = append(arcs, 0, first)
	case first < 80:
		arcs = append(arcs, 1, first-40)
	default:
		arcs = append(arcs, 2, first-80)
	}

	for pos < len(b) {
		arc, np, err := readBase128(b, pos)
		if err != nil {
			return "", err
		}
		arcs = append(arcs, arc)
		pos = np
	}

	var sb strings.Builder
	for i, arc := range arcs {
		if i > 0 {
			sb.WriteByte('.')
		}
		sb.WriteString(strconv.FormatUint(arc, 10))
	}
	return sb.String(), nil
}

func readBase128(b []byte, pos int) (uint64, int, error) {
	var val uint64
	for i := 0; i < 10; i++ {
		if pos >= len(b) {
			return 0, pos, errors.New("truncated base-128 OID arc")
		}
		octet := b[pos]
		pos++
		if val > (math.MaxUint64 >> 7) {
			return 0, pos, errors.New("OID arc overflow")
		}
		val = (val << 7) | uint64(octet&0x7f)
		if octet&0x80 == 0 {
			return val, pos, nil
		}
	}
	return 0, pos, errors.New("OID arc exceeds 10 bytes")
}

func encodeSNMPv2cGetRequest(community string, reqID int32, oid string) ([]byte, error) {
	return encodeSNMPGetRequest(snmpVersion2c, community, reqID, oid)
}

func encodeSNMPGetRequest(version int64, community string, reqID int32, oid string) ([]byte, error) {
	oidTLV, err := encodeBEROID(oid)
	if err != nil {
		return nil, err
	}
	nullTLV := encodeBERTLV(asn1Null, nil)
	varBind := encodeBERTLV(asn1Sequence, append(oidTLV, nullTLV...))
	varBindList := encodeBERTLV(asn1Sequence, varBind)

	var pduBody []byte
	pduBody = append(pduBody, encodeBERInt(int64(reqID))...)
	pduBody = append(pduBody, encodeBERInt(0)...)
	pduBody = append(pduBody, encodeBERInt(0)...)
	pduBody = append(pduBody, varBindList...)
	pdu := encodeBERTLV(snmpPDUGetRequest, pduBody)

	var msgBody []byte
	msgBody = append(msgBody, encodeBERInt(version)...)
	msgBody = append(msgBody, encodeBERTLV(asn1OctetString, []byte(community))...)
	msgBody = append(msgBody, pdu...)
	return encodeBERTLV(asn1Sequence, msgBody), nil
}

func expectTLV(data []byte, wantTag byte, ctxName string) (val, rest []byte, err error) {
	tag, val, rest, err := decodeBERTLV(data)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid %s TLV (tag=0x%02x): %w", ctxName, tag, err)
	}
	if tag != wantTag {
		return nil, nil, fmt.Errorf("invalid %s TLV (expected 0x%02x, got 0x%02x)", ctxName, wantTag, tag)
	}
	return val, rest, nil
}

func decodeSNMPv2cResponse(data []byte) (snmpResponse, error) {
	var resp snmpResponse
	msgBody, _, err := expectTLV(data, asn1Sequence, "outer SEQUENCE")
	if err != nil {
		return resp, err
	}

	verBytes, rest, err := expectTLV(msgBody, asn1Integer, "SNMP version")
	if err != nil {
		return resp, err
	}
	resp.Version, err = decodeBERInt(verBytes)
	if err != nil {
		return resp, err
	}

	commBytes, rest, err := expectTLV(rest, asn1OctetString, "SNMP community")
	if err != nil {
		return resp, err
	}
	resp.Community = string(commBytes)

	pduBody, _, err := expectTLV(rest, snmpPDUGetResponse, "GetResponse-PDU")
	if err != nil {
		return resp, err
	}

	reqIDBytes, pduRest, err := expectTLV(pduBody, asn1Integer, "request-id")
	if err != nil {
		return resp, err
	}
	resp.RequestID, err = decodeBERInt(reqIDBytes)
	if err != nil {
		return resp, err
	}

	errStatusBytes, pduRest, err := expectTLV(pduRest, asn1Integer, "error-status")
	if err != nil {
		return resp, err
	}
	resp.ErrorStatus, err = decodeBERInt(errStatusBytes)
	if err != nil {
		return resp, err
	}

	errIdxBytes, pduRest, err := expectTLV(pduRest, asn1Integer, "error-index")
	if err != nil {
		return resp, err
	}
	resp.ErrorIndex, err = decodeBERInt(errIdxBytes)
	if err != nil {
		return resp, err
	}

	vbListBytes, _, err := expectTLV(pduRest, asn1Sequence, "varbind list")
	if err != nil {
		return resp, err
	}

	for len(vbListBytes) > 0 {
		if len(resp.VarBinds) >= snmpMaxVarBinds {
			return resp, fmt.Errorf("SNMP response exceeds max varbind count (%d)", snmpMaxVarBinds)
		}
		var vbBody []byte
		vbBody, vbListBytes, err = expectTLV(vbListBytes, asn1Sequence, "varbind entry")
		if err != nil {
			return resp, err
		}
		var oidBytes, valRest []byte
		oidBytes, valRest, err = expectTLV(vbBody, asn1ObjectID, "varbind OID")
		if err != nil {
			return resp, err
		}
		oidStr, err := decodeBEROID(oidBytes)
		if err != nil {
			return resp, err
		}
		valTag, valBytes, _, err := decodeBERTLV(valRest)
		if err != nil {
			return resp, err
		}
		sv, err := decodeSNMPValue(valTag, valBytes)
		if err != nil {
			return resp, err
		}
		resp.VarBinds = append(resp.VarBinds, snmpVarBind{OID: oidStr, Value: sv})
	}
	return resp, nil
}

func decodeSNMPValue(tag byte, raw []byte) (snmpValue, error) {
	switch tag {
	case asn1Integer:
		v, err := decodeBERInt(raw)
		if err != nil {
			return snmpValue{}, err
		}
		return snmpValue{
			TypeName:  "INTEGER",
			IsNumeric: true,
			NumValue:  float64(v),
			StrValue:  strconv.FormatInt(v, 10),
		}, nil
	case asn1OctetString:
		return snmpValue{
			TypeName: "OCTET STRING",
			StrValue: formatSNMPOctetString(raw),
		}, nil
	case asn1Null:
		return snmpValue{
			TypeName: "NULL",
			StrValue: "NULL",
		}, nil
	case asn1ObjectID:
		oidStr, err := decodeBEROID(raw)
		if err != nil {
			return snmpValue{}, err
		}
		return snmpValue{
			TypeName: "OID",
			StrValue: oidStr,
		}, nil
	case asn1IPAddress:
		if len(raw) != 4 {
			return snmpValue{}, fmt.Errorf("invalid IpAddress length %d", len(raw))
		}
		return snmpValue{
			TypeName: "IpAddress",
			StrValue: net.IP(raw).String(),
		}, nil
	case asn1Counter32, asn1Gauge32, asn1TimeTicks, asn1Counter64:
		v, err := decodeBERUint(raw)
		if err != nil {
			return snmpValue{}, err
		}
		name := "Counter32"
		switch tag {
		case asn1Gauge32:
			name = "Gauge32"
		case asn1TimeTicks:
			name = "TimeTicks"
		case asn1Counter64:
			name = "Counter64"
		}
		return snmpValue{
			TypeName:   name,
			IsNumeric:  true,
			IsUnsigned: true,
			UintValue:  v,
			NumValue:   float64(v),
			StrValue:   strconv.FormatUint(v, 10),
		}, nil
	case asn1NoSuchObject:
		return snmpValue{TypeName: "NoSuchObject", StrValue: "NoSuchObject", Missing: true}, nil
	case asn1NoSuchInstance:
		return snmpValue{TypeName: "NoSuchInstance", StrValue: "NoSuchInstance", Missing: true}, nil
	case asn1EndOfMibView:
		return snmpValue{TypeName: "EndOfMibView", StrValue: "EndOfMibView", Missing: true}, nil
	default:
		return snmpValue{}, fmt.Errorf("unsupported SNMP BER tag 0x%02x", tag)
	}
}

func formatSNMPOctetString(raw []byte) string {
	if s, ok := textenc.DecodeSNMPOctetString(raw); ok {
		return s
	}
	return "0x" + hex.EncodeToString(raw)
}
