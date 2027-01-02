// SPDX-License-Identifier: AGPL-3.0-or-later

package bprule

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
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
		"999999999999999999999 of: a",
		"1 of: 999999999999999999999 of: a",
		"web-01 &",
	}
	for _, expr := range bad {
		if _, err := Parse(expr); err == nil {
			t.Fatalf("expected error for %q", expr)
		}
	}
	// Multi-byte UTF-8 runes containing bytes 0xA0/0x85 must not be misread as spaces.
	node, err := Parse("café-à & hôte-…")
	if err != nil {
		t.Fatalf("unexpected error parsing UTF-8 host names: %v", err)
	}
	and, ok := node.(AndNode)
	if !ok || len(and.Items) != 2 {
		t.Fatalf("unexpected AST for UTF-8 host names: %#v", node)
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
	lookup := sortedFakeLookup{hosts: hosts}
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

func TestParse_DepthLimit(t *testing.T) {
	expr := strings.Repeat("(", 70) + "web-01" + strings.Repeat(")", 70)
	if _, err := Parse(expr); err == nil {
		t.Fatalf("expected nesting depth error for 70 parens")
	}
}

func TestMatchGlob_SlashAgnosticAndLiteralBrackets(t *testing.T) {
	lookup := fakeLookup{
		hosts: map[string]domain.HostState{
			"web-01":        domain.HostUp,
			"[prod] web-02": domain.HostUp,
		},
		services: map[string]map[string]domain.ServiceState{
			"web-01": {
				"Disk /var":     domain.ServiceOK,
				"HTTP /healthz": domain.ServiceOK,
			},
			"[prod] web-02": {
				"Disk /data": domain.ServiceOK,
			},
		},
	}

	for _, expr := range []string{"web-01,Disk *", "web-01,HTTP /*", `\[prod\]*,Disk *`} {
		ast, err := Parse(expr)
		if err != nil {
			t.Fatalf("Parse(%q): %v", expr, err)
		}
		res := Evaluate(ast, lookup)
		if res.State != domain.ServiceOK || len(res.Dependencies) != 1 {
			t.Fatalf("Evaluate(%q) = %s deps=%v, want OK with 1 dep", expr, res.State, res.Dependencies)
		}
	}
}

func TestMatchGlob_CharClassesAndEscapes(t *testing.T) {
	cases := []struct {
		pattern string
		value   string
		want    bool
	}{
		{"web-[12]", "web-1", true},
		{"web-[12]", "web-2", true},
		{"web-[12]", "web-3", false},
		{"web-[0-9]", "web-7", true},
		{"web-[0-9]", "web-a", false},
		{"web-[!0-9]", "web-a", true},
		{"web-[!0-9]", "web-5", false},
		{"web-[^a-z]", "web-3", true},
		{"web-[^a-z]", "web-x", false},
		{`web-[a\-z]`, "web--", true},
		{`web-[a\-z]`, "web-b", false},
		{`\[prod\]*`, "[prod] web-01", true},
		{`\[prod\]*`, "pweb-01", false},
		{"web-[unclosed", "web-[unclosed", true},
		{"web-[z-a]", "web-[z-a]", true},
		{"web-[z-a]", "web-m", false},
		{"node-[0-9][a-f]*", "node-4c-eu", true},
		{"node-[0-9][a-f]*", "node-4z-eu", false},
	}
	for _, tc := range cases {
		if got := MatchBPGlob(tc.pattern, tc.value); got != tc.want {
			t.Errorf("MatchBPGlob(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
	// Literal MatchGlob must keep '[' and ']' literal for Nagios config compatibility.
	if !MatchGlob("host-[a]", "host-[a]") || MatchGlob("host-[a]", "host-a") {
		t.Fatal("expected MatchGlob to treat '[' and ']' literally")
	}
	if !hasGlobWildcard("[prod]-[0-9]") {
		t.Fatal("expected hasGlobWildcard to detect valid class after malformed/literal bracket")
	}
	if hasGlobWildcard("web-[unclosed") {
		t.Fatal("expected hasGlobWildcard to return false for unclosed bracket")
	}
}

type groupFakeLookup struct {
	fakeLookup
	hostGroups map[string][]string
	svcGroups  map[string][]NodeID
}

func (g groupFakeLookup) HostGroupMembers(name string) []string {
	return g.hostGroups[name]
}

func (g groupFakeLookup) ServiceGroupMembers(name string) []NodeID {
	return g.svcGroups[name]
}

func TestThreshold_UnparenthesizedHostSvcAndGroupSelectors(t *testing.T) {
	lookup := groupFakeLookup{
		hosts: map[string]domain.HostState{
			"web-1": domain.HostUp,
			"web-2": domain.HostUp,
			"web-3": domain.HostDown,
			"db-1":  domain.HostUp,
		},
		services: map[string]map[string]domain.ServiceState{
			"web-1": {"HTTP": domain.ServiceOK, "TLS": domain.ServiceOK},
			"web-2": {"HTTP": domain.ServiceOK, "TLS": domain.ServiceWarning},
			"web-3": {"HTTP": domain.ServiceCritical},
			"db-1":  {"PostgreSQL": domain.ServiceOK},
		},
		hostGroups: map[string][]string{
			"web-hosts": {"web-1", "web-2", "web-3"},
		},
		svcGroups: map[string][]NodeID{
			"web-http": {
				{HostName: "web-1", ServiceDesc: "HTTP"},
				{HostName: "web-2", ServiceDesc: "HTTP"},
				{HostName: "web-3", ServiceDesc: "HTTP"},
			},
			"web-mixed": {
				{HostName: "web-1", ServiceDesc: "HTTP"},
				{HostName: "web-1", ServiceDesc: "TLS"},
				{HostName: "web-2", ServiceDesc: "TLS"},
			},
		},
	}

	cases := []struct {
		name     string
		expr     string
		want     domain.ServiceState
		wantDeps int
	}{
		{"unparenthesized host,svc list", "2 of: web-1,HTTP, web-2,HTTP, web-3,HTTP", domain.ServiceOK, 3},
		{"unparenthesized tight separator", "2 of: web-1,HTTP,web-2,HTTP,web-3,HTTP", domain.ServiceOK, 3},
		{"unparenthesized mixed with host", "2 of: web-1,HTTP, web-3, db-1", domain.ServiceOK, 3},
		{"unparenthesized failing", "3 of: web-1,HTTP, web-2,HTTP, web-3,HTTP", domain.ServiceCritical, 3},
		{"unparenthesized negated service", "2 of: !web-3,HTTP, web-1,HTTP, web-2,HTTP", domain.ServiceOK, 3},
		{"char class wildcard", "2 of: web-[12],HTTP", domain.ServiceOK, 2},
		{"hostgroup ref", "h:web-hosts", domain.ServiceCritical, 3},
		{"hostgroup threshold", "2 of: h:web-hosts", domain.ServiceOK, 3},
		{"hostgroup with service", "2 of: h:web-hosts,HTTP", domain.ServiceOK, 3},
		{"servicegroup ref", "g:web-http", domain.ServiceCritical, 3},
		{"servicegroup threshold", "2 of: g:web-http", domain.ServiceOK, 3},
		{"g:hostgroup,svc selector", "2 of: g:web-hosts,HTTP", domain.ServiceOK, 3},
		{"g:servicegroup,svc filter", "2 of: g:web-mixed,TLS", domain.ServiceWarning, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ast, err := Parse(tc.expr)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tc.expr, err)
			}
			compiled := Compile(ast, lookup)
			res := compiled.Evaluate(lookup)
			if res.State != tc.want {
				t.Fatalf("Evaluate(%q) = %s (%s), want %s", tc.expr, res.State, res.Explanation, tc.want)
			}
			if len(res.Dependencies) != tc.wantDeps {
				t.Fatalf("Dependencies(%q) = %d (%v), want %d", tc.expr, len(res.Dependencies), res.Dependencies, tc.wantDeps)
			}
			if fast := compiled.EvalState(lookup); fast != tc.want {
				t.Fatalf("EvalState(%q) = %s, want %s", tc.expr, fast, tc.want)
			}
		})
	}

	// Lookup without GroupLookup must safely return UNKNOWN with 0 deps.
	ast, err := Parse("g:web-http")
	if err != nil {
		t.Fatalf("Parse(g:web-http): %v", err)
	}
	res := Evaluate(ast, fakeLookup{})
	if res.State != domain.ServiceUnknown || len(res.Dependencies) != 0 {
		t.Fatalf("expected UNKNOWN with 0 deps without GroupLookup, got %s deps=%v", res.State, res.Dependencies)
	}
}

func TestUnknownVsWarningSeverityConsistency(t *testing.T) {
	lookup := fakeLookup{
		services: map[string]map[string]domain.ServiceState{
			"h": {
				"warn": domain.ServiceWarning,
				"unk":  domain.ServiceUnknown,
				"crit": domain.ServiceCritical,
				"ok":   domain.ServiceOK,
			},
		},
	}
	cases := []struct {
		expr string
		want domain.ServiceState
	}{
		{"h,warn & h,unk", domain.ServiceWarning},
		{"h,warn | h,unk", domain.ServiceUnknown},
		{"h,crit & h,unk", domain.ServiceCritical},
		{"h,crit | h,unk", domain.ServiceUnknown},
		{"h,ok | h,unk", domain.ServiceOK},
		{"h,ok & h,unk", domain.ServiceUnknown},
		{"2 of: h,ok, h,warn, h,unk", domain.ServiceWarning},
		{"2 of: h,ok, h,unk, h,crit", domain.ServiceUnknown},
		{"!h,unk", domain.ServiceUnknown},
		{"!h,warn", domain.ServiceWarning},
	}
	for _, tc := range cases {
		ast, err := Parse(tc.expr)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.expr, err)
		}
		compiled := Compile(ast, lookup)
		if got := compiled.Evaluate(lookup).State; got != tc.want {
			t.Errorf("Evaluate(%q) = %s, want %s", tc.expr, got, tc.want)
		}
		if got := compiled.EvalState(lookup); got != tc.want {
			t.Errorf("EvalState(%q) = %s, want %s", tc.expr, got, tc.want)
		}
	}
}

