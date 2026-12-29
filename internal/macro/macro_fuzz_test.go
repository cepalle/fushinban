// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"testing"
)

func FuzzSplitCommandLine(f *testing.F) {
	seeds := []string{
		"",
		`builtin://check_http -H 10.0.0.1 -u /healthz -e 200`,
		`check_http -H "10.0.0.1" -s 'Hello world' --msg=a\ b`,
		`"C:\Program Files\Shinken\check_disk.exe" -p C:\ --dir "C:\Program Files\" --share \\filesrv\ops\`,
		`check_x foo\\ bar baz\\\ qux`,
		`check_x "trailing\\" "quote \"inside\"" "both \"\\"`,
		`check_x "unterminated`,
		`check_x 'unterminated`,
		`"" '' \ \\ \\\`,
		`check_utf8 "Température CPU" 'hôte café'`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, cmd string) {
		if len(cmd) > 8192 {
			return
		}
		_, _ = SplitCommandLine(cmd)
	})
}
