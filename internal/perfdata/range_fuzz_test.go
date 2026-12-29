// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import (
	"testing"
)

func FuzzParseRange(f *testing.F) {
	seeds := []string{
		"",
		"10",
		"-10",
		"0",
		"10:",
		"~:10",
		":10",
		"~:",
		"10:20",
		"@10:20",
		"@-1.5:2.5",
		"-20:-10",
		"~:-5.5",
		"@18446744073709551614:18446744073709551614",
		":",
		"@:",
		"10:5",
		"0x10:0x20",
		"1_000",
		"1,5:2,5",
		"NaN",
		"Inf",
		"1:2:3",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, spec string) {
		if len(spec) > 256 {
			return
		}
		r, err := ParseRange(spec)
		if err != nil {
			return
		}
		if !r.StartInf && !r.EndInf && r.Start > r.End {
			t.Fatalf("ParseRange(%q) returned Start (%g) > End (%g)", spec, r.Start, r.End)
		}
		_ = FormatRangePerf(r, 1.0)
	})
}
