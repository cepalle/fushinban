// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func BenchmarkResolve_CommandWithCustomVars(b *testing.B) {
	ctx := Context{
		Host: &domain.Host{
			Name:       "web-prod-01",
			Address:    "10.10.20.30",
			CustomVars: map[string]string{"_PORT": "8443", "_ENV": "prod", "_REGION": "eu-west"},
		},
		Service: &domain.Service{
			Description: "HTTPS API",
			CustomVars:  map[string]string{"_PATH": "/healthz"},
		},
		Args:       []string{"200", "2.5", "5.0"},
		UserMacros: map[string]string{"$USER1$": "builtin://", "$USER2$": "https"},
		Now:        time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC),
	}
	tmpl := `$USER1$check_http -H $HOSTADDRESS$ -p $_HOSTPORT$ -u $_SERVICEPATH$ -e $ARG1$ -w $ARG2$ -c $ARG3$ --env=$_HOSTENV$`

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out := Resolve(tmpl, ctx)
		if len(out) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkSplitCommandLine_WindowsAndPOSIX(b *testing.B) {
	line := `"C:\Program Files\Shinken\check_disk.exe" -p C:\ --share \\filesrv\ops -a "drive=C:\" --msg=a\ b`
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		args, err := SplitCommandLine(line)
		if err != nil || len(args) != 8 {
			b.Fatalf("unexpected: %v %v", args, err)
		}
	}
}
