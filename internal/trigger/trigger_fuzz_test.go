// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func FuzzParseAndEvalTrigger(f *testing.F) {
	seeds := []struct {
		expr  string
		value string
	}{
		// Valid Shinken-Go trigger expressions across fields, operators, and actions
		{`state == CRITICAL`, "2"},
		{`state != ok && exit_code >= 1`, "CRITICAL: $OUTPUT$"},
		{`output ~ "timeout.*\\d+"`, "1"},
		{`output =~ "slow response" || output !~ "^OK"`, "override $OUTPUT$"},
		{`metric("cpu") > 80`, "cpu_high=1;0;1"},
		{`metric(http_ms) <= 420.5 && business_impact >= 3`, "5"},
		{`(state == CRITICAL || state == WARNING) && !(host == "dev-01")`, "4"},
		{`state == WARNING & metric("cpu") > 50 | !exit_code == 0`, "0"},
		{`service == "HTTP" && host ~ "^web-[0-9]+$"`, "annotated: $OUTPUT$"},
		{`metric("errors") == 0 && metric("temp") > -10.5`, "alert=1"},
		{`output == "line1\nline2\t\"quoted\"\\end"`, "3"},
		{strings.Repeat("(", 32) + `state == OK` + strings.Repeat(")", 32), "1"},
		{strings.Repeat("!", 32) + `state == CRITICAL`, "0"},

		// Malformed / foreign / edge-case expressions
		{`output ~ /timeout/`, "2"},
		{`perf.cpu > 80`, "2"},
		{``, ""},
		{`   `, "invalid"},
		{`state = CRITICAL`, "2"},
		{`state ==`, "2"},
		{`state == "unterminated`, "2"},
		{`(state == CRITICAL`, "2"},
		{`state == CRITICAL)`, "2"},
		{`metric() > 10`, "2"},
		{`metric("") > 10`, "2"},
		{`metric("cpu" > 10`, "2"},
		{`metric("cpu") > "fast"`, "2"},
		{`exit_code ~ "2"`, "2"},
		{`output ~ "[invalid("`, "2"},
		{`output ~ "(?P<bad"`, "2"},
		{`unknown_field == 1`, "2"},
		{`state == OK &&`, "2"},
		{`!`, "2"},
		{`exit_code == 9999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999`, "2"},
		{"\x00\xff\xfe", "\x00\xff"},
	}

	for _, s := range seeds {
		f.Add(s.expr, s.value)
	}

	svcInput := EvalInput{
		ObjectType:     domain.ObjectService,
		HostName:       "web-01",
		ServiceDesc:    "HTTP",
		State:          "WARNING",
		ExitCode:       1,
		Output:         "HTTP WARNING - slow response 420ms (timeout approaching)",
		BusinessImpact: domain.ImpactHigh,
		Perfdata: []domain.PerfMetric{
			{Label: "cpu", Value: 88.5, UOM: "%"},
			{Label: "http_ms", Value: 420.5, UOM: "ms"},
			{Label: "errors", Value: 0},
			{Label: "temp", Value: -2.5, UOM: "C"},
		},
	}
	hostInput := EvalInput{
		ObjectType:     domain.ObjectHost,
		HostName:       "db-01",
		State:          "",
		ExitCode:       1,
		Output:         "CRITICAL - host down",
		BusinessImpact: domain.ImpactCritical,
	}

	actions := []string{
		ActionSetExitCode,
		ActionSetOutput,
		ActionAddMetric,
		ActionSetBusinessImpact,
	}

	f.Fuzz(func(t *testing.T, expr, value string) {
		if len(expr) > 2048 || len(value) > 512 {
			return
		}

		// Direct condition parse check.
		cond, condErr := ParseCondition(expr)
		if condErr == nil {
			_ = cond.String()
			_ = cond.Eval(svcInput)
			_ = cond.Eval(hostInput)
		}

		// Compile and evaluate across all supported declarative trigger actions.
		for _, act := range actions {
			trig := domain.Trigger{
				Name:      "fuzz-" + act,
				Enabled:   true,
				Condition: expr,
				Action:    act,
				Target:    "fuzz_metric",
				Value:     value,
			}
			_ = ValidateTrigger(trig)

			ct, err := Compile(trig)
			if err != nil {
				continue
			}
			_ = ct.Condition.String()
			_ = EvaluateCompiled([]*CompiledTrigger{ct}, svcInput)
			_ = EvaluateCompiled([]*CompiledTrigger{ct}, hostInput)
		}
	})
}
