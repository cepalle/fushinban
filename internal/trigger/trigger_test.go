// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/perfdata"
)

func TestParseCondition_SyntaxErrors(t *testing.T) {
	badExprs := []struct {
		expr    string
		wantSub string
	}{
		{"", "empty"},
		{"   ", "empty"},
		{"unknown_field == 1", "unknown field"},
		{"state = CRITICAL", "unexpected '='"},
		{"state ==", "expected value"},
		{"state == \"unterminated", "unterminated string"},
		{"(state == CRITICAL", "expected ')'"},
		{"state == CRITICAL)", "unexpected token"},
		{"metric() > 10", "expected metric label"},
		{"metric(\"\") > 10", "cannot be empty"},
		{"metric(\"http_ms\" > 10", "expected ')'"},
		{"metric(\"http_ms\") > \"fast\"", "expected numeric literal"},
		{"exit_code ~ \"2\"", "regex operator"},
		{"output ~ \"[invalid(\"", "invalid regex"},
		{"state == OK &&", "unexpected end"},
		{"state == OK @", "unexpected character"},
	}

	for _, tc := range badExprs {
		t.Run(tc.expr, func(t *testing.T) {
			_, err := ParseCondition(tc.expr)
			if err == nil {
				t.Fatalf("expected error for %q, got nil", tc.expr)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q for %q, got %v", tc.wantSub, tc.expr, err)
			}
		})
	}
}

func TestParseCondition_BooleanPrecedenceAndOperators(t *testing.T) {
	in := EvalInput{
		ObjectType:     domain.ObjectService,
		HostName:       "web-01",
		ServiceDesc:    "HTTP",
		State:          "WARNING",
		ExitCode:       1,
		Output:         "HTTP WARNING - slow response 420ms (timeout approaching)",
		BusinessImpact: domain.ImpactTop,
		Perfdata: []domain.PerfMetric{
			{Label: "http_ms", Value: 420, UOM: "ms"},
			{Label: "errors", Value: 0},
		},
	}

	cases := []struct {
		expr string
		want bool
	}{
		// Precedence: && binds tighter than ||
		{`state == CRITICAL || state == WARNING && metric("http_ms") > 300`, true},
		{`state == CRITICAL || state == WARNING && metric("http_ms") > 500`, false},
		{`(state == CRITICAL || state == WARNING) && metric("http_ms") > 300`, true},
		{`(state == CRITICAL || state == OK) && metric("http_ms") > 300`, false},

		// Single-char aliases & and |
		{`state == WARNING & metric("http_ms") >= 420`, true},
		{`state == OK | host == web-01`, true},

		// Negation and parentheses
		{`!(state == OK)`, true},
		{`!(state == WARNING)`, false},
		{`!state == CRITICAL && !output ~ "fatal"`, true},
		{`!!(exit_code == 1)`, true},

		// Numeric comparisons
		{`exit_code == 1 && exit_code != 0`, true},
		{`exit_code < 2 && exit_code <= 1 && exit_code > 0 && exit_code >= 1`, true},
		{`business_impact == 4 && business_impact >= 3 && business_impact < 5`, true},
		{`metric("http_ms") > 300 && metric("http_ms") <= 420`, true},
		{`metric("errors") == 0 && metric("errors") > -1`, true},

		// Missing metric evaluates to false cleanly (never panics)
		{`metric("nonexistent") > 0`, false},
		{`metric("nonexistent") != 1`, false},

		// Regex match & non-match
		{`output ~ "slow response \\d+ms"`, true},
		{`output ~ "slow response \d+ms"`, true},
		{`output !~ "connection refused"`, true},
		{`output ~ "connection refused"`, false},
		{`host ~ "^web-\\d+$" && service == "HTTP"`, true},

		// Case-insensitive state literal matching (bare & quoted)
		{`state == warning`, true},
		{`state == "WARNING"`, true},
		{`state != "CRITICAL"`, true},
	}

	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			cond, err := ParseCondition(tc.expr)
			if err != nil {
				t.Fatalf("ParseCondition(%q) unexpected error: %v", tc.expr, err)
			}
			got := cond.Eval(in)
			if got != tc.want {
				t.Fatalf("Eval(%q) = %v, want %v (ast=%s)", tc.expr, got, tc.want, cond.String())
			}
		})
	}
}

