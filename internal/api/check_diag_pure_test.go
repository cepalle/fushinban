// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/plugins"
	"github.com/cepalle/fushinban/internal/timeperiod"
)

func TestCheckDiagPure_HostAndServiceResolution(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	runner := plugins.NewHybridRunner(plugins.WithAllowExternal(false))
	defer runner.Close()

	cmds := map[string]*domain.Command{
		"check_http": {
			Name:        "check_http",
			CommandLine: "$USER1$check_http -H $HOSTADDRESS$ -S -e 200 $ARG1$",
		},
		"check_disk_ext": {
			Name:        "check_disk_ext",
			CommandLine: "/usr/lib/nagios/plugins/check_disk -w 20% -c 10%",
		},
		"check_http_ext": {
			Name:        "check_http_ext",
			CommandLine: "/usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$",
		},
	}

	host := &domain.Host{
		Name:                 "web-01",
		Address:              "10.20.30.40",
		Alias:                "Primary Web",
		CheckCommand:         "check_http!--sni web-01.example.com",
		CheckInterval:        5 * time.Minute,
		RetryInterval:        1 * time.Minute,
		MaxCheckAttempts:     3,
		CheckPeriod:          "24x7",
		ActiveChecksEnabled:  true,
		PassiveChecksEnabled: true,
		PollerTag:            "dmz",
		Realm:                "eu-west",
		CustomVars: map[string]string{
			"_ENV":       "prod",
			"_API_TOKEN": "tok-super-secret-99",
		},
	}
	svc := &domain.Service{
		HostName:             "web-01",
		Description:          "HTTPS",
		CheckCommand:         "check_http!-k",
		CheckInterval:        2 * time.Minute,
		RetryInterval:        30 * time.Second,
		MaxCheckAttempts:     4,
		CheckPeriod:          "workhours",
		ActiveChecksEnabled:  true,
		PassiveChecksEnabled: false,
		PollerTag:            "edge",
		CustomVars: map[string]string{
			"_ENDPOINT": "/healthz",
		},
	}
	userMacros := map[string]string{
		"$USER1$": "builtin://",
		"$USER2$": "VerySecretUserMacro2",
	}

	t.Run("host resolved via USER1 builtin prefix", func(t *testing.T) {
		plan, err := buildCheckDiagPlan(checkDiagInput{
			Host:       host,
			Commands:   cmds,
			UserMacros: userMacros,
			Now:        now,
			IsAdmin:    true,
			HasBuiltin: runner.HasBuiltin,
		})
		if err != nil {
			t.Fatalf("buildCheckDiagPlan: %v", err)
		}
		got := plan.Inspect
		if got.ObjectType != domain.ObjectHost || got.HostName != "web-01" || got.ServiceDesc != "" {
			t.Fatalf("unexpected identity: %+v", got)
		}
		if got.CommandName != "check_http" {
			t.Fatalf("command_name = %q, want check_http", got.CommandName)
		}
		if !got.IsBuiltin || got.BuiltinPlugin != "check_http" || !got.CanTestBuiltin {
			t.Fatalf("expected builtin check_http testable, got is_builtin=%v plugin=%q can_test=%v", got.IsBuiltin, got.BuiltinPlugin, got.CanTestBuiltin)
		}
		if got.CheckInterval != "5m0s" || got.RetryInterval != "1m0s" || got.MaxCheckAttempts != 3 || got.CheckPeriod != "24x7" {
			t.Fatalf("unexpected scheduling summary: %+v", got)
		}
		if !got.ActiveChecksEnabled || !got.PassiveChecksEnabled || got.PollerTag != "dmz" || got.Realm != "eu-west" {
			t.Fatalf("unexpected execution flags/routing: %+v", got)
		}
		if len(plan.ExecArgv) < 1 || plan.ExecArgv[0] != "builtin://check_http" {
			t.Fatalf("expected real exec argv[0]=builtin://check_http, got %v", plan.ExecArgv)
		}
		// $USER1$ must be redacted in resolved_argv_redacted and macros provenance.
		if strings.Contains(strings.Join(got.ResolvedArgvRedacted, " "), "builtin://") {
			t.Fatalf("expected $USER1$ value redacted in resolved_argv_redacted, got %v", got.ResolvedArgvRedacted)
		}
		if !slices.ContainsFunc(got.Macros, func(m CheckMacroResolution) bool {
			return m.Token == "$USER1$" && m.Source == "user_macro" && m.Redacted && m.Value == "[REDACTED]"
		}) {
			t.Fatalf("missing redacted $USER1$ provenance: %+v", got.Macros)
		}
		if !slices.ContainsFunc(got.Macros, func(m CheckMacroResolution) bool {
			return m.Token == "$HOSTADDRESS$" && m.Source == "host" && !m.Redacted && m.Value == "10.20.30.40"
		}) {
			t.Fatalf("missing $HOSTADDRESS$ provenance: %+v", got.Macros)
		}
	})

	t.Run("service inherits host realm and supports command_override", func(t *testing.T) {
		plan, err := buildCheckDiagPlan(checkDiagInput{
			Host:            host,
			Service:         svc,
			CommandOverride: "builtin://check_http -H $HOSTADDRESS$ -S -s $_SERVICEENDPOINT$ --header X-Env:$_HOSTENV$",
			Commands:        cmds,
			UserMacros:      userMacros,
			Now:             now,
			IsAdmin:         true,
			HasBuiltin:      runner.HasBuiltin,
		})
		if err != nil {
			t.Fatalf("buildCheckDiagPlan: %v", err)
		}
		got := plan.Inspect
		if got.ObjectType != domain.ObjectService || got.ServiceDesc != "HTTPS" || got.Realm != "eu-west" {
			t.Fatalf("unexpected service identity/realm: %+v", got)
		}
		if !got.IsBuiltin || got.BuiltinPlugin != "check_http" || !got.CanTestBuiltin {
			t.Fatalf("expected builtin check_http, got %+v", got)
		}
		if got.CheckInterval != "2m0s" || got.RetryInterval != "30s" || got.MaxCheckAttempts != 4 || got.PollerTag != "edge" {
			t.Fatalf("unexpected service scheduling: %+v", got)
		}
		wantArgv := []string{"builtin://check_http", "-H", "10.20.30.40", "-S", "-s", "/healthz", "--header", "X-Env:prod"}
		if !slices.Equal(got.ResolvedArgvRedacted, wantArgv) {
			t.Fatalf("resolved_argv_redacted = %v, want %v", got.ResolvedArgvRedacted, wantArgv)
		}
	})

	t.Run("external plugins and path-based overrides are not testable builtins", func(t *testing.T) {
		for _, ov := range []string{"check_disk_ext", "check_http_ext", "builtin://notify_log"} {
			plan, err := buildCheckDiagPlan(checkDiagInput{
				Host:            host,
				CommandOverride: ov,
				Commands:        cmds,
				Now:             now,
				IsAdmin:         true,
				HasBuiltin:      runner.HasBuiltin,
			})
			if err != nil {
				t.Fatalf("%s: unexpected err: %v", ov, err)
			}
			if plan.Inspect.IsBuiltin || plan.Inspect.CanTestBuiltin || plan.Inspect.BuiltinPlugin != "" {
				t.Fatalf("%s: expected non-builtin, got is_builtin=%v can_test=%v plugin=%q",
					ov, plan.Inspect.IsBuiltin, plan.Inspect.CanTestBuiltin, plan.Inspect.BuiltinPlugin)
			}
		}
	})

	t.Run("passive-only host with empty check_command returns clean empty summary", func(t *testing.T) {
		passiveHost := &domain.Host{Name: "passive-1", PassiveChecksEnabled: true, Realm: "All"}
		plan, err := buildCheckDiagPlan(checkDiagInput{Host: passiveHost, Now: now, IsAdmin: true})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if plan.Inspect.CommandName != "" || plan.Inspect.CanTestBuiltin || plan.Inspect.ResolvedArgvRedacted == nil || plan.Inspect.Macros == nil {
			t.Fatalf("unexpected passive inspect result: %+v", plan.Inspect)
		}
	})

	t.Run("unknown command and syntax error return sentinel errors", func(t *testing.T) {
		if _, err := buildCheckDiagPlan(checkDiagInput{
			Host: host, CommandOverride: "does_not_exist!arg", Commands: cmds, Now: now, IsAdmin: true,
		}); err == nil {
			t.Fatal("expected error for unknown command")
		}
		if _, err := buildCheckDiagPlan(checkDiagInput{
			Host: host, CommandOverride: `builtin://check_dummy 0 "unterminated`, Commands: cmds, Now: now, IsAdmin: true,
		}); err == nil {
			t.Fatal("expected error for unterminated quote")
		}
	})
}

