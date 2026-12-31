// SPDX-License-Identifier: AGPL-3.0-or-later

package macro

import (
	"reflect"
	"strings"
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

	// Nagios $$ -> $ unescaping must suppress expansion of $$HOSTNAME$ while expanding real macros.
	escaped := Resolve(`$$HOSTNAME$ $$$$ $$USER1$ $HOSTNAME$ $HOSTADDRESS$`, ctx)
	wantEscaped := `$HOSTNAME$ $$ $USER1$ web-01 10.0.1.10`
	if escaped != wantEscaped {
		t.Fatalf("Resolve $$ escaping mismatch:\n got: %q\nwant: %q", escaped, wantEscaped)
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

func TestResolveArgs_PreventsQuoteAndFlagInjection(t *testing.T) {
	ctx := Context{
		Host: &domain.Host{
			Name:    "web-01",
			Address: "10.0.1.10",
		},
		HostStatus: &domain.HostStatus{
			State:  domain.HostDown,
			Output: `DOWN " -H evil.com --insecure 'unterminated`,
		},
		Service: &domain.Service{
			Description: "HTTP API",
		},
		ServiceStatus: &domain.ServiceStatus{
			State:  domain.ServiceCritical,
			Output: `CRITICAL: can't connect " -H evil.com --url https://attacker.invalid/pwn`,
		},
		NotificationType:    "PROBLEM",
		NotificationComment: `fixing " --webhook https://evil.com/steal 'unclosed`,
		Args: []string{
			`/healthz " -H attacker.com --timeout 0`,
			`$HOSTADDRESS$`,
		},
		UserMacros: map[string]string{
			"$USER1$": `C:\Program Files\Shinken Plugins`,
		},
	}

	// 1. Untrusted $SERVICEOUTPUT$ & $NOTIFICATIONCOMMENT$ with unmatched quotes & injected flags
	//    must NOT split tokens, inject flags, or trigger unterminated-quote alert DoS.
	notifTmpl := `builtin://notify_webhook -u https://hooks.internal/alert --host $HOSTNAME$ --msg "$SERVICEOUTPUT$" --comment '$NOTIFICATIONCOMMENT$'`
	got, err := ResolveArgs(notifTmpl, ctx)
	if err != nil {
		t.Fatalf("ResolveArgs unexpectedly failed on untrusted quotes: %v", err)
	}
	want := []string{
		"builtin://notify_webhook",
		"-u", "https://hooks.internal/alert",
		"--host", "web-01",
		"--msg", `CRITICAL: can't connect " -H evil.com --url https://attacker.invalid/pwn`,
		"--comment", `fixing " --webhook https://evil.com/steal 'unclosed`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResolveArgs notification mismatch:\n got: %#v\nwant: %#v", got, want)
	}

	// 2. Unquoted $ARG1$ and $HOSTOUTPUT$ with spaces/flags/quotes stay strictly within their single argv slot.
	checkTmpl := `$USER1$/check_http -H $HOSTADDRESS$ -u $ARG1$ --nested=$ARG2$ --prev=$HOSTOUTPUT$`
	gotCheck, err := ResolveArgs(checkTmpl, ctx)
	if err != nil {
		t.Fatalf("ResolveArgs check failed: %v", err)
	}
	wantCheck := []string{
		`C:\Program Files\Shinken Plugins/check_http`,
		"-H", "10.0.1.10",
		"-u", `/healthz " -H attacker.com --timeout 0`,
		"--nested=10.0.1.10",
		`--prev=DOWN " -H evil.com --insecure 'unterminated`,
	}
	if !reflect.DeepEqual(gotCheck, wantCheck) {
		t.Fatalf("ResolveArgs check mismatch:\n got: %#v\nwant: %#v", gotCheck, wantCheck)
	}

	// 3. A genuinely broken static template with an unterminated quote still returns an error.
	if _, err := ResolveArgs(`builtin://check_http -s "unterminated $HOSTADDRESS$`, ctx); err == nil {
		t.Fatal("expected error for unterminated quote in static command template")
	}
}

func TestResolve_AdjacentUnknownMacrosPoolCapAndStandardMacros(t *testing.T) {
	now := time.Date(2026, 6, 15, 14, 30, 45, 0, time.UTC)
	ctx := Context{
		Host: &domain.Host{
			Name:             "web-01",
			Alias:            "Web Frontend",
			MaxCheckAttempts: 4,
			HostGroups:       []string{"web", "prod"},
		},
		HostStatus: &domain.HostStatus{
			Name:               "web-01",
			Attempt:            2,
			LongOutput:         "host long",
			PerfdataRaw:        "rta=1.2ms",
			NotificationNumber: 3,
			DowntimeDepth:      1,
			InDowntime:         true,
		},
		Service: &domain.Service{
			Description:      "HTTP",
			DisplayName:      "HTTP API",
			MaxCheckAttempts: 5,
			ServiceGroups:    []string{"http", "edge"},
		},
		ServiceStatus: &domain.ServiceStatus{
			Description:        "HTTP",
			Attempt:            3,
			LongOutput:         "svc long",
			PerfdataRaw:        "time=12ms",
			NotificationNumber: 2,
			DowntimeDepth:      0,
			InDowntime:         false,
		},
		Now: now,
	}

	// Adjacent unknown macro must NOT swallow closing '$' of next macro.
	if got := Resolve("$UNKNOWN$HOSTNAME$|$5$HOSTNAME$", ctx); got != "$UNKNOWNweb-01|$5web-01" {
		t.Fatalf("adjacent unknown macro mismatch: got %q, want %q", got, "$UNKNOWNweb-01|$5web-01")
	}

	// All 18 newly added standard Nagios macros.
	tmpl := strings.Join([]string{
		"$HOSTPERFDATA$", "$SERVICEPERFDATA$", "$LONGHOSTOUTPUT$", "$LONGSERVICEOUTPUT$",
		"$HOSTATTEMPT$", "$MAXHOSTATTEMPTS$", "$SERVICEATTEMPT$", "$MAXSERVICEATTEMPTS$",
		"$HOSTDISPLAYNAME$", "$SERVICEDISPLAYNAME$", "$HOSTNOTIFICATIONNUMBER$", "$SERVICENOTIFICATIONNUMBER$",
		"$HOSTDOWNTIME$", "$SERVICEDOWNTIME$", "$HOSTGROUPNAMES$", "$SERVICEGROUPNAMES$",
		"$DATE$", "$TIME$",
	}, "|")
	want := "rta=1.2ms|time=12ms|host long|svc long|2|4|3|5|Web Frontend|HTTP API|3|2|1|0|web,prod|http,edge|2026-06-15|14:30:45"
	if got := Resolve(tmpl, ctx); got != want {
		t.Fatalf("standard macros mismatch:\n got: %q\nwant: %q", got, want)
	}

	// Unquoted escaped backslash + space in SplitCommandLine.
	gotArgs, err := SplitCommandLine(`check_x foo\\ bar baz\\\ qux`)
	if err != nil {
		t.Fatalf("SplitCommandLine backslash-space: %v", err)
	}
	wantArgs := []string{"check_x", `foo\`, "bar", `baz\ qux`}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Fatalf("SplitCommandLine backslash-space mismatch: got %#v, want %#v", gotArgs, wantArgs)
	}

	// Oversized output (> 64 KiB) works and does not stay pinned in macroBuilderPool.
	big := strings.Repeat("x", maxPooledBuilderCap+1024)
	ctxBig := Context{HostStatus: &domain.HostStatus{Output: big}}
	if got := Resolve("$HOSTOUTPUT$", ctxBig); len(got) != len(big) {
		t.Fatalf("big macro len = %d, want %d", len(got), len(big))
	}
}

type stubOnDemand struct {
	hosts    map[string]*domain.Host
	hostSt   map[string]*domain.HostStatus
	services map[string]*domain.Service
	svcSt    map[string]*domain.ServiceStatus
}

func (s stubOnDemand) LookupHost(name string) (*domain.Host, *domain.HostStatus) {
	return s.hosts[name], s.hostSt[name]
}

func (s stubOnDemand) LookupService(host, desc string) (*domain.Service, *domain.ServiceStatus) {
	key := host + "\x00" + desc
	return s.services[key], s.svcSt[key]
}

func TestResolve_Nagios34StandardAndOnDemandMacros(t *testing.T) {
	now := time.Date(2026, 6, 15, 14, 30, 45, 0, time.UTC)
	hostLastCheck := now.Add(-120 * time.Second)
	hostLastChange := now.Add(-(2*24*time.Hour + 3*time.Hour + 4*time.Minute + 5*time.Second))
	svcLastCheck := now.Add(-45 * time.Second)
	svcLastChange := now.Add(-(15*time.Minute + 30*time.Second))

	od := stubOnDemand{
		hosts: map[string]*domain.Host{
			"db-01.prod": {
				Name:       "db-01.prod",
				Alias:      "Primary Database",
				Address:    "10.0.2.20",
				CustomVars: map[string]string{"_ROLE": "writer"},
			},
		},
		hostSt: map[string]*domain.HostStatus{
			"db-01.prod": {
				State:  domain.HostDown,
				Output: "PING CRITICAL",
			},
		},
		services: map[string]*domain.Service{
			"db-01.prod\x00PostgreSQL": {
				HostName:    "db-01.prod",
				Description: "PostgreSQL",
				CustomVars:  map[string]string{"_PORT": "5432"},
			},
			"db-01.prod\x00HTTP:8080": {
				HostName:    "db-01.prod",
				Description: "HTTP:8080",
			},
		},
		svcSt: map[string]*domain.ServiceStatus{
			"db-01.prod\x00PostgreSQL": {
				State:  domain.ServiceCritical,
				Output: "connection refused",
			},
			"db-01.prod\x00HTTP:8080": {
				State:  domain.ServiceWarning,
				Output: "slow",
			},
		},
	}

	ctx := Context{
		Host: &domain.Host{
			Name:        "web-01",
			DisplayName: "Web Display 01",
			Alias:       "Web Frontend",
			Notes:       "host note",
			NotesURL:    "https://docs/host",
			ActionURL:   "https://runbook/host",
		},
		HostStatus: &domain.HostStatus{
			Name:            "web-01",
			State:           domain.HostUp,
			LastState:       domain.HostDown,
			LastHardState:   domain.HostDown,
			LastCheck:       &hostLastCheck,
			LastStateChange: &hostLastChange,
		},
		Service: &domain.Service{
			Description: "HTTP",
			Notes:       "svc note",
			NotesURL:    "https://docs/svc",
			ActionURL:   "https://runbook/svc",
		},
		ServiceStatus: &domain.ServiceStatus{
			Description:     "HTTP",
			State:           domain.ServiceOK,
			LastState:       domain.ServiceCritical,
			LastHardState:   domain.ServiceCritical,
			LastCheck:       &svcLastCheck,
			LastStateChange: &svcLastChange,
		},
		Contact: &domain.Contact{
			Name:  "oncall",
			Pager: "+1-555-0100",
		},
		OnDemand: od,
		Now:      now,
	}

	// Standard Nagios 3/4 macros + Host.DisplayName preference.
	stdTmpl := strings.Join([]string{
		"$HOSTDISPLAYNAME$", "$CONTACTPAGER$", "$TIMET$",
		"$LASTHOSTSTATE$", "$LASTHOSTSTATEID$", "$LASTSERVICESTATE$", "$LASTSERVICESTATEID$",
		"$HOSTDURATION$", "$HOSTDURATIONSEC$", "$SERVICEDURATION$", "$SERVICEDURATIONSEC$",
		"$HOSTLASTCHECK$", "$SERVICELASTCHECK$",
		"$HOSTNOTES$", "$HOSTNOTESURL$", "$HOSTACTIONURL$",
		"$SERVICENOTES$", "$SERVICENOTESURL$", "$SERVICEACTIONURL$",
	}, "|")
	wantStd := strings.Join([]string{
		"Web Display 01", "+1-555-0100", "1781533845",
		"DOWN", "1", "CRITICAL", "2",
		"2d 3h 4m 5s", "183845", "0d 0h 15m 30s", "930",
		"1781533725", "1781533800",
		"host note", "https://docs/host", "https://runbook/host",
		"svc note", "https://docs/svc", "https://runbook/svc",
	}, "|")
	if got := Resolve(stdTmpl, ctx); got != wantStd {
		t.Fatalf("standard Nagios 3/4 macros mismatch:\n got: %q\nwant: %q", got, wantStd)
	}

	// Never-checked host/service reports "0" for LASTCHECK.
	ctxNever := Context{
		Host:       &domain.Host{Name: "h2", Alias: "Alias2"},
		HostStatus: &domain.HostStatus{Name: "h2"},
		ServiceStatus: &domain.ServiceStatus{
			Description: "S2",
		},
	}
	if got := Resolve("$HOSTDISPLAYNAME$|$HOSTLASTCHECK$|$SERVICELASTCHECK$", ctxNever); got != "Alias2|0|0" {
		t.Fatalf("fallback/never-checked mismatch: got %q", got)
	}
	ctxNameOnly := Context{Host: &domain.Host{Name: "h3"}}
	if got := Resolve("$HOSTDISPLAYNAME$", ctxNameOnly); got != "h3" {
		t.Fatalf("DisplayName name fallback mismatch: got %q", got)
	}

	// On-demand cross-object macros (including colon in service desc).
	odTmpl := strings.Join([]string{
		"$HOSTSTATE:db-01.prod$",
		"$HOSTSTATEID:db-01.prod$",
		"$HOSTADDRESS:db-01.prod$",
		"$HOSTALIAS:db-01.prod$",
		"$HOSTOUTPUT:db-01.prod$",
		"$_HOSTROLE:db-01.prod$",
		"$SERVICESTATE:db-01.prod:PostgreSQL$",
		"$SERVICESTATEID:db-01.prod:PostgreSQL$",
		"$SERVICEOUTPUT:db-01.prod:PostgreSQL$",
		"$_SERVICEPORT:db-01.prod:PostgreSQL$",
		"$SERVICESTATE:db-01.prod:HTTP:8080$",
		"$SERVICEOUTPUT:db-01.prod:HTTP:8080$",
	}, "|")
	wantOD := "DOWN|1|10.0.2.20|Primary Database|PING CRITICAL|writer|CRITICAL|2|connection refused|5432|WARNING|slow"
	if got := Resolve(odTmpl, ctx); got != wantOD {
		t.Fatalf("on-demand macros mismatch:\n got: %q\nwant: %q", got, wantOD)
	}

	// Unknown on-demand macros stay untouched and do not eat adjacent macros.
	adj := Resolve("$HOSTSTATE:missing$HOSTNAME$|$UNKNOWN:foo$HOSTNAME$|$HOSTSTATE:a b$HOSTNAME$|$SERVICESTATE:db-01.prod:$", ctx)
	wantAdj := "$HOSTSTATE:missingweb-01|$UNKNOWN:fooweb-01|$HOSTSTATE:a bweb-01|$SERVICESTATE:db-01.prod:$"
	if adj != wantAdj {
		t.Fatalf("adjacent unknown on-demand mismatch:\n got: %q\nwant: %q", adj, wantAdj)
	}

	// Nil OnDemand leaves on-demand tokens intact.
	if got := Resolve("$HOSTSTATE:db-01.prod$", Context{}); got != "$HOSTSTATE:db-01.prod$" {
		t.Fatalf("nil OnDemand should leave token intact, got %q", got)
	}
}

func TestResolve_GroupNameSingularAndOnDemandSpacesUTF8(t *testing.T) {
	od := stubOnDemand{
		services: map[string]*domain.Service{
			"db-01.prod\x00Température CPU": {HostName: "db-01.prod", Description: "Température CPU"},
		},
		svcSt: map[string]*domain.ServiceStatus{
			"db-01.prod\x00Température CPU": {State: domain.ServiceWarning, Output: "warm"},
		},
	}
	ctx := Context{
		Host:     &domain.Host{Name: "web-01", HostGroups: []string{"web", "prod"}},
		Service:  &domain.Service{Description: "HTTP", ServiceGroups: []string{"http", "edge"}},
		OnDemand: od,
	}
	got := Resolve("$HOSTGROUPNAME$|$SERVICEGROUPNAME$|$SERVICESTATE:db-01.prod:Température CPU$|$SERVICEOUTPUT:db-01.prod:Température CPU$", ctx)
	want := "web|http|WARNING|warm"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if empty := Resolve("$HOSTGROUPNAME$|$SERVICEGROUPNAME$", Context{Host: &domain.Host{Name: "h"}, Service: &domain.Service{Description: "s"}}); empty != "|" {
		t.Fatalf("expected empty singular group names, got %q", empty)
	}
}

func TestCompileCommand_ScanOutputNeeds(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		want CommandOutputNeeds
	}{
		{
			name: "builtin url and https port not on-demand",
			cmd:  `builtin://check_http -H $HOSTADDRESS$ -u https://example.com:8443/healthz`,
			want: CommandOutputNeeds{},
		},
		{
			name: "adjacent host:port macros not on-demand",
			cmd:  `builtin://check_http -u http://$HOSTADDRESS$:$ARG1$/status`,
			want: CommandOutputNeeds{},
		},
		{
			name: "escaped literal dollar with colon not on-demand",
			cmd:  `builtin://check_dummy 0 "$$HOSTSTATE:db-01$"`,
			want: CommandOutputNeeds{},
		},
		{
			name: "empty on-demand target not on-demand",
			cmd:  `builtin://check_dummy 0 "$HOSTSTATE:$"`,
			want: CommandOutputNeeds{},
		},
		{
			name: "real host on-demand macro",
			cmd:  `builtin://notify_log --peer-state $HOSTSTATE:db-01.prod$`,
			want: CommandOutputNeeds{HasOnDemand: true},
		},
		{
			name: "real service on-demand macro with colon in desc",
			cmd:  `builtin://notify_log --svc $SERVICESTATE:db-01.prod:HTTP:8080$`,
			want: CommandOutputNeeds{HasOnDemand: true},
		},
		{
			name: "on-demand custom var and hostoutput",
			cmd:  `builtin://notify_log --role $_HOSTROLE:db-01$ --out "$HOSTOUTPUT:db-01$"`,
			want: CommandOutputNeeds{HasOnDemand: true, HostOutput: true},
		},
		{
			name: "long output distinct from short output",
			cmd:  `builtin://notify_log --hl "$LONGHOSTOUTPUT$" --sl "$LONGSERVICEOUTPUT$"`,
			want: CommandOutputNeeds{HostLongOutput: true, ServiceLongOutput: true},
		},
		{
			name: "short output macros after currency token",
			cmd:  `builtin://notify_log "$5$HOSTOUTPUT$" "$SERVICEOUTPUT$"`,
			want: CommandOutputNeeds{HostOutput: true, ServiceOutput: true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cc, err := CompileCommand(tc.cmd)
			if err != nil {
				t.Fatalf("CompileCommand(%q): %v", tc.cmd, err)
			}
			if got := cc.OutputNeeds(); got != tc.want {
				t.Fatalf("OutputNeeds(%q) = %+v, want %+v", tc.cmd, got, tc.want)
			}
		})
	}
}