func TestTopologicalOrder_OrderAndCycleDetection(t *testing.T) {
	nLeaf, _ := Parse("web-01,HTTP")
	nMid, _ := Parse("biz,Leaf")
	nTop, _ := Parse("biz,Mid & biz,Leaf")
	rules := map[domain.ServiceKey]Node{
		{HostName: "biz", Description: "Top"}:  nTop,
		{HostName: "biz", Description: "Mid"}:  nMid,
		{HostName: "biz", Description: "Leaf"}: nLeaf,
	}
	order, err := TopologicalOrder(rules)
	if err != nil {
		t.Fatalf("TopologicalOrder unexpected error: %v", err)
	}
	want := []domain.ServiceKey{
		{HostName: "biz", Description: "Leaf"},
		{HostName: "biz", Description: "Mid"},
		{HostName: "biz", Description: "Top"},
	}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order[%d] = %v, want %v", i, order[i], want[i])
		}
	}

	// Cross-service cycle detection.
	nA, _ := Parse("biz,B")
	nB, _ := Parse("biz,A")
	if _, err := TopologicalOrder(map[domain.ServiceKey]Node{
		{HostName: "biz", Description: "A"}: nA,
		{HostName: "biz", Description: "B"}: nB,
	}); err == nil {
		t.Fatal("expected cycle error for A <-> B")
	}

	// Self-cycle detection.
	nSelf, _ := Parse("biz,Self")
	if _, err := TopologicalOrder(map[domain.ServiceKey]Node{
		{HostName: "biz", Description: "Self"}: nSelf,
	}); err == nil {
		t.Fatal("expected cycle error for Self -> Self")
	}
}