func TestEvaluate_AllActionsAndChaining(t *testing.T) {
	origPerf := []domain.PerfMetric{
		{Label: "http_ms", Value: 450, UOM: "ms"},
	}
	in := EvalInput{
		ObjectType:     domain.ObjectService,
		HostName:       "web-01",
		ServiceDesc:    "HTTP",
		State:          "OK",
		ExitCode:       0,
		Output:         "HTTP OK - 200 OK in 450ms",
		Perfdata:       origPerf,
		BusinessImpact: domain.ImpactMedium,
	}

	triggers := []domain.Trigger{
		{
			Name:      "disabled-trigger",
			Condition: `state == OK`,
			Action:    ActionSetExitCode,
			Value:     "3",
			Enabled:   false,
		},
		{
			Name:      "high-latency-escalate",
			Condition: `state == OK && metric("http_ms") > 300`,
			Action:    ActionSetExitCode,
			Value:     "2",
			Enabled:   true,
		},
		{
			Name:      "annotate-output",
			Condition: `state == CRITICAL && host == "web-01"`,
			Action:    ActionSetOutput,
			Value:     "SLA BREACH: $OUTPUT$ [triggered]",
			Enabled:   true,
		},
		{
			Name:      "record-breach-metric",
			Condition: `output ~ "SLA BREACH"`,
			Action:    ActionAddMetric,
			Value:     "sla_breach=1;;;0",
			Enabled:   true,
		},
		{
			Name:      "record-target-metric",
			Condition: `metric("sla_breach") == 1`,
			Action:    ActionAddMetric,
			Target:    "penalty_score",
			Value:     "10",
			Enabled:   true,
		},
		{
			Name:      "raise-business-impact",
			Condition: `exit_code == 2 && metric("penalty_score") >= 10`,
			Action:    ActionSetBusinessImpact,
			Value:     "5",
			Enabled:   true,
		},
		{
			Name:      "unmatched-trigger",
			Condition: `host == "db-primary"`,
			Action:    ActionSetOutput,
			Value:     "SHOULD NOT APPLY",
			Enabled:   true,
		},
	}

	out := Evaluate(triggers, in)

	if out.ExitCode != 2 {
		t.Fatalf("expected ExitCode=2, got %d", out.ExitCode)
	}
	wantOutput := "SLA BREACH: HTTP OK - 200 OK in 450ms [triggered]"
	if out.Output != wantOutput {
		t.Fatalf("expected Output=%q, got %q", wantOutput, out.Output)
	}
	if out.BusinessImpact != domain.ImpactCritical {
		t.Fatalf("expected BusinessImpact=5, got %d", out.BusinessImpact)
	}
	if len(out.Perfdata) != 3 {
		t.Fatalf("expected 3 metrics, got %+v", out.Perfdata)
	}
	if out.Perfdata[1].Label != "sla_breach" || out.Perfdata[1].Value != 1 {
		t.Fatalf("unexpected added metric[1]: %+v", out.Perfdata[1])
	}
	if out.Perfdata[2].Label != "penalty_score" || out.Perfdata[2].Value != 10 {
		t.Fatalf("unexpected added metric[2]: %+v", out.Perfdata[2])
	}

	wantMatched := []string{
		"high-latency-escalate",
		"annotate-output",
		"record-breach-metric",
		"record-target-metric",
		"raise-business-impact",
	}
	if len(out.MatchedTriggers) != len(wantMatched) {
		t.Fatalf("expected %v matched triggers, got %v", wantMatched, out.MatchedTriggers)
	}
	for i, name := range wantMatched {
		if out.MatchedTriggers[i] != name {
			t.Fatalf("MatchedTriggers[%d] = %q, want %q", i, out.MatchedTriggers[i], name)
		}
	}

	// Ensure caller's input perfdata slice was not mutated.
	if len(origPerf) != 1 || origPerf[0].Label != "http_ms" {
		t.Fatalf("caller Perfdata slice was mutated: %+v", origPerf)
	}
}

