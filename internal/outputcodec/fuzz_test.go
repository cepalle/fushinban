// SPDX-License-Identifier: AGPL-3.0-or-later

package outputcodec

import (
	"strings"
	"testing"
)

func FuzzCompactTextRoundTrip(f *testing.F) {
	f.Add("", "")
	f.Add("hello world", "host")
	f.Add("web-01 web-010 myweb-01 web-01.prod\n", "web-01")
	f.Add("\x01\x00\x01\x01\x01\x02\x01\xff\xfe\r\n", "node-01")
	f.Add("2026-12-29T14:09:11.123+02:00 10.0.0.1 550e8400-e29b-41d4-a716-446655440000 0xdeadbeef 42,5ms -1.2e-5\n", "")
	f.Add(strings.Repeat("a", 5000)+",123,"+strings.Repeat("b", 5000), "db-01")
	f.Add(strings.Repeat("x\n", 400), "")

	f.Fuzz(func(t *testing.T, s, host string) {
		c1 := Compact(s, host)
		if got := c1.String(); got != s {
			t.Fatalf("Compact round-trip mismatch: got len=%d want len=%d", len(got), len(s))
		}
		if !c1.EqualString(s) {
			t.Fatalf("Compact.EqualString returned false")
		}

		c2 := CompactWithMin(s, host, 0)
		if got := c2.String(); got != s {
			t.Fatalf("CompactWithMin(0) round-trip mismatch: got len=%d want len=%d", len(got), len(s))
		}
		if !c2.EqualString(s) {
			t.Fatalf("CompactWithMin(0).EqualString returned false")
		}
	})
}