func TestCheckDiagPure_MacroProvenanceAndSecretRedaction(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	host := &domain.Host{
		Name:         "db-01",
		Address:      "10.0.1.5",
		CheckCommand: "check_pg!monitor!ArgSecretPass42!inline-secret-for-viewer",
		CustomVars: map[string]string{
			"_API_TOKEN":     "HostApiToken999",
			"_SNMP_COMM":     "unused",
			"_COMMUNITY":     "SnmpCommSecret88",
			"_ENDPOINT":      "https://svc:UrlPass777@db-01.internal/status",
			"_ENV":           "staging",
			"_DB_PORT_LABEL": "primary",
		},
	}
	cmds := map[string]*domain.Command{
		"check_pg": {
			Name: "check_pg",
			CommandLine: "builtin://check_postgres -H $HOSTADDRESS$ -U $ARG1$ --password $ARG2$ " +
				"--token $_HOSTAPI_TOKEN$ -C $_HOSTCOMMUNITY$ -a $USER2$ " +
				"--url $_HOSTENDPOINT$ --env $_HOSTENV$ --note $ARG3$ --missing $_HOSTNO_SUCH_VAR$ --esc $$5",
		},
	}
	userMacros := map[string]string{
		"$USER2$": "User2TopSecret55",
	}

	secrets := []string{"ArgSecretPass42", "HostApiToken999", "SnmpCommSecret88", "UrlPass777", "User2TopSecret55"}

	for _, tc := range []struct {
		name               string
		isAdmin            bool
		expectArg3Redacted bool
	}{
		{name: "admin redacts all secrets but keeps benign ARG3", isAdmin: true, expectArg3Redacted: false},
		{name: "non-admin redacts all secrets AND saved positional args", isAdmin: false, expectArg3Redacted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := buildCheckDiagPlan(checkDiagInput{
				Host:       host,
				Commands:   cmds,
				UserMacros: userMacros,
				Now:        now,
				IsAdmin:    tc.isAdmin,
			})
			if err != nil {
				t.Fatalf("buildCheckDiagPlan: %v", err)
			}
			joined := plan.Inspect.CommandLineRedacted + " " + strings.Join(plan.Inspect.ResolvedArgvRedacted, " ")
			for _, m := range plan.Inspect.Macros {
				joined += " " + m.Value
			}
			for _, sec := range secrets {
				if strings.Contains(joined, sec) {
					t.Errorf("secret %q leaked in inspect output: %s", sec, joined)
				}
			}
			if tc.expectArg3Redacted && strings.Contains(joined, "inline-secret-for-viewer") {
				t.Errorf("non-admin leaked saved positional ARG3: %s", joined)
			}
			if !tc.expectArg3Redacted && !strings.Contains(joined, "inline-secret-for-viewer") {
				t.Errorf("admin over-redacted benign ARG3: %s", joined)
			}

			// Verify provenance entries.
			byTok := make(map[string]CheckMacroResolution, len(plan.Inspect.Macros))
			for _, m := range plan.Inspect.Macros {
				byTok[m.Token] = m
			}
			if m := byTok["$HOSTADDRESS$"]; m.Source != "host" || m.Value != "10.0.1.5" || m.Redacted {
				t.Errorf("$HOSTADDRESS$ provenance mismatch: %+v", m)
			}
			if m := byTok["$_HOSTENV$"]; m.Source != "host_custom_var" || m.Value != "staging" || m.Redacted {
				t.Errorf("$_HOSTENV$ provenance mismatch: %+v", m)
			}
			if m := byTok["$_HOSTAPI_TOKEN$"]; m.Source != "host_custom_var" || m.Value != "[REDACTED]" || !m.Redacted {
				t.Errorf("$_HOSTAPI_TOKEN$ provenance mismatch: %+v", m)
			}
			if m := byTok["$USER2$"]; m.Source != "user_macro" || m.Value != "[REDACTED]" || !m.Redacted {
				t.Errorf("$USER2$ provenance mismatch: %+v", m)
			}
			if m := byTok["$ARG2$"]; m.Source != "arg" || m.Value != "[REDACTED]" || !m.Redacted {
				t.Errorf("$ARG2$ provenance mismatch: %+v", m)
			}
			if m := byTok["$_HOSTENDPOINT$"]; m.Source != "host_custom_var" || !m.Redacted || strings.Contains(m.Value, "UrlPass777") {
				t.Errorf("$_HOSTENDPOINT$ provenance mismatch: %+v", m)
			}
			if m := byTok["$_HOSTNO_SUCH_VAR$"]; m.Source != "unresolved" || m.Value != "" {
				t.Errorf("$_HOSTNO_SUCH_VAR$ provenance mismatch: %+v", m)
			}
			if _, hasEsc := byTok["$$5"]; hasEsc {
				t.Errorf("escaped $$5 should not appear in macros provenance")
			}

			// Also verify output scrubbing scrubs secrets even if echoed verbatim by a plugin.
			res := buildCheckTestResponse(plan, domain.ObjectHost, domain.CheckResult{
				ExitCode:   2,
				Output:     "CRITICAL auth failed for User2TopSecret55 with HostApiToken999 and ArgSecretPass42",
				LongOutput: "detail: SnmpCommSecret88 Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdef123456",
			})
			for _, sec := range []string{"User2TopSecret55", "HostApiToken999", "ArgSecretPass42", "SnmpCommSecret88", "eyJhbGciOiJIUzI1NiJ9"} {
				if strings.Contains(res.Output, sec) || strings.Contains(res.LongOutput, sec) {
					t.Errorf("buildCheckTestResponse leaked %q in output=%q long=%q", sec, res.Output, res.LongOutput)
				}
			}
		})
	}
}

