// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
)

func TestHybridRunner_DefaultPolicyBlocksLoopbackAndIMDS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	runner := NewHybridRunner() // defaults to netguard.MonitoringPolicy() (blocks loopback + IMDS)
	ctx := context.Background()

	// 1. check_http blocks 127.0.0.1 by default.
	resLoop := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL,
		Timeout:     2 * time.Second,
	})
	if resLoop.ExitCode != 2 || !strings.Contains(resLoop.Output, "netguard:") {
		t.Fatalf("expected check_http to block 127.0.0.1 by default, got %+v", resLoop)
	}

	// 2. check_http blocks IMDS 169.254.169.254 by default.
	resIMDS := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u http://169.254.169.254/latest/meta-data/",
		Timeout:     2 * time.Second,
	})
	if resIMDS.ExitCode != 2 || !strings.Contains(resIMDS.Output, "netguard:") {
		t.Fatalf("expected check_http to block IMDS by default, got %+v", resIMDS)
	}

	// 3. check_tcp, check_tls, check_nrpe, check_snmp, check_icmp all block 127.0.0.1 & IMDS by default.
	for _, cmd := range []string{
		"builtin://check_tcp -H 127.0.0.1 -p 80",
		"builtin://check_tcp -H 169.254.169.254 -p 80",
		"builtin://check_tls -H 127.0.0.1 -p 443 -k",
		"builtin://check_nrpe -H 127.0.0.1 -p 5666 -n",
		"builtin://check_snmp -H 127.0.0.1 -p 161 -o 1.3.6.1.2.1.1.1.0",
		"builtin://check_icmp -H 169.254.169.254 -n 1",
		"builtin://check_icmp -H 127.0.0.1 -n 1",
	} {
		res := runner.Execute(ctx, domain.CheckRequest{CommandLine: cmd, Timeout: 2 * time.Second})
		if res.ExitCode != 2 || !strings.Contains(res.Output, "netguard:") {
			t.Fatalf("expected netguard block for %q, got %+v", cmd, res)
		}
	}

	// 4. SSRF redirect to IMDS is blocked even when loopback is allowlisted.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer redirSrv.Close()

	runner.SetNetPolicy(loopbackMonitoringPolicy())
	resRedir := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + redirSrv.URL,
		Timeout:     2 * time.Second,
	})
	if resRedir.ExitCode != 2 || !strings.Contains(resRedir.Output, "netguard:") {
		t.Fatalf("expected check_http redirect to IMDS to be blocked, got %+v", resRedir)
	}
}

func TestMultiNotifier_DefaultPolicyBlocksWebhookSSRFAndBadSchemes(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)))
	u, _ := url.Parse(srv.URL)

	cases := []string{
		"builtin://notify_webhook " + srv.URL,
		"webhook://" + u.Host + "/hook",
		"builtin://remediate_webhook " + srv.URL,
		"builtin://notify_webhook http://169.254.169.254/latest/meta-data/",
		"builtin://notify_webhook http://10.0.0.1/hook",
		"builtin://notify_webhook file:///etc/passwd",
		"builtin://notify_webhook ftp://example.com/alert",
		"builtin://notify_webhook gopher://example.com/1",
	}
	for _, cmd := range cases {
		res := n.Send(context.Background(), domain.NotificationRequest{
			ID:          "ssrf-test",
			HostName:    "h1",
			CommandLine: cmd,
		})
		if res.Success || !strings.Contains(res.Error, "netguard:") {
			t.Fatalf("expected netguard SSRF/scheme block for %q, got %+v", cmd, res)
		}
	}
	if hit {
		t.Fatal("loopback webhook server must not have been contacted under default strict policy")
	}

	// Explicit AllowedCIDRs via NotifierOptions allows the specific loopback target.
	cidrs, err := netguard.ParseCIDRs("127.0.0.1/32")
	if err != nil {
		t.Fatalf("ParseCIDRs: %v", err)
	}
	pol := netguard.DefaultStrictPolicy()
	pol.AllowedCIDRs = cidrs
	nAllow := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), WithNotifierOptions(NotifierOptions{
		NetPolicy: &pol,
	}))
	resOK := nAllow.Send(context.Background(), domain.NotificationRequest{
		ID:          "ssrf-allow",
		HostName:    "h1",
		CommandLine: "builtin://notify_webhook " + srv.URL,
	})
	if !resOK.Success || !hit {
		t.Fatalf("expected allowlisted CIDR webhook to succeed, got %+v", resOK)
	}
}

