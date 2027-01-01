// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/fsutil"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/wire/ber"
)

// HostAnalyzeRequest describes a targeted single-host inspection via WinRM or SNMP.
type HostAnalyzeRequest struct {
	HostName  string `json:"host_name"`
	Address   string `json:"address"`
	Protocol  string `json:"protocol"` // "snmp" | "winrm"
	Port      int    `json:"port,omitempty"`
	Community string `json:"community,omitempty"` // SNMPv2c
	Username  string `json:"username,omitempty"`  // WinRM
	Password  string `json:"password,omitempty"`  // WinRM
	UseHTTPS  bool   `json:"use_https,omitempty"`
	Insecure  bool   `json:"insecure,omitempty"`
}

// HostAnalysisResult lists discovered host internals and ready-to-stage Shinken .cfg.
type HostAnalysisResult struct {
	HostName           string   `json:"host_name"`
	Address            string   `json:"address"`
	Protocol           string   `json:"protocol"`
	DetectedOS         string   `json:"detected_os"`
	SystemDescription  string   `json:"system_description,omitempty"`
	DiscoveredDisks    []string `json:"discovered_disks"`
	DiscoveredServices []string `json:"discovered_services"`
	Interfaces         []string `json:"interfaces"`
	SuggestedTemplates []string `json:"suggested_templates"`
	SuggestedPacks     []string `json:"suggested_packs"`
	GeneratedCfg       string   `json:"generated_cfg"`
}

// AnalyzeHost inspects one remote host via WinRM/WMI or SNMPv2c to propose
// concrete disks, services, interfaces, and matching monitoring packs.
func AnalyzeHost(ctx context.Context, req HostAnalyzeRequest, client *http.Client, policy netguard.Policy) (HostAnalysisResult, error) {
	addr := strings.TrimSpace(req.Address)
	if addr == "" {
		return HostAnalysisResult{}, fmt.Errorf("address is required")
	}
	proto := strings.ToLower(strings.TrimSpace(req.Protocol))
	if proto == "" {
		proto = "snmp"
	}

	probe := hostAnalysisProbe{
		HostName: req.HostName,
		Address:  addr,
		Protocol: proto,
	}

	switch proto {
	case "snmp":
		port := req.Port
		if port <= 0 {
			port = 161
		}
		comm := firstNonEmpty(req.Community, "public")
		sess, err := openSNMPv2Session(ctx, policy, addr, port, comm)
		if err != nil {
			return emptyHostAnalysisResult(req.HostName, addr, proto), fmt.Errorf("SNMPv2c query failed on %s:%d: %w", addr, port, err)
		}
		defer sess.Close()

		sysDescr, err := sess.getString(ctx, "1.3.6.1.2.1.1.1.0")
		if err != nil {
			return emptyHostAnalysisResult(req.HostName, addr, proto), fmt.Errorf("SNMPv2c query failed on %s:%d: %w", addr, port, err)
		}
		probe.SysDescr = sysDescr
		if sysName, err := sess.getString(ctx, "1.3.6.1.2.1.1.5.0"); err == nil && sysName != "" {
			probe.SysName = sysName
		}
		// Walk a bounded number of hrStorageDescr & ifDescr entries on the same UDP socket,
		// preferring multi-OID GET with per-OID fallback for older/strict agents.
		storageOIDs := make([]string, 0, 8)
		ifaceOIDs := make([]string, 0, 8)
		for idx := 1; idx <= 8; idx++ {
			storageOIDs = append(storageOIDs, fmt.Sprintf("1.3.6.1.2.1.25.2.3.1.3.%d", idx))
			ifaceOIDs = append(ifaceOIDs, fmt.Sprintf("1.3.6.1.2.1.2.2.1.2.%d", idx))
		}
		probe.StorageDescrs = sess.getStringsWithFallback(ctx, storageOIDs)
		probe.Interfaces = sess.getStringsWithFallback(ctx, ifaceOIDs)

	case "winrm":
		if client == nil {
			tr := netguard.NewTransport(policy, req.Insecure)
			defer tr.CloseIdleConnections()
			client = netguard.NewHTTPClientWithTransport(policy, tr, 15*time.Second)
		}
		endpoint := resolveWinRMEndpoint(req)
		osRows, err := queryWinRMWQL(ctx, client, endpoint, req.Username, req.Password, "SELECT Caption FROM Win32_OperatingSystem")
		if err != nil {
			return emptyHostAnalysisResult(req.HostName, addr, proto), fmt.Errorf("winrm os query failed: %w", err)
		}
		if len(osRows) > 0 && osRows[0]["Caption"] != "" {
			probe.OSCaption = osRows[0]["Caption"]
		}
		if diskRows, dErr := queryWinRMWQL(ctx, client, endpoint, req.Username, req.Password, "SELECT DeviceID FROM Win32_LogicalDisk WHERE DriveType=3"); dErr == nil {
			for _, r := range diskRows {
				if id := strings.TrimSpace(r["DeviceID"]); id != "" {
					probe.DiskDeviceIDs = append(probe.DiskDeviceIDs, id)
				}
			}
		}
		if svcRows, sErr := queryWinRMWQL(ctx, client, endpoint, req.Username, req.Password, "SELECT Name,State FROM Win32_Service WHERE StartMode='Auto'"); sErr == nil {
			for _, r := range svcRows {
				if name := strings.TrimSpace(r["Name"]); name != "" {
					probe.ServiceNames = append(probe.ServiceNames, name)
				}
			}
		}

	default:
		return emptyHostAnalysisResult(req.HostName, addr, proto), fmt.Errorf("unsupported host analyzer protocol %q (use snmp or winrm)", proto)
	}

	return buildHostAnalysisResult(probe), nil
}

