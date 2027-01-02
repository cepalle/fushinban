// SPDX-License-Identifier: AGPL-3.0-or-later

package discovery

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

func TestExpandTargets_CIDRAndCaps(t *testing.T) {
	// Valid mixed list: CIDR /30 (2 usable hosts), single IP, hostname, duplicate ignored.
	got, err := ExpandTargets("192.168.10.0/30, 127.0.0.1 localhost 127.0.0.1")
	if err != nil {
		t.Fatalf("ExpandTargets valid: %v", err)
	}
	want := []string{"192.168.10.1", "192.168.10.2", "127.0.0.1", "localhost"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExpandTargets = %v, want %v", got, want)
	}

	// /24 produces 254 usable hosts (within 256 cap).
	hosts24, err := ExpandTargets("10.0.0.0/24")
	if err != nil {
		t.Fatalf("ExpandTargets /24: %v", err)
	}
	if len(hosts24) != 254 {
		t.Fatalf("expected 254 usable hosts for /24, got %d", len(hosts24))
	}

	// /23 exceeds MaxTargets (256) and must be rejected.
	if _, err := ExpandTargets("10.0.0.0/23"); err == nil {
		t.Fatal("expected error for /23 exceeding 256 targets")
	}

	// /24 + 3 extra hosts = 257 > 256 -> must fail.
	if _, err := ExpandTargets("10.0.0.0/24 10.1.0.1 10.1.0.2 10.1.0.3"); err == nil {
		t.Fatal("expected error for 257 combined targets")
	}

	// >32 ports must be rejected by Scan.
	tooManyPorts := make([]int, 33)
	for i := range tooManyPorts {
		tooManyPorts[i] = 1000 + i
	}
	if _, err := Scan(context.Background(), ScanRequest{Targets: "127.0.0.1", Ports: tooManyPorts}); err == nil {
		t.Fatal("expected error when >32 ports requested")
	}
}