func TestExternalExec_SanitizedEnvStripsShinkenSecrets(t *testing.T) {
	t.Setenv("SHINKEN_RPC_TOKEN", "secret-rpc-token-999")
	t.Setenv("SHINKEN_SMTP_PASSWORD", "secret-smtp-pass-999")
	t.Setenv("SHINKEN_DATABASE_URL", "postgres://user:secret@db/shinken")
	t.Setenv("SHINKEN_JWT_SECRET", "secret-jwt-999")
	t.Setenv("SHINKEN_NSCA_PASSWORD", "secret-nsca-999")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret-aws-999")
	t.Setenv("NAGIOS_HOSTNAME", "web-prod-01")

	// Direct unit check on sanitizedEnv()
	env := sanitizedEnv("NAGIOS_SERVICEDESC=HTTP", "SHINKEN_RPC_TOKEN=injected-secret", "EVIL_VAR=bad")
	if env == nil {
		t.Fatal("sanitizedEnv must never return nil")
	}
	joined := "\n" + strings.Join(env, "\n") + "\n"
	for _, forbidden := range []string{
		"SHINKEN_RPC_TOKEN",
		"SHINKEN_SMTP_PASSWORD",
		"SHINKEN_DATABASE_URL",
		"SHINKEN_JWT_SECRET",
		"SHINKEN_NSCA_PASSWORD",
		"AWS_SECRET_ACCESS_KEY",
		"EVIL_VAR",
		"secret-rpc-token-999",
		"injected-secret",
	} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("sanitizedEnv leaked forbidden entry %q in %v", forbidden, env)
		}
	}
	if !strings.Contains(joined, "NAGIOS_HOSTNAME=web-prod-01") || !strings.Contains(joined, "NAGIOS_SERVICEDESC=HTTP") {
		t.Fatalf("expected safe NAGIOS_* vars preserved, got %v", env)
	}

	// Real child execution test via BOTH HybridRunner and MultiNotifier.
	dir := t.TempDir()
	var scriptPath string
	if runtime.GOOS == "windows" {
		scriptPath = filepath.Join(dir, "dump_env.cmd")
		if err := os.WriteFile(scriptPath, []byte("@echo off\r\nset\r\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	} else {
		scriptPath = filepath.Join(dir, "dump_env.sh")
		if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nenv\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	runner := NewHybridRunner(
		WithAllowedPluginDir(dir),
		WithExtraEnv([]string{"NAGIOS_SERVICE=API", "SHINKEN_RPC_TOKEN=must-strip"}),
	)
	resRun := runner.ExecuteArgs(context.Background(), []string{filepath.Base(scriptPath)}, 5*time.Second)
	if resRun.ExitCode != 0 {
		t.Fatalf("env dump plugin failed: %+v", resRun)
	}
	fullOut := resRun.Output + "\n" + resRun.LongOutput
	for _, secret := range []string{"SHINKEN_RPC_TOKEN", "SHINKEN_SMTP_PASSWORD", "SHINKEN_DATABASE_URL", "SHINKEN_JWT_SECRET", "SHINKEN_NSCA_PASSWORD", "AWS_SECRET_ACCESS_KEY", "must-strip"} {
		if strings.Contains(fullOut, secret) {
			t.Fatalf("HybridRunner child process leaked secret %q:\n%s", secret, fullOut)
		}
	}
	if !strings.Contains(fullOut, "NAGIOS_HOSTNAME=web-prod-01") || !strings.Contains(fullOut, "NAGIOS_SERVICE=API") {
		t.Fatalf("HybridRunner child process missing expected NAGIOS_* env:\n%s", fullOut)
	}

	notifier := NewMultiNotifier(
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithNotifierAllowedPluginDir(dir),
		WithNotifierExtraEnv([]string{"NAGIOS_CONTACT=oncall", "SHINKEN_JWT_SECRET=must-strip"}),
	)
	resNotif := notifier.SendArgs(context.Background(), []string{filepath.Base(scriptPath)}, domain.NotificationRequest{
		ID: "env-check", HostName: "h1", Timeout: 5 * time.Second,
	})
	if !resNotif.Success {
		t.Fatalf("env dump notifier failed: %+v", resNotif)
	}
	for _, secret := range []string{"SHINKEN_RPC_TOKEN", "SHINKEN_SMTP_PASSWORD", "SHINKEN_DATABASE_URL", "SHINKEN_JWT_SECRET", "SHINKEN_NSCA_PASSWORD", "AWS_SECRET_ACCESS_KEY", "must-strip"} {
		if strings.Contains(resNotif.Output, secret) {
			t.Fatalf("MultiNotifier child process leaked secret %q:\n%s", secret, resNotif.Output)
		}
	}
	if !strings.Contains(resNotif.Output, "NAGIOS_CONTACT=oncall") {
		t.Fatalf("MultiNotifier child process missing NAGIOS_CONTACT:\n%s", resNotif.Output)
	}
}

func TestExternalExec_OutputCappedAt256KiBInRunnerAndNotifier(t *testing.T) {
	dir := t.TempDir()
	bigFile := filepath.Join(dir, "big_output.txt")
	// Write 512 KiB (> 256 KiB cap) of ASCII payload.
	payload := bytes.Repeat([]byte("A"), 512<<10)
	if err := os.WriteFile(bigFile, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	var scriptPath string
	if runtime.GOOS == "windows" {
		scriptPath = filepath.Join(dir, "spew.cmd")
		if err := os.WriteFile(scriptPath, []byte("@echo off\r\ntype \"%~1\"\r\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	} else {
		scriptPath = filepath.Join(dir, "spew.sh")
		if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\ncat \"$1\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	runner := NewHybridRunner(WithAllowedPluginDir(dir))
	resRun := runner.ExecuteArgs(context.Background(), []string{filepath.Base(scriptPath), bigFile}, 10*time.Second)
	if resRun.ExitCode != 0 {
		t.Fatalf("HybridRunner big output failed: %+v", resRun)
	}
	if len(resRun.Output) != maxExternalPluginOutputBytes {
		t.Fatalf("HybridRunner output len = %d, want capped %d", len(resRun.Output), maxExternalPluginOutputBytes)
	}

	notifier := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), WithNotifierAllowedPluginDir(dir))
	resNotif := notifier.SendArgs(context.Background(), []string{filepath.Base(scriptPath), bigFile}, domain.NotificationRequest{
		ID: "big-notif", Timeout: 10 * time.Second,
	})
	if !resNotif.Success {
		t.Fatalf("MultiNotifier big output failed: %+v", resNotif)
	}
	if len(resNotif.Output) != maxExternalPluginOutputBytes {
		t.Fatalf("MultiNotifier output len = %d, want capped %d", len(resNotif.Output), maxExternalPluginOutputBytes)
	}
}

func TestExternalExec_ProcessTreeCleanupKillsGrandchildOnTimeout(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "grandchild.pid")

	var scriptPath string
	var args []string
	if runtime.GOOS == "windows" {
		// PowerShell wrapper spawns a separate child powershell.exe process sleeping 30s,
		// writes grandchild PID to pidFile, and waits on it.
		scriptPath = filepath.Join(dir, "spawn_tree.ps1")
		ps := `param($pidOut)
$child = Start-Process -FilePath "powershell.exe" -ArgumentList @("-NoProfile","-NonInteractive","-Command","Start-Sleep -Seconds 30") -PassThru -WindowStyle Hidden
Set-Content -Path $pidOut -Value $child.Id -NoNewline
Start-Sleep -Seconds 30
`
		if err := os.WriteFile(scriptPath, []byte(ps), 0o700); err != nil {
			t.Fatal(err)
		}
		args = []string{filepath.Base(scriptPath), pidFile}
	} else {
		scriptPath = filepath.Join(dir, "spawn_tree.sh")
		sh := "#!/bin/sh\nsleep 30 &\necho $! > \"$1\"\nwait\n"
		if err := os.WriteFile(scriptPath, []byte(sh), 0o755); err != nil {
			t.Fatal(err)
		}
		args = []string{filepath.Base(scriptPath), pidFile}
	}

	runner := NewHybridRunner(WithAllowedPluginDir(dir))
	timeout := 2500 * time.Millisecond
	if runtime.GOOS != "windows" {
		timeout = 700 * time.Millisecond
	}
	start := time.Now()
	res := runner.ExecuteArgs(context.Background(), args, timeout)
	elapsed := time.Since(start)

	if res.ExitCode != 2 || res.Error != "timeout" {
		t.Fatalf("expected timeout exit 2, got %+v", res)
	}
	if elapsed > timeout+4*time.Second {
		t.Fatalf("timed-out process tree hung too long (%s > %s)", elapsed, timeout+4*time.Second)
	}

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		// On slower CI systems PowerShell may time out before writing pidFile;
		// at minimum verify the command itself timed out promptly without hanging.
		t.Logf("grandchild pid file not written before timeout (%v); timeout bounded cleanly in %s", err, elapsed)
		return
	}
	gcPID, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || gcPID <= 0 {
		t.Fatalf("invalid grandchild pid %q: %v", string(rawPID), err)
	}

	// Wait briefly for OS termination and confirm the grandchild process is dead.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !isProcessAlive(gcPID) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("orphaned grandchild PID %d survived timeout (process-tree cleanup failed)", gcPID)
}

func TestConfineToDir_FailClosedAndNoStaleCache(t *testing.T) {
	allowedDir := t.TempDir()
	outsideDir := t.TempDir()

	// 1. Non-existent binary inside allowedDir MUST fail closed (never return absCand).
	if p, err := confineToDir(allowedDir, "does_not_exist.sh"); err == nil {
		t.Fatalf("expected fail-closed error for non-existent file, got path %q", p)
	}

	// 2. Subdirectory inside allowedDir is not a regular file -> rejected.
	subDir := filepath.Join(allowedDir, "subdir")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if p, err := confineToDir(allowedDir, "subdir"); err == nil {
		t.Fatalf("expected error for directory target, got %q", p)
	}

	// 3. Symlink escaping allowedDir (and dangling symlink) MUST fail closed.
	outsideTarget := filepath.Join(outsideDir, "secret.sh")
	if err := os.WriteFile(outsideTarget, []byte("#!/bin/sh\necho pwned\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(allowedDir, "escape_link")
	if err := os.Symlink(outsideTarget, escapeLink); err == nil {
		if p, errConf := confineToDir(allowedDir, "escape_link"); errConf == nil {
			t.Fatalf("expected symlink escape rejection, got %q", p)
		}
		danglingLink := filepath.Join(allowedDir, "dangling_link")
		if err := os.Symlink(filepath.Join(outsideDir, "nonexistent"), danglingLink); err == nil {
			if p, errConf := confineToDir(allowedDir, "dangling_link"); errConf == nil {
				t.Fatalf("expected dangling symlink fail-closed rejection, got %q", p)
			}
		}
	}

	// 4. Removing file between two runner executions is detected immediately (no stale pathCache!).
	var scriptPath string
	if runtime.GOOS == "windows" {
		scriptPath = filepath.Join(allowedDir, "ephemeral.cmd")
		if err := os.WriteFile(scriptPath, []byte("@echo off\r\necho OK - alive\r\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	} else {
		scriptPath = filepath.Join(allowedDir, "ephemeral.sh")
		if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho OK - alive\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	runner := NewHybridRunner(WithAllowedPluginDir(allowedDir))
	res1 := runner.ExecuteArgs(context.Background(), []string{filepath.Base(scriptPath)}, 5*time.Second)
	if res1.ExitCode != 0 || !strings.Contains(res1.Output, "OK - alive") {
		t.Fatalf("first execution failed: %+v", res1)
	}
	if err := os.Remove(scriptPath); err != nil {
		t.Fatal(err)
	}
	res2 := runner.ExecuteArgs(context.Background(), []string{filepath.Base(scriptPath)}, 5*time.Second)
	if res2.ExitCode != 3 {
		t.Fatalf("expected fail-closed exit 3 after script deletion (no pathCache), got %+v", res2)
	}
}

func TestExternalExec_WindowsBatchMetacharactersRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		dir := t.TempDir()
		bat := filepath.Join(dir, "probe.cmd")
		if err := os.WriteFile(bat, []byte("@echo off\r\necho %~1\r\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		runner := NewHybridRunner(WithAllowedPluginDir(dir))
		for _, badArg := range []string{"foo&whoami", "a|calc", "a>out.txt", "%COMSPEC%", "a^b", "a;b", "a\"b"} {
			res := runner.ExecuteArgs(context.Background(), []string{"probe.cmd", badArg}, 5*time.Second)
			if res.ExitCode != 3 || !strings.Contains(res.Error, "metacharacter") {
				t.Fatalf("expected batch metacharacter rejection for %q, got %+v", badArg, res)
			}
		}
		// Clean argument still succeeds.
		resOK := runner.ExecuteArgs(context.Background(), []string{"probe.cmd", "safe_value-123.txt"}, 5*time.Second)
		if resOK.ExitCode != 0 || !strings.Contains(resOK.Output, "safe_value-123.txt") {
			t.Fatalf("expected safe batch arg to succeed, got %+v", resOK)
		}
	}

	// NUL byte rejection applies across all OSes.
	if err := validateExternalArgs("/usr/bin/check_foo", []string{"ok", "bad\x00arg"}); err == nil {
		t.Fatal("expected NUL byte argument rejection")
	}
}

func TestExecuteArgsAndSendArgs_PreservePreTokenizedArgv(t *testing.T) {
	runner := NewHybridRunner()
	// Single argument containing quotes, spaces, and flag-like text must NOT be re-split.
	res := runner.ExecuteArgs(context.Background(), []string{
		"builtin://check_dummy",
		"1",
		`WARNING - untrusted "output" -H evil.com`,
	}, 2*time.Second)
	if res.ExitCode != 1 || res.Output != `WARNING - untrusted "output" -H evil.com` {
		t.Fatalf("ExecuteArgs altered pre-tokenized argv: %+v", res)
	}

	// domain.CheckRequest.CommandArgs also bypasses string splitting cleanly.
	resReq := runner.Execute(context.Background(), domain.CheckRequest{
		ID:          "req-args",
		CommandLine: "builtin://check_dummy 2 SHOULD_NOT_BE_USED",
		CommandArgs: []string{"builtin://check_dummy", "0", `OK - exact "token" preserved`},
		Timeout:     2 * time.Second,
	})
	if resReq.ExitCode != 0 || resReq.Output != `OK - exact "token" preserved` {
		t.Fatalf("CheckRequest.CommandArgs not honored: %+v", resReq)
	}

	// MultiNotifier.SendArgs and NotificationRequest.CommandArgs preserve pre-tokenized argv.
	var captured []string
	n := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)))
	n.Register("custom_capture", func(_ context.Context, _ NotifierEnv, args []string, _ domain.NotificationRequest) domain.NotificationResult {
		captured = append([]string(nil), args...)
		return domain.NotificationResult{Success: true, Output: "captured"}
	})
	resSend := n.SendArgs(context.Background(), []string{
		"builtin://custom_capture",
		`arg with "unclosed quote`,
		"--flag=value",
	}, domain.NotificationRequest{ID: "n-args", HostName: "web-01"})
	if !resSend.Success || len(captured) != 2 || captured[0] != `arg with "unclosed quote` || captured[1] != "--flag=value" {
		t.Fatalf("SendArgs failed to preserve argv: res=%+v captured=%v", resSend, captured)
	}
}

func TestCheckHTTP_TLS12EnforcedAndKeepAliveReuse(t *testing.T) {
	// 1. Keep-alive connection reuse even when response body is slightly larger than 1 MiB.
	var newConns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		// Send 1 MiB + 4 KiB so the 1 MiB LimitReader leaves a small remainder that must be drained.
		_, _ = w.Write(bytes.Repeat([]byte("x"), (1<<20)+4096))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	defer runner.Close()

	for i := 0; i < 3; i++ {
		res := runner.Execute(context.Background(), domain.CheckRequest{
			CommandLine: "builtin://check_http -u " + srv.URL + " -w 5 -c 10",
			Timeout:     5 * time.Second,
		})
		if res.ExitCode != 0 {
			t.Fatalf("keep-alive request %d failed: %+v", i, res)
		}
	}
	if got := newConns.Load(); got != 1 {
		t.Fatalf("expected HTTP keep-alive connection reuse (1 TCP conn across 3 checks), got %d new connections", got)
	}

	// 2. TLS < 1.2 server is rejected by check_http, check_tls, and check_nrpe.
	cert := generateSelfSignedCert(t)
	tls10Ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS10,
		MaxVersion:   tls.VersionTLS10,
	})
	if err != nil {
		t.Fatalf("tls10 listen: %v", err)
	}
	defer func() { _ = tls10Ln.Close() }()
	go func() {
		for {
			c, errAcc := tls10Ln.Accept()
			if errAcc != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				_ = conn.(*tls.Conn).Handshake()
			}(c)
		}
	}()
	h, p, _ := net.SplitHostPort(tls10Ln.Addr().String())

	resTLS := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_tls -H %s -p %s -k", h, p),
		Timeout:     3 * time.Second,
	})
	if resTLS.ExitCode != 2 {
		t.Fatalf("expected check_tls to reject TLS 1.0 server, got %+v", resTLS)
	}
	resNRPE := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_nrpe -H %s -p %s -S -k", h, p),
		Timeout:     3 * time.Second,
	})
	if resNRPE.ExitCode != 2 {
		t.Fatalf("expected check_nrpe to reject TLS 1.0 server, got %+v", resNRPE)
	}
	resHTTP := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_http -u https://%s:%s/ -k", h, p),
		Timeout:     3 * time.Second,
	})
	if resHTTP.ExitCode != 2 {
		t.Fatalf("expected check_http to reject TLS 1.0 server, got %+v", resHTTP)
	}
}