func TestThreshold_WildcardExpansionAndUnknownVsCritical(t *testing.T) {
	lookup := sortedFakeLookup{
		hosts: map[string]domain.HostState{
			"web-01": domain.HostUp,
			"web-02": domain.HostUp,
			"web-03": domain.HostDown,
		},
		services: map[string]map[string]domain.ServiceState{
			"web-01": {"HTTP": domain.ServiceOK},
			"web-02": {"HTTP": domain.ServiceOK},
			"web-03": {"HTTP": domain.ServiceCritical},
		}}

	ast, err := Parse("2 of: (web*,HTTP)")
	if err != nil {
		t.Fatalf("Parse wildcard threshold failed: %v", err)
	}
	res := Evaluate(ast, lookup)
	if res.State != domain.ServiceOK || len(res.Dependencies) != 3 {
		t.Fatalf("Evaluate(2 of: (web*,HTTP)) = %s deps=%v, want OK with 3 deps", res.State, res.Dependencies)
	}

	// UNKNOWN must be distinguished from CRITICAL in cKindThreshold.
	astUnk, err := Parse("2 of: web-01, missing-host, web-03")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	resUnk := Evaluate(astUnk, lookup)
	if resUnk.State != domain.ServiceUnknown {
		t.Fatalf("expected UNKNOWN for (OK, UNKNOWN, CRIT) need 2, got %s (%s)", resUnk.State, resUnk.Explanation)
	}
	compiledUnk := Compile(astUnk, lookup)
	if st := compiledUnk.EvalState(lookup); st != domain.ServiceUnknown {
		t.Fatalf("EvalState mismatch: got %s, want UNKNOWN", st)
	}

	lookup2 := fakeLookup{
		hosts: map[string]domain.HostState{"h1": domain.HostUp, "h2": domain.HostDown, "h3": domain.HostDown},
	}
	astAllDef, _ := Parse("2 of: h1, h2, h3")
	if got := Evaluate(astAllDef, lookup2).State; got != domain.ServiceCritical {
		t.Fatalf("expected CRITICAL for (OK, CRIT, CRIT) need 2, got %s", got)
	}
}

