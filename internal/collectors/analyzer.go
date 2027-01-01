// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/netguard"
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
		sysDescr, err := snmpGetString(ctx, policy, addr, port, comm, "1.3.6.1.2.1.1.1.0")
		if err != nil {
			return HostAnalysisResult{
				HostName:           sanitizeCfgIdent(firstNonEmpty(req.HostName, addr)),
				Address:            addr,
				Protocol:           proto,
				DiscoveredDisks:    []string{},
				DiscoveredServices: []string{},
				Interfaces:         []string{},
				SuggestedTemplates: []string{},
				SuggestedPacks:     []string{},
			}, fmt.Errorf("SNMPv2c query failed on %s:%d: %w", addr, port, err)
		}
		probe.SysDescr = sysDescr
		if sysName, err := snmpGetString(ctx, policy, addr, port, comm, "1.3.6.1.2.1.1.5.0"); err == nil && sysName != "" {
			probe.SysName = sysName
		}
		// Walk a bounded number of hrStorageDescr & ifDescr entries if exposed.
		for idx := 1; idx <= 8; idx++ {
			if d, err := snmpGetString(ctx, policy, addr, port, comm, fmt.Sprintf("1.3.6.1.2.1.25.2.3.1.3.%d", idx)); err == nil && d != "" {
				probe.StorageDescrs = append(probe.StorageDescrs, d)
			}
			if ifn, err := snmpGetString(ctx, policy, addr, port, comm, fmt.Sprintf("1.3.6.1.2.1.2.2.1.2.%d", idx)); err == nil && ifn != "" {
				probe.Interfaces = append(probe.Interfaces, ifn)
			}
		}

	case "winrm":
		if client == nil {
			tr := netguard.NewTransport(policy, req.Insecure)
			defer tr.CloseIdleConnections()
			client = netguard.NewHTTPClientWithTransport(policy, tr, 15*time.Second)
		}
		endpoint := resolveWinRMEndpoint(req)
		osRows, err := queryWinRMWQL(ctx, client, endpoint, req.Username, req.Password, "SELECT Caption FROM Win32_OperatingSystem")
		if err != nil {
			return HostAnalysisResult{
				HostName:           sanitizeCfgIdent(firstNonEmpty(req.HostName, addr)),
				Address:            addr,
				Protocol:           proto,
				DiscoveredDisks:    []string{},
				DiscoveredServices: []string{},
				Interfaces:         []string{},
				SuggestedTemplates: []string{},
				SuggestedPacks:     []string{},
			}, fmt.Errorf("winrm os query failed: %w", err)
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
		return HostAnalysisResult{
			HostName:           sanitizeCfgIdent(firstNonEmpty(req.HostName, addr)),
			Address:            addr,
			Protocol:           proto,
			DiscoveredDisks:    []string{},
			DiscoveredServices: []string{},
			Interfaces:         []string{},
			SuggestedTemplates: []string{},
			SuggestedPacks:     []string{},
		}, fmt.Errorf("unsupported host analyzer protocol %q (use snmp or winrm)", proto)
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("winrm HTTP %d", resp.StatusCode)
	}
	return parseWinRMItemsXML(body), nil
}

// Lightweight SNMPv2c UDP GET for a single string OID (e.g. sysDescr 1.3.6.1.2.1.1.1.0),
// validating the target IP/resolved host against policy via netguard.SafeDialer.
func snmpGetString(ctx context.Context, policy netguard.Policy, host string, port int, community, oid string) (string, error) {
	pkt, err := buildSNMPv2GetPacket(community, oid, 42)
	if err != nil {
		return "", err
	}
	pol := policy
	if pol.DialTimeout <= 0 || pol.DialTimeout > 1500*time.Millisecond {
		pol.DialTimeout = 1500 * time.Millisecond
	}
	sd := netguard.NewSafeDialer(pol)
	conn, err := sd.DialContext(ctx, "udp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(2 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	if _, err := conn.Write(pkt); err != nil {
		return "", err
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil || n == 0 {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return "", err
	}
	val, ok := parseSNMPv2FirstString(buf[:n])
	if !ok {
		return "", fmt.Errorf("unexpected SNMPv2c response")
	}
	return val, nil
}