// Lightweight WinRM WS-Man WQL SOAP helper (compatible with standard WinRM and test mocks).
func queryWinRMWQL(ctx context.Context, client *http.Client, endpoint, user, pass, wql string) ([]map[string]string, error) {
	envelope := buildWinRMWQLEnvelope(endpoint, wql)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewBufferString(envelope))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/soap+xml;charset=UTF-8")
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxCollectorErrorSnippetBytes)) //nolint:errcheck // best-effort drain before returning HTTP status error
		return nil, fmt.Errorf("winrm HTTP %d", resp.StatusCode)
	}
	body, err := fsutil.ReadBounded(resp.Body, 4<<20, "winrm response")
	if err != nil {
		return nil, err
	}
	return parseWinRMItemsXML(body), nil
}

type snmpv2Session struct {
	conn      net.Conn
	community string
	nextReqID int32
}

func randomSNMPReqID() int32 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 1
	}
	id := int32(binary.BigEndian.Uint32(b[:]) & 0x7fffffff)
	if id <= 0 {
		return 1
	}
	return id
}

func openSNMPv2Session(ctx context.Context, policy netguard.Policy, host string, port int, community string) (*snmpv2Session, error) {
	pol := policy
	if pol.DialTimeout <= 0 || pol.DialTimeout > 1500*time.Millisecond {
		pol.DialTimeout = 1500 * time.Millisecond
	}
	sd := netguard.NewSafeDialer(pol)
	conn, err := sd.DialContext(ctx, "udp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	return &snmpv2Session{
		conn:      conn,
		community: community,
		nextReqID: randomSNMPReqID(),
	}, nil
}

func (s *snmpv2Session) Close() {
	if s != nil && s.conn != nil {
		_ = s.conn.Close()
	}
}

func (s *snmpv2Session) allocReqID() int32 {
	id := s.nextReqID
	if id <= 0 || id == 0x7fffffff {
		s.nextReqID = 1
	} else {
		s.nextReqID = id + 1
	}
	return id
}

func (s *snmpv2Session) getMulti(ctx context.Context, oids []string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reqID := s.allocReqID()
	pkt, err := ber.EncodeSNMPGetRequestMulti(ber.SNMPVersion2c, s.community, reqID, oids)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(2 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = s.conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = s.conn.SetDeadline(time.Now()) })
	defer stop()

	if _, err := s.conn.Write(pkt); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	buf := make([]byte, 8192)
	for {
		n, err := s.conn.Read(buf)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		if n == 0 {
			return nil, io.ErrUnexpectedEOF
		}
		vals, matched, vErr := validateSNMPv2StringResponse(buf[:n], s.community, reqID)
		if !matched {
			continue
		}
		if vErr != nil {
			return nil, vErr
		}
		return vals, nil
	}
}

func (s *snmpv2Session) getString(ctx context.Context, oid string) (string, error) {
	vals, err := s.getMulti(ctx, []string{oid})
	if err != nil {
		return "", err
	}
	key := strings.TrimPrefix(oid, ".")
	if v, ok := vals[key]; ok {
		return v, nil
	}
	return "", fmt.Errorf("unexpected SNMPv2c response: OID %s missing or non-string", oid)
}

func (s *snmpv2Session) getStringsWithFallback(ctx context.Context, oids []string) []string {
	if len(oids) == 0 {
		return nil
	}
	var out []string
	if vals, err := s.getMulti(ctx, oids); err == nil {
		for _, oid := range oids {
			if v := vals[strings.TrimPrefix(oid, ".")]; v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	for _, oid := range oids {
		if ctx.Err() != nil {
			break
		}
		if v, err := s.getString(ctx, oid); err == nil && v != "" {
			out = append(out, v)
		}
	}
	return out
}

// Lightweight SNMPv2c UDP GET for a single string OID (e.g. sysDescr 1.3.6.1.2.1.1.1.0),
// validating the target IP/resolved host against policy via netguard.SafeDialer.
func snmpGetString(ctx context.Context, policy netguard.Policy, host string, port int, community, oid string) (string, error) {
	sess, err := openSNMPv2Session(ctx, policy, host, port, community)
	if err != nil {
		return "", err
	}
	defer sess.Close()
	return sess.getString(ctx, oid)
}