func TestCheckSNMP_RetriesOIDMismatchSpoofCapAndCounter64Precision(t *testing.T) {
	// 1. Crypto-random RequestID is non-sequential.
	sequential := 0
	var prev int32
	for i := 0; i < 16; i++ {
		id, err := randomSNMPRequestID()
		if err != nil || id <= 0 {
			t.Fatalf("randomSNMPRequestID failed: id=%d err=%v", id, err)
		}
		if i > 0 && id == prev+1 {
			sequential++
		}
		prev = id
	}
	if sequential > 2 {
		t.Fatalf("randomSNMPRequestID looks sequential (%d/15 consecutive increments)", sequential)
	}

	// Custom UDP SNMP mock agent supporting: drop-first-N, spoof-flood, OID-mismatch, and Counter64 MaxUint64-1.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("udp listen: %v", err)
	}
	defer func() { _ = pc.Close() }()

	var flakyHits atomic.Int32
	go func() {
		buf := make([]byte, 4096)
		buildResp := func(reqID int64, oid string, valTLV []byte) []byte {
			oidTLV, _ := encodeBEROID(oid)
			vbResp := encodeBERTLV(asn1Sequence, append(oidTLV, valTLV...))
			vbRespList := encodeBERTLV(asn1Sequence, vbResp)
			var pduBody []byte
			pduBody = append(pduBody, encodeBERInt(reqID)...)
			pduBody = append(pduBody, encodeBERInt(0)...)
			pduBody = append(pduBody, encodeBERInt(0)...)
			pduBody = append(pduBody, vbRespList...)
			var msgBody []byte
			msgBody = append(msgBody, encodeBERInt(snmpVersion2c)...)
			msgBody = append(msgBody, encodeBERTLV(asn1OctetString, []byte("pub"))...)
			msgBody = append(msgBody, encodeBERTLV(snmpPDUGetResponse, pduBody)...)
			return encodeBERTLV(asn1Sequence, msgBody)
		}
		for {
			n, remote, errRead := pc.ReadFrom(buf)
			if errRead != nil {
				return
			}
			_, msgBody, _, err := decodeBERTLV(buf[:n])
			if err != nil {
				continue
			}
			_, _, rest, _ := decodeBERTLV(msgBody)
			_, _, rest, _ = decodeBERTLV(rest)
			_, pduBody, _, _ := decodeBERTLV(rest)
			_, reqIDB, pduRest, _ := decodeBERTLV(pduBody)
			reqID, _ := decodeBERInt(reqIDB)
			_, _, pduRest, _ = decodeBERTLV(pduRest)
			_, _, pduRest, _ = decodeBERTLV(pduRest)
			_, vbList, _, _ := decodeBERTLV(pduRest)
			_, vbEntry, _, _ := decodeBERTLV(vbList)
			_, oidB, _, _ := decodeBERTLV(vbEntry)
			reqOID, _ := decodeBEROID(oidB)

			switch reqOID {
			case "1.3.6.1.4.1.9999.10.0":
				// Drop first 2 requests, reply on 3rd (verifies -r 2 retry logic).
				if flakyHits.Add(1) < 3 {
					continue
				}
				_, _ = pc.WriteTo(buildResp(reqID, reqOID, encodeBERInt(42)), remote)
			case "1.3.6.1.4.1.9999.11.0":
				// Reply with mismatched OID.
				_, _ = pc.WriteTo(buildResp(reqID, "1.3.6.1.4.1.9999.99.9", encodeBERInt(10)), remote)
			case "1.3.6.1.4.1.9999.12.0":
				// Flood 40 spoofed responses with wrong RequestID.
				for i := 0; i < 40; i++ {
					_, _ = pc.WriteTo(buildResp(reqID^0x5555, reqOID, encodeBERInt(1)), remote)
				}
			case "1.3.6.1.4.1.9999.13.0":
				// Counter64 = MaxUint64 - 1 (18446744073709551614): impossible to distinguish
				// from MaxUint64 (18446744073709551615) in IEEE 754 float64!
				_, _ = pc.WriteTo(buildResp(reqID, reqOID, encodeTestBERUint(asn1Counter64, math.MaxUint64-1)), remote)
			}
		}
	}()

	host, port, _ := net.SplitHostPort(pc.LocalAddr().String())
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	ctx := context.Background()

	// 2. Bounded UDP retries succeed when first 2 packets drop.
	resRetry := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C pub -o 1.3.6.1.4.1.9999.10.0 -r 2", host, port),
		Timeout:     3 * time.Second,
	})
	if resRetry.ExitCode != 0 || !strings.Contains(resRetry.Output, "42") {
		t.Fatalf("expected SNMP retry to succeed on 3rd attempt, got %+v", resRetry)
	}

	// 3. Mismatched response OID is rejected with UNKNOWN (3).
	resMismatch := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C pub -o 1.3.6.1.4.1.9999.11.0 -r 0", host, port),
		Timeout:     2 * time.Second,
	})
	if resMismatch.ExitCode != 3 || !strings.Contains(resMismatch.Output, "does not match requested OID") {
		t.Fatalf("expected OID mismatch exit 3, got %+v", resMismatch)
	}

	// 4. Spoofed UDP packet flood hits bounded packet read cap cleanly without hanging.
	resFlood := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C pub -o 1.3.6.1.4.1.9999.12.0 -r 0", host, port),
		Timeout:     2 * time.Second,
	})
	if resFlood.ExitCode != 2 || !strings.Contains(resFlood.Output, "exceeded max mismatched UDP packets") {
		t.Fatalf("expected bounded spoof flood exit 2, got %+v", resFlood)
	}

	// 5. Counter64 MaxUint64-1 vs threshold MaxUint64 must be OK (exact uint64 comparison, no float64 rounding!).
	resC64OK := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C pub -o 1.3.6.1.4.1.9999.13.0 -c 18446744073709551615 -r 0", host, port),
		Timeout:     2 * time.Second,
	})
	if resC64OK.ExitCode != 0 || !strings.Contains(resC64OK.Output, "18446744073709551614") {
		t.Fatalf("expected Counter64 MaxUint64-1 < MaxUint64 to be OK, got %+v", resC64OK)
	}
	resC64Crit := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C pub -o 1.3.6.1.4.1.9999.13.0 -c 18446744073709551614 -r 0", host, port),
		Timeout:     2 * time.Second,
	})
	if resC64Crit.ExitCode != 2 {
		t.Fatalf("expected Counter64 MaxUint64-1 >= MaxUint64-1 to be CRITICAL, got %+v", resC64Crit)
	}
}

