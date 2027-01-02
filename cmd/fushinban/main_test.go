// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/api"
	"github.com/cepalle/fushinban/internal/daemon/broker"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/nsca"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestRun_VersionAndHelpAndUnknownAndStrayArgs(t *testing.T) {
	// 1. version subcommand
	var stdout, stderr bytes.Buffer
	if err := run([]string{"version"}, &stdout, &stderr); err != nil {
		t.Fatalf("version failed: %v", err)
	}
	want := "fushinban " + version + "\n"
	if stdout.String() != want {
		t.Fatalf("version output = %q, want %q", stdout.String(), want)
	}

	// Verify version is a mutable package var (ldflags -X main.version=... compatible).
	origVer := version
	version = "2.9.9-test"
	defer func() { version = origVer }()
	stdout.Reset()
	if err := run([]string{"version"}, &stdout, &stderr); err != nil {
		t.Fatalf("version after injection failed: %v", err)
	}
	if stdout.String() != "fushinban 2.9.9-test\n" {
		t.Fatalf("injected version output = %q", stdout.String())
	}

	// 2. missing subcommand -> usageError
	stdout.Reset()
	stderr.Reset()
	err := run(nil, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected error for missing subcommand")
	}
	var uErr usageError
	if !errors.As(err, &uErr) {
		t.Fatalf("expected usageError for missing subcommand, got %T: %v", err, err)
	}

	// 3. unknown subcommand -> usageError + usage text
	stdout.Reset()
	stderr.Reset()
	err = run([]string{"does-not-exist"}, &stdout, &stderr)
	if err == nil || !errors.As(err, &uErr) {
		t.Fatalf("expected usageError for unknown subcommand, got %v", err)
	}
	if !strings.Contains(stderr.String(), "unknown subcommand") {
		t.Fatalf("expected unknown subcommand message in stderr, got %q", stderr.String())
	}

	// 4. help / -h / --help exit cleanly with nil error
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {"broker", "-h"}, {"arbiter", "--help"}, {"all-in-one", "-h"}} {
		stdout.Reset()
		stderr.Reset()
		if err := run(args, &stdout, &stderr); err != nil {
			t.Fatalf("run(%v) returned unexpected error: %v", args, err)
		}
		if stdout.Len() == 0 && stderr.Len() == 0 {
			t.Fatalf("run(%v) produced no help output", args)
		}
	}

	// 5. Stray positional args rejected across non-positional subcommands
	strayCases := [][]string{
		{"version", "stray"},
		{"help", "stray"},
		{"check-config", "stray"},
		{"migrate-config", "stray"},
		{"import-legacy-data", "stray"},
		{"discover", "stray"},
		{"migrate", "stray"},
		{"packs", "list", "stray"},
		{"all-in-one", "stray"},
		{"arbiter", "stray"},
		{"scheduler", "stray"},
		{"poller", "stray"},
		{"reactionner", "stray"},
		{"receiver", "stray"},
		{"broker", "stray"},
	}
	for _, tc := range strayCases {
		stdout.Reset()
		stderr.Reset()
		err := run(tc, &stdout, &stderr)
		if err == nil {
			t.Fatalf("run(%v): expected error for stray positional arg, got nil", tc)
		}
		if !errors.As(err, &uErr) {
			t.Fatalf("run(%v): expected usageError, got %T: %v", tc, err, err)
		}
		if !strings.Contains(err.Error(), "unexpected positional") {
			t.Fatalf("run(%v): expected 'unexpected positional' in error, got %q", tc, err.Error())
		}
	}
}

