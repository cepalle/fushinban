// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"reflect"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

func TestResolve(t *testing.T) {
	now := time.Date(2026, 6, 15, 14, 30, 0, 0, time.UTC)
	ctx := Context{
		Host: &domain.Host{
			Name:       "web-01",
			Alias:      "Frontend Web 01",
			Address:    "10.0.1.10",
			CustomVars: map[string]string{"_ENV": "prod", "_PORT": "8080"},
		},
		HostStatus: &domain.HostStatus{
			State:     domain.HostUp,
			StateType: domain.StateHard,
			Output:    "HTTP OK",
		},
		Service: &domain.Service{
			Description: "HTTP Latency",
			CustomVars:  map[string]string{"_PATH": "/healthz"},
		},
		ServiceStatus: &domain.ServiceStatus{
			State:     domain.ServiceWarning,
			StateType: domain.StateSoft,
			Output:    "Slow response",
		},
		Contact: &domain.Contact{
			Name:  "oncall",
			Email: "oncall@example.com",
		},
		NotificationType:    "PROBLEM",
		NotificationComment: "Investigating",
		Args:                []string{"200", "5.0"},
		UserMacros:          map[string]string{"$USER1$": "/usr/lib/nagios/plugins"},
		Now:                 now,
	}

	got := Resolve(`$USER1$/check_http -H $HOSTADDRESS$ -p $_HOSTPORT$ -u $_SERVICEPATH$ -e $ARG1$ -w $ARG2$ --env=$_HOSTENV$ --state=$SERVICESTATE$ --id=$SERVICESTATEID$ --t=$TIMET$ --unknown=$FOO$`, ctx)
	want := `/usr/lib/nagios/plugins/check_http -H 10.0.1.10 -p 8080 -u /healthz -e 200 -w 5.0 --env=prod --state=WARNING --id=1 --t=1781533800 --unknown=$FOO$`
	if got != want {
		t.Fatalf("Resolve mismatch:\n got: %s\nwant: %s", got, want)
	}

	nested := Resolve(`$USER1$check_http -u $ARG1$ -e $ARG2$`, Context{
		Args:       []string{"$USER2$", "200"},
		UserMacros: map[string]string{"$USER1$": "builtin://", "$USER2$": "http://127.0.0.1:8090/healthz"},
	})
	if nested != "builtin://check_http -u http://127.0.0.1:8090/healthz -e 200" {
		t.Fatalf("nested macro resolution failed: %q", nested)
	}
}

func TestSplitCommandLine(t *testing.T) {
	args, err := SplitCommandLine(`check_http -H "10.0.0.1" -s 'Hello world' --msg=a\ b`)
	if err != nil {
		t.Fatalf("SplitCommandLine: %v", err)
	}
	want := []string{"check_http", "-H", "10.0.0.1", "-s", "Hello world", "--msg=a b"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("got %#v, want %#v", args, want)
	}

	if _, err := SplitCommandLine(`check_http -s "unterminated`); err == nil {
		t.Fatal("expected error for unterminated quote")
	}

	// Cross-platform Windows drive paths, UNC paths & quoted Windows paths.
	winArgs, err := SplitCommandLine(`"C:\Program Files\Shinken\check_disk.exe" -p C:\ --dir "C:\Program Files\" --share \\filesrv\ops\ -a "drive=C:\" --quote "hello \"world\""`)
	if err != nil {
		t.Fatalf("SplitCommandLine Windows paths failed: %v", err)
	}
	wantWin := []string{
		`C:\Program Files\Shinken\check_disk.exe`,
		`-p`, `C:\`,
		`--dir`, `C:\Program Files\`,
		`--share`, `\\filesrv\ops\`,
		`-a`, `drive=C:\`,
		`--quote`, `hello "world"`,
	}
	if !reflect.DeepEqual(winArgs, wantWin) {
		t.Fatalf("Windows SplitCommandLine mismatch:\n got: %#v\nwant: %#v", winArgs, wantWin)
	}
}
