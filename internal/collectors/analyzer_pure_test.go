// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"slices"
	"strings"
	"testing"
)

func TestDetectOSFromSysDescr(t *testing.T) {
	tests := []struct {
		sysDescr string
		want     string
	}{
		{"Hardware: Intel64 - Software: Windows Version 10.0", "Windows"},
		{"Cisco IOS Software, C2960X", "Network Device"},
		{"Juniper Networks JunOS 22.4", "Network Device"},
		{"Arista Networks EOS", "Network Device"},
		{"FortiOS v7.4", "Network Device"},
		{"Linux app-01 6.8.0 Ubuntu", "Linux"},
		{"Debian GNU/Linux 12", "Linux"},
		{"RedHat Enterprise 9", "Linux"},
		{"Custom Appliance Firmware 1.0", "Unknown"},
	}
	for _, tc := range tests {
		if got := detectOSFromSysDescr(tc.sysDescr); got != tc.want {
			t.Errorf("detectOSFromSysDescr(%q) = %q, want %q", tc.sysDescr, got, tc.want)
		}
	}
}

func TestResolveWinRMEndpoint(t *testing.T) {
	tests := []struct {
		name string
		req  HostAnalyzeRequest
		want string
	}{
		{name: "explicit_url", req: HostAnalyzeRequest{Address: "https://win-01:5986/custom"}, want: "https://win-01:5986/custom"},
		{name: "default_http", req: HostAnalyzeRequest{Address: "10.0.0.5"}, want: "http://10.0.0.5:5985/wsman"},
		{name: "default_https", req: HostAnalyzeRequest{Address: "10.0.0.5", UseHTTPS: true}, want: "https://10.0.0.5:5986/wsman"},
		{name: "custom_port", req: HostAnalyzeRequest{Address: "10.0.0.5", UseHTTPS: true, Port: 8443}, want: "https://10.0.0.5:8443/wsman"},
		{name: "ipv6_bare_http", req: HostAnalyzeRequest{Address: "::1"}, want: "http://[::1]:5985/wsman"},
		{name: "ipv6_bare_https", req: HostAnalyzeRequest{Address: "2001:db8::1", UseHTTPS: true}, want: "https://[2001:db8::1]:5986/wsman"},
		{name: "ipv6_bracketed", req: HostAnalyzeRequest{Address: "[::1]", Port: 5985}, want: "http://[::1]:5985/wsman"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveWinRMEndpoint(tc.req); got != tc.want {
				t.Fatalf("resolveWinRMEndpoint = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildHostAnalysisResultAndRenderCfg(t *testing.T) {
	tests := []struct {
		name          string
		probe         hostAnalysisProbe
		wantHost      string
		wantOS        string
		wantDisks     []string
		wantTemplates []string
		wantPacks     []string
		wantCfgSubstr []string
	}{
		{
			name: "snmp_linux_uses_sysname_fallback_and_filters_storage",
			probe: hostAnalysisProbe{
				Address:       "10.0.1.5",
				Protocol:      "snmp",
				SysDescr:      "Linux edge-01 6.8.0 Ubuntu",
				SysName:       "edge-01.corp",
				StorageDescrs: []string{"Physical memory", "/", "/var/lib", "Swap space"},
				Interfaces:    []string{"lo", "eth0"},
			},
			wantHost:      "edge-01.corp",
			wantOS:        "Linux",
			wantDisks:     []string{"/", "/var/lib"},
			wantTemplates: []string{"pack-linux-host"},
			wantPacks:     []string{"linux"},
			wantCfgSubstr: []string{"use                     pack-linux-host", "check_snmp_storage!/var/lib"},
		},
		{
			name: "snmp_network_keeps_explicit_hostname",
			probe: hostAnalysisProbe{
				HostName: "core-sw-01",
				Address:  "10.0.0.1",
				Protocol: "snmp",
				SysDescr: "Cisco IOS XE 17.9",
				SysName:  "ignored-sysname",
			},
			wantHost:      "core-sw-01",
			wantOS:        "Network Device",
			wantDisks:     []string{},
			wantTemplates: []string{"pack-snmp-network-host"},
			wantPacks:     []string{"snmp-network"},
			wantCfgSubstr: []string{"host_name               core-sw-01", "pack-snmp-network-host"},
		},
		{
			name: "snmp_windows_disk_drive_letters",
			probe: hostAnalysisProbe{
				HostName:      "win-snmp",
				Address:       "10.0.2.10",
				Protocol:      "snmp",
				SysDescr:      "Windows Server 2022",
				StorageDescrs: []string{`C:\ Label:OS`, "Virtual Memory"},
			},
			wantHost:      "win-snmp",
			wantOS:        "Windows",
			wantDisks:     []string{`C:\ Label:OS`},
			wantTemplates: []string{"pack-windows-host"},
			wantPacks:     []string{"windows"},
			wantCfgSubstr: []string{"pack-windows-host", "check_snmp_storage!C: Label:OS"},
		},
		{
			name: "winrm_detects_http_postgres_mysql_packs",
			probe: hostAnalysisProbe{
				HostName:      "win-app-01",
				Address:       "10.0.3.10",
				Protocol:      "winrm",
				OSCaption:     "Microsoft Windows Server 2022 Standard",
				DiskDeviceIDs: []string{"C:", "D:"},
				ServiceNames:  []string{"W3SVC", "postgresql-x64-16", "MariaDB"},
			},
			wantHost:      "win-app-01",
			wantOS:        "Microsoft Windows Server 2022 Standard",
			wantDisks:     []string{"C:", "D:"},
			wantTemplates: []string{"pack-windows-host"},
			wantPacks:     []string{"windows", "http", "postgresql", "mysql"},
			wantCfgSubstr: []string{"check_winrm_disk!C:", "check_winrm_service!W3SVC", "check_winrm_service!MariaDB"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := buildHostAnalysisResult(tc.probe)
			if got.HostName != tc.wantHost {
				t.Errorf("HostName = %q, want %q", got.HostName, tc.wantHost)
			}
			if got.DetectedOS != tc.wantOS {
				t.Errorf("DetectedOS = %q, want %q", got.DetectedOS, tc.wantOS)
			}
			if !slices.Equal(got.DiscoveredDisks, tc.wantDisks) {
				t.Errorf("DiscoveredDisks = %v, want %v", got.DiscoveredDisks, tc.wantDisks)
			}
			if !slices.Equal(got.SuggestedTemplates, tc.wantTemplates) {
				t.Errorf("SuggestedTemplates = %v, want %v", got.SuggestedTemplates, tc.wantTemplates)
			}
			if !slices.Equal(got.SuggestedPacks, tc.wantPacks) {
				t.Errorf("SuggestedPacks = %v, want %v", got.SuggestedPacks, tc.wantPacks)
			}
			for _, sub := range tc.wantCfgSubstr {
				if !strings.Contains(got.GeneratedCfg, sub) {
					t.Errorf("GeneratedCfg missing %q:\n%s", sub, got.GeneratedCfg)
				}
			}
		})
	}
}