func TestRun_CheckConfigValidAndInvalid(t *testing.T) {
	// Valid config directory.
	validDir := t.TempDir()
	validCfg := `
define timeperiod {
	timeperiod_name 24x7
	alias           Always
	monday          00:00-24:00
}
define command {
	command_name check_ok
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name          web-01
	address            10.0.0.1
	check_command      check_ok
	check_period       24x7
	max_check_attempts 3
}
`
	if err := os.WriteFile(filepath.Join(validDir, "main.cfg"), []byte(validCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := run([]string{"check-config", "--config-dir", validDir}, &stdout, &stderr); err != nil {
		t.Fatalf("check-config on valid dir failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "Configuration OK") || !strings.Contains(stdout.String(), "hosts=1") || !strings.Contains(stdout.String(), "timeperiods=1") {
		t.Fatalf("unexpected check-config output (expected hosts=1 and timeperiods=1):\n%s", stdout.String())
	}

	// Invalid config directory (host references missing check_command).
	invalidDir := t.TempDir()
	invalidCfg := `
define host {
	host_name     broken-host
	address       10.0.0.2
	check_command does_not_exist
}
`
	if err := os.WriteFile(filepath.Join(invalidDir, "broken.cfg"), []byte(invalidCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"check-config", "--config-dir", invalidDir}, &stdout, &stderr); err == nil {
		t.Fatalf("expected check-config to fail on invalid config, stdout:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "ERROR") {
		t.Fatalf("expected ERROR line in check-config stdout, got:\n%s", stdout.String())
	}
}

func TestRun_PacksListInstallHelpAndFlagParsing(t *testing.T) {
	var stdout, stderr bytes.Buffer

	// 1. packs list shows built-in monitoring packs
	if err := run([]string{"packs", "list"}, &stdout, &stderr); err != nil {
		t.Fatalf("packs list failed: %v", err)
	}
	out := stdout.String()
	for _, want := range []string{"NAME", "linux", "http", "postgresql"} {
		if !strings.Contains(out, want) {
			t.Fatalf("packs list output missing %q:\n%s", want, out)
		}
	}

	// 2. packs install -h / --help works cleanly (exit 0 / nil err) and prints usage
	for _, args := range [][]string{
		{"packs", "-h"},
		{"packs", "install", "-h"},
		{"packs", "install", "--help"},
		{"packs", "install", "linux", "-h"},
	} {
		stdout.Reset()
		stderr.Reset()
		if err := run(args, &stdout, &stderr); err != nil {
			t.Fatalf("run(%v) failed: %v", args, err)
		}
		if !strings.Contains(stderr.String(), "Usage:") {
			t.Fatalf("run(%v) expected Usage in stderr, got %q", args, stderr.String())
		}
	}

	// 3. Install supports BOTH `<name> --config-dir <dir>` AND `--config-dir <dir> <name>`
	makeBaseCfgDir := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		base := `
define timeperiod {
	timeperiod_name 24x7
	alias           Always
	sunday          00:00-24:00
	monday          00:00-24:00
	tuesday         00:00-24:00
	wednesday       00:00-24:00
	thursday        00:00-24:00
	friday          00:00-24:00
	saturday        00:00-24:00
}
define contactgroup {
	contactgroup_name ops
	alias             Ops
}
define host {
	name                   generic-host
	register               0
	check_period           24x7
	notification_period    24x7
	contact_groups         ops
	max_check_attempts     3
}
define service {
	name                   generic-service
	register               0
	check_period           24x7
	notification_period    24x7
	contact_groups         ops
	max_check_attempts     3
}
`
		if err := os.WriteFile(filepath.Join(dir, "base.cfg"), []byte(base), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	dir1 := makeBaseCfgDir(t)
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"packs", "install", "linux", "--config-dir", dir1}, &stdout, &stderr); err != nil {
		t.Fatalf("packs install <name> --config-dir failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir1, "packs", "pack-linux.cfg")); err != nil {
		t.Fatalf("expected pack-linux.cfg installed: %v", err)
	}

	dir2 := makeBaseCfgDir(t)
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"packs", "install", "--config-dir", dir2, "linux"}, &stdout, &stderr); err != nil {
		t.Fatalf("packs install --config-dir <name> failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, "packs", "pack-linux.cfg")); err != nil {
		t.Fatalf("expected pack-linux.cfg installed in dir2: %v", err)
	}

	// 4. Stray extra positional arg on packs install rejected
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"packs", "install", "linux", "--config-dir", dir2, "extra-arg"}, &stdout, &stderr); err == nil {
		t.Fatal("expected error for extra positional arg on packs install")
	}

	// 5. Custom --packs-dir overlay works in both packs list and packs install
	customPacksDir := t.TempDir()
	customPackPath := filepath.Join(customPacksDir, "custom-app")
	if err := os.MkdirAll(customPackPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customPackPath, "pack.json"), []byte(`{
		"name": "custom-app",
		"version": "1.2.3",
		"category": "custom",
		"tags": ["app"],
		"description": "Custom test overlay pack"
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customPackPath, "commands.cfg"), []byte(`
define command {
	command_name check_custom_app
	command_line builtin://check_dummy 0 CustomOK
}
`), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"packs", "list", "--packs-dir", customPacksDir}, &stdout, &stderr); err != nil {
		t.Fatalf("packs list --packs-dir failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "custom-app") || !strings.Contains(stdout.String(), "linux") {
		t.Fatalf("expected both custom-app and built-in linux in overlay list:\n%s", stdout.String())
	}

	dir3 := makeBaseCfgDir(t)
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"packs", "install", "--packs-dir", customPacksDir, "--config-dir", dir3, "custom-app"}, &stdout, &stderr); err != nil {
		t.Fatalf("packs install custom overlay failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir3, "packs", "pack-custom-app.cfg")); err != nil {
		t.Fatalf("expected pack-custom-app.cfg installed: %v", err)
	}

	// 6. M7: packs install routes through reg.Install (checks shinken.cfg cfg_dir=packs and collisions).
	dirNoInclude := makeBaseCfgDir(t)
	if err := os.WriteFile(filepath.Join(dirNoInclude, "shinken.cfg"), []byte("cfg_file=base.cfg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"packs", "install", "--config-dir", dirNoInclude, "linux"}, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "cfg_dir=packs") {
		t.Fatalf("expected shinken.cfg cfg_dir=packs error from reg.Install, got: %v", err)
	}

	dirCollision := makeBaseCfgDir(t)
	if err := os.WriteFile(filepath.Join(dirCollision, "existing.cfg"), []byte("define command {\n\tcommand_name check_custom_app\n\tcommand_line builtin://check_dummy 0 Dup\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"packs", "install", "--packs-dir", customPacksDir, "--config-dir", dirCollision, "custom-app"}, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("expected collision error from reg.Install, got: %v", err)
	}
}

func TestFailFast_MissingOrWeakJWTSecret(t *testing.T) {
	t.Setenv("FUSHINBAN_JWT_SECRET", "")
	t.Setenv("FUSHINBAN_DEV_MODE", "false")
	t.Setenv("FUSHINBAN_RPC_TOKEN", "strong-rpc-token-for-test")

	for _, sub := range []string{"all-in-one", "broker"} {
		var stdout, stderr bytes.Buffer
		err := run([]string{sub}, &stdout, &stderr)
		if err == nil {
			t.Fatalf("%s: expected fail-fast error on empty FUSHINBAN_JWT_SECRET when --dev-mode=false", sub)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "jwt secret") {
			t.Fatalf("%s: expected JWT secret error, got: %v", sub, err)
		}

		// Short (<32 byte) JWT secret also rejected in production mode.
		stdout.Reset()
		stderr.Reset()
		err = run([]string{sub, "--jwt-secret", "too-short-secret"}, &stdout, &stderr)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "jwt secret") {
			t.Fatalf("%s: expected fail-fast error on short JWT secret, got: %v", sub, err)
		}

		// Hardcoded weak secret rejected EVEN with --dev-mode=true.
		stdout.Reset()
		stderr.Reset()
		err = run([]string{sub, "--dev-mode", "--jwt-secret", "shinken-go-dev-secret-change-in-production"}, &stdout, &stderr)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "jwt secret") {
			t.Fatalf("%s: expected fail-fast error on hardcoded weak JWT secret even in dev mode, got: %v", sub, err)
		}
	}
}

func TestFailFast_EmptyRPCTokenOnNonLoopback(t *testing.T) {
	t.Setenv("FUSHINBAN_RPC_TOKEN", "")
	t.Setenv("FUSHINBAN_RPC_ROLE_TOKENS", "")
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_RPC", "false")
	t.Setenv("FUSHINBAN_DEV_MODE", "false")
	t.Setenv("FUSHINBAN_RPC_TLS_CA", "")
	t.Setenv("FUSHINBAN_JWT_SECRET", strings.Repeat("s", 32))

	// CLI fail-fast on 0.0.0.0 across all standalone network daemons.
	for _, sub := range []string{"arbiter", "scheduler", "poller", "reactionner", "receiver", "broker"} {
		var stdout, stderr bytes.Buffer
		err := run([]string{sub, "--listen", "0.0.0.0:17777"}, &stdout, &stderr)
		if err == nil {
			t.Fatalf("%s: expected fail-fast error on 0.0.0.0 with empty FUSHINBAN_RPC_TOKEN", sub)
		}
		if !strings.Contains(err.Error(), "FUSHINBAN_RPC_TOKEN") {
			t.Fatalf("%s: expected FUSHINBAN_RPC_TOKEN guidance in error, got: %v", sub, err)
		}
	}

	// Unit matrix for validateRPCSecurity.
	cases := []struct {
		name             string
		addr             string
		token            string
		tlsCfg           rpc.TLSConfig
		allowInsecureRPC bool
		devMode          bool
		wantErr          bool
	}{
		{name: "wildcard_empty_rejected", addr: ":7770", wantErr: true},
		{name: "ipv4_any_empty_rejected", addr: "0.0.0.0:7770", wantErr: true},
		{name: "ipv6_any_empty_rejected", addr: "[::]:7770", wantErr: true},
		{name: "lan_ip_empty_rejected", addr: "10.0.0.5:7770", wantErr: true},
		{name: "loopback_ipv4_allowed", addr: "127.0.0.1:7770", wantErr: false},
		{name: "loopback_ipv6_allowed", addr: "[::1]:7770", wantErr: false},
		{name: "localhost_allowed", addr: "localhost:7770", wantErr: false},
		{name: "token_provided_allowed", addr: "0.0.0.0:7770", token: "secret-tok", wantErr: false},
		{name: "mtls_ca_provided_allowed", addr: "0.0.0.0:7770", tlsCfg: rpc.TLSConfig{CAFile: "/ca.pem"}, wantErr: false},
		{name: "allow_insecure_flag_allowed", addr: "0.0.0.0:7770", allowInsecureRPC: true, wantErr: false},
		{name: "dev_mode_flag_allowed", addr: "0.0.0.0:7770", devMode: true, wantErr: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateRPCSecurity(tc.addr, tc.token, tc.tlsCfg, tc.allowInsecureRPC, tc.devMode, nil)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestParseRoleTokensAndAuthOptions(t *testing.T) {
	// Empty / whitespace returns nil, nil.
	if got, err := rpc.ParseRoleTokens("   "); err != nil || got != nil {
		t.Fatalf("rpc.ParseRoleTokens(empty) = (%v, %v), want (nil, nil)", got, err)
	}

	// Valid multi-role parsing normalizes case and whitespace.
	toks, err := rpc.ParseRoleTokens(" Arbiter=tok-arb , scheduler=tok-sched, poller=tok-poll, , reactionner=tok-react, broker=tok-brk, receiver=tok-recv ")
	if err != nil {
		t.Fatalf("rpc.ParseRoleTokens valid failed: %v", err)
	}
	if len(toks) != 6 || toks["arbiter"] != "tok-arb" || toks["scheduler"] != "tok-sched" || toks["receiver"] != "tok-recv" {
		t.Fatalf("unexpected parsed role tokens: %v", toks)
	}
	if got := rpc.TokenForRole(toks, "scheduler", "fallback"); got != "tok-sched" {
		t.Fatalf("TokenForRole(scheduler) = %q, want tok-sched", got)
	}
	if got := rpc.TokenForRole(nil, "scheduler", "fallback"); got != "fallback" {
		t.Fatalf("TokenForRole(nil) = %q, want fallback", got)
	}

	// Invalid cases fail closed.
	badInputs := []struct {
		name string
		raw  string
	}{
		{"missing_equals", "arbiter-token"},
		{"empty_role", "=tok"},
		{"empty_token", "arbiter="},
		{"whitespace_token", "arbiter=   "},
		{"unknown_role", "admin=tok"},
		{"duplicate_role", "arbiter=one,ARBITER=two"},
	}
	for _, tc := range badInputs {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := rpc.ParseRoleTokens(tc.raw); err == nil {
				t.Fatalf("rpc.ParseRoleTokens(%q) succeeded with %v, want error", tc.raw, got)
			}
		})
	}

	// rpcSecurityFlags populates RequireMTLS, AllowLoopback, AllowInsecure, RoleTokens and permits non-loopback with role tokens.
	t.Setenv("FUSHINBAN_RPC_ROLE_TOKENS", "arbiter=tok-arb,scheduler=tok-sched")
	t.Setenv("FUSHINBAN_RPC_ALLOW_LOOPBACK", "false")
	fs := newFlagSet("test-rpc-sec", &bytes.Buffer{})
	rpcSec := addRPCSecurityFlags(fs)
	if err := fs.Parse([]string{"--allow-insecure-rpc"}); err != nil {
		t.Fatal(err)
	}
	authOpts, serverTLS, err := rpcSec.prepare("0.0.0.0:7770", nil)
	if err != nil {
		t.Fatalf("rpcSec.prepare with role tokens failed: %v", err)
	}
	if serverTLS != nil || !authOpts.AllowInsecure || authOpts.AllowLoopback || authOpts.RequireMTLS || len(authOpts.RoleTokens) != 2 {
		t.Fatalf("unexpected authOpts=%+v serverTLS=%v", authOpts, serverTLS)
	}

	// Setting CAFile sets RequireMTLS=true inside buildAuthOptions.
	rpcSec.TLS.CAFile = "/etc/fushinban/ca.pem"
	mtlsOpts, err := rpcSec.buildAuthOptions()
	if err != nil || !mtlsOpts.RequireMTLS {
		t.Fatalf("expected RequireMTLS=true when CAFile is set, got opts=%+v err=%v", mtlsOpts, err)
	}

	// CLI rejects malformed --rpc-role-tokens across daemons.
	var stdout, stderr bytes.Buffer
	err = run([]string{"scheduler", "--listen", "127.0.0.1:0", "--rpc-role-tokens", "bogus=secret"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "rpc-role-tokens") {
		t.Fatalf("expected --rpc-role-tokens error, got: %v", err)
	}
}

func TestFailClosed_LivestatusNonLoopback(t *testing.T) {
	t.Setenv("FUSHINBAN_LIVESTATUS_ALLOWED_CIDRS", "")
	t.Setenv("FUSHINBAN_LIVESTATUS_TLS_CERT", "")
	t.Setenv("FUSHINBAN_LIVESTATUS_TLS_KEY", "")
	t.Setenv("FUSHINBAN_LIVESTATUS_TLS_CA", "")
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_LIVESTATUS", "false")
	t.Setenv("FUSHINBAN_LIVESTATUS_ROLE", "")

	// Rejected non-loopback addresses without CIDRs, mTLS CA, or explicit allow-insecure flag.
	for _, addr := range []string{"0.0.0.0:6557", ":6557", "[::]:6557", "10.0.0.5:6557"} {
		ls := &livestatusFlags{Addr: addr}
		if _, _, err := ls.prepare(); err == nil || !strings.Contains(err.Error(), "FUSHINBAN_ALLOW_INSECURE_LIVESTATUS") {
			t.Fatalf("addr %q: expected fail-closed livestatus error, got %v", addr, err)
		}
	}

	// Loopback and disabled addresses allowed without CIDRs/CA.
	for _, addr := range []string{"", "127.0.0.1:6557", "[::1]:6557", "localhost:6557"} {
		ls := &livestatusFlags{Addr: addr}
		if _, _, err := ls.prepare(); err != nil {
			t.Fatalf("addr %q: unexpected error: %v", addr, err)
		}
	}

	// Non-loopback allowed when AllowedCIDRs is set.
	if cidrs, _, err := (&livestatusFlags{Addr: "0.0.0.0:6557", AllowedCIDRs: "10.0.0.0/8"}).prepare(); err != nil || len(cidrs) != 1 {
		t.Fatalf("expected non-loopback allowed with CIDR list, got cidrs=%v err=%v", cidrs, err)
	}

	// Clients may only send commands or read secrets when something tells them apart.
	for _, ls := range []livestatusFlags{
		{Addr: "0.0.0.0:6557", Role: "operator", AllowInsecureLivestatus: true},
		{Addr: "127.0.0.1:6557", Role: "root"},
	} {
		if _, _, err := ls.prepare(); err == nil || !strings.Contains(err.Error(), "livestatus-role") {
			t.Fatalf("%+v: got %v", ls, err)
		}
	}
	for _, ls := range []livestatusFlags{
		{Addr: "0.0.0.0:6557", Role: " Operator", AllowedCIDRs: "10.0.0.0/8"},
		{Addr: "127.0.0.1:6557", Role: "admin"},
	} {
		if _, _, err := ls.prepare(); err != nil {
			t.Fatalf("%+v: %v", ls, err)
		}
	}

	// Non-loopback allowed when AllowInsecureLivestatus is explicitly enabled.
	if _, _, err := (&livestatusFlags{Addr: "0.0.0.0:6557", AllowInsecureLivestatus: true}).prepare(); err != nil {
		t.Fatalf("expected non-loopback allowed with AllowInsecureLivestatus=true, got %v", err)
	}

	// Non-loopback allowed when mTLS CA + cert/key are configured.
	certPath, keyPath := writeSelfSignedTestCert(t)
	if _, tlsCfg, err := (&livestatusFlags{
		Addr:    "0.0.0.0:6557",
		TLSCert: certPath,
		TLSKey:  keyPath,
		TLSCA:   certPath,
	}).prepare(); err != nil || tlsCfg == nil {
		t.Fatalf("expected non-loopback allowed with mTLS CA, got tlsCfg=%v err=%v", tlsCfg, err)
	}

	// Env var FUSHINBAN_ALLOW_INSECURE_LIVESTATUS parsed by addLivestatusFlags.
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_LIVESTATUS", "true")
	lsFS := newFlagSet("test-ls-env", &bytes.Buffer{})
	lsEnv := addLivestatusFlags(lsFS)
	if err := lsFS.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if !lsEnv.AllowInsecureLivestatus {
		t.Fatal("expected FUSHINBAN_ALLOW_INSECURE_LIVESTATUS=true to be parsed")
	}

	// End-to-end broker CLI rejects non-loopback --livestatus-addr without allowlist/CA/allow-insecure.
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_LIVESTATUS", "false")
	t.Setenv("FUSHINBAN_JWT_SECRET", strings.Repeat("j", 32))
	var stdout, stderr bytes.Buffer
	err := run([]string{"broker", "--dev-mode", "--listen", "127.0.0.1:0", "--livestatus-addr", "0.0.0.0:6557"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "FUSHINBAN_ALLOW_INSECURE_LIVESTATUS") {
		t.Fatalf("broker CLI expected fail-closed livestatus error, got: %v", err)
	}
}

func writeSelfSignedTestCert(t *testing.T) (certPath, keyPath string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "fushinban-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath = filepath.Join(dir, "tls.crt")
	keyPath = filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestAddRetentionFlags_AllEnvVarsAndDefaults(t *testing.T) {
	// 1. All 6 retention day env vars + interval explicitly set.
	t.Setenv("FUSHINBAN_RETENTION_PERFDATA_DAYS", "14")
	t.Setenv("FUSHINBAN_RETENTION_ROLLUP_DAYS", "180")
	t.Setenv("FUSHINBAN_RETENTION_HISTORY_DAYS", "60")
	t.Setenv("FUSHINBAN_RETENTION_NOTIFICATION_DAYS", "45")
	t.Setenv("FUSHINBAN_RETENTION_AUDIT_DAYS", "730")
	t.Setenv("FUSHINBAN_RETENTION_COMMENTS_DAYS", "30")
	t.Setenv("FUSHINBAN_RETENTION_INTERVAL", "30m")

	fs := newFlagSet("test-ret", &bytes.Buffer{})
	ret := addRetentionFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	pol := ret.Policy()
	if pol.PerfdataDays != 14 || pol.HourlyRollupDays != 180 || pol.HistoryDays != 60 || pol.NotificationDays != 45 || pol.AuditDays != 730 || pol.CommentsDays != 30 {
		t.Fatalf("unexpected retention policy: %+v", pol)
	}
	if ret.Interval != 30*time.Minute {
		t.Fatalf("retention interval = %v, want 30m", ret.Interval)
	}

	// 2. When FUSHINBAN_RETENTION_NOTIFICATION_DAYS is unset, NotificationDays defaults to HistoryDays
	//    and CommentsDays defaults to 90.
	t.Setenv("FUSHINBAN_RETENTION_NOTIFICATION_DAYS", "")
	t.Setenv("FUSHINBAN_RETENTION_HISTORY_DAYS", "120")
	t.Setenv("FUSHINBAN_RETENTION_COMMENTS_DAYS", "")

	fs2 := newFlagSet("test-ret-default-notif", &bytes.Buffer{})
	ret2 := addRetentionFlags(fs2)
	if err := fs2.Parse(nil); err != nil {
		t.Fatal(err)
	}
	pol2 := ret2.Policy()
	if pol2.NotificationDays != 120 || pol2.CommentsDays != 90 {
		t.Fatalf("unexpected fallback policy: %+v (want NotificationDays=120, CommentsDays=90)", pol2)
	}
}

func TestAddAPIFlags_EnvVarsAndValidation(t *testing.T) {
	t.Setenv("FUSHINBAN_API_ADDR", "127.0.0.1:9090")
	t.Setenv("FUSHINBAN_CORS_ORIGINS", "https://ui.example.com, https://ops.example.com")
	t.Setenv("FUSHINBAN_TRUSTED_PROXIES", "10.0.0.0/8, 192.168.1.10")
	t.Setenv("FUSHINBAN_DEV_MODE", "true")
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_RPC", "true")
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_COOKIES", "false")
	t.Setenv("FUSHINBAN_METRICS_TOKEN", "prom-secret")
	t.Setenv("FUSHINBAN_PROTECT_METRICS", "true")
	t.Setenv("FUSHINBAN_JWT_SECRET", strings.Repeat("k", 32))
	t.Setenv("FUSHINBAN_ADMIN_USER", "superadmin")
	t.Setenv("FUSHINBAN_ADMIN_PASSWORD", "supersecret-password")
	t.Setenv("FUSHINBAN_MAX_SSE_PER_USER", "8")
	t.Setenv("FUSHINBAN_MAX_SSE_GLOBAL", "512")
	t.Setenv("FUSHINBAN_MAX_CONCURRENT_SCANS", "4")
	t.Setenv("FUSHINBAN_DISCOVERY_ALLOWED_CIDRS", "10.10.0.0/16")
	t.Setenv("FUSHINBAN_OIDC_ALLOWED_CIDRS", "10.20.0.0/16,192.168.10.5")
	t.Setenv("FUSHINBAN_OIDC_ISSUER_URL", "https://idp.example.com")
	t.Setenv("FUSHINBAN_OIDC_CLIENT_ID", "fushinban-web")
	t.Setenv("FUSHINBAN_OIDC_CLIENT_SECRET", "oidc-secret")
	t.Setenv("FUSHINBAN_OIDC_REDIRECT_URL", "https://ui.example.com/api/v1/auth/oidc/callback")
	t.Setenv("FUSHINBAN_OIDC_ADMIN_GROUPS", "sre,platform")
	t.Setenv("FUSHINBAN_OIDC_OPERATOR_GROUPS", "ops")
	t.Setenv("FUSHINBAN_OIDC_DEFAULT_ROLE", "viewer")
	t.Setenv("FUSHINBAN_OIDC_DISPLAY_NAME", "Corp SSO")

	fs := newFlagSet("test-api", &bytes.Buffer{})
	rpcSec, cfg := addRPCAndAPIFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}

	if cfg.Addr != "127.0.0.1:9090" {
		t.Fatalf("Addr = %q", cfg.Addr)
	}
	if origins := splitCSV(cfg.CORSOrigins); len(origins) != 2 || origins[0] != "https://ui.example.com" || origins[1] != "https://ops.example.com" {
		t.Fatalf("CORSOrigins = %v", origins)
	}
	if cfg.MaxSSEPerUser != 8 || cfg.MaxSSEGlobal != 512 || cfg.MaxConcurrentScans != 4 {
		t.Fatalf("unexpected tuning limits: sseUser=%d sseGlobal=%d scans=%d", cfg.MaxSSEPerUser, cfg.MaxSSEGlobal, cfg.MaxConcurrentScans)
	}
	// DevMode auto-enables AllowInsecureCookies even when FUSHINBAN_ALLOW_INSECURE_COOKIES=false.
	if !cfg.effectiveAllowInsecureCookies() || !rpcSec.DevMode || !rpcSec.AllowInsecureRPC {
		t.Fatal("expected shared DevMode/AllowInsecureRPC and effectiveAllowInsecureCookies=true")
	}
	if rpcSec.MetricsToken != "prom-secret" || cfg.effectiveMetricsToken() != "prom-secret" || !cfg.ProtectMetrics {
		t.Fatalf("unexpected metrics settings: rpcToken=%q apiToken=%q protect=%v", rpcSec.MetricsToken, cfg.effectiveMetricsToken(), cfg.ProtectMetrics)
	}

	proxies, apiTLS, _, err := cfg.validateAndPrepare(nil)
	if err != nil {
		t.Fatalf("validateAndPrepare failed: %v", err)
	}
	if len(proxies) != 2 || apiTLS != nil {
		t.Fatalf("unexpected proxies=%v apiTLS=%v", proxies, apiTLS)
	}
	oidc := cfg.oidcConfig()
	if !oidc.Enabled() || oidc.DisplayName != "Corp SSO" || len(oidc.AdminGroups) != 2 || !oidc.AllowInsecureCookies || len(oidc.AllowedCIDRs) != 2 {
		t.Fatalf("unexpected OIDC config: %+v", oidc)
	}

	// Invalid CIDR in --trusted-proxies fails fast.
	cfg.TrustedProxies = "not-a-cidr"
	if _, _, _, err := cfg.validateAndPrepare(nil); err == nil {
		t.Fatal("expected error for invalid trusted proxy CIDR")
	}
	cfg.TrustedProxies = "10.0.0.0/8"

	// Invalid CIDR in --discovery-allowed-cidrs fails closed.
	cfg.DiscoveryAllowedCIDRs = "bad-discovery-cidr"
	if _, _, _, err := cfg.validateAndPrepare(nil); err == nil || !strings.Contains(err.Error(), "discovery-allowed-cidrs") {
		t.Fatalf("expected fail-closed error for invalid discovery CIDR, got: %v", err)
	}
	cfg.DiscoveryAllowedCIDRs = "10.10.0.0/16"

	// Invalid CIDR in --oidc-allowed-cidrs fails closed.
	cfg.OIDCAllowedCIDRs = "bad-oidc-cidr"
	if _, _, _, err := cfg.validateAndPrepare(nil); err == nil || !strings.Contains(err.Error(), "oidc-allowed-cidrs") {
		t.Fatalf("expected fail-closed error for invalid OIDC CIDR, got: %v", err)
	}
	cfg.OIDCAllowedCIDRs = ""

	// Negative tuning limits fail closed.
	cfg.MaxSSEPerUser = -1
	if _, _, _, err := cfg.validateAndPrepare(nil); err == nil {
		t.Fatal("expected error for negative --max-sse-per-user")
	}
	cfg.MaxSSEPerUser = 0
	cfg.MaxSSEGlobal = -1
	if _, _, _, err := cfg.validateAndPrepare(nil); err == nil {
		t.Fatal("expected error for negative --max-sse-global")
	}
	cfg.MaxSSEGlobal = 0
	cfg.MaxConcurrentScans = -1
	if _, _, _, err := cfg.validateAndPrepare(nil); err == nil {
		t.Fatal("expected error for negative --max-concurrent-scans")
	}
}

func TestAddLivestatusNSCAAndDBFlags(t *testing.T) {
	// Default livestatus addr is loopback 127.0.0.1:6557.
	t.Setenv("FUSHINBAN_LIVESTATUS_ALLOWED_CIDRS", "127.0.0.1/32,10.20.0.0/16")
	fs := newFlagSet("test-ls", &bytes.Buffer{})
	ls := addLivestatusFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if ls.Addr != "127.0.0.1:6557" {
		t.Fatalf("default livestatus addr = %q, want 127.0.0.1:6557", ls.Addr)
	}
	cidrs, tlsCfg, err := ls.prepare()
	if err != nil || len(cidrs) != 2 || tlsCfg != nil {
		t.Fatalf("livestatus prepare failed: cidrs=%v tls=%v err=%v", cidrs, tlsCfg, err)
	}

	// Mismatched NSCA TLS cert without key fails closed; default addr is loopback 127.0.0.1:5667.
	t.Setenv("FUSHINBAN_NSCA_ADDR", "")
	nscaFS := newFlagSet("test-nsca", &bytes.Buffer{})
	nscaCfg := addNSCAFlags(nscaFS)
	if err := nscaFS.Parse([]string{"--nsca-tls-cert", "/tmp/only-cert.pem"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nscaCfg.prepareTLS(); err == nil {
		t.Fatal("expected error when only --nsca-tls-cert is provided without --nsca-tls-key")
	}

	nscaDefaultFS := newFlagSet("test-nsca-default", &bytes.Buffer{})
	os.Unsetenv("FUSHINBAN_NSCA_ADDR")
	nscaDef := addNSCAFlags(nscaDefaultFS)
	if err := nscaDefaultFS.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if nscaDef.Addr != nsca.DefaultListenAddr {
		t.Fatalf("default nsca addr = %q, want %q", nscaDef.Addr, nsca.DefaultListenAddr)
	}

	// DB auto-migrate default respects caller default and FUSHINBAN_AUTO_MIGRATE override,
	// plus pool sizing / PgBouncer transaction pool flags and role defaults.
	dbFS1 := newFlagSet("test-db-arbiter", &bytes.Buffer{})
	dbArb := addDBFlags(dbFS1, false)
	_ = dbFS1.Parse(nil)
	if dbArb.AutoMigrate {
		t.Fatal("expected Arbiter AutoMigrate default false")
	}
	arbOpts, err := dbArb.openOptions(dbRoleArbiter, true)
	if err != nil || arbOpts.MaxConns != 4 || arbOpts.MinConns != 1 || arbOpts.ManagePartitions == nil || *arbOpts.ManagePartitions || !arbOpts.DisableOutputCodec || arbOpts.PgBouncerTransactionPool {
		t.Fatalf("unexpected Arbiter DB options: %+v err=%v", arbOpts, err)
	}
	schedOpts, err := dbArb.openOptions(dbRoleScheduler, true)
	if err != nil || schedOpts.MaxConns != 6 || schedOpts.MinConns != 1 || schedOpts.ManagePartitions == nil || *schedOpts.ManagePartitions {
		t.Fatalf("unexpected Scheduler DB options: %+v err=%v", schedOpts, err)
	}
	brkOpts, err := dbArb.openOptions(dbRoleBroker, false)
	if err != nil || brkOpts.MaxConns != 16 || brkOpts.MinConns != 4 || brkOpts.ManagePartitions == nil || !*brkOpts.ManagePartitions {
		t.Fatalf("unexpected Broker DB options: %+v err=%v", brkOpts, err)
	}
	aioOpts, err := dbArb.openOptions(dbRoleAllInOne, false)
	if err != nil || aioOpts.MaxConns != 0 || aioOpts.MinConns != 0 || aioOpts.ManagePartitions == nil || !*aioOpts.ManagePartitions {
		t.Fatalf("unexpected AllInOne DB options: %+v err=%v", aioOpts, err)
	}

	t.Setenv("FUSHINBAN_AUTO_MIGRATE", "true")
	t.Setenv("FUSHINBAN_DB_MAX_CONNS", "12")
	t.Setenv("FUSHINBAN_DB_MIN_CONNS", "3")
	t.Setenv("FUSHINBAN_DB_PGBOUNCER_TX_POOL", "true")
	dbFS2 := newFlagSet("test-db-arbiter-env", &bytes.Buffer{})
	dbArbEnv := addDBFlags(dbFS2, false)
	_ = dbFS2.Parse(nil)
	if !dbArbEnv.AutoMigrate || dbArbEnv.MaxConns != 12 || dbArbEnv.MinConns != 3 || !dbArbEnv.PgBouncerTransactionPool {
		t.Fatalf("unexpected env-overridden dbFlags: %+v", dbArbEnv)
	}
	customOpts, err := dbArbEnv.openOptions(dbRoleArbiter, true)
	if err != nil || customOpts.MaxConns != 12 || customOpts.MinConns != 3 || !customOpts.PgBouncerTransactionPool {
		t.Fatalf("unexpected env-overridden openOptions: %+v err=%v", customOpts, err)
	}

	// MinConns clamps to MaxConns when role default MinConns exceeds explicit MaxConns.
	clampedOpts, err := (&dbFlags{MaxConns: 2}).openOptions(dbRoleBroker, false)
	if err != nil || clampedOpts.MaxConns != 2 || clampedOpts.MinConns != 2 {
		t.Fatalf("expected MinConns clamped to 2, got %+v err=%v", clampedOpts, err)
	}
	if _, err := (&dbFlags{MaxConns: -1}).openOptions(dbRoleArbiter, true); err == nil {
		t.Fatal("expected error for negative --db-max-conns")
	}
	if _, err := (&dbFlags{MinConns: -1}).openOptions(dbRoleArbiter, true); err == nil {
		t.Fatal("expected error for negative --db-min-conns")
	}
}

func TestBuildLogger_JSONAndTextAndLevels(t *testing.T) {
	// JSON format at debug level emits structured JSON including debug records.
	var jsonBuf bytes.Buffer
	jsonLog, err := buildLogger("json", "debug", &jsonBuf)
	if err != nil {
		t.Fatalf("buildLogger(json, debug) failed: %v", err)
	}
	jsonLog.Debug("hello json", "k", "v")
	var parsed map[string]any
	if err := json.Unmarshal(jsonBuf.Bytes(), &parsed); err != nil {
		t.Fatalf("expected valid JSON log line, got %q: %v", jsonBuf.String(), err)
	}
	if parsed["msg"] != "hello json" || parsed["level"] != "DEBUG" || parsed["k"] != "v" {
		t.Fatalf("unexpected JSON log payload: %+v", parsed)
	}

	// Text format at warn level drops info logs and writes key=value text for warn.
	var textBuf bytes.Buffer
	textLog, err := buildLogger("text", "warn", &textBuf)
	if err != nil {
		t.Fatalf("buildLogger(text, warn) failed: %v", err)
	}
	textLog.Info("should be filtered")
	if textBuf.Len() != 0 {
		t.Fatalf("expected info message filtered at warn level, got %q", textBuf.String())
	}
	textLog.Warn("warning visible", "code", 42)
	if !strings.Contains(textBuf.String(), "level=WARN") || !strings.Contains(textBuf.String(), "code=42") {
		t.Fatalf("unexpected text log output: %q", textBuf.String())
	}

	// Invalid format and level rejected cleanly.
	if _, err := buildLogger("xml", "info", &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for invalid log format")
	}
	if _, err := buildLogger("text", "verbose", &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for invalid log level")
	}

	// Global --log-format/--log-level before subcommand and per-subcommand override both validate.
	var stdout, stderr bytes.Buffer
	if err := run([]string{"--log-format", "invalid-fmt", "arbiter", "--listen", "127.0.0.1:0"}, &stdout, &stderr); err == nil {
		t.Fatal("expected invalid global --log-format to fail")
	}
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"arbiter", "--log-level", "invalid-lvl", "--listen", "127.0.0.1:0"}, &stdout, &stderr); err == nil {
		t.Fatal("expected invalid subcommand --log-level to fail")
	}
}

func TestFailClosed_PartialRPCAndAPITLSConfig(t *testing.T) {
	// Partial RPC TLS (only CA without cert/key) must fail closed.
	if _, err := prepareServerTLS(rpc.TLSConfig{CAFile: "/nonexistent/ca.pem"}); err == nil {
		t.Fatal("expected prepareServerTLS to fail closed when CAFile set without CertFile/KeyFile")
	}
	// Partial API TLS (only cert without key) must fail closed.
	if _, err := prepareOptionalServerTLS("/nonexistent/cert.pem", "", "", "api"); err == nil {
		t.Fatal("expected prepareOptionalServerTLS to fail closed when only cert is set")
	}
	// Missing cert/key files on disk must fail closed before binding listeners.
	if _, err := prepareOptionalServerTLS("/nonexistent/cert.pem", "/nonexistent/key.pem", "", "api"); err == nil {
		t.Fatal("expected prepareOptionalServerTLS to fail closed for nonexistent files")
	}

	// H22: HTTP RPC server TLS uses VerifyClientCertIfGiven (for kubelet HTTPS health probes),
	// whereas raw TCP optional TLS (Livestatus/NSCA) uses RequireAndVerifyClientCert when CA is set.
	certPath, keyPath := writeSelfSignedTestCert(t)
	rpcTLS, err := prepareServerTLS(rpc.TLSConfig{CertFile: certPath, KeyFile: keyPath, CAFile: certPath})
	if err != nil {
		t.Fatalf("prepareServerTLS mTLS failed: %v", err)
	}
	if rpcTLS.ClientAuth != tls.VerifyClientCertIfGiven {
		t.Fatalf("prepareServerTLS ClientAuth = %v, want VerifyClientCertIfGiven", rpcTLS.ClientAuth)
	}
	tcpMTLS, err := prepareOptionalServerTLS(certPath, keyPath, certPath, "livestatus")
	if err != nil {
		t.Fatalf("prepareOptionalServerTLS mTLS failed: %v", err)
	}
	if tcpMTLS.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatalf("prepareOptionalServerTLS mTLS ClientAuth = %v, want RequireAndVerifyClientCert", tcpMTLS.ClientAuth)
	}
	apiOnlyTLS, err := prepareOptionalServerTLS(certPath, keyPath, "", "api")
	if err != nil {
		t.Fatalf("prepareOptionalServerTLS server-only failed: %v", err)
	}
	if apiOnlyTLS.ClientAuth != tls.NoClientCert {
		t.Fatalf("prepareOptionalServerTLS server-only ClientAuth = %v, want NoClientCert", apiOnlyTLS.ClientAuth)
	}
}

func TestArbiterFlags_EnvFallbacks(t *testing.T) {
	t.Setenv("FUSHINBAN_HEARTBEAT_INTERVAL", "7s")
	t.Setenv("FUSHINBAN_MAX_MISSED", "5")
	t.Setenv("FUSHINBAN_LEASE_TTL", "12s")
	t.Setenv("FUSHINBAN_FAILOVER_DRAIN_DELAY", "500ms")
	t.Setenv("FUSHINBAN_READ_ONLY_CONFIG", "true")
	t.Setenv("FUSHINBAN_RPC_TOKEN", "arbiter-token")
	t.Setenv("FUSHINBAN_RPC_TLS_CA", "/nonexistent/ca.pem")

	// Verify runArbiter parses all new flags/env vars cleanly and fails closed on invalid TLS (proving parse succeeded).
	var stdout, stderr bytes.Buffer
	err := run([]string{"arbiter", "--listen", "0.0.0.0:17779"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected fail-closed TLS error")
	}
	if !strings.Contains(err.Error(), "rpc tls") {
		t.Fatalf("expected rpc tls fail-closed error, got: %v", err)
	}
	if envDuration("FUSHINBAN_HEARTBEAT_INTERVAL", 3*time.Second) != 7*time.Second {
		t.Fatal("FUSHINBAN_HEARTBEAT_INTERVAL fallback not read")
	}
	if envDuration("FUSHINBAN_LEASE_TTL", 0) != 12*time.Second {
		t.Fatal("FUSHINBAN_LEASE_TTL fallback not read")
	}
	if envDuration("FUSHINBAN_FAILOVER_DRAIN_DELAY", 0) != 500*time.Millisecond {
		t.Fatal("FUSHINBAN_FAILOVER_DRAIN_DELAY fallback not read")
	}
	if envInt("FUSHINBAN_MAX_MISSED", 3) != 5 {
		t.Fatal("FUSHINBAN_MAX_MISSED fallback not read")
	}
	if !envBool("FUSHINBAN_READ_ONLY_CONFIG", false) {
		t.Fatal("FUSHINBAN_READ_ONLY_CONFIG fallback not read")
	}

	// C4: --peer-arbiter flag is deleted and spare arbiter without --database-url fails fast.
	t.Setenv("FUSHINBAN_RPC_TLS_CA", "")
	t.Setenv("FUSHINBAN_DATABASE_URL", "")
	stdout.Reset()
	stderr.Reset()
	var uErr usageError
	if err := run([]string{"arbiter", "--listen", "127.0.0.1:0", "--peer-arbiter", "http://arbiter:7770"}, &stdout, &stderr); err == nil || !errors.As(err, &uErr) {
		t.Fatalf("expected usageError for removed --peer-arbiter flag, got %T: %v", err, err)
	}
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"arbiter", "--listen", "127.0.0.1:0", "--spare"}, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), "--database-url") {
		t.Fatalf("expected fail-fast --database-url error for arbiter --spare, got: %v", err)
	}
}

func TestDaemonNewTuningFlagsParseWithoutConflict(t *testing.T) {
	cases := [][]string{
		{"arbiter", "--listen", "127.0.0.1:0", "--db-max-conns", "4", "--db-min-conns", "1", "--db-pgbouncer-tx-pool", "--rpc-role-tokens", "arbiter=tok-a", "--log-format", "invalid"},
		{"scheduler", "--listen", "127.0.0.1:0", "--heartbeat-lease-ttl", "10s", "--database-url", "", "--db-max-conns", "6", "--db-min-conns", "1", "--db-pgbouncer-tx-pool", "--rpc-role-tokens", "arbiter=tok-a", "--log-format", "invalid"},
		{"poller", "--listen", "127.0.0.1:0", "--drain-timeout", "3s", "--allow-loopback-probes", "--credentials-dir", t.TempDir(), "--rpc-role-tokens", "scheduler=tok-s", "--log-format", "invalid"},
		{"reactionner", "--listen", "127.0.0.1:0", "--drain-timeout", "4s", "--rpc-role-tokens", "scheduler=tok-s", "--log-format", "invalid"},
		{"receiver", "--listen", "127.0.0.1:0", "--rpc-role-tokens", "arbiter=tok-a", "--log-format", "invalid"},
		{"broker", "--listen", "127.0.0.1:0", "--modules", "audit-log,json-file", "--json-file-path", filepath.Join(t.TempDir(), "broks.jsonl"), "--module-config", "audit-log.mode=compact", "--ingest-lease-ttl", "8s", "--db-max-conns", "16", "--db-min-conns", "4", "--db-pgbouncer-tx-pool", "--retention-comments-days", "45", "--max-sse-per-user", "4", "--max-sse-global", "100", "--max-concurrent-scans", "2", "--oidc-allowed-cidrs", "10.0.0.0/8", "--rpc-role-tokens", "arbiter=tok-a", "--dev-mode", "--log-format", "invalid"},
		{"all-in-one", "--modules", "audit-log,json-file", "--json-file-path", filepath.Join(t.TempDir(), "aio.jsonl"), "--read-only-config", "--allow-loopback-probes", "--credentials-dir", t.TempDir(), "--db-max-conns", "10", "--db-min-conns", "2", "--db-pgbouncer-tx-pool", "--retention-comments-days", "45", "--max-sse-per-user", "4", "--max-sse-global", "100", "--max-concurrent-scans", "2", "--oidc-allowed-cidrs", "10.0.0.0/8", "--rpc-role-tokens", "arbiter=tok-a", "--dev-mode", "--log-format", "invalid"},
	}
	for _, args := range cases {
		var stdout, stderr bytes.Buffer
		err := run(args, &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), "invalid log format") {
			t.Fatalf("run(%v): expected flag parse to succeed and fail at buildLogger, got: %v", args, err)
		}
	}
}

func TestBrokerModuleFlagsParseAndInitJSONFile(t *testing.T) {
	// 1. Env CSV + CLI override + --json-file-path shortcut.
	outPath := filepath.Join(t.TempDir(), "events.jsonl")
	cfg := &brokerModuleFlags{
		ModulesRaw:   "audit-log, json-file",
		ConfigsEnv:   "json-file.path=/old.jsonl,custom.flag=envval",
		ConfigsCLI:   multiStringFlag{"custom.flag=clival"},
		JSONFilePath: outPath,
	}
	enabled, configs, err := cfg.parse()
	if err != nil {
		t.Fatalf("parse CSV: %v", err)
	}
	if len(enabled) != 2 || enabled[0] != "audit-log" || enabled[1] != "json-file" {
		t.Fatalf("unexpected enabled modules: %v", enabled)
	}
	if configs["json-file"]["path"] != outPath || configs["custom"]["flag"] != "clival" {
		t.Fatalf("unexpected parsed configs: %+v", configs)
	}

	// 2. Env JSON object.
	cfgJSON := &brokerModuleFlags{
		ModulesRaw: "json-file",
		ConfigsEnv: `{"json-file":{"path":"` + strings.ReplaceAll(outPath, `\`, `\\`) + `"}}`,
	}
	_, configsJSON, err := cfgJSON.parse()
	if err != nil {
		t.Fatalf("parse JSON: %v", err)
	}
	if configsJSON["json-file"]["path"] != outPath {
		t.Fatalf("unexpected JSON config: %+v", configsJSON)
	}

	// 3. Invalid entries rejected.
	for _, bad := range []brokerModuleFlags{
		{ConfigsEnv: "missingequals"},
		{ConfigsEnv: "missingdot=val"},
		{ConfigsEnv: ".empty=val"},
		{ConfigsEnv: "mod.=val"},
		{ConfigsEnv: "{not-json"},
		{ConfigsCLI: multiStringFlag{"bad"}},
	} {
		if _, _, err := bad.parse(); err == nil {
			t.Fatalf("expected parse error for %+v", bad)
		}
	}

	// 4. End-to-end Broker init with parsed config cleanly activates json-file module.
	brk, err := broker.New(broker.Options{
		Name:              "brk-mod-test",
		Store:             memory.New(),
		RetentionInterval: -1,
		EnabledModules:    enabled,
		ModuleConfigs:     configs,
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	defer brk.CloseModules()
	gotMods := brk.Modules()
	if len(gotMods) != 2 || gotMods[0] != "audit-log" || gotMods[1] != "json-file" {
		t.Fatalf("expected [audit-log json-file] initialized, got %v", gotMods)
	}
}

func TestNewHTTPServer_Timeouts(t *testing.T) {
	h := http.NewServeMux()
	sseSrv := newHTTPServer(":8090", h, nil)
	if sseSrv.ReadHeaderTimeout != 5*time.Second || sseSrv.ReadTimeout != 30*time.Second ||
		sseSrv.IdleTimeout != 90*time.Second || sseSrv.MaxHeaderBytes != 1<<20 || sseSrv.WriteTimeout != 0 {
		t.Fatalf("unexpected SSE server timeouts: %+v", sseSrv)
	}

	rpcSrv := newHTTPServer(":7770", h, nil)
	if rpcSrv.ReadHeaderTimeout != 5*time.Second || rpcSrv.ReadTimeout != 30*time.Second ||
		rpcSrv.IdleTimeout != 90*time.Second || rpcSrv.MaxHeaderBytes != 1<<20 || rpcSrv.WriteTimeout != 0 {
		t.Fatalf("unexpected RPC server timeouts: %+v", rpcSrv)
	}
}

func TestShutdownServersConcurrentlyAndOrderedLifecycle(t *testing.T) {
	// 1. Two servers with stalled requests shut down concurrently in ~1*timeout (not 2*timeout).
	blockCh := make(chan struct{})
	defer close(blockCh)

	started := make(chan struct{}, 2)
	makeStalledServer := func() (*http.Server, net.Listener) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := newHTTPServer(ln.Addr().String(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			started <- struct{}{}
			select {
			case <-blockCh:
			case <-r.Context().Done():
			}
		}), nil)
		go func() { _ = srv.Serve(ln) }()
		return srv, ln
	}

	s1, l1 := makeStalledServer()
	s2, l2 := makeStalledServer()

	// Open one in-flight request against each server so Shutdown blocks until timeout fallback Close().
	go func() { _, _ = http.Get("http://" + l1.Addr().String()) }()
	go func() { _, _ = http.Get("http://" + l2.Addr().String()) }()
	<-started
	<-started

	t0 := time.Now()
	shutdownServersConcurrently(context.Background(), 150*time.Millisecond, s1, s2)
	elapsed := time.Since(t0)
	if elapsed >= 280*time.Millisecond {
		t.Fatalf("expected concurrent shutdown in ~150ms, took %v (sequential starvation?)", elapsed)
	}

	// 2. runOrderedLifecycle runs preShutdownDrain strictly BEFORE stopping listeners,
	//    and stops listeners strictly BEFORE cancelling daemonCtx.
	var (
		mu     sync.Mutex
		events []string
	)
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := newHTTPServer(ln.Addr().String(), mux, nil)
	ctx, cancel := context.WithCancel(context.Background())

	auxStarted := make(chan struct{})
	daemonStarted := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- runOrderedLifecycle(
			ctx,
			[]managedHTTPServer{{srv: srv, ln: ln}},
			[]managedAuxListener{{
				run: func(auxCtx context.Context) error {
					close(auxStarted)
					<-auxCtx.Done()
					record("aux_stopped")
					return nil
				},
			}},
			func(daemonCtx context.Context) error {
				close(daemonStarted)
				<-daemonCtx.Done()
				record("daemon_stopped")
				return nil
			},
			func(drainCtx context.Context) {
				req, reqErr := http.NewRequestWithContext(drainCtx, http.MethodGet, "http://"+ln.Addr().String()+"/ping", nil)
				if reqErr != nil {
					t.Errorf("build pre-shutdown ping request: %v", reqErr)
					return
				}
				resp, doErr := http.DefaultClient.Do(req)
				if doErr != nil {
					t.Errorf("expected HTTP server still reachable during preShutdownDrain, got: %v", doErr)
					return
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("expected 200 OK during preShutdownDrain, got %d", resp.StatusCode)
				}
				record("pre_shutdown_drain")
			},
			time.Second,
		)
	}()

	<-auxStarted
	<-daemonStarted
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("runOrderedLifecycle returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 3 || events[0] != "pre_shutdown_drain" || events[1] != "aux_stopped" || events[2] != "daemon_stopped" {
		t.Fatalf("expected ordered shutdown [pre_shutdown_drain aux_stopped daemon_stopped], got %v", events)
	}
}

func TestHelmEnvVarsExistInGoSource(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	templatesDir := filepath.Join(repoRoot, "deploy", "helm", "fushinban", "templates")
	entries, err := os.ReadDir(templatesDir)
	if err != nil {
		t.Fatalf("read helm templates dir %s: %v", templatesDir, err)
	}

	// Extract every `name: FUSHINBAN_*` env var across all Helm YAML/template files.
	envRe := regexp.MustCompile(`(?m)^\s*-?\s*name:\s*(FUSHINBAN_[A-Z0-9_]+)\b`)
	helmEnvs := make(map[string][]string)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != ".yaml" && ext != ".yml" && ext != ".tpl" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(templatesDir, e.Name()))
		if err != nil {
			t.Fatalf("read template %s: %v", e.Name(), err)
		}
		for _, m := range envRe.FindAllStringSubmatch(string(raw), -1) {
			name := m[1]
			helmEnvs[name] = append(helmEnvs[name], e.Name())
		}
	}
	if len(helmEnvs) < 20 {
		t.Fatalf("expected >=20 FUSHINBAN_* env vars in Helm templates, found only %d: %v", len(helmEnvs), helmEnvs)
	}

	// Collect all non-test Go source code in cmd/fushinban/ and internal/.
	var goCorpus strings.Builder
	for _, rel := range []string{"cmd/fushinban", "internal"} {
		root := filepath.Join(repoRoot, rel)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			b, readErr := os.ReadFile(p)
			if readErr != nil {
				return readErr
			}
			goCorpus.Write(b)
			goCorpus.WriteByte('\n')
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	corpus := goCorpus.String()

	required := []string{
		"FUSHINBAN_TRUSTED_PROXIES",
		"FUSHINBAN_ALLOW_INSECURE_COOKIES",
		"FUSHINBAN_METRICS_TOKEN",
		"FUSHINBAN_PROTECT_METRICS",
		"FUSHINBAN_DISCOVERY_ALLOWED_CIDRS",
		"FUSHINBAN_OIDC_ALLOWED_CIDRS",
		"FUSHINBAN_DATABASE_URL",
	}
	for _, req := range required {
		if !strings.Contains(corpus, `"`+req+`"`) {
			t.Fatalf("required env var %q missing from non-test Go source", req)
		}
	}

	var missing []string
	for envName := range helmEnvs {
		if !strings.Contains(corpus, `"`+envName+`"`) {
			missing = append(missing, envName+" (from "+strings.Join(helmEnvs[envName], ",")+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("Helm templates reference FUSHINBAN_* env vars missing from Go source code:\n  - %s", strings.Join(missing, "\n  - "))
	}
}

func TestHelmDefaultJWTSecretPassesValidation(t *testing.T) {
	valuesPath := filepath.Join("..", "..", "deploy", "helm", "fushinban", "values.yaml")
	raw, err := os.ReadFile(valuesPath)
	if err != nil {
		t.Fatalf("read %s: %v", valuesPath, err)
	}

	inSecurity := false
	secret := ""
	found := false
	for line := range strings.SplitSeq(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			inSecurity = strings.HasPrefix(trimmed, "security:")
			continue
		}
		if inSecurity && strings.HasPrefix(trimmed, "jwtSecret:") {
			val := strings.TrimSpace(strings.TrimPrefix(trimmed, "jwtSecret:"))
			val = strings.Trim(val, `"'`)
			secret = val
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("could not locate security.jwtSecret in %s", valuesPath)
	}
	if err := api.ValidateSecret(secret, false); err != nil {
		t.Fatalf("default Helm security.jwtSecret (%q, %d bytes) failed api.ValidateSecret(secret, false): %v", secret, len(secret), err)
	}
}

func TestAPIFlags_PacksDirOverlayWiredToServer(t *testing.T) {
	overlayDir := t.TempDir()
	packDir := filepath.Join(overlayDir, "cli-overlay")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packDir, "pack.json"), []byte(`{
		"name": "cli-overlay",
		"version": "2.0.0",
		"description": "Overlay pack from --packs-dir",
		"category": "custom"
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packDir, "commands.cfg"), []byte("define command {\n\tcommand_name check_cli_overlay\n\tcommand_line builtin://check_dummy 0 OK\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fs := newFlagSet("test-packs-wire", &bytes.Buffer{})
	apiCfg := addAPIFlags(fs)
	if err := fs.Parse([]string{"--dev-mode", "--packs-dir", overlayDir}); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	proxies, _, packReg, err := apiCfg.validateAndPrepare(nil)
	if err != nil {
		t.Fatalf("validateAndPrepare: %v", err)
	}
	if packReg == nil {
		t.Fatal("expected non-nil packReg when --packs-dir is set")
	}

	st := memory.New()
	srv := apiCfg.buildServer(nil, st, proxies, packReg, store.RetentionPolicy{}, nil, nil)
	if err := srv.Auth().SeedDefaultAdmin(context.Background(), st, "admin", "secret123"); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
	u, err := st.GetUserByUsername(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := srv.Auth().IssueTokenWithVersion(u, u.TokenVersion)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/packs", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/packs failed: %d %s", rec.Code, rec.Body.String())
	}
	var listed []domain.PackManifest
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("unmarshal packs: %v", err)
	}
	found := false
	for _, p := range listed {
		if p.Name == "cli-overlay" && p.Version == "2.0.0" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected cli-overlay pack from --packs-dir in GET /api/v1/packs, got %+v", listed)
	}
}

func TestFailClosed_NSCANonLoopback(t *testing.T) {
	t.Setenv("FUSHINBAN_NSCA_ALLOWED_CIDRS", "")
	t.Setenv("FUSHINBAN_NSCA_TLS_CERT", "")
	t.Setenv("FUSHINBAN_NSCA_TLS_KEY", "")
	t.Setenv("FUSHINBAN_NSCA_TLS_CA", "")
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_NSCA", "false")

	// Rejected non-loopback addresses without CIDRs, mTLS CA, or explicit allow-insecure flag.
	for _, addr := range []string{"0.0.0.0:5667", ":5667", "[::]:5667", "10.0.0.5:5667"} {
		cfg := &nscaFlags{Addr: addr}
		if _, _, err := cfg.prepare(); err == nil || !strings.Contains(err.Error(), "FUSHINBAN_ALLOW_INSECURE_NSCA") {
			t.Fatalf("addr %q: expected fail-closed NSCA error, got %v", addr, err)
		}
	}

	// Loopback and disabled addresses allowed without CIDRs/CA.
	for _, addr := range []string{"", "127.0.0.1:5667", "[::1]:5667", "localhost:5667"} {
		cfg := &nscaFlags{Addr: addr}
		if _, _, err := cfg.prepare(); err != nil {
			t.Fatalf("addr %q: unexpected error: %v", addr, err)
		}
	}

	// Non-loopback with ONLY AllowedCIDRs (no TLS, no AllowInsecureNSCA) MUST fail closed (H18).
	if _, _, err := (&nscaFlags{Addr: "0.0.0.0:5667", AllowedCIDRs: "10.0.0.0/8,192.168.1.10"}).prepare(); err == nil || !strings.Contains(err.Error(), "FUSHINBAN_ALLOW_INSECURE_NSCA") {
		t.Fatalf("expected non-loopback NSCA with CIDR allowlist alone (no TLS) to fail closed, got err=%v", err)
	}

	// Invalid CIDR fails closed.
	if _, _, err := (&nscaFlags{Addr: "127.0.0.1:5667", AllowedCIDRs: "not-a-cidr"}).prepare(); err == nil || !strings.Contains(err.Error(), "nsca-allowed-cidrs") {
		t.Fatalf("expected invalid --nsca-allowed-cidrs error, got %v", err)
	}

	// Non-loopback allowed with TLS cert/key (with or without AllowedCIDRs and mTLS CA).
	certPath, keyPath := writeSelfSignedTestCert(t)
	if cidrs, tlsCfg, err := (&nscaFlags{Addr: "0.0.0.0:5667", AllowedCIDRs: "10.0.0.0/8,192.168.1.10", TLSCert: certPath, TLSKey: keyPath}).prepare(); err != nil || len(cidrs) != 2 || tlsCfg == nil {
		t.Fatalf("expected non-loopback allowed with TLS + CIDR list, got cidrs=%v tlsCfg=%v err=%v", cidrs, tlsCfg, err)
	}
	if _, tlsCfg, err := (&nscaFlags{Addr: "0.0.0.0:5667", TLSCert: certPath, TLSKey: keyPath, TLSCA: certPath}).prepare(); err != nil || tlsCfg == nil || tlsCfg.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatalf("expected non-loopback allowed with strict mTLS CA, got tlsCfg=%v err=%v", tlsCfg, err)
	}

	// Non-loopback allowed with explicit AllowInsecureNSCA.
	if _, _, err := (&nscaFlags{Addr: "0.0.0.0:5667", AllowInsecureNSCA: true}).prepare(); err != nil {
		t.Fatalf("expected non-loopback allowed with AllowInsecureNSCA=true, got %v", err)
	}

	// End-to-end receiver & all-in-one CLIs fail closed on non-loopback --nsca-addr.
	t.Setenv("FUSHINBAN_JWT_SECRET", strings.Repeat("n", 32))
	for _, args := range [][]string{
		{"receiver", "--listen", "127.0.0.1:0", "--nsca-addr", "0.0.0.0:5667"},
		{"all-in-one", "--dev-mode", "--nsca-addr", "0.0.0.0:5667"},
	} {
		var stdout, stderr bytes.Buffer
		err := run(args, &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), "FUSHINBAN_ALLOW_INSECURE_NSCA") {
			t.Fatalf("run(%v): expected fail-closed NSCA error, got %v", args, err)
		}
	}
}

func TestFailClosed_DefaultOrShortAdminPassword(t *testing.T) {
	t.Setenv("FUSHINBAN_DEV_MODE", "false")
	t.Setenv("FUSHINBAN_JWT_SECRET", strings.Repeat("a", 32))

	for _, bad := range []string{"", defaultAdminPassword, "shinken-admin", "short7"} {
		cfg := &apiFlags{
			DevMode:       false,
			JWTSecret:     strings.Repeat("a", 32),
			AdminPassword: bad,
		}
		if _, _, _, err := cfg.validateAndPrepare(nil); err == nil || !strings.Contains(err.Error(), "FUSHINBAN_ADMIN_PASSWORD") {
			t.Fatalf("password %q: expected fail-closed admin password error when !DevMode, got %v", bad, err)
		}
	}

	// Valid non-default >= 8-byte password succeeds when !DevMode.
	cfg := &apiFlags{
		DevMode:       false,
		JWTSecret:     strings.Repeat("a", 32),
		AdminPassword: "StrongPassword!1",
	}
	if _, _, _, err := cfg.validateAndPrepare(nil); err != nil {
		t.Fatalf("expected strong password to succeed when !DevMode, got %v", err)
	}

	// DevMode permits defaultAdminPassword for local development.
	devCfg := &apiFlags{
		DevMode:       true,
		JWTSecret:     strings.Repeat("a", 32),
		AdminPassword: defaultAdminPassword,
	}
	if _, _, _, err := devCfg.validateAndPrepare(nil); err != nil {
		t.Fatalf("expected default password allowed when DevMode=true, got %v", err)
	}

	// Passwords > 72 bytes rejected before bcrypt in both production and DevMode.
	for _, devMode := range []bool{false, true} {
		tooLong := &apiFlags{
			DevMode:       devMode,
			JWTSecret:     strings.Repeat("a", 32),
			AdminPassword: strings.Repeat("p", 73),
		}
		if _, _, _, err := tooLong.validateAndPrepare(nil); err == nil || !strings.Contains(err.Error(), "72 bytes") {
			t.Fatalf("devMode=%v: expected >72-byte admin password error, got %v", devMode, err)
		}
	}
}

func TestEnvHelpers_InvalidValuesPreserveFallbackAndWarn(t *testing.T) {
	var logBuf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(orig)

	// envBool preserves fallback=true on invalid input and parses valid ParseBool + yes/no/on/off values.
	t.Setenv("FUSHINBAN_TEST_BOOL", "maybe")
	if got := envBool("FUSHINBAN_TEST_BOOL", true); !got {
		t.Fatal("expected envBool to preserve fallback=true on invalid value")
	}
	for _, tc := range []struct {
		val  string
		fb   bool
		want bool
	}{
		{"false", true, false},
		{"TRUE", false, true},
		{"0", true, false},
		{"yes", false, true},
		{"YES", false, true},
		{"on", false, true},
		{"ON", false, true},
		{"no", true, false},
		{"No", true, false},
		{"off", true, false},
		{"OFF", true, false},
	} {
		t.Setenv("FUSHINBAN_TEST_BOOL", tc.val)
		if got := envBool("FUSHINBAN_TEST_BOOL", tc.fb); got != tc.want {
			t.Fatalf("envBool(%q, %v) = %v, want %v", tc.val, tc.fb, got, tc.want)
		}
	}

	t.Setenv("FUSHINBAN_TEST_INT", "notanint")
	if got := envInt("FUSHINBAN_TEST_INT", 42); got != 42 {
		t.Fatalf("envInt fallback = %d, want 42", got)
	}
	t.Setenv("FUSHINBAN_TEST_DUR", "notadur")
	if got := envDuration("FUSHINBAN_TEST_DUR", 5*time.Second); got != 5*time.Second {
		t.Fatalf("envDuration fallback = %v, want 5s", got)
	}

	out := logBuf.String()
	for _, want := range []string{"FUSHINBAN_TEST_BOOL", "FUSHINBAN_TEST_INT", "FUSHINBAN_TEST_DUR"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected warning log mentioning %s, got:\n%s", want, out)
		}
	}
}

func TestAPIFlags_OIDCAllowHS256WiredFromEnv(t *testing.T) {
	cfg := &apiFlags{}
	t.Setenv("FUSHINBAN_OIDC_ALLOW_HS256", "")
	if cfg.oidcConfig().AllowHS256 {
		t.Fatal("expected AllowHS256 default false")
	}
	t.Setenv("FUSHINBAN_OIDC_ALLOW_HS256", "yes")
	if !cfg.oidcConfig().AllowHS256 {
		t.Fatal("expected AllowHS256=true when FUSHINBAN_OIDC_ALLOW_HS256=yes")
	}
}

func TestArbiterAndReactionnerNewFlags(t *testing.T) {
	t.Setenv("FUSHINBAN_SATELLITES_FILE", "/tmp/satellites.cfg")
	t.Setenv("FUSHINBAN_EXCLUDE_CANONICAL_FILES", "local.cfg, extra/node.cfg")
	t.Setenv("FUSHINBAN_RPC_TOKEN", "arbiter-token")
	t.Setenv("FUSHINBAN_RPC_TLS_CA", "/nonexistent/ca.pem")

	var stdout, stderr bytes.Buffer
	err := run([]string{"arbiter", "--listen", "0.0.0.0:17779", "--satellites-file", "/tmp/override-sat.cfg", "--exclude-canonical-files", "a.cfg,b.cfg"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "rpc tls") {
		t.Fatalf("expected arbiter flag parse to succeed and fail at rpc tls, got: %v", err)
	}

	// reactionner validates --notifier-allowed-cidrs and accepts --allow-private-notifiers.
	t.Setenv("FUSHINBAN_RPC_TLS_CA", "")
	stdout.Reset()
	stderr.Reset()
	err = run([]string{"reactionner", "--listen", "127.0.0.1:0", "--notifier-allowed-cidrs", "bad-cidr"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "notifier-allowed-cidrs") {
		t.Fatalf("expected invalid --notifier-allowed-cidrs error, got: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	err = run([]string{"reactionner", "--listen", "127.0.0.1:0", "--notifier-allowed-cidrs", "10.0.0.0/8", "--allow-private-notifiers", "--log-format", "invalid"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "invalid log format") {
		t.Fatalf("expected reactionner notifier flags to parse cleanly, got: %v", err)
	}

	// broker also accepts --notifier-allowed-cidrs and --allow-private-notifiers for live test-alert diagnostics.
	stdout.Reset()
	stderr.Reset()
	err = run([]string{"broker", "--dev-mode", "--listen", "127.0.0.1:0", "--notifier-allowed-cidrs", "bad-cidr"}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "notifier-allowed-cidrs") {
		t.Fatalf("expected broker invalid --notifier-allowed-cidrs error, got: %v", err)
	}
}

func TestRunDiscover_AllowedCIDRsAndAllowLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	// Invalid --allowed-cidrs rejected as usageError.
	var stdout, stderr bytes.Buffer
	err = run([]string{"discover", "--targets", "127.0.0.1", "--allowed-cidrs", "not-a-cidr"}, &stdout, &stderr)
	var uErr usageError
	if err == nil || !errors.As(err, &uErr) || !strings.Contains(err.Error(), "allowed-cidrs") {
		t.Fatalf("expected usageError for invalid --allowed-cidrs, got %T: %v", err, err)
	}

	// Explicit --allowed-cidrs permits scanning 127.0.0.1.
	stdout.Reset()
	stderr.Reset()
	err = run([]string{"discover", "--targets", "127.0.0.1", "--ports", strings.TrimSpace(strings.TrimPrefix(ln.Addr().String(), "127.0.0.1:")), "--allowed-cidrs", "127.0.0.1/32"}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("discover with --allowed-cidrs 127.0.0.1/32 failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "127.0.0.1") {
		t.Fatalf("expected discovered host 127.0.0.1 in output:\n%s", stdout.String())
	}

	// --allow-loopback combined with --allowed-cidrs does not clobber AllowLoopback.
	stdout.Reset()
	stderr.Reset()
	portStr := strings.TrimSpace(strings.TrimPrefix(ln.Addr().String(), "127.0.0.1:"))
	if port <= 0 || portStr == "" {
		t.Fatal("invalid ephemeral port")
	}
	err = run([]string{"discover", "--targets", "127.0.0.1", "--ports", portStr, "--allowed-cidrs", "10.0.0.0/8", "--allow-loopback"}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("discover with --allowed-cidrs + --allow-loopback failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "127.0.0.1") {
		t.Fatalf("expected discovered host 127.0.0.1 with --allow-loopback:\n%s", stdout.String())
	}
}

func TestRunMigrateConfig_TargetModeAndJSONOnValidationError(t *testing.T) {
	srcDir := t.TempDir()
	brokenLegacy := `
define host {
	host_name     legacy-web
	address       10.0.0.10
	check_command missing_check_cmd
}
`
	if err := os.WriteFile(filepath.Join(srcDir, "hosts.cfg"), []byte(brokenLegacy), 0o600); err != nil {
		t.Fatal(err)
	}

	// Invalid --target-mode rejected with usageError.
	var stdout, stderr bytes.Buffer
	err := run([]string{"migrate-config", "--from", srcDir, "--target-mode", "standalone"}, &stdout, &stderr)
	var uErr usageError
	if err == nil || !errors.As(err, &uErr) || !strings.Contains(err.Error(), "target-mode") {
		t.Fatalf("expected usageError for invalid --target-mode, got %T: %v", err, err)
	}

	// Valid --target-mode with validation error still writes --json report AND returns error.
	outDir := filepath.Join(t.TempDir(), "migrated")
	stdout.Reset()
	stderr.Reset()
	err = run([]string{"migrate-config", "--from", srcDir, "--to", outDir, "--target-mode", "cluster", "--json"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("expected migrate-config to return validation error")
	}
	var report struct {
		Validation struct {
			Valid bool `json:"valid"`
		} `json:"validation"`
	}
	if decErr := json.Unmarshal(stdout.Bytes(), &report); decErr != nil {
		t.Fatalf("expected JSON report emitted even on validation error, got decode error %v, stdout=%q", decErr, stdout.String())
	}
	if report.Validation.Valid {
		t.Fatalf("expected report.validation.valid=false, got stdout=%s", stdout.String())
	}
}

func TestRunOrderedLifecycle_EarlyNilExitAndInstantSSEShutdownAndDrainBound(t *testing.T) {
	// 1. Early nil exit from daemonRun triggers shutdown promptly.
	t.Run("daemon_early_nil_exit", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := newHTTPServer(ln.Addr().String(), http.NewServeMux(), nil)
		auxCanceled := make(chan struct{})
		t0 := time.Now()
		err = runOrderedLifecycle(
			context.Background(),
			[]managedHTTPServer{{srv: srv, ln: ln}},
			[]managedAuxListener{{
				run: func(auxCtx context.Context) error {
					<-auxCtx.Done()
					close(auxCanceled)
					return nil
				},
			}},
			func(context.Context) error { return nil },
			nil,
			time.Second,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		select {
		case <-auxCanceled:
		default:
			t.Fatal("expected aux listener canceled on daemonRun early nil exit")
		}
		if time.Since(t0) > time.Second {
			t.Fatalf("expected prompt exit, took %v", time.Since(t0))
		}
	})

	// 2. Early nil exit from auxListener triggers shutdown promptly.
	t.Run("aux_early_nil_exit", func(t *testing.T) {
		daemonCanceled := make(chan struct{})
		t0 := time.Now()
		err := runOrderedLifecycle(
			context.Background(),
			nil,
			[]managedAuxListener{{
				run: func(context.Context) error { return nil },
			}},
			func(daemonCtx context.Context) error {
				<-daemonCtx.Done()
				close(daemonCanceled)
				return nil
			},
			nil,
			time.Second,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		select {
		case <-daemonCanceled:
		default:
			t.Fatal("expected daemon canceled on auxListener early nil exit")
		}
		if time.Since(t0) > time.Second {
			t.Fatalf("expected prompt exit, took %v", time.Since(t0))
		}
	})

	// 3. BaseContext canceled at Phase 1 start makes SSE handler exit immediately (not after 5s timeout).
	t.Run("base_context_instant_sse_shutdown", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		reqStarted := make(chan struct{})
		reqDone := make(chan struct{})
		srv := newHTTPServer(ln.Addr().String(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			close(reqStarted)
			<-r.Context().Done()
			close(reqDone)
		}), nil)

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- runOrderedLifecycle(ctx, []managedHTTPServer{{srv: srv, ln: ln}}, nil, nil, nil, 5*time.Second)
		}()

		clientDone := make(chan struct{})
		go func() {
			defer close(clientDone)
			resp, err := http.Get("http://" + ln.Addr().String())
			if err == nil {
				_ = resp.Body.Close()
			}
		}()

		<-reqStarted
		t0 := time.Now()
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("runOrderedLifecycle error: %v", err)
		}
		elapsed := time.Since(t0)
		<-reqDone
		<-clientDone
		if elapsed > time.Second {
			t.Fatalf("expected instant BaseContext SSE cancellation, took %v (shutdownTimeout=5s)", elapsed)
		}
	})

	// 4. Phase 2 daemonWG.Wait is bounded by daemonDrainTimeout.
	t.Run("phase2_drain_timeout_bounded", func(t *testing.T) {
		orig := daemonDrainTimeout
		daemonDrainTimeout = 80 * time.Millisecond
		defer func() { daemonDrainTimeout = orig }()

		release := make(chan struct{})
		defer close(release)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		t0 := time.Now()
		err := runOrderedLifecycle(
			ctx,
			nil,
			nil,
			func(context.Context) error {
				<-release
				return nil
			},
			nil,
			50*time.Millisecond,
		)
		elapsed := time.Since(t0)
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("expected bounded drain timeout error, got %v", err)
		}
		if elapsed > time.Second {
			t.Fatalf("expected drain timeout ~80ms, took %v", elapsed)
		}
	})
}

func TestPprofFlags_LoopbackEnforcementAndEnvVars(t *testing.T) {
	t.Setenv("FUSHINBAN_PPROF_ADDR", "")
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_PPROF", "false")
	t.Setenv("FUSHINBAN_DEV_MODE", "false")
	t.Setenv("FUSHINBAN_JWT_SECRET", strings.Repeat("p", 32))
	t.Setenv("FUSHINBAN_ADMIN_PASSWORD", "StrongAdminPassword1")
	t.Setenv("FUSHINBAN_RPC_TOKEN", "strong-rpc-token-for-pprof-test")

	// Empty and loopback addresses are allowed.
	for _, addr := range []string{"", "127.0.0.1:6060", "127.0.0.1:0", "[::1]:6060", "localhost:6060"} {
		if err := (&pprofFlags{Addr: addr}).validate(false, nil); err != nil {
			t.Fatalf("addr %q: unexpected error: %v", addr, err)
		}
	}

	// Non-loopback addresses fail closed without --allow-insecure-pprof or --dev-mode.
	for _, addr := range []string{":6060", "0.0.0.0:6060", "[::]:6060", "10.0.0.5:6060"} {
		if err := (&pprofFlags{Addr: addr}).validate(false, nil); err == nil || !strings.Contains(err.Error(), "FUSHINBAN_ALLOW_INSECURE_PPROF") {
			t.Fatalf("addr %q: expected fail-closed pprof error, got %v", addr, err)
		}
		if err := (&pprofFlags{Addr: addr, AllowInsecurePprof: true}).validate(false, nil); err != nil {
			t.Fatalf("addr %q with AllowInsecurePprof: unexpected error: %v", addr, err)
		}
		if err := (&pprofFlags{Addr: addr}).validate(true, nil); err != nil {
			t.Fatalf("addr %q with devMode: unexpected error: %v", addr, err)
		}
	}

	// Env vars FUSHINBAN_PPROF_ADDR and FUSHINBAN_ALLOW_INSECURE_PPROF are wired into addPprofFlags.
	t.Setenv("FUSHINBAN_PPROF_ADDR", "127.0.0.1:6060")
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_PPROF", "true")
	fs := newFlagSet("test-pprof-env", &bytes.Buffer{})
	cfg := addPprofFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != "127.0.0.1:6060" || !cfg.AllowInsecurePprof {
		t.Fatalf("unexpected pprofFlags from env: %+v", cfg)
	}

	// End-to-end CLI rejects non-loopback --pprof-addr across all-in-one and all 6 daemons.
	t.Setenv("FUSHINBAN_PPROF_ADDR", "")
	t.Setenv("FUSHINBAN_ALLOW_INSECURE_PPROF", "false")
	daemonCases := [][]string{
		{"all-in-one", "--pprof-addr", "0.0.0.0:6060"},
		{"arbiter", "--listen", "127.0.0.1:0", "--pprof-addr", "0.0.0.0:6060"},
		{"scheduler", "--listen", "127.0.0.1:0", "--pprof-addr", "0.0.0.0:6060"},
		{"poller", "--listen", "127.0.0.1:0", "--pprof-addr", "0.0.0.0:6060"},
		{"reactionner", "--listen", "127.0.0.1:0", "--pprof-addr", "0.0.0.0:6060"},
		{"receiver", "--listen", "127.0.0.1:0", "--pprof-addr", "0.0.0.0:6060"},
		{"broker", "--listen", "127.0.0.1:0", "--pprof-addr", "0.0.0.0:6060"},
	}
	for _, args := range daemonCases {
		var stdout, stderr bytes.Buffer
		err := run(args, &stdout, &stderr)
		if err == nil || !strings.Contains(err.Error(), "FUSHINBAN_ALLOW_INSECURE_PPROF") {
			t.Fatalf("run(%v): expected fail-closed pprof error, got %v", args, err)
		}
	}
}

func TestPprofServer_ServesDebugPprofAndShutsDownCleanly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	pprofCfg := &pprofFlags{Addr: "127.0.0.1:0"}
	if err := pprofCfg.validate(false, logger); err != nil {
		t.Fatalf("validate loopback pprof: %v", err)
	}
	managed, err := setupPprofServer(ctx, pprofCfg, logger)
	if err != nil {
		t.Fatalf("setupPprofServer: %v", err)
	}
	if managed == nil || managed.srv == nil || managed.ln == nil {
		t.Fatalf("expected non-nil managed pprof server, got %+v", managed)
	}
	if managed.srv.ReadHeaderTimeout != 5*time.Second || managed.srv.WriteTimeout != 0 {
		t.Fatalf("unexpected pprof server timeouts: ReadHeaderTimeout=%v WriteTimeout=%v",
			managed.srv.ReadHeaderTimeout, managed.srv.WriteTimeout)
	}
	addr := managed.ln.Addr().String()

	listening := make(chan struct{})
	origOnListen := managed.onListen
	managed.onListen = func() {
		if origOnListen != nil {
			origOnListen()
		}
		close(listening)
	}

	done := make(chan error, 1)
	go func() {
		done <- runOrderedLifecycle(ctx, []managedHTTPServer{*managed}, nil, func(dCtx context.Context) error {
			<-dCtx.Done()
			return nil
		}, nil, 2*time.Second)
	}()

	<-listening

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + addr + "/debug/pprof/")
	if err != nil {
		t.Fatalf("GET /debug/pprof/: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read /debug/pprof/ body: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Types of profiles available") {
		t.Fatalf("unexpected /debug/pprof/ response: status=%d body=%q", resp.StatusCode, string(body))
	}

	cmdResp, err := client.Get("http://" + addr + "/debug/pprof/cmdline")
	if err != nil {
		t.Fatalf("GET /debug/pprof/cmdline: %v", err)
	}
	_ = cmdResp.Body.Close()
	if cmdResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /debug/pprof/cmdline status=%d, want 200", cmdResp.StatusCode)
	}

	// Verify graceful shutdown closes listener promptly.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runOrderedLifecycle returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for pprof server shutdown")
	}

	if _, err := client.Get("http://" + addr + "/debug/pprof/"); err == nil {
		t.Fatal("expected pprof server to refuse connections after shutdown")
	}
}

func TestEnvFloat_ValidAndInvalidFallback(t *testing.T) {
	t.Setenv("FUSHINBAN_TEST_FLOAT", "0.75")
	if got := envFloat("FUSHINBAN_TEST_FLOAT", 0.85); got != 0.75 {
		t.Fatalf("envFloat valid = %v, want 0.75", got)
	}
	for _, bad := range []string{"not-a-float", "NaN", "Inf", "-Inf"} {
		t.Setenv("FUSHINBAN_TEST_FLOAT", bad)
		if got := envFloat("FUSHINBAN_TEST_FLOAT", 0.85); got != 0.85 {
			t.Fatalf("envFloat(%q) = %v, want fallback 0.85", bad, got)
		}
	}
}

func TestRetentionFlags_PolicyForStore(t *testing.T) {
	for _, env := range []string{
		"FUSHINBAN_RETENTION_PERFDATA_DAYS",
		"FUSHINBAN_RETENTION_ROLLUP_DAYS",
		"FUSHINBAN_RETENTION_HISTORY_DAYS",
		"FUSHINBAN_RETENTION_NOTIFICATION_DAYS",
		"FUSHINBAN_RETENTION_AUDIT_DAYS",
		"FUSHINBAN_RETENTION_COMMENTS_DAYS",
	} {
		t.Setenv(env, "")
	}

	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	rf := addRetentionFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("Parse: %v", err)
	}

	pgPol := rf.PolicyForStore(true)
	defPG := store.DefaultRetentionPolicy()
	if pgPol.PerfdataDays != defPG.PerfdataDays || pgPol.HistoryDays != defPG.HistoryDays || pgPol.AuditDays != defPG.AuditDays {
		t.Fatalf("postgres policy = %+v, want %+v", pgPol, defPG)
	}

	memPol := rf.PolicyForStore(false)
	defMem := store.DefaultMemoryRetentionPolicy()
	if memPol.PerfdataDays != defMem.PerfdataDays || memPol.HistoryDays != defMem.HistoryDays || memPol.AuditDays != defMem.AuditDays || memPol.HourlyRollupDays != defMem.HourlyRollupDays {
		t.Fatalf("memory policy = %+v, want %+v", memPol, defMem)
	}

	// Explicit CLI flag and env overrides apply even in memory mode.
	t.Setenv("FUSHINBAN_RETENTION_AUDIT_DAYS", "14")
	fs2 := flag.NewFlagSet("test2", flag.ContinueOnError)
	rf2 := addRetentionFlags(fs2)
	if err := fs2.Parse([]string{"--retention-perfdata-days", "3"}); err != nil {
		t.Fatalf("Parse override: %v", err)
	}
	memOverride := rf2.PolicyForStore(false)
	if memOverride.PerfdataDays != 3 {
		t.Fatalf("explicit flag override PerfdataDays = %d, want 3", memOverride.PerfdataDays)
	}
	if memOverride.AuditDays != 14 {
		t.Fatalf("explicit env override AuditDays = %d, want 14", memOverride.AuditDays)
	}
	if memOverride.HistoryDays != defMem.HistoryDays {
		t.Fatalf("unmodified HistoryDays = %d, want memory default %d", memOverride.HistoryDays, defMem.HistoryDays)
	}
}

func TestMemoryStoreFlags(t *testing.T) {
	for _, env := range []string{
		"FUSHINBAN_MEMORY_AUTO_SCALE",
		"FUSHINBAN_MEMORY_MAX_PERFDATA_POINTS",
		"FUSHINBAN_MEMORY_MAX_HOURLY_BUCKETS",
		"FUSHINBAN_MEMORY_MAX_HISTORY_ROWS",
		"FUSHINBAN_MEMORY_MAX_NOTIFICATION_ROWS",
		"FUSHINBAN_MEMORY_MAX_AUDIT_ROWS",
		"FUSHINBAN_MEMORY_MAX_OUTBOX_ROWS",
		"FUSHINBAN_MEMORY_MAX_SNAPSHOTS",
		"FUSHINBAN_MEMORY_MAX_CONFIG_REVISIONS",
		"FUSHINBAN_MEMORY_MAX_DISCOVERY_RUNS",
	} {
		t.Setenv(env, "")
	}

	// Defaults with unlimited memory (0) resolve to standard defaults, unscaled.
	fs := newFlagSet("mem-default", &bytes.Buffer{})
	mc := addMemoryStoreFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	opts, scaled, err := mc.options(true, 0)
	if err != nil {
		t.Fatalf("options: %v", err)
	}
	if scaled || opts.MaxPerfdataPoints != memory.DefaultMaxPerfdataPoints || opts.MaxOutboxRows != memory.DefaultMaxOutboxRows {
		t.Fatalf("unexpected default memory options: scaled=%v opts=%+v", scaled, opts)
	}

	// With a 256 MiB memory limit and auto-scale enabled (default), unset caps scale down.
	opts256, scaled, err := mc.options(true, 256<<20)
	if err != nil {
		t.Fatalf("options 256MiB: %v", err)
	}
	if !scaled || opts256.MaxPerfdataPoints != 125_000 || opts256.MaxOutboxRows != 5_000 {
		t.Fatalf("unexpected 256 MiB auto-scaled options: scaled=%v opts=%+v", scaled, opts256)
	}

	// --memory-auto-scale=false keeps full defaults even under a 256 MiB memory limit.
	fsNoScale := newFlagSet("mem-noscale", &bytes.Buffer{})
	mcNoScale := addMemoryStoreFlags(fsNoScale)
	if err := fsNoScale.Parse([]string{"--memory-auto-scale=false"}); err != nil {
		t.Fatalf("Parse noscale: %v", err)
	}
	optsFixed, scaled, err := mcNoScale.options(true, 256<<20)
	if err != nil {
		t.Fatalf("options noscale: %v", err)
	}
	if scaled || optsFixed.MaxPerfdataPoints != memory.DefaultMaxPerfdataPoints {
		t.Fatalf("expected unscaled defaults with --memory-auto-scale=false, got scaled=%v opts=%+v", scaled, optsFixed)
	}

	// CLI flags and env vars override individual caps, including -1 (unlimited).
	t.Setenv("FUSHINBAN_MEMORY_MAX_AUDIT_ROWS", "1234")
	t.Setenv("FUSHINBAN_MEMORY_MAX_HISTORY_ROWS", "-1")
	fsOv := newFlagSet("mem-override", &bytes.Buffer{})
	mcOv := addMemoryStoreFlags(fsOv)
	if err := fsOv.Parse([]string{
		"--memory-max-perfdata-points=25000",
		"--memory-max-hourly-buckets=10000",
		"--memory-max-notification-rows=4000",
		"--memory-max-outbox-rows=2000",
		"--memory-max-snapshots=8",
		"--memory-max-config-revisions=40",
		"--memory-max-discovery-runs=12",
	}); err != nil {
		t.Fatalf("Parse override: %v", err)
	}
	optsOv, scaled, err := mcOv.options(true, 256<<20)
	if err != nil {
		t.Fatalf("options override: %v", err)
	}
	if scaled {
		t.Fatalf("expected scaled=false when all caps are explicitly configured, got %+v", optsOv)
	}
	if optsOv.MaxPerfdataPoints != 25_000 || optsOv.MaxHourlyBuckets != 10_000 ||
		optsOv.MaxHistoryRows != -1 || optsOv.MaxNotificationRows != 4_000 ||
		optsOv.MaxAuditRows != 1_234 || optsOv.MaxOutboxRows != 2_000 ||
		optsOv.MaxSnapshots != 8 || optsOv.MaxConfigRevisions != 40 || optsOv.MaxDiscoveryRuns != 12 {
		t.Fatalf("unexpected override options: %+v", optsOv)
	}

	// openStoreWithCodecOption wires resolved options into the opened memory.Store.
	st, err := openStoreWithCodecOption(context.Background(), dbFlags{}, optsOv, false, dbRoleAllInOne, false, true, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("openStoreWithCodecOption: %v", err)
	}
	defer st.Close()
	memSt, ok := st.(*memory.Store)
	if !ok {
		t.Fatalf("expected *memory.Store, got %T", st)
	}
	if memSt.Options().MaxPerfdataPoints != 25_000 || memSt.Options().MaxHistoryRows != -1 {
		t.Fatalf("opened store options mismatch: %+v", memSt.Options())
	}

	// Values < -1 are rejected cleanly.
	fsBad := newFlagSet("mem-bad", &bytes.Buffer{})
	mcBad := addMemoryStoreFlags(fsBad)
	if err := fsBad.Parse([]string{"--memory-max-perfdata-points=-2"}); err != nil {
		t.Fatalf("Parse bad: %v", err)
	}
	if _, _, err := mcBad.options(true, 0); err == nil || !strings.Contains(err.Error(), "--memory-max-perfdata-points") {
		t.Fatalf("expected validation error for -2, got %v", err)
	}
}
