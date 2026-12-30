// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/netguard"
)

const (
	dnsTypeA     uint16 = 1
	dnsTypeCNAME uint16 = 5
	dnsTypePTR   uint16 = 12
	dnsTypeMX    uint16 = 15
	dnsTypeTXT   uint16 = 16
	dnsTypeAAAA  uint16 = 28
	dnsTypeSRV   uint16 = 33
	dnsClassIN   uint16 = 1
)

func parseDNSRecordType(raw string) (uint16, string, error) {
	upper := strings.ToUpper(strings.TrimSpace(raw))
	switch upper {
	case "", "A":
		return dnsTypeA, "A", nil
	case "AAAA":
		return dnsTypeAAAA, "AAAA", nil
	case "MX":
		return dnsTypeMX, "MX", nil
	case "TXT":
		return dnsTypeTXT, "TXT", nil
	case "SRV":
		return dnsTypeSRV, "SRV", nil
	case "CNAME":
		return dnsTypeCNAME, "CNAME", nil
	case "PTR":
		return dnsTypePTR, "PTR", nil
	default:
		return 0, "", fmt.Errorf("unsupported DNS record type %q (supported: A, AAAA, MX, TXT, SRV, CNAME, PTR)", raw)
	}
}

func normalizeDNSServer(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("empty DNS server")
	}
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s, nil
	}
	return net.JoinHostPort(s, "53"), nil
}

func encodeDNSQuery(id uint16, name string, qtype uint16) ([]byte, error) {
	trimmed := strings.TrimSuffix(strings.TrimSpace(name), ".")
	if trimmed == "" {
		return nil, errors.New("empty DNS query name")
	}
	var pkt []byte
	hdr := make([]byte, 12)
	binary.BigEndian.PutUint16(hdr[0:2], id)
	binary.BigEndian.PutUint16(hdr[2:4], 0x0100) // RD = 1
	binary.BigEndian.PutUint16(hdr[4:6], 1)      // QDCOUNT = 1
	pkt = append(pkt, hdr...)

	for _, label := range strings.Split(trimmed, ".") {
		if label == "" || len(label) > 63 {
			return nil, fmt.Errorf("invalid DNS label %q in %q", label, name)
		}
		pkt = append(pkt, byte(len(label)))
		pkt = append(pkt, label...)
	}
	pkt = append(pkt, 0)
	tail := make([]byte, 4)
	binary.BigEndian.PutUint16(tail[0:2], qtype)
	binary.BigEndian.PutUint16(tail[2:4], dnsClassIN)
	pkt = append(pkt, tail...)
	return pkt, nil
}

func decodeDNSName(msg []byte, off int) (string, int, error) {
	var labels []string
	nextOff := -1
	cur := off
	for jumps := 0; jumps < 32; jumps++ {
		if cur >= len(msg) {
			return "", 0, errors.New("truncated DNS name")
		}
		n := int(msg[cur])
		if n == 0 {
			if nextOff < 0 {
				nextOff = cur + 1
			}
			return strings.Join(labels, "."), nextOff, nil
		}
		if n&0xC0 == 0xC0 {
			if cur+1 >= len(msg) {
				return "", 0, errors.New("truncated DNS name pointer")
			}
			ptr := int(binary.BigEndian.Uint16(msg[cur:cur+2]) & 0x3FFF)
			if nextOff < 0 {
				nextOff = cur + 2
			}
			cur = ptr
			continue
		}
		if n&0xC0 != 0 {
			return "", 0, errors.New("invalid DNS label encoding")
		}
		cur++
		if cur+n > len(msg) {
			return "", 0, errors.New("truncated DNS label")
		}
		labels = append(labels, string(msg[cur:cur+n]))
		cur += n
	}
	return "", 0, errors.New("DNS name compression loop")
}

type dnsWireResult struct {
	answers       []string
	authoritative bool
	rcode         uint16
}

func decodeDNSResponse(msg []byte, wantID uint16, wantType uint16) (dnsWireResult, error) {
	var res dnsWireResult
	if len(msg) < 12 {
		return res, errors.New("truncated DNS response")
	}
	id := binary.BigEndian.Uint16(msg[0:2])
	if id != wantID {
		return res, fmt.Errorf("DNS response ID mismatch (got %d, want %d)", id, wantID)
	}
	flags := binary.BigEndian.Uint16(msg[2:4])
	if flags&0x8000 == 0 {
		return res, errors.New("DNS message is not a response")
	}
	res.authoritative = flags&0x0400 != 0
	res.rcode = flags & 0x000F
	qdCount := int(binary.BigEndian.Uint16(msg[4:6]))
	anCount := int(binary.BigEndian.Uint16(msg[6:8]))

	off := 12
	for range qdCount {
		var err error
		_, off, err = decodeDNSName(msg, off)
		if err != nil {
			return res, err
		}
		if off+4 > len(msg) {
			return res, errors.New("truncated DNS question")
		}
		off += 4
	}

	for range anCount {
		_, nextOff, err := decodeDNSName(msg, off)
		if err != nil {
			return res, err
		}
		off = nextOff
		if off+10 > len(msg) {
			return res, errors.New("truncated DNS answer header")
		}
		rtype := binary.BigEndian.Uint16(msg[off : off+2])
		rdlen := int(binary.BigEndian.Uint16(msg[off+8 : off+10]))
		off += 10
		if off+rdlen > len(msg) {
			return res, errors.New("truncated DNS answer rdata")
		}
		rdata := msg[off : off+rdlen]
		rdataStart := off
		off += rdlen

		if rtype != wantType {
			continue
		}
		switch rtype {
		case dnsTypeA:
			if len(rdata) == 4 {
				res.answers = append(res.answers, net.IP(rdata).String())
			}
		case dnsTypeAAAA:
			if len(rdata) == 16 {
				res.answers = append(res.answers, net.IP(rdata).String())
			}
		case dnsTypeCNAME, dnsTypePTR:
			name, _, dErr := decodeDNSName(msg, rdataStart)
			if dErr == nil && name != "" {
				res.answers = append(res.answers, name)
			}
		case dnsTypeMX:
			if len(rdata) >= 3 {
				pref := binary.BigEndian.Uint16(rdata[0:2])
				exch, _, dErr := decodeDNSName(msg, rdataStart+2)
				if dErr == nil {
					res.answers = append(res.answers, fmt.Sprintf("%d %s", pref, exch))
				}
			}
		case dnsTypeTXT:
			var parts []string
			for p := 0; p < len(rdata); {
				ln := int(rdata[p])
				p++
				if p+ln > len(rdata) {
					break
				}
				parts = append(parts, string(rdata[p:p+ln]))
				p += ln
			}
			res.answers = append(res.answers, strings.Join(parts, ""))
		case dnsTypeSRV:
			if len(rdata) >= 7 {
				prio := binary.BigEndian.Uint16(rdata[0:2])
				weight := binary.BigEndian.Uint16(rdata[2:4])
				port := binary.BigEndian.Uint16(rdata[4:6])
				target, _, dErr := decodeDNSName(msg, rdataStart+6)
				if dErr == nil {
					res.answers = append(res.answers, fmt.Sprintf("%d %d %d %s", prio, weight, port, target))
				}
			}
		}
	}
	return res, nil
}

