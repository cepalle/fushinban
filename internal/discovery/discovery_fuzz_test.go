// SPDX-License-Identifier: AGPL-3.0-or-later

package discovery

import (
	"testing"
	"unicode/utf8"
)

func FuzzCleanDisplayText(f *testing.F) {
	seeds := []struct {
		s      string
		maxLen int
	}{
		{"", 0},
		{"Hello World", 5},
		{"Température CPU élevée", 6},
		{"ééééééé", 3},
		{"日本語テスト", 4},
		{`foo\bar ;#{} $HOSTADDRESS$` + "\r\nline2", 12},
		{"😀😁😂😃", 5},
		{"\xff\xfe\x80abc", 2},
	}
	for _, s := range seeds {
		f.Add(s.s, s.maxLen)
	}

	f.Fuzz(func(t *testing.T, s string, maxLen int) {
		if len(s) > 4096 || maxLen > 4096 || maxLen < -10 {
			return
		}
		got := cleanDisplayText(s, maxLen)
		if maxLen > 0 && len(got) > maxLen {
			t.Fatalf("cleanDisplayText(%q, %d) len=%d exceeds maxLen", s, maxLen, len(got))
		}
		if utf8.ValidString(s) && !utf8.ValidString(got) {
			t.Fatalf("cleanDisplayText(%q, %d) broke valid UTF-8: %q", s, maxLen, got)
		}
	})
}
