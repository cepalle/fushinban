// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"testing"
	"time"
)

func TestFixPass2_CompareTimeUnixSeconds(t *testing.T) {
	ts := time.Unix(1700000100, 500_000_000).UTC()

	cases := []struct {
		name string
		val  any
		want int
	}{
		{"eq_int", int(1700000100), 0},
		{"gt_int", int(1700000099), 1},
		{"lt_int", int(1700000101), -1},
		{"eq_int64", int64(1700000100), 0},
		{"gt_int64_neg", int64(-1), 1},
		{"eq_uint64", uint64(1700000100), 0},
		{"lt_uint64", uint64(1700000101), -1},
		{"eq_float64", float64(1700000100), 0},
		{"lt_float64_frac", 1700000100.5, -1},
		{"gt_float64_frac", 1700000099.5, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := compareNumericValues(ts, tc.val)
			if !ok || got != tc.want {
				t.Fatalf("compareNumericValues(%v, %#v) = (%d, %v), want (%d, true)", ts, tc.val, got, ok, tc.want)
			}
			rev, ok := compareNumericValues(tc.val, ts)
			if !ok || rev != -tc.want {
				t.Fatalf("compareNumericValues(%#v, %v) = (%d, %v), want (%d, true)", tc.val, ts, rev, ok, -tc.want)
			}
		})
	}
}
