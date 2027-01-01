// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/fushinban/internal/config"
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
	hostName := sanitizeCfgIdent(firstNonEmpty(req.HostName, addr))
	if addr == "" {
		return HostAnalysisResult{}, fmt.Errorf("address is required")
	}
	proto := strings.ToLower(strings.TrimSpace(req.Protocol))
	if proto == "" {
		proto = "snmp"
	}

	res := HostAnalysisResult{
		HostName:           hostName,
		Address:            addr,
		Protocol:           proto,
		DiscoveredDisks:    []string{},
		DiscoveredServices: []string{},
		Interfaces:         []string{},
		SuggestedTemplates: []string{},
		SuggestedPacks:     []string{},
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
			return res, fmt.Errorf("SNMPv2c query failed on %s:%d: %w", addr, port, err)
		}
		res.SystemDescription = sysDescr
		res.DetectedOS = detectOSFromSysDescr(sysDescr)
		if sysName, err := snmpGetString(ctx, policy, addr, port, comm, "1.3.6.1.2.1.1.5.0"); err == nil && sysName != "" && req.HostName == "" {
			res.HostName = sanitizeCfgIdent(sysName)
		}
		// Walk a bounded number of hrStorageDescr & ifDescr entries if exposed.
		for idx := 1; idx <= 8; idx++ {
			if d, err := snmpGetString(ctx, policy, addr, port, comm, fmt.Sprintf("1.3.6.1.2.1.25.2.3.1.3.%d", idx)); err == nil && d != "" {
				if strings.HasPrefix(d, "/") || strings.Contains(d, ":\\") {
					res.DiscoveredDisks = append(res.DiscoveredDisks, d)
				}
			}
			if ifn, err := snmpGetString(ctx, policy, addr, port, comm, fmt.Sprintf("1.3.6.1.2.1.2.2.1.2.%d", idx)); err == nil && ifn != "" {
				res.Interfaces = append(res.Interfaces, ifn)
			}
		}
		if strings.Contains(strings.ToLower(res.DetectedOS), "windows") {
			res.SuggestedTemplates = append(res.SuggestedTemplates, "pack-windows-host")
			res.SuggestedPacks = append(res.SuggestedPacks, "windows")
		} else if strings.Contains(strings.ToLower(res.DetectedOS), "network") {
			res.SuggestedTemplates = append(res.SuggestedTemplates, "pack-snmp-network-host")
			res.SuggestedPacks = append(res.SuggestedPacks, "snmp-network")
		} else {
			res.SuggestedTemplates = append(res.SuggestedTemplates, "pack-linux-host")
			res.SuggestedPacks = append(res.SuggestedPacks, "linux")
		}

	case "winrm":
		if client == nil {
			tr := netguard.NewTransport(policy, req.Insecure)
			defer tr.CloseIdleConnections()
			client = netguard.NewHTTPClientWithTransport(policy, tr, 15*time.Second)
		}
		endpoint := addr
		if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
			scheme := "http"
			port := req.Port
			if req.UseHTTPS {
				scheme = "https"
				if port <= 0 {
					port = 5986
				}
			} else if port <= 0 {
				port = 5985
			}
			endpoint = fmt.Sprintf("%s://%s:%d/wsman", scheme, addr, port)
		}
		osRows, err := queryWinRMWQL(ctx, client, endpoint, req.Username, req.Password, "SELECT Caption FROM Win32_OperatingSystem")
		if err != nil {
			return res, fmt.Errorf("winrm os query failed: %w", err)
		}
		res.DetectedOS = "Windows"
		if len(osRows) > 0 && osRows[0]["Caption"] != "" {
			res.DetectedOS = osRows[0]["Caption"]
			res.SystemDescription = osRows[0]["Caption"]
		}
		if diskRows, dErr := queryWinRMWQL(ctx, client, endpoint, req.Username, req.Password, "SELECT DeviceID FROM Win32_LogicalDisk WHERE DriveType=3"); dErr == nil {
			for _, r := range diskRows {
				if id := strings.TrimSpace(r["DeviceID"]); id != "" {
					res.DiscoveredDisks = append(res.DiscoveredDisks, id)
				}
			}
		}
		if svcRows, sErr := queryWinRMWQL(ctx, client, endpoint, req.Username, req.Password, "SELECT Name,State FROM Win32_Service WHERE StartMode='Auto'"); sErr == nil {
			for _, r := range svcRows {
				if name := strings.TrimSpace(r["Name"]); name != "" {
					res.DiscoveredServices = append(res.DiscoveredServices, name)
				}
			}
		}
		res.SuggestedTemplates = append(res.SuggestedTemplates, "pack-windows-host")
		res.SuggestedPacks = append(res.SuggestedPacks, "windows")
		for _, svc := range res.DiscoveredServices {
			ls := strings.ToLower(svc)
			if strings.Contains(ls, "w3svc") || strings.Contains(ls, "nginx") || strings.Contains(ls, "apache") {
				res.SuggestedPacks = mergeUnique(res.SuggestedPacks, []string{"http"})
			}
			if strings.Contains(ls, "postgres") {
				res.SuggestedPacks = mergeUnique(res.SuggestedPacks, []string{"postgresql"})
			}
			if strings.Contains(ls, "mysql") || strings.Contains(ls, "mariadb") {
				res.SuggestedPacks = mergeUnique(res.SuggestedPacks, []string{"mysql"})
			}
		}

	default:
		return res, fmt.Errorf("unsupported host analyzer protocol %q (use snmp or winrm)", proto)
	}

	res.GeneratedCfg = renderAnalyzedHostCfg(res)
	return res, nil
}