func TestCheckDiagPure_TokenizeBeforeExpandNoShellInjection(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	host := &domain.Host{
		Name:         "app-01",
		Address:      "10.0.0.1",
		Alias:        "app; rm -rf /; $(whoami) `id`",
		CheckCommand: `check_msg!--injected "foo" | cat /etc/passwd`,
	}
	cmds := map[string]*domain.Command{
		"check_msg": {
			Name:        "check_msg",
			CommandLine: "builtin://check_dummy 0 $HOSTALIAS$ $ARG1$",
		},
	}
	plan, err := buildCheckDiagPlan(checkDiagInput{
		Host:     host,
		Commands: cmds,
		Now:      now,
		IsAdmin:  true,
	})
	if err != nil {
		t.Fatalf("buildCheckDiagPlan: %v", err)
	}
	// Exactly 4 argv slots: no splitting occurred inside expanded macros!
	if len(plan.ExecArgv) != 4 {
		t.Fatalf("expected exactly 4 argv slots (tokenize-before-expand), got %d: %q", len(plan.ExecArgv), plan.ExecArgv)
	}
	if plan.ExecArgv[2] != "app; rm -rf /; $(whoami) `id`" {
		t.Fatalf("unexpected argv[2]: %q", plan.ExecArgv[2])
	}
	if plan.ExecArgv[3] != `--injected "foo" | cat /etc/passwd` {
		t.Fatalf("unexpected argv[3]: %q", plan.ExecArgv[3])
	}
}

