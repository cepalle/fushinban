// SPDX-License-Identifier: AGPL-3.0-or-later

package trigger

import (
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
)

func BenchmarkEvaluate_WithRegexAndMetric(b *testing.B) {
	w, c := 80.0, 90.0
	triggers := []domain.Trigger{
		{
			Name:      "high-latency-crit",
			Enabled:   true,
			Condition: `metric("time") > 500 && output ~ "HTTP (WARNING|CRITICAL)"`,
			Action:    ActionSetExitCode,
			Value:     "2",
		},
		{
			Name:      "oom-escalate",
			Enabled:   true,
			Condition: `output ~ "OutOfMemory|OOMKilled"`,
			Action:    ActionSetBusinessImpact,
			Value:     "5",
		},
	}
	input := EvalInput{
		ObjectType:     domain.ObjectService,
		HostName:       "api-01",
		ServiceDesc:    "HTTPS",
		ExitCode:       0,
		Output:         "HTTP OK - 200 OK in 14.2ms",
		BusinessImpact: domain.ImpactMedium,
		Perfdata: []domain.PerfMetric{
			{Label: "time", Value: 14.2, UOM: "ms", Warn: &w, Crit: &c},
			{Label: "size", Value: 2048, UOM: "B"},
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out := Evaluate(triggers, input)
		if out.ExitCode != 0 {
			b.Fatalf("unexpected exit code %d", out.ExitCode)
		}
	}
}