func renderAnalyzedHostCfg(res HostAnalysisResult) string {
	var sb strings.Builder
	hostDirs := map[string]string{
		"host_name": res.HostName,
		"address":   res.Address,
	}
	if len(res.SuggestedTemplates) > 0 {
		hostDirs["use"] = strings.Join(res.SuggestedTemplates, ",")
	}
	if res.DetectedOS != "" {
		hostDirs["_OS"] = cleanCfgVal(res.DetectedOS)
	}
	sb.WriteString(config.RenderNewBlock("host", hostDirs))

	for _, d := range res.DiscoveredDisks {
		sb.WriteByte('\n')
		cmd := "check_winrm_disk!" + cleanCfgVal(d)
		if res.Protocol == "snmp" {
			cmd = "check_snmp_storage!" + cleanCfgVal(d)
		}
		sb.WriteString(config.RenderNewBlock("service", map[string]string{
			"host_name":           res.HostName,
			"service_description": "Disk " + cleanCfgVal(d),
			"check_command":       cmd,
		}))
	}
	for _, svc := range res.DiscoveredServices {
		sb.WriteByte('\n')
		sb.WriteString(config.RenderNewBlock("service", map[string]string{
			"host_name":           res.HostName,
			"service_description": "Service " + cleanCfgVal(svc),
			"check_command":       "check_winrm_service!" + cleanCfgVal(svc),
		}))
	}
	return sb.String()
}

func detectOSFromSysDescr(sysDescr string) string {
	low := strings.ToLower(sysDescr)
	switch {
	case strings.Contains(low, "windows"):
		return "Windows"
	case strings.Contains(low, "cisco"), strings.Contains(low, "junos"), strings.Contains(low, "arista"), strings.Contains(low, "fortios"):
		return "Network Device"
	case strings.Contains(low, "ubuntu"), strings.Contains(low, "debian"), strings.Contains(low, "redhat"), strings.Contains(low, "linux"):
		return "Linux"
	default:
		return "Unknown"
	}
}