func TestCheckDiagPure_CheckAndMacroModulations(t *testing.T) {
	tp := timeperiod.NewEvaluator([]domain.TimePeriod{
		{
			Name: "daytime",
			Weekdays: map[time.Weekday][]domain.TimeRange{
				time.Saturday: {{StartMin: 9 * 60, EndMin: 18 * 60}},
			},
		},
	})
	// 2027-01-02 is a Saturday.
	inside := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	outside := time.Date(2027, 1, 2, 22, 0, 0, 0, time.UTC)

	host := &domain.Host{
		Name:             "web-mod",
		Address:          "10.0.0.8",
		CheckCommand:     "cmd_normal",
		CheckInterval:    5 * time.Minute,
		RetryInterval:    1 * time.Minute,
		MaxCheckAttempts: 3,
		CheckModulations: []string{"fast_day"},
		MacroModulations: []string{"day_threshold"},
		CustomVars:       map[string]string{"_WARN": "80"},
	}
	cmds := map[string]*domain.Command{
		"cmd_normal": {Name: "cmd_normal", CommandLine: "builtin://check_http -H $HOSTADDRESS$ -w $_HOSTWARN$"},
		"cmd_fast":   {Name: "cmd_fast", CommandLine: "builtin://check_http -H $HOSTADDRESS$ -w $_HOSTWARN$ -S"},
	}
	checkMods := map[string]*domain.CheckModulation{
		"fast_day": {
			Name:             "fast_day",
			CheckCommand:     "cmd_fast",
			CheckPeriod:      "daytime",
			CheckInterval:    1 * time.Minute,
			RetryInterval:    15 * time.Second,
			MaxCheckAttempts: 5,
		},
	}
	macroMods := map[string]*domain.MacroModulation{
		"day_threshold": {
			Name:             "day_threshold",
			ModulationPeriod: "daytime",
			Macros:           map[string]string{"_WARN": "50"},
		},
	}

	planIn, err := buildCheckDiagPlan(checkDiagInput{
		Host: host, Commands: cmds, CheckMods: checkMods, MacroMods: macroMods, TimePeriods: tp, Now: inside, IsAdmin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if planIn.Inspect.CommandName != "cmd_fast" || planIn.Inspect.CheckInterval != "1m0s" ||
		planIn.Inspect.RetryInterval != "15s" || planIn.Inspect.MaxCheckAttempts != 5 {
		t.Fatalf("expected active CheckModulation applied, got %+v", planIn.Inspect)
	}
	if !slices.ContainsFunc(planIn.Inspect.Macros, func(m CheckMacroResolution) bool {
		return m.Token == "$_HOSTWARN$" && m.Source == "macro_modulation" && m.Value == "50"
	}) {
		t.Fatalf("expected macro_modulation provenance for $_HOSTWARN$, got %+v", planIn.Inspect.Macros)
	}

	planOut, err := buildCheckDiagPlan(checkDiagInput{
		Host: host, Commands: cmds, CheckMods: checkMods, MacroMods: macroMods, TimePeriods: tp, Now: outside, IsAdmin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if planOut.Inspect.CommandName != "cmd_normal" || planOut.Inspect.CheckInterval != "5m0s" {
		t.Fatalf("expected base config outside modulation period, got %+v", planOut.Inspect)
	}
	if !slices.ContainsFunc(planOut.Inspect.Macros, func(m CheckMacroResolution) bool {
		return m.Token == "$_HOSTWARN$" && m.Source == "host_custom_var" && m.Value == "80"
	}) {
		t.Fatalf("expected base custom var outside modulation period, got %+v", planOut.Inspect.Macros)
	}
}

func TestCheckDiagPure_PerfdataNagiosRanges(t *testing.T) {
	raw := `'load 1m'=0.42;2.0;5.0;0; latency=120ms;100;500;0;5000 cpu=97%;80;95;0;100 ` +
		`free=8%;20:;10:;0;100 drift=15;@10:20;@12:18 temp=5C;~:0;~:10 missing=U`
	got := ParseCheckPerfdata(raw)
	want := map[string]string{
		"load 1m": "ok",
		"latency": "warning",
		"cpu":     "critical",
		"free":    "critical",
		"drift":   "critical",
		"temp":    "warning",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d metrics (%+v), want %d", len(got), got, len(want))
	}
	for _, m := range got {
		if wantStatus, ok := want[m.Label]; !ok || m.Status != wantStatus {
			t.Errorf("metric %q status = %q, want %q (full: %+v)", m.Label, m.Status, wantStatus, m)
		}
	}

	if empty := ParseCheckPerfdata(""); empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty slice for empty perfdata, got %#v", empty)
	}
}

func TestCheckDiagPure_TimeoutClampingAndValidation(t *testing.T) {
	if d := clampCheckTestTimeout(0, 0); d != 10*time.Second {
		t.Fatalf("default timeout = %v, want 10s", d)
	}
	if d := clampCheckTestTimeout(0, 60*time.Second); d != 15*time.Second {
		t.Fatalf("clamped obj timeout = %v, want 15s", d)
	}
	if d := clampCheckTestTimeout(5, 30*time.Second); d != 5*time.Second {
		t.Fatalf("explicit timeout = %v, want 5s", d)
	}
	if d := clampCheckTestTimeout(999, 5*time.Second); d != 15*time.Second {
		t.Fatalf("clamped explicit timeout = %v, want 15s", d)
	}
	if msg := validateCheckTargetInput("", "", ""); msg == "" {
		t.Fatal("expected error for empty host_name")
	}
	if msg := validateCheckTargetInput("web\n01", "", ""); msg == "" {
		t.Fatal("expected error for newline in host_name")
	}
	if msg := validateCheckTargetInput("web-01", "", strings.Repeat("a", maxCheckCommandOverrideLen+1)); msg == "" {
		t.Fatal("expected error for oversized command_override")
	}
}

func FuzzCheckDiagPure_PerfdataAndMacroScan(f *testing.F) {
	f.Add("rta=14.2ms;100;500;0; 'load 1m'=0.5;2;5")
	f.Add("builtin://check_http -H $HOSTADDRESS$ --password $USER2$ -a $_HOSTAPI_TOKEN$ $$literal")
	f.Add("$ARG1$ $HOSTSTATE:other-host$ $UNTERMINATED")
	f.Fuzz(func(t *testing.T, input string) {
		_ = ParseCheckPerfdata(input)
		spans := scanMacroSpans(input)
		for _, sp := range spans {
			_ = isSecretMacro(sp.token)
			_ = parseArgMacroIndex(sp.token)
		}
	})
}

type stubDiagOnDemand struct {
	hosts map[string]*domain.Host
}

func (s stubDiagOnDemand) LookupHost(name string) (*domain.Host, *domain.HostStatus) {
	return s.hosts[name], nil
}

func (s stubDiagOnDemand) LookupService(_, _ string) (*domain.Service, *domain.ServiceStatus) {
	return nil, nil
}

func TestCheckDiagPure_SecretLeakRegressions(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	hostA := &domain.Host{
		Name:         "priv-a",
		Address:      "10.10.0.1",
		CheckCommand: "check_tcp_port!443!HostASavedArg44",
		Notes:        "token=$_HOSTAPI_TOKEN$ user=$USER2$",
		ActionURL:    "https://ops.internal/run?k=$USER2$&tok=$_HOSTAPI_TOKEN$",
		CustomVars: map[string]string{
			"_API_TOKEN": "HostAApiToken77",
			"_CUSTOMCMD": "check_foo!CustomBangSecret88",
		},
	}
	hostB := &domain.Host{
		Name:         "priv-b",
		Address:      "10.10.0.2",
		CheckCommand: "check_tcp_port!443!SavedArgSecret55",
		Notes:        "db=$_HOSTDB_PASSWORD$",
		CustomVars: map[string]string{
			"_DB_PASSWORD": "HostBDbPassword66",
		},
	}
	onDemand := stubDiagOnDemand{
		hosts: map[string]*domain.Host{
			"priv-a": hostA,
			"priv-b": hostB,
		},
	}
	userMacros := map[string]string{
		"$USER1$": "builtin://",
		"$USER2$": "SuperSecretUserMacro99",
	}

	cases := []struct {
		name      string
		override  string
		forbid    []string
		wantToken string
	}{
		{
			name:      "HOSTNOTES referencing _HOSTAPI_TOKEN and USER2",
			override:  "builtin://check_dummy 0 $HOSTNOTES$",
			forbid:    []string{"HostAApiToken77", "SuperSecretUserMacro99"},
			wantToken: "$HOSTNOTES$",
		},
		{
			name:      "on-demand HOSTCHECKCOMMAND leaks bang args",
			override:  "builtin://check_dummy 0 $HOSTCHECKCOMMAND:priv-b$",
			forbid:    []string{"SavedArgSecret55"},
			wantToken: "$HOSTCHECKCOMMAND:priv-b$",
		},
		{
			name:      "adjacent malformed macro token FOO + on-demand secret custom var",
			override:  "builtin://check_dummy 0 $FOO$_HOSTDB_PASSWORD:priv-b$",
			forbid:    []string{"HostBDbPassword66"},
			wantToken: "$_HOSTDB_PASSWORD:priv-b$",
		},
		{
			name:      "USER2 via HOSTACTIONURL and custom var holding check_foo!secret",
			override:  "builtin://check_dummy 0 $HOSTACTIONURL$ $_HOSTCUSTOMCMD$",
			forbid:    []string{"SuperSecretUserMacro99", "HostAApiToken77", "CustomBangSecret88"},
			wantToken: "$HOSTACTIONURL$",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := buildCheckDiagPlan(checkDiagInput{
				Host:            hostA,
				CommandOverride: tc.override,
				UserMacros:      userMacros,
				OnDemand:        onDemand,
				Now:             now,
				IsAdmin:         false, // delegated config editor
			})
			if err != nil {
				t.Fatalf("buildCheckDiagPlan: %v", err)
			}
			var buf strings.Builder
			buf.WriteString(plan.Inspect.CommandLineRedacted)
			buf.WriteByte(' ')
			buf.WriteString(strings.Join(plan.Inspect.ResolvedArgvRedacted, " "))
			var sawToken bool
			for _, m := range plan.Inspect.Macros {
				buf.WriteByte(' ')
				buf.WriteString(m.Value)
				if m.Token == tc.wantToken {
					sawToken = true
					if !m.Redacted {
						t.Errorf("expected macro %q to be marked redacted=true, got %+v", tc.wantToken, m)
					}
				}
			}
			if !sawToken {
				t.Errorf("expected macro provenance to contain %q, got %+v", tc.wantToken, plan.Inspect.Macros)
			}
			combined := buf.String()
			for _, secret := range tc.forbid {
				if strings.Contains(combined, secret) {
					t.Errorf("leaked secret %q in inspect output: %s (macros=%+v)", secret, combined, plan.Inspect.Macros)
				}
			}
		})
	}
}

func TestCheckDiagPure_RuntimeChecksStateBPRulePortsPerfdataAndNetguard(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	t.Run("M7 live runtime active/passive checks flags override static config", func(t *testing.T) {
		hostCfg := &domain.Host{
			Name:                 "web-01",
			Address:              "10.0.0.1",
			CheckCommand:         "builtin://check_dummy 0 ok",
			ActiveChecksEnabled:  true,
			PassiveChecksEnabled: true,
		}
		hostStatus := &domain.HostStatus{
			Name:                 "web-01",
			ActiveChecksEnabled:  false,
			PassiveChecksEnabled: false,
		}
		plan, err := buildCheckDiagPlan(checkDiagInput{
			Host:       hostCfg,
			HostStatus: hostStatus,
			Now:        now,
			IsAdmin:    true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if plan.Inspect.ActiveChecksEnabled || plan.Inspect.PassiveChecksEnabled {
			t.Fatalf("expected runtime false flags to override static true config, got active=%v passive=%v",
				plan.Inspect.ActiveChecksEnabled, plan.Inspect.PassiveChecksEnabled)
		}

		svcCfg := &domain.Service{
			HostName:             "web-01",
			Description:          "HTTP",
			CheckCommand:         "builtin://check_dummy 0 ok",
			ActiveChecksEnabled:  true,
			PassiveChecksEnabled: false,
		}
		svcStatus := &domain.ServiceStatus{
			HostName:             "web-01",
			Description:          "HTTP",
			ActiveChecksEnabled:  false,
			PassiveChecksEnabled: true,
		}
		svcPlan, err := buildCheckDiagPlan(checkDiagInput{
			Host:          hostCfg,
			HostStatus:    hostStatus,
			Service:       svcCfg,
			ServiceStatus: svcStatus,
			Now:           now,
			IsAdmin:       true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if svcPlan.Inspect.ActiveChecksEnabled || !svcPlan.Inspect.PassiveChecksEnabled {
			t.Fatalf("expected service runtime flags active=false passive=true, got active=%v passive=%v",
				svcPlan.Inspect.ActiveChecksEnabled, svcPlan.Inspect.PassiveChecksEnabled)
		}
	})

	t.Run("LOW numeric -p port flags preserved while non-port passwords redacted", func(t *testing.T) {
		cmds := map[string]*domain.Command{
			"check_tcp_port": {
				Name:        "check_tcp_port",
				CommandLine: "builtin://check_tcp -H $HOSTADDRESS$ -p $ARG1$",
			},
			"check_tcp_lit": {
				Name:        "check_tcp_lit",
				CommandLine: "builtin://check_tcp -H $HOSTADDRESS$ -p 8080 -p443 --password $ARG1$",
			},
			"check_db_pass": {
				Name:        "check_db_pass",
				CommandLine: "builtin://check_mysql -H $HOSTADDRESS$ -p $ARG1$",
			},
		}
		host := &domain.Host{Name: "web-01", Address: "10.0.0.1"}

		// Numeric port 443 via $ARG1$ must NOT be redacted.
		pPort, err := buildCheckDiagPlan(checkDiagInput{
			Host: host, CommandOverride: "check_tcp_port!443", Commands: cmds, Now: now, IsAdmin: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(pPort.Inspect.ResolvedArgvRedacted, []string{"builtin://check_tcp", "-H", "10.0.0.1", "-p", "443"}) {
			t.Fatalf("numeric port arg was redacted: %v", pPort.Inspect.ResolvedArgvRedacted)
		}
		if !slices.ContainsFunc(pPort.Inspect.Macros, func(m CheckMacroResolution) bool {
			return m.Token == "$ARG1$" && m.Value == "443" && !m.Redacted
		}) {
			t.Fatalf("expected numeric $ARG1$ port not redacted in macros: %+v", pPort.Inspect.Macros)
		}

		// Literal -p 8080 and -p443 preserved in both CommandLineRedacted and ResolvedArgvRedacted, while --password is redacted.
		pLit, err := buildCheckDiagPlan(checkDiagInput{
			Host: host, CommandOverride: "check_tcp_lit!SuperSecretPw99", Commands: cmds, Now: now, IsAdmin: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(pLit.Inspect.CommandLineRedacted, "-p 8080") || !strings.Contains(pLit.Inspect.CommandLineRedacted, "-p443") {
			t.Fatalf("expected numeric -p ports preserved in CommandLineRedacted, got %q", pLit.Inspect.CommandLineRedacted)
		}
		if !slices.Equal(pLit.Inspect.ResolvedArgvRedacted, []string{"builtin://check_tcp", "-H", "10.0.0.1", "-p", "8080", "-p443", "--password", "[REDACTED]"}) {
			t.Fatalf("unexpected resolved argv for literal ports: %v", pLit.Inspect.ResolvedArgvRedacted)
		}

		// Non-port value after -p (and out-of-range port 70000) MUST still be redacted.
		for _, badVal := range []string{"DbSecretPass88", "70000"} {
			pSec, err := buildCheckDiagPlan(checkDiagInput{
				Host: host, CommandOverride: "check_db_pass!" + badVal, Commands: cmds, Now: now, IsAdmin: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.Join(pSec.Inspect.ResolvedArgvRedacted, " "), badVal) {
				t.Fatalf("non-port -p value %q was not redacted: %v", badVal, pSec.Inspect.ResolvedArgvRedacted)
			}
		}
	})

	t.Run("LOW bp_rule service without check_command reports bp_rule indicator", func(t *testing.T) {
		svc := &domain.Service{
			HostName:    "app-cluster",
			Description: "Checkout SLA",
			BPRule:      "web-01,HTTP & db-01,Postgres",
			Realm:       "prod",
		}
		plan, err := buildCheckDiagPlan(checkDiagInput{
			Host:    &domain.Host{Name: "app-cluster", Realm: "prod"},
			Service: svc,
			Now:     now,
			IsAdmin: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if plan.Inspect.CommandName != "bp_rule" {
			t.Fatalf("expected command_name=bp_rule, got %q", plan.Inspect.CommandName)
		}
		if plan.Inspect.CommandLineRedacted != "bp_rule: web-01,HTTP & db-01,Postgres" {
			t.Fatalf("unexpected bp_rule command_line_redacted: %q", plan.Inspect.CommandLineRedacted)
		}
		if plan.Inspect.IsBuiltin || plan.Inspect.CanTestBuiltin {
			t.Fatalf("bp_rule must not be testable as builtin: %+v", plan.Inspect)
		}
	})

	t.Run("LOW perfdata label secret scrubbing and M5 netguard policy detection", func(t *testing.T) {
		plan := checkDiagPlan{
			Inspect: CheckInspectResponse{
				CommandName:          "check_tcp",
				BuiltinPlugin:        "check_tcp",
				ResolvedArgvRedacted: []string{"builtin://check_tcp", "-H", "10.0.0.5", "-p", "443"},
			},
			SecretValues: []string{"SuperSecretUserMacro99"},
		}

		// Perfdata label containing secret must be scrubbed.
		perfRes := buildCheckTestResponse(plan, domain.ObjectService, domain.CheckResult{
			ExitCode:    0,
			Output:      "OK",
			PerfdataRaw: `'tok_SuperSecretUserMacro99'=12ms;50;100`,
		})
		if len(perfRes.Perfdata) != 1 || strings.Contains(perfRes.Perfdata[0].Label, "SuperSecretUserMacro99") || !strings.Contains(perfRes.Perfdata[0].Label, "[REDACTED]") {
			t.Fatalf("perfdata label leaked secret: %+v", perfRes.Perfdata)
		}

		// Netguard blocked host probe must report BLOCKED + blocked_by_policy=true, not DOWN.
		blockedRes := buildCheckTestResponse(plan, domain.ObjectHost, domain.CheckResult{
			ExitCode: 2,
			Output:   "TCP CRITICAL - 10.0.0.5:443 unreachable: " + netguard.ErrBlockedAddress.Error() + ": private address 10.0.0.5",
		})
		if !blockedRes.BlockedByPolicy || blockedRes.State != "BLOCKED" || blockedRes.OK {
			t.Fatalf("expected blocked_by_policy=true state=BLOCKED ok=false, got %+v", blockedRes)
		}
		if !strings.Contains(blockedRes.Output, "FUSHINBAN_DISCOVERY_ALLOWED_CIDRS") || !strings.Contains(blockedRes.Output, "netguard:") {
			t.Fatalf("expected FUSHINBAN_DISCOVERY_ALLOWED_CIDRS + netguard detail in output, got %q", blockedRes.Output)
		}
	})

	t.Run("LOW unknown command error never echoes bang args or inline flags", func(t *testing.T) {
		for _, spec := range []string{
			"missing_cmd!SecretBangArg1!SecretBangArg2",
			"missing_cmd --password InlineSecretPass99",
		} {
			_, err := buildCheckDiagPlan(checkDiagInput{
				Host:            &domain.Host{Name: "web-01"},
				CommandOverride: spec,
				Now:             now,
				IsAdmin:         false,
			})
			if err == nil {
				t.Fatalf("expected error for %q", spec)
			}
			for _, leak := range []string{"SecretBangArg1", "SecretBangArg2", "InlineSecretPass99"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("unknown command error leaked %q: %v", leak, err)
				}
			}
		}
	})
}
