// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import (
	"testing"
)

func TestSplitOutputAndParse(t *testing.T) {
	stdout := "OK - HTTP 200 in 14.2ms | time=14.2ms;500;1000;0; 'size bytes'=1024B;;;\nDetail line 1\nDetail line 2 | 'load 1m'=0.42;@1.5:2.5;~:5;0;8"
	out, longOut, raw, metrics := SplitOutput(stdout)

	if out != "OK - HTTP 200 in 14.2ms" {
		t.Fatalf("unexpected output: %q", out)
	}
	if longOut != "Detail line 1\nDetail line 2" {
		t.Fatalf("unexpected longOutput: %q", longOut)
	}
	if raw == "" || len(metrics) != 3 {
		t.Fatalf("expected 3 metrics, got %d (%q)", len(metrics), raw)
	}

	m0 := metrics[0]
	if m0.Label != "time" || m0.Value != 14.2 || m0.UOM != "ms" || m0.Warn == nil || *m0.Warn != 500 || m0.Crit == nil || *m0.Crit != 1000 {
		t.Fatalf("unexpected metric[0]: %+v", m0)
	}
	m1 := metrics[1]
	if m1.Label != "size bytes" || m1.Value != 1024 || m1.UOM != "B" {
		t.Fatalf("unexpected metric[1]: %+v", m1)
	}
	m2 := metrics[2]
	if m2.Label != "load 1m" || m2.Value != 0.42 || m2.WarnRaw != "@1.5:2.5" || m2.Warn == nil || *m2.Warn != 2.5 || m2.CritRaw != "~:5" || m2.Crit == nil || *m2.Crit != 5 {
		t.Fatalf("unexpected metric[2]: %+v", m2)
	}
}

func TestParse_Error(t *testing.T) {
	if _, err := Parse("'unterminated=12"); err == nil {
		t.Fatal("expected error for unterminated quote")
	}
	if _, err := Parse("missing_equals"); err == nil {
		t.Fatal("expected error for missing '='")
	}
}
