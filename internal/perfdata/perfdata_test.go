// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import (
	"encoding/json"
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

func TestSplitOutput_WindowsEncodingsQuotesAndFrenchDecimals(t *testing.T) {
	// Pure Windows-1252 output with accented text (é=0xE9), NUL byte, CRLF, Windows drive
	// backslash label, double-quoted NSClient++ label, and French comma decimals.
	rawBytes := append(
		[]byte{'O', 'K', ' ', '-', ' ', 'M', 0xE9, 'm', 'o', 'i', 'r', 'e', ' ', 'u', 't', 'i', 'l', 'i', 's', 0xE9, 'e', 0x00, ' ', '|', ' ',
			'\'', 'D', 'i', 's', 'q', 'u', 'e', ' ', 'C', ':', '\\', ' ', 'u', 't', 'i', 'l', 'i', 's', 0xE9, '\'', '='},
		[]byte(`82,5%;85,0;95,0;0;100 "Espace D:\"=41.2GB;80;90`+"\r\n"+`Ligne d'info`+"\r\n")...,
	)
	out, longOut, _, metrics := SplitOutput(string(rawBytes))
	if out != "OK - Mémoire utilisée" {
		t.Fatalf("unexpected decoded output: %q", out)
	}
	if longOut != "Ligne d'info" {
		t.Fatalf("unexpected longOutput: %q", longOut)
	}
	if len(metrics) != 2 {
		t.Fatalf("expected 2 metrics, got %d (%+v)", len(metrics), metrics)
	}
	if metrics[0].Label != `Disque C:\ utilisé` || metrics[0].Value != 82.5 || metrics[0].UOM != "%" || metrics[0].Warn == nil || *metrics[0].Warn != 85 {
		t.Fatalf("unexpected metric[0]: %+v", metrics[0])
	}
	if metrics[1].Label != `Espace D:\` || metrics[1].Value != 41.2 || metrics[1].UOM != "GB" {
		t.Fatalf("unexpected metric[1]: %+v", metrics[1])
	}

	// Also verify pure UTF-8 output with French accented labels & decimal commas.
	utf8Out, _, _, utf8Metrics := SplitOutput("OK - Température 42,5°C | 'Température CPU'=42,5C;70,5;90,0\r\n")
	if utf8Out != "OK - Température 42,5°C" {
		t.Fatalf("unexpected UTF-8 output: %q", utf8Out)
	}
	if len(utf8Metrics) != 1 || utf8Metrics[0].Label != "Température CPU" || utf8Metrics[0].Value != 42.5 || utf8Metrics[0].Warn == nil || *utf8Metrics[0].Warn != 70.5 {
		t.Fatalf("unexpected UTF-8 metric: %+v", utf8Metrics)
	}
}

func TestParse_RejectsNaNAndInf(t *testing.T) {
	for _, raw := range []string{
		"m=NaN",
		"m=nan",
		"m=Inf",
		"m=+Inf",
		"m=-Inf",
		"m=inf",
	} {
		if _, err := Parse(raw); err == nil {
			t.Errorf("Parse(%q) expected error for non-finite value, got nil", raw)
		}
	}

	metrics, err := Parse("ok=1.5;NaN;+Inf;-Inf;nan")
	if err != nil {
		t.Fatalf("Parse thresholds failed unexpectedly: %v", err)
	}
	if len(metrics) != 1 {
		t.Fatalf("expected 1 metric, got %d", len(metrics))
	}
	m := metrics[0]
	if m.Warn != nil || m.Crit != nil || m.Min != nil || m.Max != nil {
		t.Fatalf("expected non-finite warn/crit/min/max to be rejected, got %+v", m)
	}
	if _, err := json.Marshal(metrics); err != nil {
		t.Fatalf("json.Marshal(metrics) failed: %v", err)
	}
}