func TestScan_RealSocketsHTTPTitleRulesAndValidCfg(t *testing.T) {
	// 1. Real raw TCP listener (immediately closes accepted connections).
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer tcpLn.Close()
	go func() {
		for {
			c, acceptErr := tcpLn.Accept()
			if acceptErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	tcpPort := tcpLn.Addr().(*net.TCPAddr).Port

	// 2. Real httptest HTTP server with <title> and Server header.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Server", "Shinken-Test-Web/1.0")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><html><head><title>Shinken Billing Portal</title></head><body>ok</body></html>"))
	}))
	defer httpSrv.Close()

	u, err := url.Parse(httpSrv.URL)
	if err != nil {
		t.Fatalf("parse httptest URL: %v", err)
	}
	httpPort, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse httptest port: %v", err)
	}

	// 3. Find a closed port so we verify closed ports are NOT reported.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen closed port: %v", err)
	}
	closedPort := closedLn.Addr().(*net.TCPAddr).Port
	_ = closedLn.Close()

	rules := []domain.DiscoveryRule{
		{
			Name:          "billing-web",
			MatchesPorts:  []int{httpPort},
			MatchesBanner: "billing portal",
			HostTemplate:  "linux-server",
			AddHostGroups: []string{"web-servers", "payments"},
			AddServices:   []string{"Billing HTTP"},
			Realm:         "Europe",
		},
		{
			Name:          "tcp-daemon",
			MatchesPorts:  []int{tcpPort},
			AddHostGroups: []string{"core-network"},
			AddServices:   []string{"Internal RPC"},
		},
		{
			Name:          "non-matching-banner",
			MatchesPorts:  []int{httpPort},
			MatchesBanner: "postgres-admin-panel",
			AddHostGroups: []string{"databases"},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pol := DefaultPolicy()
	pol.AllowLoopback = true
	loopbackScanner := NewScanner(ScannerOptions{Policy: &pol})

	run, err := loopbackScanner.Scan(ctx, ScanRequest{
		Targets:      "127.0.0.1",
		Ports:        []int{tcpPort, httpPort, closedPort},
		Timeout:      500 * time.Millisecond,
		AllowedCIDRs: []string{"127.0.0.1/32"},
		Rules:        rules,
		TriggeredBy:  "admin",
	})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}

	if run.ID == "" || run.TriggeredBy != "admin" || run.HostsFound != 1 || len(run.Results) != 1 {
		t.Fatalf("unexpected DiscoveryRun summary: id=%q hosts=%d len=%d", run.ID, run.HostsFound, len(run.Results))
	}

	res := run.Results[0]
	if res.Address != "127.0.0.1" {
		t.Fatalf("expected address 127.0.0.1, got %q", res.Address)
	}
	if res.ConfigHostName == "" {
		t.Fatalf("expected ConfigHostName populated on DiscoveryHostResult, got empty")
	}

	// OpenPorts should contain tcpPort & httpPort (sorted) and NOT closedPort.
	wantPorts := []int{tcpPort, httpPort}
	if wantPorts[0] > wantPorts[1] {
		wantPorts[0], wantPorts[1] = wantPorts[1], wantPorts[0]
	}
	if !reflect.DeepEqual(res.OpenPorts, wantPorts) {
		t.Fatalf("OpenPorts = %v, want %v", res.OpenPorts, wantPorts)
	}

	if res.HTTPTitle != "Shinken Billing Portal" {
		t.Fatalf("HTTPTitle = %q, want %q", res.HTTPTitle, "Shinken Billing Portal")
	}
	if res.HostTemplate != "linux-server" {
		t.Fatalf("HostTemplate = %q, want linux-server", res.HostTemplate)
	}
	if !reflect.DeepEqual(res.MatchedRules, []string{"billing-web", "tcp-daemon"}) {
		t.Fatalf("MatchedRules = %v, want [billing-web tcp-daemon]", res.MatchedRules)
	}
	if !reflect.DeepEqual(res.SuggestedGroups, []string{"web-servers", "payments", "core-network"}) {
		t.Fatalf("SuggestedGroups = %v", res.SuggestedGroups)
	}
	if !reflect.DeepEqual(res.SuggestedService, []string{"Billing HTTP", "Internal RPC"}) {
		t.Fatalf("SuggestedService = %v", res.SuggestedService)
	}

	// Verify GeneratedCfg parses AND compiles cleanly with Fushinban's own Nagios/Shinken validator!
	rawCfg, err := config.ParseText("discovered.cfg", run.GeneratedCfg)
	if err != nil {
		t.Fatalf("config.ParseText(GeneratedCfg) failed: %v\n%s", err, run.GeneratedCfg)
	}
	valRes := config.ValidateText("discovered.cfg", run.GeneratedCfg)
	if !valRes.Valid || len(valRes.Errors) > 0 {
		t.Fatalf("config.ValidateText(GeneratedCfg) invalid: errors=%+v\n%s", valRes.Errors, run.GeneratedCfg)
	}
	var hostBlocks, svcBlocks int
	for _, blk := range rawCfg.Blocks {
		if blk.Directives["register"].Value == "0" {
			continue
		}
		switch blk.Type {
		case "host":
			hostBlocks++
			if blk.Directives["address"].Value != "127.0.0.1" {
				t.Fatalf("host block address mismatch: %+v", blk.Directives)
			}
			if blk.Directives["use"].Value != "linux-server" {
				t.Fatalf("host block template mismatch: %+v", blk.Directives)
			}
			if blk.Directives["realm"].Value != "Europe" {
				t.Fatalf("host block realm mismatch: %+v", blk.Directives)
			}
			if blk.Directives["hostgroups"].Value != "web-servers,payments,core-network" {
				t.Fatalf("host block hostgroups mismatch: %+v", blk.Directives)
			}
		case "service":
			svcBlocks++
		}
	}
	if hostBlocks != 1 || svcBlocks != 2 {
		t.Fatalf("expected 1 host block and 2 service blocks, got hosts=%d services=%d\n%s", hostBlocks, svcBlocks, run.GeneratedCfg)
	}
	if !strings.Contains(run.GeneratedCfg, "Billing HTTP") || !strings.Contains(run.GeneratedCfg, "Internal RPC") {
		t.Fatalf("GeneratedCfg missing expected services:\n%s", run.GeneratedCfg)
	}
}