func TestEvaluate_ExplanationByteBudgetAndTopologicalHeapOrder(t *testing.T) {
	// Deep nested rule with wide fan-out must cap explanation cleanly to maxExplBytes.
	var sb strings.Builder
	for i := range 12 {
		if i > 0 {
			sb.WriteString(" & ")
		}
		sb.WriteString("(")
		for j := range 15 {
			if j > 0 {
				sb.WriteString(" | ")
			}
			fmt.Fprintf(&sb, "very-long-hostname-prefix-%02d-%02d,service-name-%02d", i, j, j)
		}
		sb.WriteString(")")
	}
	ast, err := Parse(sb.String())
	if err != nil {
		t.Fatalf("Parse deep wide rule: %v", err)
	}
	res := Evaluate(ast, fakeLookup{})
	if len(res.Explanation) > maxExplBytes {
		t.Fatalf("explanation len=%d exceeded maxExplBytes=%d", len(res.Explanation), maxExplBytes)
	}
	if !strings.Contains(res.Explanation, "...") {
		t.Fatalf("expected truncated explanation to contain '...', got %q", res.Explanation)
	}

	// Deterministic TopologicalOrder with min-heap over a chain.
	rules := make(map[domain.ServiceKey]Node, 50)
	for i := range 50 {
		key := domain.ServiceKey{HostName: "biz", Description: fmt.Sprintf("S%02d", i)}
		if i == 0 {
			rules[key], _ = Parse("leaf,HTTP")
		} else {
			rules[key], _ = Parse(fmt.Sprintf("biz,S%02d", i-1))
		}
	}
	order, err := TopologicalOrder(rules)
	if err != nil {
		t.Fatalf("TopologicalOrder: %v", err)
	}
	for i := range 50 {
		want := fmt.Sprintf("S%02d", i)
		if order[i].Description != want {
			t.Fatalf("order[%d] = %q, want %q", i, order[i].Description, want)
		}
	}
}

func TestEvaluate_NestedExplanationPreservesOuterPrefix(t *testing.T) {
	lookup := sortedFakeLookup{
		hosts: map[string]domain.HostState{
			"h1":   domain.HostUp,
			"web1": domain.HostUp,
			"web2": domain.HostUp,
			"web3": domain.HostDown,
			"db1":  domain.HostUp,
			"db2":  domain.HostUp,
		}}
	cases := []struct {
		expr       string
		wantState  domain.ServiceState
		wantPrefix string
	}{
		{"(2 of: web1, web2, web3) & db*", domain.ServiceOK, "AND(2 of 3 OK (need 2): [web1=OK, web2=OK, web3=CRITICAL]=OK & db* -> OK (db1=OK, db2=OK))=OK"},
		{"!(2 of: web1, web2)", domain.ServiceCritical, "NOT(2 of 2 OK (need 2): [web1=OK, web2=OK]=OK)=CRITICAL"},
		{"h1 | db*", domain.ServiceOK, "OR(h1=OK | db* -> OK (db1=OK, db2=OK))=OK"},
	}
	for _, tc := range cases {
		ast, err := Parse(tc.expr)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.expr, err)
		}
		res := Evaluate(ast, lookup)
		if res.State != tc.wantState {
			t.Fatalf("Evaluate(%q) state=%s, want %s (%s)", tc.expr, res.State, tc.wantState, res.Explanation)
		}
		if res.Explanation != tc.wantPrefix {
			t.Fatalf("Evaluate(%q) explanation:\n got:  %q\n want: %q", tc.expr, res.Explanation, tc.wantPrefix)
		}
	}
}