func reverseAddrPTR(raw string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	addr = addr.Unmap()
	if addr.Is4() {
		b := addr.As4()
		return fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa", b[3], b[2], b[1], b[0])
	}
	b := addr.As16()
	const hexChars = "0123456789abcdef"
	var sb strings.Builder
	for i := 15; i >= 0; i-- {
		sb.WriteByte(hexChars[b[i]&0x0f])
		sb.WriteByte('.')
		sb.WriteByte(hexChars[b[i]>>4])
		sb.WriteByte('.')
	}
	sb.WriteString("ip6.arpa")
	return sb.String()
}

func queryDNSWire(ctx context.Context, dialer *netguard.SafeDialer, serverAddr, name string, qtype uint16) (dnsWireResult, error) {
	return queryDNSWireNet(ctx, dialer, "udp", "tcp", serverAddr, name, qtype)
}

func queryDNSWireNet(ctx context.Context, dialer *netguard.SafeDialer, udpNet, tcpNet, serverAddr, name string, qtype uint16) (dnsWireResult, error) {
	if qtype == dnsTypePTR {
		name = reverseAddrPTR(name)
	}
	var idBuf [2]byte
	if _, err := rand.Read(idBuf[:]); err != nil {
		return dnsWireResult{}, err
	}
	reqID := binary.BigEndian.Uint16(idBuf[:])
	query, err := encodeDNSQuery(reqID, name, qtype)
	if err != nil {
		return dnsWireResult{}, err
	}

	udpConn, err := dialer.DialContext(ctx, udpNet, serverAddr)
	if err != nil {
		return dnsWireResult{}, err
	}
	defer func() { _ = udpConn.Close() }()
	dl := time.Now().Add(5 * time.Second)
	if ctxDL, ok := ctx.Deadline(); ok {
		dl = ctxDL
	}
	_ = udpConn.SetDeadline(dl)
	if _, err := udpConn.Write(query); err != nil {
		return dnsWireResult{}, err
	}
	buf := make([]byte, 4096)
	n, err := udpConn.Read(buf)
	if err != nil {
		return dnsWireResult{}, err
	}
	rawResp := buf[:n]
	// Fall back to TCP when the TC (truncated) bit is set.
	if len(rawResp) >= 4 && binary.BigEndian.Uint16(rawResp[2:4])&0x0200 != 0 {
		tcpConn, tErr := dialer.DialContext(ctx, tcpNet, serverAddr)
		if tErr != nil {
			return dnsWireResult{}, tErr
		}
		defer func() { _ = tcpConn.Close() }()
		_ = tcpConn.SetDeadline(dl)
		lenBuf := make([]byte, 2+len(query))
		binary.BigEndian.PutUint16(lenBuf[0:2], uint16(len(query)))
		copy(lenBuf[2:], query)
		if _, wErr := tcpConn.Write(lenBuf); wErr != nil {
			return dnsWireResult{}, wErr
		}
		var respLenBuf [2]byte
		if _, rErr := io.ReadFull(tcpConn, respLenBuf[:]); rErr != nil {
			return dnsWireResult{}, rErr
		}
		respLen := int(binary.BigEndian.Uint16(respLenBuf[:]))
		rawResp = make([]byte, respLen)
		if _, rErr := io.ReadFull(tcpConn, rawResp); rErr != nil {
			return dnsWireResult{}, rErr
		}
	}
	res, err := decodeDNSResponse(rawResp, reqID, qtype)
	if err != nil {
		return res, err
	}
	if res.rcode != 0 {
		return res, fmt.Errorf("DNS rcode %s (%d)", dnsRcodeName(res.rcode), res.rcode)
	}
	return res, nil
}

func dnsRcodeName(code uint16) string {
	switch code {
	case 0:
		return "NOERROR"
	case 1:
		return "FORMERR"
	case 2:
		return "SERVFAIL"
	case 3:
		return "NXDOMAIN"
	case 4:
		return "NOTIMP"
	case 5:
		return "REFUSED"
	default:
		return strconv.Itoa(int(code))
	}
}
