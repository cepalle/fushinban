// SPDX-License-Identifier: AGPL-3.0-or-later

package plugins

import (
	"context"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
)

func TestCheckSNMP_NagiosRanges(t *testing.T) {
	mib := map[string][]byte{
		"1.3.6.1.4.1.9999.20.0": encodeBERInt(15),
		"1.3.6.1.4.1.9999.21.0": encodeBERInt(-15),
		"1.3.6.1.4.1.9999.22.0": encodeTestBERUint(asn1Counter64, math.MaxUint64-1),
	}
	host, port := startMockSNMPv2cAgent(t, "pub", mib)
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	ctx := context.Background()

	cases := []struct {
		name     string
		args     string
		wantCode int
	}{
		{"inside_alert_crit", "-o 1.3.6.1.4.1.9999.20.0 -c @10:20", 2},
		{"inside_alert_ok_outside", "-o 1.3.6.1.4.1.9999.20.0 -c @16:20", 0},
		{"min_bound_warn", "-o 1.3.6.1.4.1.9999.20.0 -w 20:", 1},
		{"min_bound_ok", "-o 1.3.6.1.4.1.9999.20.0 -w 15:", 0},
		{"neg_inf_crit", "-o 1.3.6.1.4.1.9999.20.0 -c ~:10", 2},
		{"neg_inf_ok", "-o 1.3.6.1.4.1.9999.20.0 -c ~:15", 0},
		{"band_ok", "-o 1.3.6.1.4.1.9999.20.0 -w 10:20", 0},
		{"band_warn_low", "-o 1.3.6.1.4.1.9999.20.0 -w 16:20", 1},
		{"negative_band_ok", "-o 1.3.6.1.4.1.9999.21.0 -c -20:-10", 0},
		{"negative_band_crit", "-o 1.3.6.1.4.1.9999.21.0 -c -10:0", 2},
		{"negative_inside_warn", "-o 1.3.6.1.4.1.9999.21.0 -w @-20:-10", 1},
		{"negative_neg_inf_crit", "-o 1.3.6.1.4.1.9999.21.0 -c ~:-20", 2},
		{"counter64_exact_inside_crit", "-o 1.3.6.1.4.1.9999.22.0 -c @18446744073709551614:18446744073709551614", 2},
		{"counter64_exact_outside_ok", "-o 1.3.6.1.4.1.9999.22.0 -c ~:18446744073709551614", 0},
		{"invalid_range_unknown", "-o 1.3.6.1.4.1.9999.20.0 -w 20:10", 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := runner.Execute(ctx, domain.CheckRequest{
				CommandLine: fmt.Sprintf("builtin://check_snmp -H %s -p %s -C pub %s", host, port, tc.args),
				Timeout:     3 * time.Second,
			})
			if res.ExitCode != tc.wantCode {
				t.Fatalf("args=%q exit=%d want=%d output=%q", tc.args, res.ExitCode, tc.wantCode, res.Output)
			}
		})
	}
}