func TestThreshold_NegatedWildcardExpansion(t *testing.T) {
	lookup := sortedFakeLookup{
		hosts: map[string]domain.HostState{
			"web-01": domain.HostUp,
			"web-02": domain.HostDown,
			"web-03": domain.HostDown,
		},
		services: map[string]map[string]domain.ServiceState{
			"web-01": {"HTTP": domain.ServiceOK},
			"web-02": {"HTTP": domain.ServiceCritical},
			"web-03": {"HTTP": domain.ServiceCritical},
		}}

	// 1. Negated wildcard service inside ThresholdNode expands into 3 negated children.
	// web-01/HTTP=OK -> NOT=CRITICAL; web-02/HTTP=CRITICAL -> NOT=OK; web-03/HTTP=CRITICAL -> NOT=OK -> 2 of 3 OK!
	ast, err := Parse("2 of: !(web-*,HTTP)")
	if err != nil {
		t.Fatalf("Parse(2 of: !(web-*,HTTP)): %v", err)
	}
	res := Evaluate(ast, lookup)
	if res.State != domain.ServiceOK || len(res.Dependencies) != 3 {
		t.Fatalf("Evaluate(2 of: !(web-*,HTTP)) = %s deps=%v (%s), want OK with 3 deps", res.State, res.Dependencies, res.Explanation)
	}
	compiled := Compile(ast, lookup)
	if got := compiled.EvalState(lookup); got != domain.ServiceOK {
		t.Fatalf("CompiledRule.EvalState = %s, want OK", got)
	}

	// Requiring 3 of 3 negated services fails (only 2 are CRITICAL).
	ast3, err := Parse("3 of: !(web-*,HTTP)")
	if err != nil {
		t.Fatalf("Parse(3 of: !(web-*,HTTP)): %v", err)
	}
	if got := Evaluate(ast3, lookup).State; got != domain.ServiceCritical {
		t.Fatalf("Evaluate(3 of: !(web-*,HTTP)) = %s, want CRITICAL", got)
	}

	// 2. Unparenthesized negated wildcard host and double negation inside ThresholdNode.
	astHost, err := Parse("2 of: !web-*")
	if err != nil {
		t.Fatalf("Parse(2 of: !web-*): %v", err)
	}
	if got := Evaluate(astHost, lookup).State; got != domain.ServiceOK {
		t.Fatalf("Evaluate(2 of: !web-*) = %s, want OK", got)
	}

	astDbl, err := Parse("2 of: !!(web-*,HTTP)")
	if err != nil {
		t.Fatalf("Parse(2 of: !!(web-*,HTTP)): %v", err)
	}
	// Double negation restores original states: 1 OK, 2 CRITICAL -> need 2 -> CRITICAL.
	if got := Evaluate(astDbl, lookup).State; got != domain.ServiceCritical {
		t.Fatalf("Evaluate(2 of: !!(web-*,HTTP)) = %s, want CRITICAL", got)
	}

	// 3. Zero wildcard matches inside negated threshold returns UNKNOWN cleanly.
	astNone, err := Parse("2 of: !(missing-*,HTTP)")
	if err != nil {
		t.Fatalf("Parse(2 of: !(missing-*,HTTP)): %v", err)
	}
	if got := Evaluate(astNone, lookup).State; got != domain.ServiceUnknown {
		t.Fatalf("Evaluate(2 of: !(missing-*,HTTP)) = %s, want UNKNOWN", got)
	}

	// 4. Non-expanding compound item containing a wildcard (e.g. AndNode) cannot satisfy minOK > len(items).
	if _, err := Parse("2 of: (web-* & db-01)"); err == nil {
		t.Fatal("expected Parse error for 2 of: (web-* & db-01) because AndNode produces only 1 threshold item")
	}
}