func xmlEscapeText(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// wqlQuotes preserves literal quotes in WQL text because Windows WinRM cuts queries at &#39;/&#34;.
var wqlQuotes = strings.NewReplacer("&#39;", "'", "&#34;", `"`)

// Lightweight WinRM WS-Man WQL SOAP helper (compatible with standard WinRM and test mocks).
func queryWinRMWQL(ctx context.Context, client *http.Client, endpoint, user, pass, wql string) ([]map[string]string, error) {
	envelope := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<s:Envelope xmlns:s="http://www.w3.org/2003/05/soap-envelope" xmlns:a="http://schemas.xmlsoap.org/ws/2004/08/addressing" xmlns:n="http://schemas.xmlsoap.org/ws/2004/09/enumeration" xmlns:w="http://schemas.dmtf.org/wbem/wsman/1/wsman.xsd">` +
		`<s:Header><a:To>` + xmlEscapeText(endpoint) + `</a:To><w:ResourceURI>http://schemas.microsoft.com/wbem/wsman/1/wmi/root/cimv2/*</w:ResourceURI>` +
		`<a:Action>http://schemas.xmlsoap.org/ws/2004/09/enumeration/Enumerate</a:Action></s:Header>` +
		`<s:Body><n:Enumerate><w:OptimizeEnumeration/><w:MaxElements>100</w:MaxElements>` +
		`<w:Filter Dialect="http://schemas.microsoft.com/wbem/wsman/1/WQL">` + wqlQuotes.Replace(xmlEscapeText(wql)) + `</w:Filter></n:Enumerate></s:Body></s:Envelope>`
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

type xmlGenericNode struct {
	XMLName  xml.Name
	Text     string           `xml:",chardata"`
	Children []xmlGenericNode `xml:",any"`
}

func parseWinRMItemsXML(data []byte) []map[string]string {
	var root xmlGenericNode
	if xml.Unmarshal(data, &root) != nil {
		return nil
	}
	var rows []map[string]string
	var walk func(n *xmlGenericNode)
	walk = func(n *xmlGenericNode) {
		if n.XMLName.Local == "Items" {
			for i := range n.Children {
				item := &n.Children[i]
				row := make(map[string]string, len(item.Children))
				for j := range item.Children {
					c := &item.Children[j]
					row[c.XMLName.Local] = strings.TrimSpace(c.Text)
				}
				if len(row) > 0 {
					rows = append(rows, row)
				}
			}
			return
		}
		for i := range n.Children {
			walk(&n.Children[i])
		}
	}
	walk(&root)
	return rows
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

func encodeOID(oid string) ([]byte, error) {
	parts := strings.Split(strings.TrimPrefix(oid, "."), ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("invalid OID %q", oid)
	}
	first, err := strconv.Atoi(parts[0])
	if err != nil {
		return nil, err
	}
	second, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, err
	}
	out := []byte{byte(first*40 + second)}
	for _, p := range parts[2:] {
		v, err := strconv.Atoi(p)
		if err != nil {
			return nil, err
		}
		if v < 128 {
			out = append(out, byte(v))
		} else {
			var enc []byte
			enc = append(enc, byte(v&0x7f))
			for v >>= 7; v > 0; v >>= 7 {
				enc = append([]byte{byte((v & 0x7f) | 0x80)}, enc...)
			}
			out = append(out, enc...)
		}
	}
	return berWrap(0x06, out), nil
}

func buildSNMPv2GetPacket(community, oid string, reqID int32) ([]byte, error) {
	oidBytes, err := encodeOID(oid)
	if err != nil {
		return nil, err
	}
	varBind := berWrap(0x30, append(oidBytes, 0x05, 0x00))
	varBindList := berWrap(0x30, varBind)
	reqIDBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(reqIDBytes, uint32(reqID))
	pduBody := berWrap(0x02, reqIDBytes)
	pduBody = append(pduBody, berInt(0)...)
	pduBody = append(pduBody, berInt(0)...)
	pduBody = append(pduBody, varBindList...)
	pdu := berWrap(0xA0, pduBody)

	msgBody := berInt(1) // SNMPv2c
	msgBody = append(msgBody, berOctet(community)...)
	msgBody = append(msgBody, pdu...)
	return berWrap(0x30, msgBody), nil
}

func parseSNMPv2FirstString(pkt []byte) (string, bool) {
	tag, body, _, ok := berReadElem(pkt, 0)
	if !ok || tag != 0x30 {
		return "", false
	}
	_, _, p1, ok := berReadElem(body, 0) // version
	if !ok {
		return "", false
	}
	_, _, p2, ok := berReadElem(body, p1) // community
	if !ok {
		return "", false
	}
	pduTag, pduBody, _, ok := berReadElem(body, p2)
	if !ok || pduTag != 0xA2 {
		return "", false
	}
	_, _, q1, ok := berReadElem(pduBody, 0) // reqID
	if !ok {
		return "", false
	}
	_, errStatus, q2, ok := berReadElem(pduBody, q1)
	if !ok || (len(errStatus) > 0 && errStatus[0] != 0) {
		return "", false
	}
	_, _, q3, ok := berReadElem(pduBody, q2) // errIndex
	if !ok {
		return "", false
	}
	_, vbList, _, ok := berReadElem(pduBody, q3)
	if !ok {
		return "", false
	}
	_, firstVB, _, ok := berReadElem(vbList, 0)
	if !ok {
		return "", false
	}
	_, _, vp, ok := berReadElem(firstVB, 0) // OID
	if !ok {
		return "", false
	}
	valTag, valBytes, _, ok := berReadElem(firstVB, vp)
	if !ok || valTag != 0x04 {
		return "", false
	}
	return string(valBytes), true
}
