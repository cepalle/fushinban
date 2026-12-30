// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import (
	"encoding/json"
	"math"
	"runtime"
	"strings"
	"testing"
	"unsafe"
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

func TestParse_UndeterminedUAndContinuesPastMalformed(t *testing.T) {
	metrics, err := Parse("a=1ms;5;10 undef=U;80;90;0;100 b=2.5s")
	if err != nil {
		t.Fatalf("expected nil error when skipping valid Nagios 'U', got %v", err)
	}
	if len(metrics) != 2 || metrics[0].Label != "a" || metrics[1].Label != "b" || metrics[1].Value != 2.5 {
		t.Fatalf("unexpected metrics with 'U': %+v", metrics)
	}

	partial, err := Parse("a=1ms bad=notanumber missing_eq undef=U b=2ms")
	if err == nil {
		t.Fatal("expected non-nil error when malformed metrics are present")
	}
	if len(partial) != 2 || partial[0].Label != "a" || partial[1].Label != "b" || partial[1].Value != 2 {
		t.Fatalf("expected parser to keep valid metrics [a b], got %+v", partial)
	}
}

func TestParseAll_PreservesUndefinedU(t *testing.T) {
	res, err := ParseAll("a=1ms;5;10 undef=U;80;90;0;100 bare_undef=U 'quoted undef'=U;@10:20;~:50;0;100 b=2.5s")
	if err != nil {
		t.Fatalf("ParseAll unexpected error: %v", err)
	}
	if len(res.Metrics) != 2 || res.Metrics[0].Label != "a" || res.Metrics[1].Label != "b" {
		t.Fatalf("unexpected concrete metrics: %+v", res.Metrics)
	}
	if len(res.Undefined) != 3 {
		t.Fatalf("expected 3 undefined metrics, got %d (%+v)", len(res.Undefined), res.Undefined)
	}
	u0 := res.Undefined[0]
	if u0.Label != "undef" || u0.Warn == nil || *u0.Warn != 80 || u0.Crit == nil || *u0.Crit != 90 || u0.Min == nil || *u0.Min != 0 || u0.Max == nil || *u0.Max != 100 {
		t.Fatalf("unexpected undefined[0]: %+v", u0)
	}
	u1 := res.Undefined[1]
	if u1.Label != "bare_undef" || u1.Warn != nil || u1.Crit != nil || u1.Min != nil || u1.Max != nil {
		t.Fatalf("unexpected undefined[1]: %+v", u1)
	}
	u2 := res.Undefined[2]
	if u2.Label != "quoted undef" || u2.WarnRaw != "@10:20" || u2.CritRaw != "~:50" || u2.Warn == nil || *u2.Warn != 20 || u2.Crit == nil || *u2.Crit != 50 {
		t.Fatalf("unexpected undefined[2]: %+v", u2)
	}

	// Ensure ParseAll still reports malformed entries alongside undefined and valid metrics.
	partial, err := ParseAll("ok=1ms bad=xyz undef=U")
	if err == nil {
		t.Fatal("expected error for malformed metric")
	}
	if len(partial.Metrics) != 1 || len(partial.Undefined) != 1 || partial.Undefined[0].Label != "undef" {
		t.Fatalf("unexpected partial ParseAll result: %+v", partial)
	}
}

func TestCheckRange(t *testing.T) {
	cases := []struct {
		spec  string
		value float64
		want  bool
	}{
		// "10" => [0, 10], alert outside
		{"10", -0.01, true},
		{"10", 0, false},
		{"10", 5.5, false},
		{"10", 10, false},
		{"10", 10.01, true},

		// "10:" => [10, +Inf], alert outside (< 10)
		{"10:", 9.99, true},
		{"10:", 10, false},
		{"10:", 1000, false},

		// "~:10" => [-Inf, 10], alert outside (> 10)
		{"~:10", -1000, false},
		{"~:10", 0, false},
		{"~:10", 10, false},
		{"~:10", 10.01, true},

		// "10:20" => [10, 20], alert outside
		{"10:20", 9.99, true},
		{"10:20", 10, false},
		{"10:20", 15, false},
		{"10:20", 20, false},
		{"10:20", 20.01, true},

		// "@10:20" => [10, 20], alert inside
		{"@10:20", 9.99, false},
		{"@10:20", 10, true},
		{"@10:20", 15, true},
		{"@10:20", 20, true},
		{"@10:20", 20.01, false},

		// "@10" => [0, 10], alert inside
		{"@10", -1, false},
		{"@10", 0, true},
		{"@10", 10, true},
		{"@10", 11, false},

		// Floats, negatives, omitted start, unbounded
		{"-20:-10", -20.5, true},
		{"-20:-10", -15, false},
		{"-20:-10", -9.5, true},
		{"~:-10.5", -10.5, false},
		{"~:-10.5", -10.4, true},
		{"-5.5:", -5.6, true},
		{"-5.5:", -5.5, false},
		{":10", -0.1, true},
		{":10", 5, false},
		{"~:", -99999, false},
		{"@~:", 42, true},
		{"1,5:2,5", 2.0, false},
		{"1,5:2,5", 3.0, true},
	}

	for _, tc := range cases {
		got, err := CheckRange(tc.spec, tc.value)
		if err != nil {
			t.Fatalf("CheckRange(%q, %v) unexpected error: %v", tc.spec, tc.value, err)
		}
		if got != tc.want {
			t.Errorf("CheckRange(%q, %v) = %v, want %v", tc.spec, tc.value, got, tc.want)
		}
	}

	// Error cases
	for _, spec := range []string{"", "  ", "@", ":", "@:", "20:10", "10:20:30", "abc", "10:abc", "abc:10", "10:~", "NaN", "10:Inf"} {
		if _, err := CheckRange(spec, 5); err == nil {
			t.Errorf("CheckRange(%q, 5) expected error, got nil", spec)
		}
	}
	if _, err := CheckRange("10:20", math.NaN()); err == nil {
		t.Fatal("CheckRange with NaN value expected error, got nil")
	}
}

