// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/netguard"
)

const (
	icmpMaxCount           = 10
	icmpDefaultCount       = 3
	icmpTypeEchoReqV4      = 8
	icmpTypeEchoRepV4      = 0
	icmpTypeEchoReqV6      = 128
	icmpTypeEchoRepV6      = 129
	icmpFallbackPort80     = 80
	icmpFallbackPort443    = 443
	icmpMaxFallbackTimeout = 1 * time.Second
	icmpMaxProbeTimeoutSec = 60.0
)

var (
	icmpSeedOnce   sync.Once
	icmpProcessID  uint16
	icmpProbeSeq   atomic.Uint32
	icmpProbeToken atomic.Uint64
)

func initICMPSeed() {
	icmpSeedOnce.Do(func() {
		var b [10]byte
		_, _ = rand.Read(b[:])
		icmpProcessID = uint16(os.Getpid()) ^ binary.BigEndian.Uint16(b[0:2])
		if icmpProcessID == 0 {
			icmpProcessID = 1
		}
		icmpProbeToken.Store(binary.BigEndian.Uint64(b[2:10]))
	})
}

// nextICMPIdentity reserves a unique (id, baseSeq, token) tuple for a single
// check_icmp invocation so concurrent workers never collide on raw ICMP replies.
func nextICMPIdentity(count int) (id uint16, baseSeq uint16, token uint64) {
	initICMPSeed()
	step := icmpProbeSeq.Add(uint32(count + 1))
	// Mix process-unique seed with high bits of atomic counter so IDs don't overlap.
	id = icmpProcessID ^ uint16(step&0xffff)
	if id == 0 {
		id = 1
	}
	baseSeq = uint16((step >> 1) & 0x7fff)
	if baseSeq == 0 {
		baseSeq = 1
	}
	token = icmpProbeToken.Add(1)
	return id, baseSeq, token
}

type icmpThreshold struct {
	rtaMs float64
	plPct float64
}

func parseICMPThreshold(raw string) (icmpThreshold, error) {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	if len(parts) != 2 {
		return icmpThreshold{}, fmt.Errorf("expected <rta_ms>,<pl%%>, got %q", raw)
	}
	rta, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	if err != nil || math.IsNaN(rta) || math.IsInf(rta, 0) || rta < 0 {
		return icmpThreshold{}, fmt.Errorf("invalid RTA threshold %q", parts[0])
	}
	plStr := strings.TrimSuffix(strings.TrimSpace(parts[1]), "%")
	pl, err := strconv.ParseFloat(plStr, 64)
	if err != nil || math.IsNaN(pl) || math.IsInf(pl, 0) || pl < 0 || pl > 100 {
		return icmpThreshold{}, fmt.Errorf("invalid packet loss threshold %q", parts[1])
	}
	return icmpThreshold{rtaMs: rta, plPct: pl}, nil
}

func parseICMPInterval(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return 0, fmt.Errorf("interval must be >= 0, got %q", raw)
		}
		return d, nil
	}
	ms, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 {
		return 0, fmt.Errorf("invalid interval %q (expected Go duration or milliseconds)", raw)
	}
	return time.Duration(ms * float64(time.Millisecond)), nil
}