func TestCheckICMP_UniqueConcurrentIdentitiesAndClockDI(t *testing.T) {
	const workers = 32
	type key struct {
		id      uint16
		baseSeq uint16
		token   uint64
	}
	var (
		mu   sync.Mutex
		seen = make(map[key]struct{}, workers*4)
		wg   sync.WaitGroup
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				id, seq, tok := nextICMPIdentity(3)
				k := key{id: id, baseSeq: seq, token: tok}
				mu.Lock()
				if _, dup := seen[k]; dup {
					mu.Unlock()
					t.Errorf("duplicate ICMP identity %+v", k)
					return
				}
				seen[k] = struct{}{}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	// Verify injected FakeClock controls CheckTime and deterministic check_sim output.
	fixed := time.Date(2026, 3, 10, 14, 30, 0, 0, time.UTC)
	fakeClk := clock.NewFake(fixed)
	runner := NewHybridRunner(WithClock(fakeClk))

	r1 := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: "builtin://check_sim --mode wave --metric cpu --base 50 --amp 10",
	})
	r2 := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: "builtin://check_sim --mode wave --metric cpu --base 50 --amp 10",
	})
	if !r1.CheckTime.Equal(fixed) || r1.Output != r2.Output {
		t.Fatalf("expected deterministic FakeClock check_sim output: r1=%+v r2=%+v", r1, r2)
	}
}

