// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestWave5_StringAndNumericHelperFunctions(t *testing.T) {
	in := EvalInput{
		ObjectType:  domain.ObjectService,
		HostName:    "WEB-01",
		ServiceDesc: "http-api",
		State:       "CRITICAL",
		ExitCode:    2,
		Output:      "Connection Refused by upstream",
		Perfdata: []domain.PerfMetric{
			{Label: "temp_delta", Value: -7.5},
			{Label: "offset", Value: -0.05},
		},
	}

	cases := []struct {
		expr string
		want bool
	}{
		{`contains(output, "Refused")`, true},
		{`contains(output, "refused")`, false},
		{`contains(lower(output), "connection refused")`, true},
		{`contains(upper(service), "API")`, true},
		{`lower(host) == "web-01"`, true},
		{`upper(service) == "HTTP-API"`, true},
		{`upper(service) =~ "^HTTP"`, true},
		{`abs(metric("temp_delta")) > 5`, true},
		{`abs(metric("offset")) <= 0.1`, true},
		{`abs(metric("offset")) > 1`, false},
		{`contains(lower(output), "timeout") || abs(metric("temp_delta")) >= 7.5`, true},
		{`!contains(lower(output), "timeout") && lower(host) == "web-01"`, true},
	}

	for _, tc := range cases {
		cond, err := ParseCondition(tc.expr)
		if err != nil {
			t.Fatalf("ParseCondition(%q) failed: %v", tc.expr, err)
		}
		if got := cond.Eval(in); got != tc.want {
			t.Errorf("Eval(%q) = %v, want %v (ast=%s)", tc.expr, got, tc.want, cond.String())
		}
	}

	for _, bad := range []string{
		`contains(output)`,
		`contains(exit_code, "2")`,
		`lower(exit_code) == "2"`,
		`abs(output) > 1`,
		`upper() == "X"`,
	} {
		if _, err := ParseCondition(bad); err == nil {
			t.Errorf("expected error for invalid expression %q", bad)
		}
	}
}
