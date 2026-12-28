// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

type fuzzBPLookup struct {
	hostNames []string
	hosts     map[string]domain.HostState
	svcNames  map[string][]string
	services  map[string]map[string]domain.ServiceState
}

func newFuzzBPLookup() fuzzBPLookup {
	return fuzzBPLookup{
		hostNames: []string{"app-01", "cache-01", "db-01", "gw-01", "web-01", "web-02"},
		hosts: map[string]domain.HostState{
			"app-01":   domain.HostPending,
			"cache-01": domain.HostUp,
			"db-01":    domain.HostUp,
			"gw-01":    domain.HostUnreachable,
			"web-01":   domain.HostUp,
			"web-02":   domain.HostDown,
		},
		svcNames: map[string][]string{
			"app-01":   {"API", "Worker"},
			"cache-01": {"Redis"},
			"db-01":    {"PostgreSQL"},
			"web-01":   {"HTTP", "TLS"},
			"web-02":   {"HTTP"},
		},
		services: map[string]map[string]domain.ServiceState{
			"app-01":   {"API": domain.ServiceUnknown, "Worker": domain.ServicePending},
			"cache-01": {"Redis": domain.ServiceWarning},
			"db-01":    {"PostgreSQL": domain.ServiceOK},
			"web-01":   {"HTTP": domain.ServiceOK, "TLS": domain.ServiceWarning},
			"web-02":   {"HTTP": domain.ServiceCritical},
		},
	}
}

func (f fuzzBPLookup) Hosts() []string               { return f.hostNames }
func (f fuzzBPLookup) Services(host string) []string { return f.svcNames[host] }
func (f fuzzBPLookup) HostState(host string) (domain.HostState, bool) {
	st, ok := f.hosts[host]
	return st, ok
}
func (f fuzzBPLookup) ServiceState(host, svc string) (domain.ServiceState, bool) {
	m, ok := f.services[host]
	if !ok {
		return domain.ServiceUnknown, false
	}
	st, ok := m[svc]
	return st, ok
}

func FuzzParseAndEvalBPRule(f *testing.F) {
	seeds := []string{
		// Valid simple, wildcard, boolean, negation, and threshold rules
		"web-01",
		"web-01,HTTP",
		"web-*,HTTP",
		"*,*",
		"web-?,*",
		"!gw-01",
		"!!web-01",
		"web-01 & db-01",
		"web-01 | web-02",
		"(web-01,HTTP | web-02,HTTP) & db-01,PostgreSQL",
		"1 of: web-01, web-02",
		"2 of: web-01, db-01, gw-01",
		"2 OF: (web-01,HTTP), (cache-01,Redis), !web-02",
		"((web-01,HTTP | web-02,HTTP) & db-01,PostgreSQL) | 2 of: (cache-01,Redis), !gw-01, app-*",
		"1 of: (2 of: web-01, db-01, cache-01), !gw-01",
		strings.Repeat("(", 64) + "web-01,HTTP" + strings.Repeat(")", 64),
		strings.Repeat("!", 64) + "web-01",

		// Malformed / edge-case inputs
		"",
		"   \t\r\n  ",
		"(",
		")",
		"()",
		"!",
		"&",
		"|",
		",",
		"web-01 &",
		"& web-01",
		"web-01 |",
		"| web-01",
		"web-01,",
		",HTTP",
		"web-01,,HTTP",
		"web-01,HTTP,extra",
		"(web-01 & db-01",
		"web-01 & db-01)",
		"0 of: web-01, db-01",
		"3 of: web-01, db-01",
		"999999999999999999999999999 of: web-01",
		"1 of:",
		"1 of: ,web-01",
		"1 of: !!web-01",
		"1 of: (web-01 & db-01",
		"web-[invalid-glob,HTTP",
		"\x00\x85\xa0\xff",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	lookup := newFuzzBPLookup()

	f.Fuzz(func(t *testing.T, expr string) {
		if len(expr) > 4096 {
			return
		}

		node, err := Parse(expr)
		if err != nil {
			return
		}

		_ = node.String()
		deps := ExtractDependencies(node, lookup)
		compiled := Compile(node, lookup)
		fastState := compiled.EvalState(lookup)
		evalRes := compiled.Evaluate(lookup)
		directRes := Evaluate(node, lookup)

		if fastState != evalRes.State {
			t.Fatalf("EvalState (%s) != CompiledRule.Evaluate (%s) for %q", fastState, evalRes.State, expr)
		}
		if directRes.State != evalRes.State {
			t.Fatalf("Evaluate (%s) != CompiledRule.Evaluate (%s) for %q", directRes.State, evalRes.State, expr)
		}
		if len(deps) != len(compiled.Dependencies) {
			t.Fatalf("ExtractDependencies count (%d) != Compile Dependencies count (%d) for %q", len(deps), len(compiled.Dependencies), expr)
		}
	})
}