func TestMultiNotifier_CustomChannelRegistryClockAndImmutableSMTPConfig(t *testing.T) {
	fixed := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	fakeClk := clock.NewFake(fixed)

	host, port, getMessages := startMockSMTPServer(t)
	n := NewMultiNotifier(
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithNotifierClock(fakeClk),
		WithNotifierNetPolicy(loopbackWebhookPolicy()),
		WithNotifierSMTPConfig(SMTPConfig{
			Host: host,
			Port: port,
			From: "injected@shinken.local",
		}),
	)

	// Mutating env vars AFTER construction MUST NOT affect injected SMTPConfig.
	t.Setenv("SHINKEN_SMTP_HOST", "192.0.2.99")
	t.Setenv("SHINKEN_SMTP_FROM", "mutated@evil.local")

	resSMTP := n.Send(context.Background(), domain.NotificationRequest{
		ID:               "smtp-di",
		HostName:         "app-01",
		NotificationType: "PROBLEM",
		State:            "DOWN",
		ContactEmail:     "ops@example.com",
		CommandLine:      "builtin://notify_smtp",
	})
	if !resSMTP.Success || !resSMTP.SentAt.Equal(fixed) {
		t.Fatalf("injected SMTPConfig/Clock send failed: %+v", resSMTP)
	}
	msgs := getMessages()
	if len(msgs) != 1 || msgs[0].MailFrom != "<injected@shinken.local>" || !strings.Contains(msgs[0].Data, fixed.Format(time.RFC1123Z)) {
		t.Fatalf("expected construction-time SMTPConfig & FakeClock Date header, got %+v", msgs)
	}

	// Register custom channel dynamically without modifying switch statements.
	n.Register("pagerduty", func(_ context.Context, env NotifierEnv, args []string, req domain.NotificationRequest) domain.NotificationResult {
		return domain.NotificationResult{
			Success: true,
			Output:  fmt.Sprintf("pd:%s:%s:%s", req.HostName, strings.Join(args, ","), env.Clock.Now().Format(time.RFC3339)),
		}
	})
	resPD := n.Send(context.Background(), domain.NotificationRequest{
		ID:          "pd-1",
		HostName:    "checkout-01",
		CommandLine: "builtin://pagerduty sev1 payments",
	})
	if !resPD.Success || resPD.Output != "pd:checkout-01:sev1,payments:2026-05-01T09:00:00Z" || resPD.RequestID != "pd-1" {
		t.Fatalf("custom registered channel failed: %+v", resPD)
	}
}

// Verify buildICMPEchoPacket checksum and header layout remain valid.
func TestICMPPacketChecksum(t *testing.T) {
	pkt := buildICMPEchoPacket(icmpTypeEchoReqV4, 0x1234, 7, []byte("hello-shinken"))
	if binary.BigEndian.Uint16(pkt[4:6]) != 0x1234 || binary.BigEndian.Uint16(pkt[6:8]) != 7 {
		t.Fatalf("unexpected ICMP header fields")
	}
	if cs := icmpChecksum(pkt); cs != 0 {
		t.Fatalf("expected RFC 1071 verification checksum == 0, got 0x%04x", cs)
	}
}

func TestMultiNotifier_SMTPInheritsStrictPolicyByDefault(t *testing.T) {
	host, port, _ := startMockSMTPServer(t)
	strict := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)))
	res := strict.Send(context.Background(), domain.NotificationRequest{
		ID:               "smtp-strict-block",
		HostName:         "app-01",
		NotificationType: "PROBLEM",
		State:            "DOWN",
		ContactEmail:     "ops@example.com",
		CommandLine:      fmt.Sprintf("builtin://notify_smtp -H %s -p %s -f alerts@example.com -t ops@example.com", host, port),
	})
	if res.Success || !strings.Contains(res.Error, netguard.ErrBlockedAddress.Error()) {
		t.Fatalf("expected default strict SMTP policy to block loopback, got %+v", res)
	}
}

func TestCheckICMP_RejectsInvalidTimeoutAndBlocksAnyBadResolvedIP(t *testing.T) {
	runner := NewHybridRunner()
	for _, badT := range []string{"NaN", "Inf", "-Inf", "-1", "0", "120"} {
		res := runner.Execute(context.Background(), domain.CheckRequest{
			CommandLine: "builtin://check_icmp -H 93.184.216.34 -t " + badT,
		})
		if res.ExitCode != 3 {
			t.Errorf("check_icmp -t %s expected exit 3 UNKNOWN, got %d (%s)", badT, res.ExitCode, res.Output)
		}
	}

	// Verify resolveTargetIP rejects when ANY returned IP violates policy.
	dialer := netguard.NewSafeDialer(netguard.DefaultStrictPolicy())
	if _, err := resolveTargetIP(context.Background(), dialer, "169.254.169.254"); !errors.Is(err, netguard.ErrBlockedAddress) {
		t.Fatalf("expected resolveTargetIP to block literal IMDS, got %v", err)
	}
}