func TestEvaluate_HostStateDerivation(t *testing.T) {
	in := EvalInput{
		ObjectType: domain.ObjectHost,
		HostName:   "core-router-eu",
		ExitCode:   1,
		Output:     "PING CRITICAL - 100% packet loss",
	}
	triggers := []domain.Trigger{
		{
			Name:      "host-down-tag",
			Condition: `state == DOWN && exit_code == 1`,
			Action:    ActionSetOutput,
			Value:     "[CORE] $OUTPUT$",
			Enabled:   true,
		},
	}

	out := Evaluate(triggers, in)
	if len(out.MatchedTriggers) != 1 || out.MatchedTriggers[0] != "host-down-tag" {
		t.Fatalf("expected host-down-tag match, got %v", out.MatchedTriggers)
	}
	if out.Output != "[CORE] PING CRITICAL - 100% packet loss" {
		t.Fatalf("unexpected output: %q", out.Output)
	}

	// Host exit code 2 must map to DOWN (matching FSM), NOT UNREACHABLE.
	inCode2 := EvalInput{
		ObjectType: domain.ObjectHost,
		HostName:   "core-router-eu",
		ExitCode:   2,
		Output:     "PING CRITICAL - host unreachable",
	}
	triggersCode2 := []domain.Trigger{
		{
			Name:      "host-code2-down",
			Condition: `state == DOWN && exit_code == 2`,
			Action:    ActionSetOutput,
			Value:     "[DOWN-2] $OUTPUT$",
			Enabled:   true,
		},
		{
			Name:      "host-code2-not-unreachable",
			Condition: `state == UNREACHABLE`,
			Action:    ActionSetOutput,
			Value:     "WRONG",
			Enabled:   true,
		},
	}
	out2 := Evaluate(triggersCode2, inCode2)
	if len(out2.MatchedTriggers) != 1 || out2.MatchedTriggers[0] != "host-code2-down" {
		t.Fatalf("expected host exit code 2 to map to DOWN, matched=%v output=%q", out2.MatchedTriggers, out2.Output)
	}
}

func TestTriggerCache_BoundedLRUAndCompiledParity(t *testing.T) {
	// Ensure inserting more than maxTriggerCacheSize unique triggers stays strictly bounded.
	in := EvalInput{
		ObjectType: domain.ObjectService,
		HostName:   "web-01",
		ExitCode:   2,
		Output:     "CRIT",
	}
	for i := range maxTriggerCacheSize + 100 {
		tr := domain.Trigger{
			Name:      fmt.Sprintf("t-%d", i),
			Condition: fmt.Sprintf(`host == "web-01" && exit_code == 2 && output != "never-%d"`, i),
			Action:    ActionSetOutput,
			Value:     fmt.Sprintf("matched-%d", i),
			Enabled:   true,
		}
		out := Evaluate([]domain.Trigger{tr}, in)
		if len(out.MatchedTriggers) != 1 {
			t.Fatalf("expected match for %s", tr.Name)
		}
	}
	if got := defaultTriggerCache.len(); got > maxTriggerCacheSize {
		t.Fatalf("trigger LRU cache exceeded bound: got %d, max %d", got, maxTriggerCacheSize)
	}

	// Verify Compile + EvaluateCompiled produces identical output to Evaluate.
	tr := domain.Trigger{
		Name:      "parity-test",
		Condition: `state == CRITICAL && host == "web-01"`,
		Action:    ActionSetExitCode,
		Value:     "1",
		Enabled:   true,
	}
	ct, err := Compile(tr)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	outDirect := Evaluate([]domain.Trigger{tr}, in)
	outCompiled := EvaluateCompiled([]*CompiledTrigger{ct}, in)
	if outDirect.ExitCode != outCompiled.ExitCode || outDirect.Output != outCompiled.Output ||
		len(outDirect.MatchedTriggers) != len(outCompiled.MatchedTriggers) {
		t.Fatalf("Evaluate vs EvaluateCompiled mismatch: direct=%+v compiled=%+v", outDirect, outCompiled)
	}
}

