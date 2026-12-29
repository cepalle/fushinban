// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
)

func TestFixPass2_AllowExternalExplicitFalseNotOverriddenByDir(t *testing.T) {
	dir := t.TempDir()

	rDisabled := NewHybridRunner(WithAllowExternal(false), WithAllowedPluginDir(dir))
	if rDisabled.allowExternal {
		t.Fatal("HybridRunner: WithAllowExternal(false) must not be overridden by WithAllowedPluginDir")
	}
	rBackward := NewHybridRunner(WithAllowedPluginDir(dir))
	if !rBackward.allowExternal {
		t.Fatal("HybridRunner: WithAllowedPluginDir alone must preserve backward-compatible allowExternal=true")
	}

	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	nDisabled := NewMultiNotifier(discard, WithNotifierAllowExternal(false), WithNotifierAllowedPluginDir(dir))
	if nDisabled.allowExternal {
		t.Fatal("MultiNotifier options: WithNotifierAllowExternal(false) must not be overridden by WithNotifierAllowedPluginDir")
	}
	nBackward := NewMultiNotifier(discard, WithNotifierAllowedPluginDir(dir))
	if !nBackward.allowExternal {
		t.Fatal("MultiNotifier options: WithNotifierAllowedPluginDir alone must preserve backward-compatible allowExternal=true")
	}

	nChainDisabled := NewMultiNotifier(discard).WithAllowExternal(false).WithAllowedPluginDir(dir)
	if nChainDisabled.allowExternal {
		t.Fatal("MultiNotifier methods: WithAllowExternal(false) must not be overridden by WithAllowedPluginDir")
	}
	nChainBackward := NewMultiNotifier(discard).WithAllowedPluginDir(dir)
	if !nChainBackward.allowExternal {
		t.Fatal("MultiNotifier methods: WithAllowedPluginDir alone must preserve backward-compatible allowExternal=true")
	}
}

func TestFixPass2_BuiltinValidationFixes(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	pol := netguard.MonitoringPolicy()
	pol.AllowLoopback = true
	env := newPluginEnv(pol, nil)

	upperURL := "HTTP://" + strings.TrimPrefix(srv.URL, "http://")
	if code, out := checkHTTP(ctx, env, []string{"-u", upperURL, "-s", "ok"}); code != 0 {
		t.Fatalf("expected uppercase HTTP:// URL to succeed, got %d %q", code, out)
	}
	if code, out := checkHTTP(ctx, env, []string{"-H", upperURL, "-s", "ok"}); code != 0 {
		t.Fatalf("expected uppercase HTTP:// -H to succeed, got %d %q", code, out)
	}

	// checkDNS -a must match exact IP, not substring.
	if code, out := checkDNS(ctx, env, []string{"-H", "127.0.0.1", "-a", "127.0.0"}); code != 2 {
		t.Fatalf("expected check_dns substring '127.0.0' rejected with 2, got %d %q", code, out)
	}
	if code, out := checkDNS(ctx, env, []string{"-H", "127.0.0.1", "-a", "127.0.0.10"}); code != 2 {
		t.Fatalf("expected check_dns '127.0.0.10' rejected with 2, got %d %q", code, out)
	}
	if code, out := checkDNS(ctx, env, []string{"-H", "127.0.0.1", "-a", "127.0.0.1"}); code != 0 {
		t.Fatalf("expected exact check_dns '127.0.0.1' OK, got %d %q", code, out)
	}

	// checkTCP and checkTLS must reject invalid ports.
	for _, badPort := range []string{"0", "-1", "65536"} {
		if code, out := checkTCP(ctx, env, []string{"-H", "127.0.0.1", "-p", badPort}); code != 3 {
			t.Fatalf("check_tcp port=%s expected exit 3, got %d %q", badPort, code, out)
		}
		if code, out := checkTLS(ctx, env, []string{"-H", "127.0.0.1", "-p", badPort}); code != 3 {
			t.Fatalf("check_tls port=%s expected exit 3, got %d %q", badPort, code, out)
		}
	}

	// checkDummy clamps exit code to 0..3.
	for _, tc := range []struct {
		arg  string
		want int
	}{
		{"-1", 3},
		{"0", 0},
		{"1", 1},
		{"2", 2},
		{"3", 3},
		{"4", 3},
		{"99", 3},
	} {
		if code, out := checkDummy(ctx, env, []string{tc.arg, "msg"}); code != tc.want {
			t.Fatalf("check_dummy %s expected %d, got %d %q", tc.arg, tc.want, code, out)
		}
	}
}

func TestFixPass2_NotifierLogSanitizationAndBatchControlChars(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	env := NotifierEnv{Logger: logger}
	req := domain.NotificationRequest{
		Kind:             domain.NotificationKindNotification,
		NotificationType: domain.NotificationType("PROBLEM"),
		ObjectType:       domain.ObjectService,
		HostName:         "web\r\ninjected",
		ServiceDesc:      "HTTP\x1b[31m",
		State:            "CRITICAL",
		ContactName:      "ops",
		CommandName:      "remediate\nline",
		Output:           "boom\r\nFAKE=1",
	}
	channelLog(context.Background(), env, nil, req)
	channelRemediateLog(context.Background(), env, []string{"arg\twith\x07ctrl"}, req)
	logged := buf.String()
	for _, bad := range []string{"\x1b", "\x07", "web\r\n", "boom\r\n"} {
		if strings.Contains(logged, bad) {
			t.Fatalf("expected control char %q sanitized from log output, got %q", bad, logged)
		}
	}

	for _, bad := range []string{"a\tb", "a\x1bb", "a\x07b", "a\rb", "a\nb"} {
		if err := validateExternalArgsForOS("windows", `C:\plugins\alert.cmd`, []string{bad}); err == nil {
			t.Fatalf("expected Windows batch filter to reject control char arg %q", bad)
		}
	}
	if err := validateExternalArgsForOS("windows", `C:\plugins\alert.cmd`, []string{"safe-arg_123"}); err != nil {
		t.Fatalf("unexpected error for safe batch arg: %v", err)
	}
}
