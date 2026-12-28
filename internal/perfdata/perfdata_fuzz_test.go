// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import (
	"strings"
	"testing"
)

func FuzzParsePerfdata(f *testing.F) {
	seeds := []string{
		// Standard Nagios perfdata
		`time=14.2ms;500;1000;0;`,
		`cpu=42.5%;80;95;0;100 mem=1024MB;4096;8192;0;16384`,
		`'load 1m'=0.42;2.0;5.0;0; 'load 5m'=0.35;1.5;4.0;0;`,
		`'it''s a label'=12.34s;10;20;0;100`,
		`"C:\ Disk Usage"=82,5%;85,0;95,0;0;100`,
		`''=0;;;`,
		`""=0;;;`,

		// Threshold ranges, negative values, scientific notation, and special tokens
		`r1=15;@10:20;~:50;0;100`,
		`r2=-12.34;-20:-5;~:-30;-100;100`,
		`r3=1e-5;10:;~:20;0;1e+6`,
		`r4=42,5ms;10,5:20,5;@~:50,2;0,0;100,0`,
		`r5=123e;456E+;789e-`,
		`u_val=U;;;`,
		`nan_val=NaN;NaN;Inf;-Inf;+Inf`,
		`inf_val=+Inf;-Inf;NaN;0;1`,
		`neg_zero=-0.0;-Inf;+Inf;0;1e999`,
		`overflow=1e9999;1e9999;1e9999;1e9999;1e9999`,

		// UTF-8, French/Windows-1252, invalid UTF-8, and huge labels
		`'Température CPU'=42,5°C;70,5;90,0;0;120`,
		"OK - Mémoire | 'Disque C:\\'=82,5%;85;95\r\nLong line 1\r\nLong line 2 | extra=1;2;3\nmore=4ms\n",
		"\xff\xfe=12;34;56;0;100",
		"null\x00label=5;10;20",
		strings.Repeat("L", 4096) + "=1.5ms;2;3;0;10",
		"'" + strings.Repeat("Q''", 1024) + "'=42;50;80",

		// Malformed / edge cases
		``,
		`   `,
		`=`,
		`=123`,
		`a=`,
		`a=;`,
		`a=;;;;;;;`,
		`'unterminated=12`,
		`"unterminated=12`,
		`missing_equals`,
		`a=1.2.3`,
		`a=1,2,3`,
		strings.Repeat("=", 256),
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 16384 {
			return
		}

		// Must never panic on any malformed, quoted, UTF-8, range, or numeric perfdata input.
		_, _ = Parse(raw)
		_, _, _, _ = SplitOutput(raw)
	})
}