func TestScan_HTTPServerHeaderFallback(t *testing.T) {
	// Server returns no <title> tag, only Server header.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Server", "CustomEdgeProxy/2.4")
		_, _ = w.Write([]byte("plain text response"))
	}))
	defer httpSrv.Close()

	u, _ := url.Parse(httpSrv.URL)
	port, _ := strconv.Atoi(u.Port())

	pol := DefaultPolicy()
	pol.AllowLoopback = true
	loopbackScanner := NewScanner(ScannerOptions{Policy: &pol})

	run, err := loopbackScanner.Scan(context.Background(), ScanRequest{
		Targets:      "127.0.0.1",
		Ports:        []int{port},
		Timeout:      500 * time.Millisecond,
		AllowedCIDRs: []string{"127.0.0.1/32"},
		Rules: []domain.DiscoveryRule{
			{
				Name:          "edge-proxy",
				MatchesPorts:  []int{port},
				MatchesBanner: "customedgeproxy",
				HostTemplate:  "network-equipment",
				AddHostGroups: []string{"edge"},
			},
		},
	})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(run.Results) != 1 {
		t.Fatalf("expected 1 discovered host, got %d", len(run.Results))
	}
	if run.Results[0].HTTPTitle != "CustomEdgeProxy/2.4" {
		t.Fatalf("expected Server header fallback, got %q", run.Results[0].HTTPTitle)
	}
	if !reflect.DeepEqual(run.Results[0].MatchedRules, []string{"edge-proxy"}) {
		t.Fatalf("expected edge-proxy rule matched, got %v", run.Results[0].MatchedRules)
	}
}

func TestScan_HTTPTitleWindows1252Decoding(t *testing.T) {
	// Serve Windows-1252 HTML title: "Portail Métiers 10€" (é=0xE9, €=0x80)
	win1252HTML := append(
		[]byte("<html><head><title>Portail M"),
		append([]byte{0xE9}, []byte("tiers 10")...)...,
	)
	win1252HTML = append(win1252HTML, 0x80)
	win1252HTML = append(win1252HTML, []byte("</title></head><body>ok</body></html>")...)

	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=windows-1252")
		_, _ = w.Write(win1252HTML)
	}))
	defer httpSrv.Close()

	u, _ := url.Parse(httpSrv.URL)
	port, _ := strconv.Atoi(u.Port())

	pol := DefaultPolicy()
	pol.AllowLoopback = true
	loopbackScanner := NewScanner(ScannerOptions{Policy: &pol})

	run, err := loopbackScanner.Scan(context.Background(), ScanRequest{
		Targets:      "127.0.0.1",
		Ports:        []int{port},
		Timeout:      500 * time.Millisecond,
		AllowedCIDRs: []string{"127.0.0.1/32"},
	})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(run.Results) != 1 || run.Results[0].HTTPTitle != "Portail Métiers 10€" {
		t.Fatalf("expected decoded Windows-1252 HTTP title, got %+v", run.Results)
	}
}

func TestDefaultPorts_DefensiveCopy(t *testing.T) {
	p1 := DefaultPorts()
	if len(p1) == 0 {
		t.Fatal("DefaultPorts returned empty slice")
	}
	orig := p1[0]
	p1[0] = 65000
	p2 := DefaultPorts()
	if p2[0] != orig {
		t.Fatalf("mutating DefaultPorts() output leaked into global state: got %d want %d", p2[0], orig)
	}
}

func TestScan_SSRFBlockedByDefault_LoopbackIMDSLinkLocalULA(t *testing.T) {
	blockedTargets := []string{
		"127.0.0.1",
		"::1",
		"169.254.169.254",
		"fe80::1",
		"fc00::1",
		"10.0.0.1",
		"localhost",
	}
	for _, tgt := range blockedTargets {
		_, err := Scan(context.Background(), ScanRequest{
			Targets: tgt,
			Ports:   []int{80},
			Timeout: 200 * time.Millisecond,
		})
		if !errors.Is(err, netguard.ErrBlockedAddress) {
			t.Fatalf("expected ErrBlockedAddress for default scan target %q, got %v", tgt, err)
		}
	}
}

