// SPDX-License-Identifier: AGPL-3.0-or-later

package discovery

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"uuid"

	"github.com/cepalle/fushinban/internal/domain"
)

// InventoryAsset describes a host/application reported by an external collector, CMDB,
// cloud API, or agent without requiring an active TCP port scan.
type InventoryAsset struct {
	HostName  string   `json:"host_name"`
	Address   string   `json:"address"`
	OpenPorts []int    `json:"open_ports,omitempty"`
	OS        string   `json:"os,omitempty"`
	Banner    string   `json:"banner,omitempty"`
	HTTPTitle string   `json:"http_title,omitempty"`
	Realm     string   `json:"realm,omitempty"`
	Groups    []string `json:"groups,omitempty"`
	Services  []string `json:"services,omitempty"`
}

// AnalyzeRequest configures rule-based auto-configuration from external inventory assets.
type AnalyzeRequest struct {
	Assets       []InventoryAsset       `json:"assets"`
	Rules        []domain.DiscoveryRule `json:"rules,omitempty"`
	TriggeredBy  string                 `json:"triggered_by,omitempty"`
	OmitDefaults bool                   `json:"omit_defaults,omitempty"`
}

// AnalyzeInventory applies Shinken discovery rules to external collector/API inventory
// assets to auto-assign templates, hostgroups, services, and realms, returning validated
// Nagios/Shinken configuration ready to preview or apply.
func AnalyzeInventory(req AnalyzeRequest) (domain.DiscoveryRun, error) {
	return AnalyzeInventoryAt(req, "inv-"+uuid.New().String(), time.Now().UTC())
}

// AnalyzeInventoryAt is the deterministic pure functional core of AnalyzeInventory:
// given an explicit runID and timestamp, it applies Shinken discovery rules to
// inventory assets without touching system clocks or random UUID generators.
func AnalyzeInventoryAt(req AnalyzeRequest, runID string, now time.Time) (domain.DiscoveryRun, error) {
	if len(req.Assets) == 0 {
		return domain.DiscoveryRun{}, fmt.Errorf("at least one inventory asset is required")
	}
	if len(req.Assets) > MaxTargets {
		return domain.DiscoveryRun{}, fmt.Errorf("asset count exceeds maximum of %d", MaxTargets)
	}

	now = now.UTC()
	compiledRules := CompileRules(req.Rules)
	discovered := make([]discoveredHost, 0, len(req.Assets))
	portSet := make(map[int]bool)

	for _, asset := range req.Assets {
		addr := cleanDisplayText(asset.Address, 253)
		hostName := sanitizeHostName(cleanDisplayText(asset.HostName, 128))
		if addr == "" && hostName == "" {
			continue
		}
		if addr == "" {
			addr = hostName
		}
		if hostName == "" || strings.HasPrefix(hostName, "host-") {
			hostName = sanitizeHostName(addr)
		}

		ports := make([]int, 0, len(asset.OpenPorts))
		seenPort := make(map[int]bool, len(asset.OpenPorts))
		for _, p := range asset.OpenPorts {
			if p < 1 || p > 65535 || seenPort[p] {
				continue
			}
			seenPort[p] = true
			ports = append(ports, p)
			portSet[p] = true
		}
		sort.Ints(ports)

		res := domain.DiscoveryHostResult{
			Address:          addr,
			Hostname:         hostName,
			OpenPorts:        ports,
			HTTPTitle:        cleanDisplayText(asset.HTTPTitle, 160),
			SuggestedGroups:  cleanDisplayList(asset.Groups, 80),
			SuggestedService: cleanDisplayList(asset.Services, 80),
		}

		banner := strings.TrimSpace(strings.Join([]string{asset.OS, asset.Banner, asset.HTTPTitle}, " "))
		realm := applyCompiledRules(&res, banner, compiledRules)
		if realm == "" && strings.TrimSpace(asset.Realm) != "" {
			realm = cleanDisplayText(asset.Realm, 80)
		}

		httpPort := 0
		for _, p := range ports {
			if httpLikePorts[p] || p == 443 || p == 8443 {
				httpPort = p
				break
			}
		}

		discovered = append(discovered, discoveredHost{
			result:   res,
			realm:    realm,
			httpPort: httpPort,
		})
	}

	sort.Slice(discovered, func(i, j int) bool {
		if discovered[i].result.Hostname != discovered[j].result.Hostname {
			return discovered[i].result.Hostname < discovered[j].result.Hostname
		}
		return discovered[i].result.Address < discovered[j].result.Address
	})

	generatedCfg := renderNagiosCfg("inventory-api", discovered, req.OmitDefaults)

	results := make([]domain.DiscoveryHostResult, 0, len(discovered))
	for _, dh := range discovered {
		results = append(results, dh.result)
	}
	allPorts := make([]int, 0, len(portSet))
	for p := range portSet {
		allPorts = append(allPorts, p)
	}
	sort.Ints(allPorts)

	return domain.DiscoveryRun{
		ID:           runID,
		Targets:      fmt.Sprintf("inventory:%d assets", len(results)),
		Ports:        allPorts,
		TriggeredBy:  req.TriggeredBy,
		StartedAt:    now,
		CompletedAt:  now,
		HostsFound:   len(results),
		Results:      results,
		GeneratedCfg: generatedCfg,
	}, nil
}

func cleanDisplayList(items []string, maxLen int) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, it := range items {
		c := cleanDisplayText(it, maxLen)
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}