func TestMultiNotifier_WebhookPayloadOmitsSecretsAndSensitiveFields(t *testing.T) {
	var rawBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	fixed := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	n := NewMultiNotifier(
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithNotifierNetPolicy(loopbackWebhookPolicy()),
		WithNotifierClock(clock.NewFake(fixed)),
	)
	res := n.Send(context.Background(), domain.NotificationRequest{
		ID:               "req-secret-1",
		Kind:             "notification",
		ObjectType:       domain.ObjectService,
		HostName:         "api-01",
		ServiceDesc:      "HTTPS",
		NotificationType: "PROBLEM",
		State:            "CRITICAL",
		Output:           "503 Service Unavailable",
		Author:           "alice",
		Comment:          "investigating",
		ContactName:      "oncall",
		ContactEmail:     "oncall-private@example.com",
		CommandName:      "notify-webhook",
		CommandLine:      "builtin://notify_webhook " + srv.URL + " --token=super-secret-cli-token",
		CommandArgs:      []string{"builtin://notify_webhook", srv.URL, "super-secret-arg-token"},
	})
	if !res.Success {
		t.Fatalf("webhook failed: %+v", res)
	}
	bodyStr := string(rawBody)
	for _, secret := range []string{
		"command_line",
		"command_args",
		"contact_email",
		"super-secret-cli-token",
		"super-secret-arg-token",
		"oncall-private@example.com",
	} {
		if strings.Contains(bodyStr, secret) {
			t.Fatalf("webhook payload leaked forbidden field/value %q in %s", secret, bodyStr)
		}
	}
	for _, expected := range []string{
		`"request_id":"req-secret-1"`,
		`"host_name":"api-01"`,
		`"service_desc":"HTTPS"`,
		`"author":"alice"`,
		`"comment":"investigating"`,
		`"sent_at":"2026-08-01T10:00:00Z"`,
	} {
		if !strings.Contains(bodyStr, expected) {
			t.Fatalf("webhook payload missing expected %s in %s", expected, bodyStr)
		}
	}
}

func TestExternalExec_FailsClosedWithoutAllowedDirUnlessOptIn(t *testing.T) {
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	// Runner with AllowExternal=true and empty AllowedDir fails closed by default.
	rClosed := NewHybridRunner(WithAllowExternal(true))
	resClosed := rClosed.ExecuteArgs(context.Background(), []string{selfExe, "-test.list=^TestICMPPacketChecksum$"}, 5*time.Second)
	if resClosed.ExitCode != 3 || !strings.Contains(resClosed.Error, "AllowUnconfinedExternal") {
		t.Fatalf("expected fail-closed error without AllowedDir, got %+v", resClosed)
	}

	// Notifier with AllowExternal=true and empty AllowedDir fails closed by default.
	nClosed := NewMultiNotifier(slog.New(slog.NewTextHandler(io.Discard, nil)), WithNotifierAllowExternal(true))
	resNClosed := nClosed.SendArgs(context.Background(), []string{selfExe, "-test.list=^TestICMPPacketChecksum$"}, domain.NotificationRequest{Timeout: 5 * time.Second})
	if resNClosed.Success || !strings.Contains(resNClosed.Error, "AllowUnconfinedExternal") {
		t.Fatalf("expected notifier fail-closed error without AllowedDir, got %+v", resNClosed)
	}

	// Explicit AllowUnconfinedExternal permits execution.
	rOpen := NewHybridRunner(WithAllowExternal(true), WithAllowUnconfinedExternal(true))
	resOpen := rOpen.ExecuteArgs(context.Background(), []string{selfExe, "-test.list=^TestICMPPacketChecksum$"}, 5*time.Second)
	if resOpen.ExitCode != 0 || !strings.Contains(resOpen.Output, "TestICMPPacketChecksum") {
		t.Fatalf("expected AllowUnconfinedExternal execution to succeed, got %+v", resOpen)
	}
}

func TestExternalExec_PS1QuoteAndControlCharRejection(t *testing.T) {
	for _, bad := range []string{
		`arg"with"quote`,
		"arg\twith\ttab",
		"arg\rwith\rcr",
		"arg\nwith\nlf",
		"arg\x01ctrl",
		"arg\x7fdel",
	} {
		if err := validateExternalArgsForOS("windows", `C:\plugins\check.ps1`, []string{bad}); err == nil {
			t.Errorf("expected .ps1 rejection for %q, got nil", bad)
		}
	}
	if err := validateExternalArgsForOS("windows", `C:\plugins\check.ps1`, []string{"safe_value-123.txt", "a b"}); err != nil {
		t.Errorf("expected safe .ps1 args to pass, got %v", err)
	}
}

func TestHybridRunner_ExplicitPathOverridesBuiltinInsideAllowedDir(t *testing.T) {
	dir := t.TempDir()
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	exeBytes, err := os.ReadFile(selfExe)
	if err != nil {
		t.Fatalf("read executable: %v", err)
	}
	// Pick a custom builtin name matching our external binary filename (with OS extension).
	overrideName := "check_override_probe" + filepath.Ext(selfExe)
	overridePath := filepath.Join(dir, overrideName)
	if err := os.WriteFile(overridePath, exeBytes, 0o755); err != nil {
		t.Fatalf("write override bin: %v", err)
	}

	runner := NewHybridRunner(WithAllowedPluginDir(dir))
	runner.Register(overrideName, func(_ context.Context, _ []string) (int, string) {
		return 0, "BUILTIN_RESPONSE"
	})

	// Bare name and builtin:// still resolve to builtin.
	if res := runner.ExecuteArgs(context.Background(), []string{overrideName}, 5*time.Second); res.Output != "BUILTIN_RESPONSE" {
		t.Fatalf("expected bare name to resolve to builtin, got %+v", res)
	}
	if res := runner.ExecuteArgs(context.Background(), []string{"builtin://" + overrideName}, 5*time.Second); res.Output != "BUILTIN_RESPONSE" {
		t.Fatalf("expected builtin:// to resolve to builtin, got %+v", res)
	}

	// Explicit path inside AllowedDir executes external override.
	resExt := runner.ExecuteArgs(context.Background(), []string{overridePath, "-test.list=^TestICMPPacketChecksum$"}, 10*time.Second)
	if resExt.ExitCode != 0 || !strings.Contains(resExt.Output, "TestICMPPacketChecksum") {
		t.Fatalf("expected explicit path override to run external binary, got %+v", resExt)
	}
}

func TestCheckHTTP_RedirectFlagPathJoinAndErrorURLSanitization(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("status-ok"))
	})
	mux.HandleFunc("/redir", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/status", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	ctx := context.Background()

	// -H https://example.com -u status inserts leading '/' cleanly.
	resJoin := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -H " + srv.URL + " -u status -s status-ok",
		Timeout:     3 * time.Second,
	})
	if resJoin.ExitCode != 0 {
		t.Fatalf("expected -H <url> -u status to hit /status, got %+v", resJoin)
	}

	// -f=false disables following redirects and returns 302.
	resNoFollow := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + "/redir -f=false -e 302",
		Timeout:     3 * time.Second,
	})
	if resNoFollow.ExitCode != 0 {
		t.Fatalf("expected -f=false to stop at 302, got %+v", resNoFollow)
	}
	resNoFollowLong := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + "/redir --follow-redirects=false -e 302",
		Timeout:     3 * time.Second,
	})
	if resNoFollowLong.ExitCode != 0 {
		t.Fatalf("expected --follow-redirects=false to stop at 302, got %+v", resNoFollowLong)
	}

	// Error output strips userinfo and query parameters.
	resSan := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u http://alice:superpass@169.254.169.254/latest?token=secretval",
		Timeout:     2 * time.Second,
	})
	if resSan.ExitCode != 2 {
		t.Fatalf("expected CRITICAL for blocked URL, got %+v", resSan)
	}
	for _, leak := range []string{"alice", "superpass", "token=secretval"} {
		if strings.Contains(resSan.Output, leak) {
			t.Fatalf("check_http error leaked %q in %q", leak, resSan.Output)
		}
	}
}