func TestScanner_MandatoryIMDSDeniedOverridesAllowedCIDRs(t *testing.T) {
	sc := NewScanner(ScannerOptions{})
	for _, tgt := range []string{"169.254.169.254", "fd00:ec2::254", "100.100.100.200"} {
		_, err := sc.Scan(context.Background(), ScanRequest{
			Targets:      tgt,
			Ports:        []int{80},
			AllowedCIDRs: []string{tgt},
			Timeout:      200 * time.Millisecond,
		})
		if !errors.Is(err, netguard.ErrBlockedAddress) {
			t.Fatalf("expected ErrBlockedAddress for IMDS target %q even when allowlisted, got %v", tgt, err)
		}
	}
}

func TestScanner_HTTPRedirectToIMDSBlocked(t *testing.T) {
	// Even when 127.0.0.1 is allowlisted, redirects to IMDS must never be followed.
	redirectHit := false
	imdsRedirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer imdsRedirect.Close()
	_ = redirectHit

	u, _ := url.Parse(imdsRedirect.URL)
	port, _ := strconv.Atoi(u.Port())

	// Policy with AllowLoopback + MaxRedirects=2 still blocks redirect to 169.254.169.254.
	pol := DefaultPolicy()
	pol.AllowLoopback = true
	pol.MaxRedirects = 2
	sc := NewScanner(ScannerOptions{Policy: &pol})

	run, err := sc.Scan(context.Background(), ScanRequest{
		Targets: "127.0.0.1",
		Ports:   []int{port},
		Timeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if len(run.Results) != 1 {
		t.Fatalf("expected host found on open TCP port, got %+v", run.Results)
	}
	if run.Results[0].HTTPTitle != "" {
		t.Fatalf("expected HTTP metadata probe blocked on IMDS redirect, got title %q", run.Results[0].HTTPTitle)
	}
}

func TestScanner_ConcurrencySemaphoreAndTimeoutCaps(t *testing.T) {
	// Listener accepts TCP connections and stalls HTTP response until unblocked so 2 scans stay in flight.
	unblock := make(chan struct{})
	startedCh := make(chan struct{}, 4)
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedCh <- struct{}{}
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
		_, _ = w.Write([]byte("<html><title>Slow</title></html>"))
	}))
	defer func() {
		close(unblock)
		slowSrv.Close()
	}()
	u, _ := url.Parse(slowSrv.URL)
	port, _ := strconv.Atoi(u.Port())

	pol := DefaultPolicy()
	pol.AllowLoopback = true
	sc := NewScanner(ScannerOptions{
		Policy:             &pol,
		MaxConcurrentScans: 2,
		MaxScanTimeout:     10 * time.Hour, // must be hard-capped to MaxScanTimeout (2m)
		MaxProbeTimeout:    10 * time.Hour, // must be hard-capped to MaxProbeTimeout (5s)
	})
	if sc.maxScanTimeout != MaxScanTimeout {
		t.Fatalf("expected hard maxScanTimeout=%s, got %s", MaxScanTimeout, sc.maxScanTimeout)
	}
	if sc.maxProbeTimeout != MaxProbeTimeout {
		t.Fatalf("expected hard maxProbeTimeout=%s, got %s", MaxProbeTimeout, sc.maxProbeTimeout)
	}

	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Start 2 concurrent scans that block inside HTTP metadata fetch.
	for range 2 {
		wg.Go(func() {
			_, _ = sc.Scan(ctx, ScanRequest{
				Targets: "127.0.0.1",
				Ports:   []int{port},
				Timeout: 3 * time.Second,
			})
		})
	}

	// Wait until both scans are actively running inside the slow HTTP handler.
	for range 2 {
		select {
		case <-startedCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for 2 concurrent scans to enter HTTP probe")
		}
	}

	// A 3rd concurrent scan MUST fail fast with ErrScanConcurrencyLimit.
	_, err := sc.Scan(ctx, ScanRequest{
		Targets: "127.0.0.1",
		Ports:   []int{port},
		Timeout: 500 * time.Millisecond,
	})
	if !errors.Is(err, ErrScanConcurrencyLimit) {
		t.Fatalf("expected ErrScanConcurrencyLimit on 3rd concurrent scan, got %v", err)
	}

	// Verify MaxDuration enforces a short scan deadline cleanly.
	cancel()
	wg.Wait()

	scFast := NewScanner(ScannerOptions{
		Policy:         &pol,
		MaxScanTimeout: 150 * time.Millisecond,
	})
	_, errTimeout := scFast.Scan(context.Background(), ScanRequest{
		Targets: "127.0.0.1",
		Ports:   []int{port},
		Timeout: 5 * time.Second,
	})
	if !errors.Is(errTimeout, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded when scan exceeds MaxScanTimeout, got %v", errTimeout)
	}
}

