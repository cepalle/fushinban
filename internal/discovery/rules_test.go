// SPDX-License-Identifier: AGPL-3.0-or-later

package discovery

import (
	"slices"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestShinkenDiscoveryRules(t *testing.T) {
	isUp := true
	rules := []domain.DiscoveryRule{
		{
			Name:          "linux-servers",
			CreationType:  "host",
			OS:            "linux",
			IsUp:          &isUp,
			UseTemplates:  []string{"linux-base"},
			AddHostGroups: []string{"linux-hosts"},
		},
		{
			Name:         "ssh-service",
			CreationType: "service",
			MatchesPorts: []int{22},
			AddServices:  []string{"SSH-Check"},
		},
		{
			Name:         "windows-only",
			OS:           "windows",
			HostTemplate: "win-base",
		},
	}

	res := domain.DiscoveryHostResult{
		Address:   "10.0.0.10",
		Hostname:  "app-01",
		OpenPorts: []int{22, 80},
	}
	applyRules(&res, "OpenSSH_9.6 Ubuntu", rules)

	if res.HostTemplate != "linux-base" {
		t.Fatalf("expected host template linux-base, got %q", res.HostTemplate)
	}
	if len(res.MatchedRules) != 2 || res.MatchedRules[0] != "linux-servers" || res.MatchedRules[1] != "ssh-service" {
		t.Fatalf("unexpected matched rules: %+v", res.MatchedRules)
	}
	if len(res.SuggestedGroups) != 1 || res.SuggestedGroups[0] != "linux-hosts" {
		t.Fatalf("unexpected groups: %+v", res.SuggestedGroups)
	}
	if len(res.SuggestedService) != 1 || res.SuggestedService[0] != "SSH-Check" {
		t.Fatalf("unexpected services: %+v", res.SuggestedService)
	}
}

func TestDiscoveryRulesWithExpressions(t *testing.T) {
	rules := []domain.DiscoveryRule{
		{Name: "web", PortsPattern: "^80|^443$", AddServices: []string{"HTTP"}},
		{Name: "mail", PortsPattern: "^25$", AddServices: []string{"SMTP"}},
		{Name: "not-windows", NotOS: "windows", AddHostGroups: []string{"unix"}},
		{Name: "not-linux", NotOS: "linux", AddHostGroups: []string{"others"}},
	}
	res := domain.DiscoveryHostResult{Address: "10.0.0.10", Hostname: "app-01", OpenPorts: []int{22, 8080}}
	applyRules(&res, "OpenSSH_9.6 Ubuntu", rules)
	if !slices.Equal(res.MatchedRules, []string{"web", "not-windows"}) {
		t.Fatalf("matched rules: %q", res.MatchedRules)
	}
}
