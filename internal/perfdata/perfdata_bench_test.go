// SPDX-License-Identifier: AGPL-3.0-or-later

package perfdata

import "testing"

func BenchmarkSplitOutput_SingleLineMultiMetric(b *testing.B) {
	stdout := `HTTP OK - 200 OK in 12.4ms | time=12.4ms;500;1000;0;10000 size=4096B;;;0 'C:\ utilisé'=74,5%;80,0;90,0;0;100 load1=0.42;@1.5:2.5;~:5;0;8`
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out, _, _, metrics := SplitOutput(stdout)
		if out == "" || len(metrics) != 4 {
			b.Fatalf("unexpected parse: out=%q metrics=%d", out, len(metrics))
		}
	}
}