func TestScanner_AllowedCIDRsCannotWidenPolicy(t *testing.T) {
	// Default strict policy must reject request attempting to widen to loopback or RFC1918.
	scStrict := NewScanner(ScannerOptions{})
	for _, widen := range []string{"127.0.0.1/32", "10.0.0.0/24", "192.168.1.0/24", "0.0.0.0/0"} {
		_, err := scStrict.Scan(context.Background(), ScanRequest{
			Targets:      "127.0.0.1",
			Ports:        []int{80},
			AllowedCIDRs: []string{widen},
		})
		if !errors.Is(err, netguard.ErrBlockedAddress) {
			t.Errorf("expected ErrBlockedAddress when request attempts to widen with %q, got %v", widen, err)
		}
	}

	// Narrowing an allowed /16 down to /24 must succeed; requesting outside /16 must fail.
	pol := DefaultPolicy()
	pol.AllowedCIDRs = []netip.Prefix{netip.MustParsePrefix("10.10.0.0/16")}
	scNarrow := NewScanner(ScannerOptions{Policy: &pol})
	if _, err := scNarrow.effectivePolicy(ScanRequest{AllowedCIDRs: []string{"10.10.1.0/24"}}); err != nil {
		t.Fatalf("expected narrowing 10.10.0.0/16 -> 10.10.1.0/24 allowed, got %v", err)
	}
	if _, err := scNarrow.effectivePolicy(ScanRequest{AllowedCIDRs: []string{"10.11.0.0/16"}}); !errors.Is(err, netguard.ErrBlockedAddress) {
		t.Fatalf("expected widening outside 10.10.0.0/16 rejected, got %v", err)
	}
}

func TestExpandTargets_DeduplicatesBeforeMaxTargets(t *testing.T) {
	hosts, err := ExpandTargets("10.0.0.0/24 10.0.0.1 10.0.0.2 10.0.0.0/24")
	if err != nil {
		t.Fatalf("expected duplicate targets deduplicated before MaxTargets check, got %v", err)
	}
	if len(hosts) != 254 {
		t.Fatalf("expected 254 unique hosts, got %d", len(hosts))
	}
}