func TestValidateTrigger(t *testing.T) {
	valid := []domain.Trigger{
		{Name: "t1", Condition: `state == CRITICAL`, Action: ActionSetExitCode, Value: "1", Enabled: true},
		{Name: "t2", Condition: `output ~ "err"`, Action: ActionSetOutput, Value: "WARN: $OUTPUT$", Enabled: true},
		{Name: "t3", Condition: `metric("rta") > 50`, Action: ActionAddMetric, Value: "slow=1", Enabled: true},
		{Name: "t4", Condition: `host == "db-01"`, Action: ActionSetBusinessImpact, Value: "5", Enabled: true},
	}
	for _, tr := range valid {
		if err := ValidateTrigger(tr); err != nil {
			t.Fatalf("expected valid trigger %+v, got error: %v", tr, err)
		}
	}

	invalid := []domain.Trigger{
		{Name: "bad_cond", Condition: `state ==`, Action: ActionSetExitCode, Value: "1"},
		{Name: "bad_action", Condition: `state == OK`, Action: "exec_shell", Value: "rm -rf /"},
		{Name: "bad_exit", Condition: `state == OK`, Action: ActionSetExitCode, Value: "9"},
		{Name: "bad_output", Condition: `state == OK`, Action: ActionSetOutput, Value: "   "},
		{Name: "bad_metric", Condition: `state == OK`, Action: ActionAddMetric, Value: "not_perfdata"},
		{Name: "bad_bi", Condition: `state == OK`, Action: ActionSetBusinessImpact, Value: "6"},
	}
	for _, tr := range invalid {
		if err := ValidateTrigger(tr); err == nil {
			t.Fatalf("expected validation error for trigger %+v, got nil", tr)
		}
		if _, err := Compile(tr); err == nil {
			t.Fatalf("expected Compile error for invalid trigger %+v, got nil", tr)
		}
	}
}

func TestTrigger_LimitsNegativeCacheAndOutputAmplification(t *testing.T) {
	// 1. AST depth limit.
	deep := strings.Repeat("(", 70) + "state == OK" + strings.Repeat(")", 70)
	if _, err := ParseCondition(deep); err == nil {
		t.Fatal("expected AST depth error for 70 nested parens")
	}

	// 2. Token count limit.
	many := strings.Repeat("state == OK || ", 140) + "state == OK"
	if _, err := ParseCondition(many); err == nil {
		t.Fatal("expected maxTokens error")
	}

	// 3. Regex length cap.
	longRe := fmt.Sprintf(`output ~ "%s"`, strings.Repeat("a", maxTriggerRegexLen+1))
	if _, err := ParseCondition(longRe); err == nil {
		t.Fatal("expected maxTriggerRegexLen error")
	}

	// 4. ActionSetOutput cap prevents k^N amplification.
	var chain []domain.Trigger
	for i := range 20 {
		chain = append(chain, domain.Trigger{
			Name:      fmt.Sprintf("amp-%d", i),
			Condition: "state == CRITICAL",
			Action:    ActionSetOutput,
			Value:     "$OUTPUT$$OUTPUT$",
			Enabled:   true,
		})
	}
	out := Evaluate(chain, EvalInput{
		ObjectType: domain.ObjectService,
		HostName:   "h",
		ExitCode:   2,
		Output:     "AAAAAAAAAA",
	})
	if len(out.Output) > maxOutputLen {
		t.Fatalf("ActionSetOutput exceeded maxOutputLen: got %d > %d", len(out.Output), maxOutputLen)
	}

	// 5. Negative caching of invalid trigger expressions.
	cache := newTriggerCache(16)
	bad := domain.Trigger{Name: "neg", Condition: "state ===", Action: ActionSetExitCode, Value: "1", Enabled: true}
	for range 10 {
		if ct := cache.getOrCompile(bad); ct != nil {
			t.Fatal("expected nil CompiledTrigger for invalid trigger")
		}
	}
	if cache.compileCalls != 1 {
		t.Fatalf("expected invalid trigger compiled exactly once (negative cache), got %d calls", cache.compileCalls)
	}
}

