// SPDX-License-Identifier: AGPL-3.0-or-later

package timeperiod

import (
	"testing"
)

func FuzzParseException(f *testing.F) {
	seeds := []struct {
		key string
		val string
	}{
		{"2026-12-25", "00:00-24:00"},
		{"2026-07-01 - 2026-07-15 / 2", "09:00-17:00"},
		{"january 1", "00:00-00:00"},
		{"february 31", "00:00-24:00"},
		{"february -1", "08:00-12:00,13:00-17:30"},
		{"december 24 - january 2 / 3", "00:00-24:00"},
		{"day 1 - day 5", "09:00-17:00"},
		{"day 28 - day 3 / 2", "00:00-24:00"},
		{"monday 1 september", "00:00-24:00"},
		{"friday -1", "10:00-14:00"},
		{"2026-01-01 / 0", "00:00-24:00"},
		{"2026-01-01 / 2 / 3", "00:00-24:00"},
		{"", ""},
		{"- - -", "25:00-26:00"},
	}
	for _, s := range seeds {
		f.Add(s.key, s.val)
	}

	f.Fuzz(func(t *testing.T, key, val string) {
		if len(key) > 512 || len(val) > 512 {
			return
		}
		_, _ = ParseException(key, val)
	})
}
