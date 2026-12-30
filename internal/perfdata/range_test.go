// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import (
	"math"
	"testing"
)

func TestParseRange_Unified(t *testing.T) {
	tests := []struct {
		spec   string
		alerts []float64
		ok     []float64
	}{
		{spec: "10", alerts: []float64{-0.1, 10.1}, ok: []float64{0, 5, 10}},
		{spec: "10:", alerts: []float64{-5, 9.99}, ok: []float64{10, 1000}},
		{spec: "~:10", alerts: []float64{10.01, 99}, ok: []float64{-1e9, 0, 10}},
		{spec: "10:20", alerts: []float64{9.99, 20.01}, ok: []float64{10, 15, 20}},
		{spec: "@10:20", alerts: []float64{10, 15, 20}, ok: []float64{9.99, 20.01}},
		{spec: ":10", alerts: []float64{-0.01, 10.01}, ok: []float64{0, 10}},
		{spec: "@10", alerts: []float64{0, 5, 10}, ok: []float64{-0.01, 10.01}},
		{spec: "-20:-10", alerts: []float64{-20.1, -9.9, 0}, ok: []float64{-20, -15, -10}},
		{spec: "@-1.5:2.5", alerts: []float64{-1.5, 0, 2.5}, ok: []float64{-1.51, 2.51}},
		{spec: "~:-5.5", alerts: []float64{-5.4, 0}, ok: []float64{-100, -5.5}},
		{spec: "-5.5:", alerts: []float64{-5.6}, ok: []float64{-5.5, 0, 10}},
		{spec: "~:", alerts: nil, ok: []float64{-1e9, 0, 1e9}},
		{spec: "@~:", alerts: []float64{-1e9, 0, 1e9}, ok: nil},
	}

	for _, tc := range tests {
		r, err := ParseRange(tc.spec)
		if err != nil {
			t.Fatalf("ParseRange(%q) unexpected error: %v", tc.spec, err)
		}
		for _, v := range tc.alerts {
			if !r.Alerts(v) {
				t.Errorf("range %q: expected Alerts(%g)=true, got false", tc.spec, v)
			}
		}
		for _, v := range tc.ok {
			if r.Alerts(v) {
				t.Errorf("range %q: expected Alerts(%g)=false, got true", tc.spec, v)
			}
		}
	}

	// Alerts(NaN) returns true; CheckRange(spec, NaN) returns (false, err).
	rTen, err := ParseRange("10")
	if err != nil {
		t.Fatal(err)
	}
	if !rTen.Alerts(math.NaN()) {
		t.Fatal("expected Range.Alerts(NaN)=true")
	}
	if alert, err := CheckRange("10", math.NaN()); alert || err == nil {
		t.Fatalf("expected CheckRange(10, NaN)=(false, err), got (%v, %v)", alert, err)
	}

	// AlertsScalarOrRange preserves legacy >= and zeroDisabled semantics.
	plainZero, err := ParseRange("0")
	if err != nil {
		t.Fatal(err)
	}
	if plainZero.AlertsScalarOrRange(5, true) {
		t.Fatal("expected plain 0 with zeroDisabled=true to be disabled")
	}
	if !plainZero.AlertsScalarOrRange(0, false) {
		t.Fatal("expected plain 0 with zeroDisabled=false to alert on 0 >= 0")
	}
	if !rTen.AlertsScalarOrRange(10, false) || rTen.AlertsScalarOrRange(9.9, false) {
		t.Fatal("expected plain 10 to preserve >= 10 semantics")
	}
	if got := FormatRangePerf(rTen, 1000); got != "10000" {
		t.Fatalf("FormatRangePerf(10, 1000) = %q, want 10000", got)
	}
	rHalf, err := ParseRange("0.5")
	if err != nil {
		t.Fatal(err)
	}
	if got := FormatRangePerf(rHalf, 1); got != "0.5" {
		t.Fatalf("FormatRangePerf(0.5, 1) = %q, want 0.5", got)
	}
	rBand, err := ParseRange("@10:20")
	if err != nil {
		t.Fatal(err)
	}
	if got := FormatRangePerf(rBand, 1); got != "@10:20" {
		t.Fatalf("FormatRangePerf(@10:20, 1) = %q, want @10:20", got)
	}
	// A range follows the unit of the performance data, like a plain threshold.
	for raw, want := range map[string]string{
		"@10:20": "@10000:20000", "0.5:": "500:", "~:2.3": "~:2300", ":1.5": "0:1500", "2.3": "2300", "100000000": "100000000000",
	} {
		r, err := ParseRange(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := FormatRangePerf(r, 1000); got != want {
			t.Fatalf("FormatRangePerf(%s, 1000) = %q, want %q", raw, got, want)
		}
	}

	// Exact Counter64 comparisons above 2^53.
	rExact, err := ParseRange("@18446744073709551614:18446744073709551614")
	if err != nil {
		t.Fatal(err)
	}
	if !rExact.AlertsUint(math.MaxUint64-1) || rExact.AlertsUint(math.MaxUint64) {
		t.Fatal("AlertsUint lost precision on MaxUint64-1 vs MaxUint64")
	}
	rMax, err := ParseRange("~:18446744073709551614")
	if err != nil {
		t.Fatal(err)
	}
	if rMax.AlertsUint(math.MaxUint64-1) || !rMax.AlertsUint(math.MaxUint64) {
		t.Fatal("AlertsUint ~:MaxUint64-1 failed boundary check")
	}

	// Invalid specs including negative simple ranges, empty bounds, hex/underscore literals, and decimal commas.
	for _, bad := range []string{
		"", "   ", "@", "~", ":", "@:", "10:5", "-1:-5", "-10", "@-5", "1:2:3",
		"NaN", "Inf", "abc", "0x10:0x20", "0X10", "1_0:2_0", "1_000", "1,5:2,5",
	} {
		if _, err := ParseRange(bad); err == nil {
			t.Errorf("ParseRange(%q) expected error, got nil", bad)
		}
	}
	// CheckRange also rejects hex/underscore floats and empty bounds.
	for _, bad := range []string{":", "@:", "0x10:0x20", "1_0:2_0", "1_000"} {
		if _, err := CheckRange(bad, 5); err == nil {
			t.Errorf("CheckRange(%q, 5) expected error, got nil", bad)
		}
	}
}
