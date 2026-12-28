// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

type fakeLookup struct {
	hosts    map[string]domain.HostState
	services map[string]map[string]domain.ServiceState
}

func (f fakeLookup) Hosts() []string {
	out := make([]string, 0, len(f.hosts))
	for h := range f.hosts {
		out = append(out, h)
	}
	return out
}

func (f fakeLookup) Services(hostName string) []string {
	m := f.services[hostName]
	out := make([]string, 0, len(m))
	for s := range m {
		out = append(out, s)
	}
	return out
}

func (f fakeLookup) HostState(hostName string) (domain.HostState, bool) {
	st, ok := f.hosts[hostName]
	return st, ok
}

func (f fakeLookup) ServiceState(hostName, serviceDesc string) (domain.ServiceState, bool) {
	m, ok := f.services[hostName]
	if !ok {
		return domain.ServiceUnknown, false
	}
	st, ok := m[serviceDesc]
	return st, ok
}

func TestParseAndEvaluate(t *testing.T) {
	lookup := fakeLookup{
		hosts: map[string]domain.HostState{
			"web-01": domain.HostUp,
			"web-02": domain.HostDown,
			"db-01":  domain.HostUp,
			"gw-01":  domain.HostDown,
		},
		services: map[string]map[string]domain.ServiceState{
			"web-01": {"HTTP Latency": domain.ServiceOK},
			"web-02": {"HTTP Latency": domain.ServiceCritical},
			"db-01":  {"PostgreSQL": domain.ServiceOK},
			"cache":  {"Redis": domain.ServiceWarning},
		},
	}

	cases := []struct {
		name string
		expr string
		want domain.ServiceState
	}{
		{"ha web and db", "(web-01,HTTP Latency | web-02,HTTP Latency) & db-01,PostgreSQL", domain.ServiceOK},
		{"negated down host", "!gw-01", domain.ServiceOK},
		{"threshold satisfied", "2 of: web-01, db-01, gw-01", domain.ServiceOK},
		{"threshold with warning degrades to warn", "2 of: (web-01,HTTP Latency), (cache,Redis), (web-02,HTTP Latency)", domain.ServiceWarning},
		{"threshold failed", "2 of: web-02, gw-01, web-01", domain.ServiceCritical},
		{"threshold negated paren", "1 of: !(web-01), !(gw-01)", domain.ServiceOK},
		{"threshold negated service paren", "2 of: !(web-02,HTTP Latency), db-01, gw-01", domain.ServiceOK},
		{"threshold double negation", "1 of: !!web-01, gw-01", domain.ServiceOK},
		{"threshold nested unparenthesized", "1 of: 1 of: web-02, db-01", domain.ServiceOK},
		{"threshold nested negated", "1 of: !(2 of: web-02, gw-01)", domain.ServiceOK},
		{"wildcard services", "web-*,HTTP Latency", domain.ServiceCritical},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ast, err := Parse(tc.expr)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tc.expr, err)
			}
			res := Evaluate(ast, lookup)
			if res.State != tc.want {
				t.Fatalf("Evaluate(%q) = %s (%s), want %s", tc.expr, res.State, res.Explanation, tc.want)
			}
			if len(res.Dependencies) == 0 {
				t.Fatalf("expected dependencies for %q", tc.expr)
			}
		})
	}
}

func TestParse_Errors(t *testing.T) {
	bad := []string{
		"",
		"(web-01 & db-01",
		"0 of: web-01, db-01",
		"3 of: web-01, db-01",
		"web-01 &",
	}
	for _, expr := range bad {
		if _, err := Parse(expr); err == nil {
			t.Fatalf("expected error for %q", expr)
		}
	}
}

func TestEvaluate_MatchesCompiledAndCapsExplanationParts(t *testing.T) {
	hosts := make(map[string]domain.HostState, 25)
	for i := range 25 {
		name := fmt.Sprintf("node-%02d", i)
		hosts[name] = domain.HostUp
	}
	hosts["node-20"] = domain.HostDown

	// Deterministic Hosts() ordering via sorted fake lookup wrapper.
	lookup := sortedFakeLookup{fakeLookup: fakeLookup{hosts: hosts}}
	ast, err := Parse("node-*")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	direct := Evaluate(ast, lookup)
	compiled := Compile(ast, lookup)
	fromCompiled := compiled.Evaluate(lookup)
	stateOnly := compiled.EvalState(lookup)

	if direct.State != domain.ServiceCritical || fromCompiled.State != domain.ServiceCritical || stateOnly != domain.ServiceCritical {
		t.Fatalf("state mismatch: direct=%s compiled=%s stateOnly=%s", direct.State, fromCompiled.State, stateOnly)
	}
	if direct.Explanation != fromCompiled.Explanation {
		t.Fatalf("explanation drift between Evaluate and CompiledRule.Evaluate:\n direct:   %s\n compiled: %s", direct.Explanation, fromCompiled.Explanation)
	}
	if !strings.Contains(direct.Explanation, "+9 more") {
		t.Fatalf("expected bounded maxExplParts (+9 more) in explanation, got %q", direct.Explanation)
	}
	if len(direct.Dependencies) != 25 {
		t.Fatalf("expected 25 dependencies, got %d", len(direct.Dependencies))
	}
}

type sortedFakeLookup struct{ fakeLookup }

func (s sortedFakeLookup) Hosts() []string {
	h := s.fakeLookup.Hosts()
	sort.Strings(h)
	return h
}