func checkICMP(ctx context.Context, env PluginEnv, args []string) (int, string) {
	fs := flag.NewFlagSet("check_icmp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	host := fs.String("H", "", "target hostname or IP")
	count := fs.Int("n", icmpDefaultCount, "number of probes (1..10)")
	port := fs.Int("p", 0, "TCP port for connect RTT probe (0 = raw ICMP)")
	tcpFallback := fs.Bool("tcp-fallback", false, "explicitly fall back to bounded parallel TCP 80/443 connect probe if raw ICMP requires privileges")
	warnRaw := fs.String("w", "200,20%", "warning threshold <rta_ms>,<pl%>")
	critRaw := fs.String("c", "500,60%", "critical threshold <rta_ms>,<pl%>")
	probeTimeoutSec := fs.Float64("t", 2.0, "per-probe timeout in seconds")
	useV4 := fs.Bool("4", false, "force IPv4")
	useV6 := fs.Bool("6", false, "force IPv6")
	srcIPRaw := fs.String("I", "", "source IP address to bind for raw ICMP probes")
	dataSize := fs.Int("s", 24, "ICMP echo payload size in bytes (min 24, max 1400)")
	intervalRaw := fs.String("i", "", "interval between probes (Go duration or ms)")
	minReplies := fs.Int("m", 0, "minimum number of replies required (0 = default)")
	if err := fs.Parse(args); err != nil {
		return 3, fmt.Sprintf("ICMP UNKNOWN - invalid args: %v", err)
	}

	target := strings.TrimSpace(*host)
	if target == "" {
		return 3, "ICMP UNKNOWN - check_icmp requires -H <host>"
	}
	if *useV4 && *useV6 {
		return 3, "ICMP UNKNOWN - cannot combine -4 and -6"
	}
	if *count < 1 {
		return 3, "ICMP UNKNOWN - probe count -n must be >= 1"
	}
	if *count > icmpMaxCount {
		*count = icmpMaxCount
	}
	if *port < 0 || *port > 65535 {
		return 3, fmt.Sprintf("ICMP UNKNOWN - invalid port %d", *port)
	}
	if *minReplies < 0 {
		return 3, fmt.Sprintf("ICMP UNKNOWN - invalid -m min replies %d (must be >= 0)", *minReplies)
	}
	if *dataSize < 1 || *dataSize > 1400 {
		return 3, fmt.Sprintf("ICMP UNKNOWN - invalid -s payload size %d (must be 1..1400)", *dataSize)
	}
	payloadSize := max(*dataSize, 24)
	var srcIP net.IP
	if s := strings.TrimSpace(*srcIPRaw); s != "" {
		srcIP = net.ParseIP(s)
		if srcIP == nil {
			return 3, fmt.Sprintf("ICMP UNKNOWN - invalid source IP -I %q", s)
		}
	}
	interval, err := parseICMPInterval(*intervalRaw)
	if err != nil {
		return 3, fmt.Sprintf("ICMP UNKNOWN - invalid -i: %v", err)
	}
	ipFamily := 0
	if *useV4 {
		ipFamily = 4
	} else if *useV6 {
		ipFamily = 6
	}

	warnThr, err := parseICMPThreshold(*warnRaw)
	if err != nil {
		return 3, fmt.Sprintf("ICMP UNKNOWN - invalid -w threshold: %v", err)
	}
	critThr, err := parseICMPThreshold(*critRaw)
	if err != nil {
		return 3, fmt.Sprintf("ICMP UNKNOWN - invalid -c threshold: %v", err)
	}

	if math.IsNaN(*probeTimeoutSec) || math.IsInf(*probeTimeoutSec, 0) || *probeTimeoutSec <= 0 || *probeTimeoutSec > icmpMaxProbeTimeoutSec {
		return 3, fmt.Sprintf("ICMP UNKNOWN - invalid probe timeout -t %g (must be in (0, %g] seconds)", *probeTimeoutSec, icmpMaxProbeTimeoutSec)
	}
	perProbe := time.Duration(*probeTimeoutSec * float64(time.Second))

	dialer := env.dialerOrDefault()
	clk := env.clockOrReal()

	var (
		received int
		totalMs  float64
		mode     string
	)

	if *port > 0 {
		mode = fmt.Sprintf("tcp:%d", *port)
		ip, resolveErr := resolveTargetIPFamily(ctx, dialer, target, ipFamily)
		if resolveErr != nil {
			if errors.Is(resolveErr, netguard.ErrBlockedAddress) {
				return 2, fmt.Sprintf("ICMP CRITICAL - %s blocked: %v | rta=0.000ms;%g;%g;0 pl=100%%;%g;%g;0;100",
					target, resolveErr, warnThr.rtaMs, critThr.rtaMs, warnThr.plPct, critThr.plPct)
			}
			return 2, fmt.Sprintf("ICMP CRITICAL - %s resolve failed: %v | rta=0.000ms;%g;%g;0 pl=100%%;%g;%g;0;100",
				target, resolveErr, warnThr.rtaMs, critThr.rtaMs, warnThr.plPct, critThr.plPct)
		}
		received, totalMs = probeTCPConnectInterval(ctx, dialer, clk, ip.String(), *port, *count, perProbe, interval)
	} else {
		ip, resolveErr := resolveTargetIPFamily(ctx, dialer, target, ipFamily)
		if resolveErr != nil {
			if errors.Is(resolveErr, netguard.ErrBlockedAddress) {
				return 2, fmt.Sprintf("ICMP CRITICAL - %s blocked: %v | rta=0.000ms;%g;%g;0 pl=100%%;%g;%g;0;100",
					target, resolveErr, warnThr.rtaMs, critThr.rtaMs, warnThr.plPct, critThr.plPct)
			}
			return 2, fmt.Sprintf("ICMP CRITICAL - %s resolve failed: %v | rta=0.000ms;%g;%g;0 pl=100%%;%g;%g;0;100",
				target, resolveErr, warnThr.rtaMs, critThr.rtaMs, warnThr.plPct, critThr.plPct)
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			if polErr := dialer.Policy.ValidateIP(addr.Unmap()); polErr != nil {
				return 2, fmt.Sprintf("ICMP CRITICAL - %s blocked: %v | rta=0.000ms;%g;%g;0 pl=100%%;%g;%g;0;100",
					target, polErr, warnThr.rtaMs, critThr.rtaMs, warnThr.plPct, critThr.plPct)
			}
		}

		icmpRecv, icmpTotalMs, icmpErr := probeRawICMPOpts(ctx, clk, ip, srcIP, *count, perProbe, payloadSize, interval)
		if icmpErr == nil {
			mode = "icmp"
			received = icmpRecv
			totalMs = icmpTotalMs
		} else if *tcpFallback {
			fallbackPort, ok := selectFallbackTCPPort(ctx, dialer, ip.String(), perProbe)
			if !ok {
				return 2, fmt.Sprintf("ICMP CRITICAL - %s (tcp-fallback:80/443 unreachable): rta 0.000ms, lost 100%% (0/%d) | rta=0.000ms;%g;%g;0 pl=100%%;%g;%g;0;100",
					target, *count, warnThr.rtaMs, critThr.rtaMs, warnThr.plPct, critThr.plPct)
			}
			mode = fmt.Sprintf("tcp-fallback:%d", fallbackPort)
			received, totalMs = probeTCPConnectInterval(ctx, dialer, clk, ip.String(), fallbackPort, *count, perProbe, interval)
		} else {
			return 3, fmt.Sprintf("ICMP UNKNOWN - raw ICMP unavailable (%v); pass -p <port> or enable --tcp-fallback", icmpErr)
		}
	}

	rtaMs := 0.0
	if received > 0 {
		rtaMs = totalMs / float64(received)
	}
	plPct := float64(*count-received) / float64(*count) * 100.0
	perf := fmt.Sprintf("rta=%.3fms;%g;%g;0 pl=%.0f%%;%g;%g;0;100",
		rtaMs, warnThr.rtaMs, critThr.rtaMs, plPct, warnThr.plPct, critThr.plPct)

	if (*minReplies > 0 && received < *minReplies) || received == 0 || plPct >= critThr.plPct || (critThr.rtaMs > 0 && rtaMs >= critThr.rtaMs) {
		return 2, fmt.Sprintf("ICMP CRITICAL - %s (%s): rta %.3fms, lost %.0f%% (%d/%d) | %s",
			target, mode, rtaMs, plPct, received, *count, perf)
	}
	if plPct >= warnThr.plPct || (warnThr.rtaMs > 0 && rtaMs >= warnThr.rtaMs) {
		return 1, fmt.Sprintf("ICMP WARNING - %s (%s): rta %.3fms, lost %.0f%% (%d/%d) | %s",
			target, mode, rtaMs, plPct, received, *count, perf)
	}
	return 0, fmt.Sprintf("ICMP OK - %s (%s): rta %.3fms, lost %.0f%% (%d/%d) | %s",
		target, mode, rtaMs, plPct, received, *count, perf)
}

func resolveTargetIP(ctx context.Context, dialer *netguard.SafeDialer, host string) (net.IP, error) {
	return resolveTargetIPFamily(ctx, dialer, host, 0)
}

func resolveTargetIPFamily(ctx context.Context, dialer *netguard.SafeDialer, host string, family int) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if family == 4 && ip.To4() == nil {
			return nil, fmt.Errorf("address %s is not IPv4", host)
		}
		if family == 6 && ip.To4() != nil {
			return nil, fmt.Errorf("address %s is not IPv6", host)
		}
		if dialer != nil {
			if addr, ok := netip.AddrFromSlice(ip); ok {
				if err := dialer.Policy.ValidateIP(addr.Unmap()); err != nil {
					return nil, err
				}
			}
		}
		return ip, nil
	}
	resolver := net.DefaultResolver
	if dialer != nil && dialer.Resolver != nil {
		resolver = dialer.Resolver
	}
	addrs, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("no IP addresses for %s", host)
	}
	// Validate every returned A/AAAA record before picking a candidate (matches SafeDialer).
	if dialer != nil {
		for _, a := range addrs {
			if a.Zone != "" {
				return nil, fmt.Errorf("host %q resolved to blocked IP: %w: IPv6 zone identifier forbidden", host, netguard.ErrBlockedAddress)
			}
			if addr, ok := netip.AddrFromSlice(a.IP); ok {
				if err := dialer.Policy.ValidateIP(addr.Unmap()); err != nil {
					return nil, fmt.Errorf("host %q resolved to blocked IP: %w", host, err)
				}
			}
		}
	}
	if family == 4 {
		for _, a := range addrs {
			if v4 := a.IP.To4(); v4 != nil {
				return v4, nil
			}
		}
		return nil, fmt.Errorf("no IPv4 address for %s", host)
	}
	if family == 6 {
		for _, a := range addrs {
			if a.IP.To4() == nil {
				return a.IP, nil
			}
		}
		return nil, fmt.Errorf("no IPv6 address for %s", host)
	}
	for _, a := range addrs {
		if v4 := a.IP.To4(); v4 != nil {
			return v4, nil
		}
	}
	return addrs[0].IP, nil
}

