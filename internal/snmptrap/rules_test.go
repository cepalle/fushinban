// SPDX-License-Identifier: AGPL-3.0-or-later

package snmptrap

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/plugins"
)

func trapOf(oid string, values ...string) *plugins.Trap {
	t := &plugins.Trap{OID: oid, Source: netip.MustParseAddr("::ffff:192.0.2.10")}
	for i, v := range values {
		t.Variables = append(t.Variables, plugins.TrapVariable{OID: "1.3.6.1.4.1.9." + string(rune('1'+i)) + ".0", Value: v})
	}
	return t
}

func TestMostPreciseRuleWins(t *testing.T) {
	rules, err := New(&domain.SNMPTrapConfig{
		Senders: map[string][]string{"192.0.2.10": {"sw-1", "sw-1-mgmt"}},
		Rules: []domain.SNMPTrapRule{
			{Name: "any", OID: "*", ExitCode: 3},
			{Name: "cisco", OID: "1.3.6.1.4.1.9.*", ExitCode: 1},
			{Name: "cisco-env", OID: "1.3.6.1.4.1.9.9.13.*", ServiceDesc: "Environment", ExitCode: 1},
			{Name: "fan", OID: "1.3.6.1.4.1.9.9.13.3.0.4", ServiceDesc: "Fan", ExitCode: 0, Output: "Fan $2 ok"},
			{Name: "fan-broken", OID: "1.3.6.1.4.1.9.9.13.3.0.4", Variable: "1", Matches: "^(3|4)$", ServiceDesc: "Fan", ExitCode: 2, Output: "Fan $2 broken ($$$1, $A)"},
			{Name: "fixed", OID: "1.3.6.1.4.1.9.1", Variable: "1.3.6.1.4.1.9.2", Matches: "power", HostName: "ups-1", ExitCode: 2},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		trap *plugins.Trap
		want Result
	}{
		{trapOf("1.3.6.1.6.3.1.1.5.1"), Result{Rule: "any", ExitCode: 3, Output: "SNMP trap 1.3.6.1.6.3.1.1.5.1"}},
		{trapOf("1.3.6.1.4.1.9.5", "a", "b"), Result{Rule: "cisco", ExitCode: 1, Output: "SNMP trap 1.3.6.1.4.1.9.5 a b"}},
		{trapOf("1.3.6.1.4.1.9.9.13.7"), Result{Rule: "cisco-env", ServiceDesc: "Environment", ExitCode: 1, Output: "SNMP trap 1.3.6.1.4.1.9.9.13.7"}},
		{trapOf("1.3.6.1.4.1.9.9.13.3.0.4", "1", "left"), Result{Rule: "fan", ServiceDesc: "Fan", Output: "Fan left ok"}},
		{trapOf("1.3.6.1.4.1.9.9.13.3.0.4", "3", "left\nright"), Result{Rule: "fan-broken", ServiceDesc: "Fan", ExitCode: 2, Output: "Fan left right broken ($3, 192.0.2.10)"}},
		{trapOf("1.3.6.1.4.1.9.1", "x", "power lost"), Result{Rule: "fixed", Hosts: []string{"ups-1"}, ExitCode: 2, Output: "SNMP trap 1.3.6.1.4.1.9.1 x power lost"}},
	} {
		if tc.want.Hosts == nil {
			tc.want.Hosts = []string{"sw-1", "sw-1-mgmt"}
		}
		got, ok := rules.Match(tc.trap)
		if !ok || got.Rule != tc.want.Rule || !slices.Equal(got.Hosts, tc.want.Hosts) || got.ServiceDesc != tc.want.ServiceDesc || got.ExitCode != tc.want.ExitCode || got.Output != tc.want.Output {
			t.Errorf("%s: got %+v, want %+v", tc.trap.OID, got, tc.want)
		}
	}

	// A relay says which device the trap is about.
	relayed := trapOf("1.3.6.1.4.1.9.5")
	relayed.Source, relayed.Agent = netip.MustParseAddr("192.0.2.99"), netip.MustParseAddr("192.0.2.10")
	if got, ok := rules.Match(relayed); !ok || got.Hosts[0] != "sw-1" {
		t.Errorf("relayed: %+v", got)
	}
	unknown := trapOf("1.3.6.1.4.1.9.5")
	unknown.Source = netip.MustParseAddr("192.0.2.99")
	if got, ok := rules.Match(unknown); ok || got.Rule != "cisco" {
		t.Errorf("unknown sender: %+v", got)
	}
}

func TestBadRulesAreRefused(t *testing.T) {
	for want, r := range map[string]domain.SNMPTrapRule{
		"missing trap_oid":         {},
		"invalid trap_oid":         {OID: "linkDown"},
		"go together":              {OID: "1.3", Variable: "1"},
		"invalid variable \"0\"":   {OID: "1.3", Variable: "0", Matches: "x"},
		"invalid variable_matches": {OID: "1.3", Variable: "1", Matches: "("},
	} {
		if err := Validate(&r); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}

func TestSourceBeatsSpoofedAgent(t *testing.T) {
	rules, err := New(&domain.SNMPTrapConfig{
		Senders: map[string][]string{
			"192.0.2.10": {"sw-1"},
			"192.0.2.20": {"db-prod"},
		},
		Rules: []domain.SNMPTrapRule{
			{Name: "link-down", OID: "1.3.6.1.6.3.1.1.5.3", ServiceDesc: "Link", ExitCode: 2, Output: "Link down on $A"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Monitored host sw-1 (192.0.2.10) attempts to spoof trap.Agent as db-prod (192.0.2.20).
	// Authenticated UDP trap.Source MUST win over untrusted payload trap.Agent.
	spoofed := &plugins.Trap{
		OID:    "1.3.6.1.6.3.1.1.5.3",
		Source: netip.MustParseAddr("192.0.2.10"),
		Agent:  netip.MustParseAddr("192.0.2.20"),
	}
	got, ok := rules.Match(spoofed)
	if !ok {
		t.Fatal("expected trap to match rule")
	}
	if !slices.Equal(got.Hosts, []string{"sw-1"}) {
		t.Fatalf("spoofed trap attributed to %v, want [sw-1]", got.Hosts)
	}
	if got.Output != "Link down on 192.0.2.10" {
		t.Fatalf("expected $A to expand to authenticated Source 192.0.2.10, got %q", got.Output)
	}
}