func TestCompile_WildcardOverMaxExplPartsCapsRefLabelsAndEvaluatesCorrectly(t *testing.T) {
	hosts := make(map[string]domain.HostState, 8)
	services := make(map[string]map[string]domain.ServiceState, 8)
	for h := range 8 {
		hName := fmt.Sprintf("web-%02d", h)
		hosts[hName] = domain.HostUp
		svcs := make(map[string]domain.ServiceState, 5)
		for s := range 5 {
			svcs[fmt.Sprintf("HTTP-%02d", s)] = domain.ServiceOK
		}
		services[hName] = svcs
	}
	// Mark service #37 (past maxExplParts=16) as CRITICAL.
	services["web-07"]["HTTP-02"] = domain.ServiceCritical

	lookup := sortedServiceFakeLookup{
		hosts:    hosts,
		services: services}

	ast, err := Parse("web-*,HTTP-*")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	compiled := Compile(ast, lookup)
	if len(compiled.Dependencies) != 40 {
		t.Fatalf("Dependencies = %d, want 40", len(compiled.Dependencies))
	}
	if len(compiled.root.refs) != 40 {
		t.Fatalf("root.refs = %d, want 40", len(compiled.root.refs))
	}
	if len(compiled.root.refLabels) != maxExplParts {
		t.Fatalf("root.refLabels = %d, want capped at maxExplParts=%d", len(compiled.root.refLabels), maxExplParts)
	}

	res := compiled.Evaluate(lookup)
	if res.State != domain.ServiceCritical {
		t.Fatalf("Evaluate state = %s, want CRITICAL (expl=%q)", res.State, res.Explanation)
	}
	if !strings.Contains(res.Explanation, "+24 more") {
		t.Fatalf("expected '+24 more' in explanation, got %q", res.Explanation)
	}
	if st := compiled.EvalState(lookup); st != domain.ServiceCritical {
		t.Fatalf("EvalState = %s, want CRITICAL", st)
	}

	// Verify pooled explanation byte buffers are race-free and produce consistent output concurrently.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				got := compiled.Evaluate(lookup)
				if got.State != domain.ServiceCritical || got.Explanation != res.Explanation {
					t.Errorf("concurrent Evaluate drift: state=%s expl=%q", got.State, got.Explanation)
				}
			}
		})
	}
	wg.Wait()

	// Threshold wildcard over 40 services must also evaluate cleanly.
	thAst, err := Parse("39 of: (web-*,HTTP-*)")
	if err != nil {
		t.Fatalf("Parse threshold wildcard: %v", err)
	}
	thRes := Compile(thAst, lookup).Evaluate(lookup)
	if thRes.State != domain.ServiceOK || !strings.Contains(thRes.Explanation, "+24 more") {
		t.Fatalf("threshold >16 wildcard unexpected: state=%s expl=%q", thRes.State, thRes.Explanation)
	}
}

type sortedServiceFakeLookup struct{ sortedFakeLookup }

func (s sortedServiceFakeLookup) Services(hostName string) []string {
	svcs := s.sortedFakeLookup.Services(hostName)
	sort.Strings(svcs)
	return svcs
}

type countingLookup struct {
	fakeLookup
	hostsCalls int
}

func (c *countingLookup) Hosts() []string {
	c.hostsCalls++
	return c.fakeLookup.Hosts()
}

func TestThresholdNode_CapsExpandedChildren(t *testing.T) {
	const totalHosts = maxThresholdChildren + 500
	hosts := make(map[string]domain.HostState, totalHosts)
	for i := range totalHosts {
		hosts[fmt.Sprintf("h-%05d", i)] = domain.HostUp
	}
	lookup := sortedFakeLookup{fakeLookup: fakeLookup{hosts: hosts}}

	ast, err := Parse("1 of: h-*")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	direct := Evaluate(ast, lookup)
	if direct.State != domain.ServiceOK {
		t.Fatalf("direct Evaluate state = %s, want OK", direct.State)
	}
	if len(direct.Dependencies) != maxThresholdChildren {
		t.Fatalf("direct Evaluate Dependencies = %d, want capped at %d", len(direct.Dependencies), maxThresholdChildren)
	}

	compiled := Compile(ast, lookup)
	if len(compiled.Dependencies) != maxThresholdChildren {
		t.Fatalf("compiled Dependencies = %d, want capped at %d", len(compiled.Dependencies), maxThresholdChildren)
	}
	if got := compiled.Evaluate(lookup); got.State != domain.ServiceOK {
		t.Fatalf("compiled Evaluate state = %s, want OK", got.State)
	}
	if got := compiled.EvalState(lookup); got != domain.ServiceOK {
		t.Fatalf("compiled EvalState = %s, want OK", got)
	}
}