// selectFallbackTCPPort probes TCP 80 and 443 concurrently with a strict bounded
// timeout so fallback port discovery never burns sequential multi-second delays.
func selectFallbackTCPPort(ctx context.Context, dialer *netguard.SafeDialer, host string, perProbe time.Duration) (int, bool) {
	probeBudget := perProbe
	if probeBudget > icmpMaxFallbackTimeout {
		probeBudget = icmpMaxFallbackTimeout
	}
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl) / 2; rem > 0 && rem < probeBudget {
			probeBudget = rem
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeBudget)
	defer cancel()

	ports := [2]int{icmpFallbackPort80, icmpFallbackPort443}
	winner := make(chan int, len(ports))
	var wg sync.WaitGroup
	for _, p := range ports {
		port := p
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := dialer.DialContext(probeCtx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
			if err == nil {
				_ = conn.Close()
				select {
				case winner <- port:
					cancel()
				default:
				}
			}
		}()
	}
	wg.Wait()
	select {
	case p := <-winner:
		return p, true
	default:
		return 0, false
	}
}

func probeTCPConnect(ctx context.Context, dialer *netguard.SafeDialer, clk clock.Clock, host string, port, count int, perProbe time.Duration) (received int, totalMs float64) {
	return probeTCPConnectInterval(ctx, dialer, clk, host, port, count, perProbe, 0)
}

