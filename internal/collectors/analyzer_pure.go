// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/cepalle/fushinban/internal/config"
)

// hostAnalysisProbe holds the raw probe observations collected via SNMPv2c or
// WinRM before pure OS classification, pack matching, and config rendering.
type hostAnalysisProbe struct {
	HostName      string
	Address       string
	Protocol      string // "snmp" | "winrm"
	SysDescr      string
	SysName       string
	StorageDescrs []string
	Interfaces    []string
	OSCaption     string
	DiskDeviceIDs []string
	ServiceNames  []string
}

// resolveWinRMEndpoint computes the WS-Man HTTP(S) URL for a WinRM analysis request.
func resolveWinRMEndpoint(req HostAnalyzeRequest) string {
	endpoint := strings.TrimSpace(req.Address)
	if strings.HasPrefix(endpoint, "http://") || strings.HasPrefix(endpoint, "https://") {
		return endpoint
	}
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
	host := endpoint
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return fmt.Sprintf("%s://%s/wsman", scheme, net.JoinHostPort(host, strconv.Itoa(port)))
}

// emptyHostAnalysisResult builds a baseline HostAnalysisResult with non-nil
// slices so error and success paths share consistent initialization.
func emptyHostAnalysisResult(hostName, addr, proto string) HostAnalysisResult {
	return HostAnalysisResult{
		HostName:           sanitizeCfgIdent(firstNonEmpty(hostName, addr)),
		Address:            addr,
		Protocol:           proto,
		DiscoveredDisks:    []string{},
		DiscoveredServices: []string{},
		Interfaces:         []string{},
		SuggestedTemplates: []string{},
		SuggestedPacks:     []string{},
	}
}

// buildHostAnalysisResult turns raw SNMP/WinRM probe outputs into a structured
// HostAnalysisResult including OS classification, suggested templates/packs,
// and rendered Nagios/Shinken configuration.
func buildHostAnalysisResult(in hostAnalysisProbe) HostAnalysisResult {
	addr := strings.TrimSpace(in.Address)
	proto := strings.ToLower(strings.TrimSpace(in.Protocol))
	if proto == "" {
		proto = "snmp"
	}

	res := emptyHostAnalysisResult(in.HostName, addr, proto)

	switch proto {
	case "snmp":
		res.SystemDescription = in.SysDescr
		res.DetectedOS = detectOSFromSysDescr(in.SysDescr)
		if in.SysName != "" && strings.TrimSpace(in.HostName) == "" {
			res.HostName = sanitizeCfgIdent(in.SysName)
		}
		for _, d := range in.StorageDescrs {
			if d != "" && (strings.HasPrefix(d, "/") || strings.Contains(d, ":\\")) {
				res.DiscoveredDisks = append(res.DiscoveredDisks, d)
			}
		}
		for _, ifn := range in.Interfaces {
			if ifn != "" {
				res.Interfaces = append(res.Interfaces, ifn)
			}
		}
		lowOS := strings.ToLower(res.DetectedOS)
		switch {
		case strings.Contains(lowOS, "windows"):
			res.SuggestedTemplates = append(res.SuggestedTemplates, "pack-windows-host")
			res.SuggestedPacks = append(res.SuggestedPacks, "windows")
		case strings.Contains(lowOS, "network"):
			res.SuggestedTemplates = append(res.SuggestedTemplates, "pack-snmp-network-host")
			res.SuggestedPacks = append(res.SuggestedPacks, "snmp-network")
		default:
			res.SuggestedTemplates = append(res.SuggestedTemplates, "pack-linux-host")
			res.SuggestedPacks = append(res.SuggestedPacks, "linux")
		}

	case "winrm":
		res.DetectedOS = "Windows"
		if in.OSCaption != "" {
			res.DetectedOS = in.OSCaption
			res.SystemDescription = in.OSCaption
		}
		for _, id := range in.DiskDeviceIDs {
			if trimmed := strings.TrimSpace(id); trimmed != "" {
				res.DiscoveredDisks = append(res.DiscoveredDisks, trimmed)
			}
		}
		for _, name := range in.ServiceNames {
			if trimmed := strings.TrimSpace(name); trimmed != "" {
				res.DiscoveredServices = append(res.DiscoveredServices, trimmed)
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
	}

	res.GeneratedCfg = renderAnalyzedHostCfg(res)
	return res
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