func TestCompiler_ExistsCallsHostsOnce(t *testing.T) {
	lookup := &countingLookup{
		fakeLookup: fakeLookup{
			hosts: map[string]domain.HostState{
				"web-01": domain.HostUp,
				"web-02": domain.HostUp,
			},
			services: map[string]map[string]domain.ServiceState{
				"web-01": {"HTTP": domain.ServiceOK},
				"web-02": {"HTTP": domain.ServiceOK},
			},
		},
	}
	// References an absent host and wildcard alongside present ones; compiler should cache Hosts() once.
	ast, err := Parse("web-01 & web-* & missing-host & web-02,HTTP & missing-host,HTTP")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	_ = Compile(ast, lookup)
	if lookup.hostsCalls != 1 {
		t.Fatalf("expected Compile to call lookup.Hosts() exactly once, got %d", lookup.hostsCalls)
	}
}

func TestParse_MalformedThresholdHeadersRejected(t *testing.T) {
	for _, bad := range []string{
		"1,,,2 of: a & b",
		"1,2 of: a & b",
		"1,2,3,4 of: a & b",
		"1,,3 of: a & b",
	} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("expected error for malformed threshold header %q, got nil", bad)
		}
	}
	for _, good := range []string{
		"1 of: a & b",
		"1,2,3 of: a & b & c",
		"50%,25%,10% of: a & b & c",
	} {
		if _, err := Parse(good); err != nil {
			t.Errorf("expected valid threshold header %q to parse, got %v", good, err)
		}
	}
}

func TestParsePrintRoundTrip(t *testing.T) {
	cases := []string{
		"(50% of: a & b) & c",
		"(50% of: a & b) | c",
		"c & (50% of: a & b)",
		"c | (50% of: a & b)",
		"(2 of: web, db) & gw",
		"(2 of: web, db) | (1 of: app, api)",
		"2 of: (1 of: a & b) & (1 of: c & d)",
		"2 of: (1 of: a, b), c",
		"2 of: a, (1 of: b, c)",
		"2 of: (a & b), (c | d)",
		"2 of: (a & b) & (c | d)",
		"1,2,3 of: web-1,HTTP & web-2,HTTP & web-3,HTTP",
		"-1 of: web-1,HTTP & web-2,HTTP",
		"-10% of: a & b & c",
		"0 of: a & b",
		"!(50% of: a & b) & !(c | d)",
		"(a & b) | (c & d)",
		"a & (b | c)",
		"a & (b & c)",
		"a | (b | c)",
		"!!a",
		"2 of: (,HTTP), (,SSH)",
		"1 of: ,HTTP & ,SSH",
		"1 of: web,HTTP, db,PG",
		"1 of: web,HTTP, db",
		"1 of: web, db,HTTP",
		"g:web & h:prod & l:env=prod & t:linux-server & web-[1-2],HTTP",
	}

	for _, expr := range cases {
		t.Run(expr, func(t *testing.T) {
			ast1, err := Parse(expr)
			if err != nil {
				t.Fatalf("Parse(%q): %v", expr, err)
			}
			printed := ast1.String()
			ast2, err := Parse(printed)
			if err != nil {
				t.Fatalf("re-Parse(%q) from %q: %v", printed, expr, err)
			}
			if !reflect.DeepEqual(ast1, ast2) {
				t.Fatalf("round-trip AST mismatch for %q:\n printed: %q\n ast1: %#v\n ast2: %#v", expr, printed, ast1, ast2)
			}
			if printed2 := ast2.String(); printed2 != printed {
				t.Fatalf("printed form not idempotent for %q: %q != %q", expr, printed2, printed)
			}
		})
	}
}