func TestCheckHTTP_FlagsAndNagiosRanges(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/created":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("created-ok"))
		case "/redir":
			http.Redirect(w, r, "/created", http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ready"))
		}
	}))
	defer srv.Close()

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer tlsSrv.Close()
	tlsURL, _ := url.Parse(tlsSrv.URL)
	th, tp, _ := net.SplitHostPort(tlsURL.Host)

	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	ctx := context.Background()

	// -e status list accepts 201 when listed and rejects when omitted.
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + "/created -e 200,201,204 -s created-ok",
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected 201 accepted in -e list, got %+v", res)
	}
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + "/created -e 200,204",
		Timeout:     3 * time.Second,
	}); res.ExitCode != 2 {
		t.Fatalf("expected 201 rejected when absent from -e list, got %+v", res)
	}
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + "/created -e 200,bad",
		Timeout:     3 * time.Second,
	}); res.ExitCode != 3 {
		t.Fatalf("expected exit 3 for invalid -e list, got %+v", res)
	}

	// -f=false stops redirects cleanly; -f=true follows them to 201.
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + "/redir -f=false -e 302",
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected -f=false to see 302, got %+v", res)
	}
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + "/redir -f=true -e 201 -s created-ok",
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected -f=true to follow redirect to 201, got %+v", res)
	}

	// -S with -H/-p/-k uses HTTPS.
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_http -H %s -p %s -S -k -e 200,204", th, tp),
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected HTTPS -S check to succeed, got %+v", res)
	}

	// Nagios range thresholds on check_http response time.
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + " -w ~:10 -c ~:20",
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected ~:10 OK, got %+v", res)
	}
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + " -w 10: -c ~:20",
		Timeout:     3 * time.Second,
	}); res.ExitCode != 1 {
		t.Fatalf("expected 10: WARNING on sub-10s response, got %+v", res)
	}
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + " -c @0:10",
		Timeout:     3 * time.Second,
	}); res.ExitCode != 2 {
		t.Fatalf("expected @0:10 CRITICAL on sub-10s response, got %+v", res)
	}
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: "builtin://check_http -u " + srv.URL + " -w 10:5",
		Timeout:     3 * time.Second,
	}); res.ExitCode != 3 {
		t.Fatalf("expected exit 3 for invalid range on check_http, got %+v", res)
	}
}

func TestCheckTCPAndDNS_NagiosRanges(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, errAcc := ln.Accept()
			if errAcc != nil {
				return
			}
			_ = c.Close()
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	runner := NewHybridRunner(WithNetPolicy(loopbackMonitoringPolicy()))
	ctx := context.Background()

	// check_tcp range thresholds (ms).
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_tcp -H %s -p %s -w ~:10000 -c ~:20000", host, port),
		Timeout:     3 * time.Second,
	}); res.ExitCode != 0 {
		t.Fatalf("expected check_tcp ~:10000 OK, got %+v", res)
	}
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_tcp -H %s -p %s -w 10000: -c ~:20000", host, port),
		Timeout:     3 * time.Second,
	}); res.ExitCode != 1 {
		t.Fatalf("expected check_tcp 10000: WARNING, got %+v", res)
	}
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_tcp -H %s -p %s -c @0:10000", host, port),
		Timeout:     3 * time.Second,
	}); res.ExitCode != 2 {
		t.Fatalf("expected check_tcp @0:10000 CRITICAL, got %+v", res)
	}
	if res := runner.Execute(ctx, domain.CheckRequest{
		CommandLine: fmt.Sprintf("builtin://check_tcp -H %s -p %s -c bad:range", host, port),
		Timeout:     3 * time.Second,
	}); res.ExitCode != 3 {
		t.Fatalf("expected check_tcp invalid range exit 3, got %+v", res)
	}

	// check_dns range thresholds (seconds) against loopback literal lookup.
	env := PluginEnv{Policy: netguard.MonitoringPolicy()}
	env.Policy.AllowLoopback = true
	if code, out := checkDNS(ctx, env, []string{"-H", "127.0.0.1", "-a", "127.0.0.1", "-w", "~:10", "-c", "~:20"}); code != 0 {
		t.Fatalf("expected check_dns ~:10 OK, got %d %q", code, out)
	}
	if code, out := checkDNS(ctx, env, []string{"-H", "127.0.0.1", "-w", "10:", "-c", "~:20"}); code != 1 {
		t.Fatalf("expected check_dns 10: WARNING, got %d %q", code, out)
	}
	if code, out := checkDNS(ctx, env, []string{"-H", "127.0.0.1", "-c", "@0:10"}); code != 2 || !strings.Contains(out, "@0:10") {
		t.Fatalf("expected check_dns @0:10 CRITICAL, got %d %q", code, out)
	}
	if code, out := checkDNS(ctx, env, []string{"-H", "127.0.0.1", "-w", "5:1"}); code != 3 {
		t.Fatalf("expected check_dns invalid range exit 3, got %d %q", code, out)
	}
}