func TestSanitizeCfgValue_AndRenderHostDedupAndOmitDefaults(t *testing.T) {
	got := sanitizeCfgValue(`foo\bar $HOSTADDRESS$ ;#{}`, 100)
	if strings.ContainsRune(got, '\\') {
		t.Fatalf("expected backslash stripped, got %q", got)
	}
	if !strings.Contains(got, "$$HOSTADDRESS$$") {
		t.Fatalf("expected '$' escaped as '$$', got %q", got)
	}

	hosts := []discoveredHost{
		{result: domain.DiscoveryHostResult{Address: "10.0.0.1", Hostname: "dup-host", OpenPorts: []int{80}, HTTPTitle: "Title $SECRET$", HostTemplate: "generic-host", SuggestedService: []string{"HTTP"}}},
		{result: domain.DiscoveryHostResult{Address: "10.0.0.2", Hostname: "dup-host", OpenPorts: []int{22}, HostTemplate: "generic-host", SuggestedService: []string{"SSH"}}},
	}
	cfg := renderNagiosCfg("10.0.0.0/24", hosts, true)
	if strings.Contains(cfg, "timeperiod_name 24x7") || strings.Contains(cfg, "name               generic-host") || strings.Contains(cfg, "name               generic-service") {
		t.Fatalf("expected OmitDefaults to skip 24x7/generic-host/generic-service:\n%s", cfg)
	}
	if !strings.Contains(cfg, "dup-host\n") || !strings.Contains(cfg, "dup-host-10-0-0-2") {
		t.Fatalf("expected colliding host_name deduplicated with IP suffix:\n%s", cfg)
	}
	if !strings.Contains(cfg, "Title $$SECRET$$") || strings.Contains(cfg, "$$$$") {
		t.Fatalf("expected single '$' escaping without double-escaping:\n%s", cfg)
	}
}

func TestDiscovery_FixPass2EdgeCases(t *testing.T) {
	// 1. cleanDisplayText truncates on UTF-8 rune boundaries.
	trunc := cleanDisplayText("ééééé", 5)
	if !utf8.ValidString(trunc) || len(trunc) > 5 {
		t.Fatalf("expected valid UTF-8 truncated <=5 bytes, got %q (len=%d)", trunc, len(trunc))
	}

	// 2. Hostname validation rejects invalid labels like "1..2".
	for _, bad := range []string{"1..2", ".example.com", "example.com.", "-bad", "bad-"} {
		if _, err := ExpandTargets(bad); err == nil {
			t.Errorf("expected ExpandTargets(%q) to fail", bad)
		}
	}

	// 3. K8s / TLS alternate ports are excluded from plain HTTP probing.
	for _, p := range []int{6443, 8443, 9443, 10250} {
		if shouldProbeHTTP(p, true) {
			t.Errorf("expected port %d in nonHTTPPorts", p)
		}
	}

	// 4. TLS Certificate maps to check_tls!<port>, HTTPS maps to TLS check_http,
	//    SuggestedService deduplicated after sanitizeCfgValue, omitDefaults skips base commands.
	hosts := []discoveredHost{
		{result: domain.DiscoveryHostResult{
			Address:          "10.0.0.1",
			Hostname:         "tls-host",
			OpenPorts:        []int{8443},
			HostTemplate:     "generic-host",
			SuggestedService: []string{"TLS Certificate", "TLS Certificate;", "HTTPS"},
		}},
	}
	cfg := renderNagiosCfg("10.0.0.1", hosts, true)
	if count := strings.Count(cfg, "service_description TLS Certificate"); count != 1 {
		t.Fatalf("expected deduplicated TLS Certificate service (count=1), got %d:\n%s", count, cfg)
	}
	if !strings.Contains(cfg, "check_command       check_tls!8443") {
		t.Fatalf("expected check_tls!8443 mapping:\n%s", cfg)
	}
	if !strings.Contains(cfg, "check_command       check_https_url!https://$HOSTADDRESS$:8443/!200") {
		t.Fatalf("expected HTTPS mapped to check_https_url:\n%s", cfg)
	}
	if !strings.Contains(cfg, "builtin://check_http -S -u $ARG1$ -e $ARG2$") {
		t.Fatalf("expected check_https_url command definition:\n%s", cfg)
	}
	if strings.Contains(cfg, "command_name check_host_alive") {
		t.Fatalf("expected omitDefaults to skip base command check_host_alive:\n%s", cfg)
	}
}