func stringPinsStdout(s, stdout string) bool {
	if len(s) == 0 || len(stdout) == 0 {
		return false
	}
	sp := uintptr(unsafe.Pointer(unsafe.StringData(s)))
	bp := uintptr(unsafe.Pointer(unsafe.StringData(stdout)))
	return sp >= bp && sp < bp+uintptr(len(stdout))
}

func TestSplitOutput_DetachesSubstringsFromLargeStdout(t *testing.T) {
	cases := []struct {
		name           string
		stdout         string
		wantOut        string
		wantLongPrefix string
		wantMetrics    int
	}{
		{
			name:           "multiline huge longOutput with single perf part",
			stdout:         "OK - HTTP 200 | 'resp time'=12.5ms;@50:100;500;0;1000\n" + strings.Repeat("diagnostic detail line\n", 4000),
			wantOut:        "OK - HTTP 200",
			wantLongPrefix: "diagnostic detail line",
			wantMetrics:    1,
		},
		{
			name:           "multiline single-line longOutput with huge perfdata",
			stdout:         "OK - brief | a=1ms;5;10\nSingle detail line\n| " + strings.Repeat("b=2ms;5;10 ", 2000),
			wantOut:        "OK - brief",
			wantLongPrefix: "Single detail line",
			wantMetrics:    2001,
		},
		{
			name:           "multiline huge first line with tiny single-line longOutput and perfdata",
			stdout:         "OK - " + strings.Repeat("X", 4096) + " | lat=42ms;50;100\nshort detail",
			wantOut:        "OK - " + strings.Repeat("X", 4096),
			wantLongPrefix: "short detail",
			wantMetrics:    1,
		},
		{
			name:        "single-line huge perfdata detaches short output",
			stdout:      "OK - brief | " + strings.Repeat("m=1ms;5;10 ", 500),
			wantOut:     "OK - brief",
			wantMetrics: 500,
		},
		{
			name:        "single-line huge output detaches short perfdata and metrics",
			stdout:      "OK - " + strings.Repeat("Y", 4096) + " | lat=9.5ms;@10:20;50",
			wantOut:     "OK - " + strings.Repeat("Y", 4096),
			wantMetrics: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, longOut, perfRaw, metrics := SplitOutput(tc.stdout)
			if out != tc.wantOut {
				t.Fatalf("output mismatch: got len=%d want len=%d", len(out), len(tc.wantOut))
			}
			if tc.wantLongPrefix != "" && !strings.HasPrefix(longOut, tc.wantLongPrefix) {
				t.Fatalf("longOutput = %q, want prefix %q", longOut, tc.wantLongPrefix)
			}
			if len(metrics) != tc.wantMetrics {
				t.Fatalf("metrics count = %d, want %d", len(metrics), tc.wantMetrics)
			}
			isMultiline := strings.Contains(tc.stdout, "\n")
			if len(tc.stdout) > len(out)+64 && stringPinsStdout(out, tc.stdout) {
				t.Errorf("output pins large stdout buffer")
			}
			if longOut != "" && (len(tc.stdout) > len(out)+64 || len(tc.stdout) > len(longOut)+64) && stringPinsStdout(longOut, tc.stdout) {
				t.Errorf("longOutput pins large stdout buffer")
			}
			expectPerfDetached := len(tc.stdout) > len(perfRaw)+64 || (isMultiline && len(tc.stdout) > len(out)+64)
			if perfRaw != "" && expectPerfDetached && stringPinsStdout(perfRaw, tc.stdout) {
				t.Errorf("perfRaw pins large stdout buffer")
			}
			if expectPerfDetached {
				for i, m := range metrics {
					if stringPinsStdout(m.Label, tc.stdout) || stringPinsStdout(m.UOM, tc.stdout) ||
						stringPinsStdout(m.WarnRaw, tc.stdout) || stringPinsStdout(m.CritRaw, tc.stdout) {
						t.Fatalf("metric[%d] (%+v) pins large stdout buffer", i, m)
					}
				}
			}
			runtime.KeepAlive(tc.stdout)
		})
	}
}