func TestCheckSNMP_CommunityRedactedSkipsBadPacketsAndCapsVarBinds(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("udp listen: %v", err)
	}
	defer func() { _ = pc.Close() }()

	buildResp := func(ver int64, comm string, reqID int64, oid string, valTLV []byte) []byte {
		oidTLV, _ := encodeBEROID(oid)
		vbResp := encodeBERTLV(asn1Sequence, append(oidTLV, valTLV...))
		vbRespList := encodeBERTLV(asn1Sequence, vbResp)
		var pduBody []byte
		pduBody = append(pduBody, encodeBERInt(reqID)...)
		pduBody = append(pduBody, encodeBERInt(0)...)
		pduBody = append(pduBody, encodeBERInt(0)...)
		pduBody = append(pduBody, vbRespList...)
		var msgBody []byte
		msgBody = append(msgBody, encodeBERInt(ver)...)
		msgBody = append(msgBody, encodeBERTLV(asn1OctetString, []byte(comm))...)
		msgBody = append(msgBody, encodeBERTLV(snmpPDUGetResponse, pduBody)...)
		return encodeBERTLV(asn1Sequence, msgBody)
	}

	go func() {
		buf := make([]byte, 4096)
		for {
			n, remote, errRead := pc.ReadFrom(buf)
			if errRead != nil {
				return
			}
			_, msgBody, _, err := decodeBERTLV(buf[:n])
			if err != nil {
				continue
			}
			_, _, rest, _ := decodeBERTLV(msgBody)
			_, _, rest, _ = decodeBERTLV(rest)
			_, pduBody, _, _ := decodeBERTLV(rest)
			_, reqIDB, pduRest, _ := decodeBERTLV(pduBody)
			reqID, _ := decodeBERInt(reqIDB)
			_, _, pduRest, _ = decodeBERTLV(pduRest)
			_, _, pduRest, _ = decodeBERTLV(pduRest)
			_, vbList, _, _ := decodeBERTLV(pduRest)
			_, vbEntry, _, _ := decodeBERTLV(vbList)
			_, oidB, _, _ := decodeBERTLV(vbEntry)
			reqOID, _ := decodeBEROID(oidB)

			switch reqOID {
			case "1.3.6.1.4.1.9999.20.0":
				// Send garbage, wrong version, wrong community, then valid response.
				_, _ = pc.WriteTo([]byte{0x30, 0x05, 0xff}, remote)
				_, _ = pc.WriteTo(buildResp(0, "right-comm", reqID, reqOID, encodeBERInt(1)), remote)
				_, _ = pc.WriteTo(buildResp(snmpVersion2c, "leaked-bad-comm", reqID, reqOID, encodeBERInt(2)), remote)
				_, _ = pc.WriteTo(buildResp(snmpVersion2c, "right-comm", reqID, reqOID, encodeBERInt(77)), remote)
			case "1.3.6.1.4.1.9999.21.0":
				// Only wrong community — must NOT echo community string in error.
				_, _ = pc.WriteTo(buildResp(snmpVersion2c, "top-secret-wrong-comm", reqID, reqOID, encodeBERInt(9)), remote)
			}
		}
	}()

	host, port, _ := net.SplitHostPort(pc.LocalAddr().String())
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))

	resSkip := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C right-comm -o 1.3.6.1.4.1.9999.20.0 -r 0", host, port),
		Timeout:     2 * time.Second,
	})
	if resSkip.ExitCode != 0 || !strings.Contains(resSkip.Output, "77") {
		t.Fatalf("expected SNMP to skip malformed/wrong-ver/wrong-comm datagrams, got %+v", resSkip)
	}

	resRedact := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C right-comm -o 1.3.6.1.4.1.9999.21.0 -r 0", host, port),
		Timeout:     400 * time.Millisecond,
	})
	if resRedact.ExitCode == 0 {
		t.Fatalf("expected non-OK when only wrong community returned, got %+v", resRedact)
	}
	if strings.Contains(resRedact.Output, "top-secret-wrong-comm") || strings.Contains(resRedact.Output, "right-comm") {
		t.Fatalf("SNMP error leaked community string: %q", resRedact.Output)
	}

	// Verify varbind cap (max 64).
	oidTLV, _ := encodeBEROID("1.3.6.1.2.1.1.1.0")
	singleVB := encodeBERTLV(asn1Sequence, append(oidTLV, encodeBERInt(1)...))
	var vbListBody []byte
	for i := 0; i < snmpMaxVarBinds+1; i++ {
		vbListBody = append(vbListBody, singleVB...)
	}
	var pduBody []byte
	pduBody = append(pduBody, encodeBERInt(1)...)
	pduBody = append(pduBody, encodeBERInt(0)...)
	pduBody = append(pduBody, encodeBERInt(0)...)
	pduBody = append(pduBody, encodeBERTLV(asn1Sequence, vbListBody)...)
	var msgBody []byte
	msgBody = append(msgBody, encodeBERInt(snmpVersion2c)...)
	msgBody = append(msgBody, encodeBERTLV(asn1OctetString, []byte("pub"))...)
	msgBody = append(msgBody, encodeBERTLV(snmpPDUGetResponse, pduBody)...)
	oversized := encodeBERTLV(asn1Sequence, msgBody)
	if _, err := decodeSNMPv2cResponse(oversized); err == nil || !strings.Contains(err.Error(), "varbind") {
		t.Fatalf("expected varbind cap error for %d varbinds, got %v", snmpMaxVarBinds+1, err)
	}
}

func TestCheckNRPE_RejectsNULAndBangInjection(t *testing.T) {
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	for _, argv := range [][]string{
		{"builtin://check_nrpe", "-H", "127.0.0.1", "-c", "check_load!evil"},
		{"builtin://check_nrpe", "-H", "127.0.0.1", "-c", "check_load\x00evil"},
		{"builtin://check_nrpe", "-H", "127.0.0.1", "-c", "check_load", "-a", "1!2"},
		{"builtin://check_nrpe", "-H", "127.0.0.1", "-c", "check_load", "-a", "1\x002"},
		{"builtin://check_nrpe", "-H", "127.0.0.1", "-c", "check_load", "extra!arg"},
	} {
		res := runner.ExecuteArgs(context.Background(), argv, 2*time.Second)
		if res.ExitCode != 3 || !strings.Contains(res.Output, "forbidden character") {
			t.Fatalf("expected NRPE forbidden char rejection for %v, got %+v", argv, res)
		}
	}
}