func TestApplyRules_Banner(t *testing.T) {
	for _, tc := range []struct {
		pattern, banner string
		want            bool
	}{
		{"nginx", "Welcome NGINX/1.27", true},
		{"nginx|storefront", "Acme Storefront", true},
		{"(?i)nginx|storefront", "acme storefront", true},
		{"nginx|storefront", "Apache", false},
		{"Apache (Debian)", "Apache (Debian)", true},
		{"(broken", "nginx", false},
		{"(broken", "a (broken title", true},
	} {
		res := domain.DiscoveryHostResult{OpenPorts: []int{443}}
		applyRules(&res, tc.banner, []domain.DiscoveryRule{{Name: "r", MatchesPorts: []int{443}, MatchesBanner: tc.pattern, AddHostGroups: []string{"g"}}})
		if got := len(res.MatchedRules) == 1; got != tc.want {
			t.Errorf("pattern %q on %q: matched=%v, want %v", tc.pattern, tc.banner, got, tc.want)
		}
		// A rule that only adds a group keeps the default checks of the machine.
		if res.HostTemplate != "generic-host" || len(res.SuggestedService) != 1 {
			t.Errorf("pattern %q: got template %q and services %v", tc.pattern, res.HostTemplate, res.SuggestedService)
		}
	}
}

func TestDiscovery_DuplicateHostnamesPopulateConfigHostName(t *testing.T) {
	// 1. Direct renderNagiosCfg populates exact deduplicated ConfigHostName on each discoveredHost.
	hosts := []discoveredHost{
		{result: domain.DiscoveryHostResult{Address: "10.0.0.1", Hostname: "web", OpenPorts: []int{80}, HostTemplate: "generic-host", SuggestedService: []string{"HTTP"}}},
		{result: domain.DiscoveryHostResult{Address: "10.0.0.2", Hostname: "web", OpenPorts: []int{443}, HostTemplate: "generic-host", SuggestedService: []string{"HTTPS"}}},
		{result: domain.DiscoveryHostResult{Address: "10.0.0.2", Hostname: "web", OpenPorts: []int{22}, HostTemplate: "generic-host", SuggestedService: []string{"SSH"}}},
	}
	cfg := renderNagiosCfg("10.0.0.0/24", hosts, true)
	wantNames := []string{"web", "web-10-0-0-2", "web-10-0-0-2-2"}
	for i, want := range wantNames {
		if hosts[i].result.ConfigHostName != want {
			t.Fatalf("hosts[%d].ConfigHostName = %q, want %q", i, hosts[i].result.ConfigHostName, want)
		}
	}
	parsed, err := config.ParseText("dup.cfg", cfg)
	if err != nil {
		t.Fatalf("ParseText(dup.cfg): %v\n%s", err, cfg)
	}
	var gotHostNames []string
	for _, blk := range parsed.Blocks {
		if blk.Type == "host" && blk.Directives["register"].Value != "0" {
			gotHostNames = append(gotHostNames, blk.Directives["host_name"].Value)
		}
	}
	if !reflect.DeepEqual(gotHostNames, wantNames) {
		t.Fatalf("generated host_name blocks = %v, want %v", gotHostNames, wantNames)
	}

	// 2. AnalyzeInventory populates ConfigHostName matching GeneratedCfg for duplicate hostnames.
	run, err := AnalyzeInventory(AnalyzeRequest{
		TriggeredBy:  "admin",
		OmitDefaults: true,
		Assets: []InventoryAsset{
			{Address: "10.0.0.1", HostName: "web", OpenPorts: []int{80}},
			{Address: "10.0.0.2", HostName: "web", OpenPorts: []int{443}},
		},
	})
	if err != nil {
		t.Fatalf("AnalyzeInventory: %v", err)
	}
	if len(run.Results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(run.Results))
	}
	if run.Results[0].ConfigHostName != "web" || run.Results[1].ConfigHostName != "web-10-0-0-2" {
		t.Fatalf("unexpected AnalyzeInventory ConfigHostName: [%q, %q]", run.Results[0].ConfigHostName, run.Results[1].ConfigHostName)
	}
	if !strings.Contains(run.GeneratedCfg, "host_name       web\n") || !strings.Contains(run.GeneratedCfg, "host_name       web-10-0-0-2\n") {
		t.Fatalf("GeneratedCfg missing expected host_name blocks:\n%s", run.GeneratedCfg)
	}
}