func probeTCPConnectInterval(ctx context.Context, dialer *netguard.SafeDialer, clk clock.Clock, host string, port, count int, perProbe, interval time.Duration) (received int, totalMs float64) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	for i := 0; i < count; i++ {
		if ctx.Err() != nil {
			break
		}
		if i > 0 && interval > 0 {
			select {
			case <-ctx.Done():
				return received, totalMs
			case <-clk.After(interval):
			}
		}
		probeCtx, cancel := context.WithTimeout(ctx, perProbe)
		start := clk.Now()
		conn, err := dialer.DialContext(probeCtx, "tcp", addr)
		elapsed := clk.Now().Sub(start)
		cancel()
		if err == nil {
			_ = conn.Close()
			if elapsed < 0 {
				elapsed = 0
			}
			received++
			totalMs += float64(elapsed.Microseconds()) / 1000.0
		}
	}
	return received, totalMs
}

func probeRawICMP(ctx context.Context, clk clock.Clock, ip net.IP, count int, perProbe time.Duration) (received int, totalMs float64, openErr error) {
	return probeRawICMPOpts(ctx, clk, ip, nil, count, perProbe, 24, 0)
}

func probeRawICMPOpts(ctx context.Context, clk clock.Clock, ip, srcIP net.IP, count int, perProbe time.Duration, payloadSize int, interval time.Duration) (received int, totalMs float64, openErr error) {
	isV4 := ip.To4() != nil
	network := "ip4:icmp"
	reqType := byte(icmpTypeEchoReqV4)
	repType := byte(icmpTypeEchoRepV4)
	if !isV4 {
		network = "ip6:ipv6-icmp"
		reqType = icmpTypeEchoReqV6
		repType = icmpTypeEchoRepV6
	}

	dialer := &net.Dialer{}
	if srcIP != nil {
		dialer.LocalAddr = &net.IPAddr{IP: srcIP}
	}
	conn, err := dialer.DialContext(ctx, network, ip.String())
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = conn.Close() }()

	if payloadSize < 24 {
		payloadSize = 24
	}
	id, baseSeq, token := nextICMPIdentity(count)
	payload := make([]byte, payloadSize)
	copy(payload[0:16], "shinken-go-icmp:")
	binary.BigEndian.PutUint64(payload[16:24], token)

	readBuf := make([]byte, 1500)

	for i := 0; i < count; i++ {
		if ctx.Err() != nil {
			break
		}
		if i > 0 && interval > 0 {
			select {
			case <-ctx.Done():
				return received, totalMs, nil
			case <-clk.After(interval):
			}
		}
		seq := baseSeq + uint16(i)
		pkt := buildICMPEchoPacket(reqType, id, seq, payload)
		// Socket and context deadlines always compare against OS wall time, never an injected fake clock.
		deadline := time.Now().Add(perProbe)
		if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
			deadline = ctxDeadline
		}
		_ = conn.SetDeadline(deadline)
		probeCtx, cancelProbe := context.WithDeadline(ctx, deadline)
		stopRead := context.AfterFunc(probeCtx, func() {
			_ = conn.SetReadDeadline(time.Now())
		})

		start := clk.Now()
		if _, err := conn.Write(pkt); err != nil {
			stopRead()
			cancelProbe()
			continue
		}

		// Loop until deadline or context cancellation so unrelated ICMP replies from
		// concurrent workers never exhaust an arbitrary packet count cap.
		for probeCtx.Err() == nil {
			n, err := conn.Read(readBuf)
			if err != nil {
				break
			}
			msg := readBuf[:n]
			if isV4 && len(msg) >= 20 && (msg[0]>>4) == 4 {
				ihl := int(msg[0]&0x0f) * 4
				if ihl < 20 || ihl > len(msg) {
					continue
				}
				msg = msg[ihl:]
			}
			if len(msg) < 8 {
				continue
			}
			if msg[0] != repType || msg[1] != 0 {
				continue
			}
			gotID := binary.BigEndian.Uint16(msg[4:6])
			gotSeq := binary.BigEndian.Uint16(msg[6:8])
			if gotID == id && gotSeq == seq {
				// If reply carries our full payload, also match the unique probe token.
				if len(msg) >= 8+len(payload) && !bytes.Equal(msg[8:8+len(payload)], payload[:]) {
					continue
				}
				elapsed := clk.Now().Sub(start)
				if elapsed < 0 {
					elapsed = 0
				}
				received++
				totalMs += float64(elapsed.Microseconds()) / 1000.0
				break
			}
		}
		stopRead()
		cancelProbe()
	}
	return received, totalMs, nil
}

func buildICMPEchoPacket(msgType byte, id, seq uint16, payload []byte) []byte {
	pkt := make([]byte, 8+len(payload))
	pkt[0] = msgType
	pkt[1] = 0
	binary.BigEndian.PutUint16(pkt[4:6], id)
	binary.BigEndian.PutUint16(pkt[6:8], seq)
	copy(pkt[8:], payload)
	cs := icmpChecksum(pkt)
	binary.BigEndian.PutUint16(pkt[2:4], cs)
	return pkt
}

// icmpChecksum computes the RFC 1071 16-bit one's complement checksum.
func icmpChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i : i+2]))
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for (sum >> 16) != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}
