// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"testing"
)

func FuzzParseBytes(f *testing.F) {
	seeds := [][]byte{
		[]byte(""),
		[]byte("# comment only\n; semicolon comment\n"),
		[]byte("interval_length=60\n$USER1$=/usr/lib/nagios/plugins\ncfg_file=hosts.cfg\n"),
		[]byte("define timeperiod {\n\ttimeperiod_name 24x7\n\tsunday 00:00-24:00\n\tjanuary 1 00:00-24:00\n\tmonday 1 september 00:00-24:00\n}\n"),
		[]byte("define command {\n\tcommand_name check_http\n\tcommand_line builtin://check_http -H $HOSTADDRESS$ ; inline comment\n}\n"),
		[]byte("define host\n{\n\thost_name web-01\n\taddress 10.0.0.1\n\talias Web \\; Primary\n\t_CUSTOM val \\\n\tcontinued\n}\n"),
		[]byte("define service { host_name web-01 }\n"),
		[]byte("define host { host_name a }"),
		[]byte("define { }"),
		[]byte("define host\nnot-a-brace"),
		[]byte("define host {\n\tunclosed"),
		[]byte("define host {\n\tkey_without_value\n}"),
		// UTF-8 BOM + CRLF
		[]byte("\xEF\xBB\xBFdefine host {\r\n\thost_name bom-host\r\n\taddress 127.0.0.1\r\n}\r\n"),
		// UTF-16LE BOM
		{0xFF, 0xFE, 'd', 0, 'e', 0, 'f', 0, 'i', 0, 'n', 0, 'e', 0, ' ', 0, 'h', 0, 'o', 0, 's', 0, 't', 0, ' ', 0, '{', 0, '}', 0},
		// Windows-1252 accented characters
		{'d', 'e', 'f', 'i', 'n', 'e', ' ', 'h', 'o', 's', 't', ' ', '{', '\n', 'a', 'l', 'i', 'a', 's', ' ', 'R', 0xE9, 's', 'e', 'a', 'u', '\n', '}'},
		// NUL bytes and arbitrary binary noise
		{0x00, 0xFF, 0xFE, 0x80, 0x81, '{', '}', ';', '\\', '\r', '\n'},
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		raw, err := ParseBytes("fuzz.cfg", data)
		if err != nil {
			return
		}
		if raw == nil {
			t.Fatal("ParseBytes returned nil RawConfig with nil error")
		}
		for _, blk := range raw.Blocks {
			if blk == nil || blk.Type == "" {
				t.Fatalf("ParseBytes returned invalid block: %+v", blk)
			}
		}
	})
}