func TestEvaluate_AddMetricUpdatesPerfdataRaw(t *testing.T) {
	triggers := []domain.Trigger{
		{
			Name:      "add-sla",
			Condition: `state == CRITICAL`,
			Action:    ActionAddMetric,
			Value:     "sla_breach=1;@10:20;50;0;100",
			Enabled:   true,
		},
		{
			Name:      "add-spaced-label",
			Condition: `metric("sla_breach") == 1`,
			Action:    ActionAddMetric,
			Target:    "resp time",
			Value:     "42.5ms",
			Enabled:   true,
		},
	}

	// 1. Appending to existing PerfdataRaw.
	out := Evaluate(triggers, EvalInput{
		ObjectType:  domain.ObjectService,
		HostName:    "web-01",
		ServiceDesc: "HTTP",
		ExitCode:    2,
		Output:      "CRIT",
		Perfdata:    []domain.PerfMetric{{Label: "http_ms", Value: 450, UOM: "ms"}},
		PerfdataRaw: "http_ms=450ms",
	})
	wantRaw := "http_ms=450ms sla_breach=1;@10:20;50;0;100 'resp time'=42.5ms"
	if out.PerfdataRaw != wantRaw {
		t.Fatalf("PerfdataRaw = %q, want %q", out.PerfdataRaw, wantRaw)
	}
	parsed, err := perfdata.Parse(out.PerfdataRaw)
	if err != nil {
		t.Fatalf("perfdata.Parse(%q) failed: %v", out.PerfdataRaw, err)
	}
	if len(parsed) != 3 || parsed[1].Label != "sla_breach" || parsed[1].WarnRaw != "@10:20" || parsed[2].Label != "resp time" || parsed[2].UOM != "ms" {
		t.Fatalf("round-tripped perfdata mismatch: %+v", parsed)
	}

	// 2. Appending when initial PerfdataRaw is empty produces no leading space.
	outEmpty := Evaluate(triggers, EvalInput{
		ObjectType:  domain.ObjectService,
		HostName:    "web-01",
		ServiceDesc: "HTTP",
		ExitCode:    2,
		Output:      "CRIT",
	})
	wantEmpty := "sla_breach=1;@10:20;50;0;100 'resp time'=42.5ms"
	if outEmpty.PerfdataRaw != wantEmpty {
		t.Fatalf("PerfdataRaw from empty = %q, want %q", outEmpty.PerfdataRaw, wantEmpty)
	}
}

func TestTriggerCache_LazyInit(t *testing.T) {
	c := newTriggerCache(maxTriggerCacheSize)
	if c.len() != 0 {
		t.Fatalf("expected len() == 0 on unused triggerCache, got %d", c.len())
	}
	tr := domain.Trigger{
		Name:      "lazy-1",
		Condition: `state == CRITICAL`,
		Action:    ActionSetExitCode,
		Value:     "1",
		Enabled:   true,
	}
	ct := c.getOrCompile(tr)
	if ct == nil || c.len() != 1 {
		t.Fatalf("expected lazy init to compile and cache trigger, ct=%v len=%d", ct != nil, c.len())
	}
}

func TestTokenize_LengthCapsAndScientificNotation(t *testing.T) {
	// 1. Source exceeding maxSourceBytes is rejected.
	huge := strings.Repeat(" ", maxSourceBytes+1)
	if _, err := ParseCondition(huge); err == nil || !strings.Contains(err.Error(), "maximum length") {
		t.Fatalf("expected maximum length error for >64KiB source, got %v", err)
	}

	// 2. Single string literal exceeding maxStringLiteralBytes is rejected.
	longStr := `output == "` + strings.Repeat("a", maxStringLiteralBytes+1) + `"`
	if _, err := ParseCondition(longStr); err == nil || !strings.Contains(err.Error(), "string literal") {
		t.Fatalf("expected string literal length error, got %v", err)
	}

	// 3. Scientific notation literals parse and evaluate accurately.
	in := EvalInput{
		ObjectType: domain.ObjectService,
		HostName:   "web-01",
		State:      "OK",
		Perfdata: []domain.PerfMetric{
			{Label: "reqs", Value: 150000},
			{Label: "err_rate", Value: 0.0012},
			{Label: "delta", Value: -250},
		},
	}
	for _, tc := range []struct {
		expr string
		want bool
	}{
		{`metric("reqs") > 1e5`, true},
		{`metric("reqs") == 1.5E+5`, true},
		{`metric("err_rate") <= 1.5e-3`, true},
		{`metric("err_rate") < 1e-3`, false},
		{`metric("delta") == -2.5E+2`, true},
	} {
		cond, err := ParseCondition(tc.expr)
		if err != nil {
			t.Fatalf("ParseCondition(%q) unexpected error: %v", tc.expr, err)
		}
		if got := cond.Eval(in); got != tc.want {
			t.Fatalf("Eval(%q) = %v, want %v", tc.expr, got, tc.want)
		}
	}

	// 4. Malformed scientific notation is rejected.
	for _, bad := range []string{
		`metric("reqs") > 1e`,
		`metric("reqs") > 1e+`,
		`metric("reqs") > 1.5E-`,
	} {
		if _, err := ParseCondition(bad); err == nil {
			t.Errorf("expected error for malformed scientific notation %q", bad)
		}
	}
}