func TestMultiNotifier_WrapImplicitSMTPTLS_EnforcesTLS12(t *testing.T) {
	cert := generateSelfSignedCert(t)
	ln12, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls12 listen: %v", err)
	}
	defer func() { _ = ln12.Close() }()
	go func() {
		if c, errAcc := ln12.Accept(); errAcc == nil {
			defer func() { _ = c.Close() }()
			_ = c.(*tls.Conn).Handshake()
		}
	}()

	rawConn, err := net.DialTimeout("tcp", ln12.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = rawConn.Close() }()
	tlsConn, err := wrapImplicitSMTPTLS(context.Background(), rawConn, "127.0.0.1", &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("expected implicit TLS 1.2 handshake to succeed, got %v", err)
	}
	_ = tlsConn.Close()

	ln10, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS10,
		MaxVersion:   tls.VersionTLS10,
	})
	if err != nil {
		t.Fatalf("tls10 listen: %v", err)
	}
	defer func() { _ = ln10.Close() }()
	go func() {
		if c, errAcc := ln10.Accept(); errAcc == nil {
			defer func() { _ = c.Close() }()
			_ = c.(*tls.Conn).Handshake()
		}
	}()

	raw10, err := net.DialTimeout("tcp", ln10.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial tls10: %v", err)
	}
	defer func() { _ = raw10.Close() }()
	if _, err := wrapImplicitSMTPTLS(context.Background(), raw10, "127.0.0.1", &tls.Config{InsecureSkipVerify: true}); err == nil {
		t.Fatal("expected implicit SMTPS helper to reject TLS 1.0 server")
	}
}

func TestExternalExec_WindowsPipeHoldingGrandchildDoesNotStall(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-only job-object pipe-cleanup test")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "detach_pipe.cmd")
	// Spawn a grandchild inheriting stdout pipe (sleeping 10s), while parent exits immediately.
	// With early closeJob on direct-child exit, cmd.Wait() finishes well below externalWaitDelay (2s).
	cmdContent := "@echo off\r\necho parent-done\r\nstart \"\" /B ping -n 10 127.0.0.1 >nul\r\nexit /b 0\r\n"
	if err := os.WriteFile(script, []byte(cmdContent), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := NewHybridRunner(WithAllowedPluginDir(dir))
	start := time.Now()
	res := runner.ExecuteArgs(context.Background(), []string{"detach_pipe.cmd"}, 8*time.Second)
	elapsed := time.Since(start)
	if res.ExitCode != 0 || !strings.Contains(res.Output, "parent-done") {
		t.Fatalf("unexpected result: %+v", res)
	}
	if elapsed >= externalWaitDelay {
		t.Fatalf("expected early closeJob to avoid WaitDelay (%s), took %s", externalWaitDelay, elapsed)
	}
}

func TestCheckSNMP_UsesWallClockDeadlineWithFakeClock(t *testing.T) {
	// L14: A FakeClock in the distant past must NOT cause conn.SetDeadline to expire immediately.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("udp listen: %v", err)
	}
	defer func() { _ = pc.Close() }()

	go func() {
		buf := make([]byte, 4096)
		n, remote, errRead := pc.ReadFrom(buf)
		if errRead != nil {
			return
		}
		_, msgBody, _, err := decodeBERTLV(buf[:n])
		if err != nil {
			return
		}
		_, _, rest, _ := decodeBERTLV(msgBody)
		_, _, rest, _ = decodeBERTLV(rest)
		_, pduBody, _, _ := decodeBERTLV(rest)
		_, reqIDB, pduRest, _ := decodeBERTLV(pduBody)
		reqID, _ := decodeBERInt(reqIDB)
		_, _, pduRest, _ = decodeBERTLV(pduRest)
		_, _, pduRest, _ = decodeBERTLV(pduRest)
		_, vbList, _, _ := decodeBERTLV(pduRest)
		_, vbEntry, _, _ := decodeBERTLV(vbList)
		_, oidB, _, _ := decodeBERTLV(vbEntry)
		reqOID, _ := decodeBEROID(oidB)

		oidTLV, _ := encodeBEROID(reqOID)
		vbResp := encodeBERTLV(asn1Sequence, append(oidTLV, encodeBERInt(77)...))
		vbRespList := encodeBERTLV(asn1Sequence, vbResp)
		var respPDU []byte
		respPDU = append(respPDU, encodeBERInt(reqID)...)
		respPDU = append(respPDU, encodeBERInt(0)...)
		respPDU = append(respPDU, encodeBERInt(0)...)
		respPDU = append(respPDU, vbRespList...)
		var respMsg []byte
		respMsg = append(respMsg, encodeBERInt(snmpVersion2c)...)
		respMsg = append(respMsg, encodeBERTLV(asn1OctetString, []byte("pub"))...)
		respMsg = append(respMsg, encodeBERTLV(snmpPDUGetResponse, respPDU)...)
		_, _ = pc.WriteTo(encodeBERTLV(asn1Sequence, respMsg), remote)
	}()

	host, port, _ := net.SplitHostPort(pc.LocalAddr().String())
	pastClock := clock.NewFake(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()), WithClock(pastClock))
	res := runner.Execute(context.Background(), domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C pub -o 1.3.6.1.4.1.9999.1.0 -r 0", host, port),
		Timeout:     3 * time.Second,
	})
	if res.ExitCode != 0 || !strings.Contains(res.Output, "77") {
		t.Fatalf("expected SNMP to succeed under past FakeClock using wall-clock socket deadline, got %+v", res)
	}
}

func TestMultiNotifier_CachesSanitizedEnvAtConstruction(t *testing.T) {
	// L15: MultiNotifier populates cachedEnv at construction so external alerts do not rescan os.Environ().
	t.Setenv("NAGIOS_CACHED_TEST", "before_construct")
	dir := t.TempDir()
	var scriptPath string
	if runtime.GOOS == "windows" {
		scriptPath = filepath.Join(dir, "print_env.cmd")
		if err := os.WriteFile(scriptPath, []byte("@echo off\r\necho %NAGIOS_CACHED_TEST%:%NAGIOS_LATE_MUTATION%\r\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	} else {
		scriptPath = filepath.Join(dir, "print_env.sh")
		if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho \"$NAGIOS_CACHED_TEST:$NAGIOS_LATE_MUTATION\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	n := NewMultiNotifier(
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithNotifierAllowedPluginDir(dir),
	)
	if n.cachedEnv == nil {
		t.Fatal("expected MultiNotifier.cachedEnv populated at construction")
	}

	// Mutate OS env AFTER construction: cachedEnv must not re-scan os.Environ().
	t.Setenv("NAGIOS_LATE_MUTATION", "should_not_appear")
	res := n.SendArgs(context.Background(), []string{filepath.Base(scriptPath)}, domain.NotificationRequest{
		ID: "cached-env", HostName: "h1", Timeout: 5 * time.Second,
	})
	if !res.Success {
		t.Fatalf("cachedEnv notifier failed: %+v", res)
	}
	if !strings.Contains(res.Output, "before_construct") || strings.Contains(res.Output, "should_not_appear") {
		t.Fatalf("expected construction-time cachedEnv without per-alert os.Environ rescan, got %q", res.Output)
	}
}
