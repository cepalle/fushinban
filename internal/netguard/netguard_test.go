package netguard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestPolicy_ValidateIP(t *testing.T) {
	strict := DefaultStrictPolicy()
	blocked := []string{
		"127.0.0.1",
		"::1",
		"169.254.169.254",
		"fe80::1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.10",
		"fc00::1",
		"100.64.0.1",
		"0.0.0.0",
		"224.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:127.0.0.1",
	}
	for _, s := range blocked {
		ip := netip.MustParseAddr(s)
		if err := strict.ValidateIP(ip); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("strict policy expected ErrBlockedAddress for %s, got %v", s, err)
		}
	}

	if err := strict.ValidateIP(netip.MustParseAddr("93.184.216.34")); err != nil {
		t.Errorf("strict policy should allow public IP, got %v", err)
	}

	mon := MonitoringPolicy()
	if err := mon.ValidateIP(netip.MustParseAddr("10.1.2.3")); err != nil {
		t.Errorf("monitoring policy should allow RFC1918, got %v", err)
	}
	if err := mon.ValidateIP(netip.MustParseAddr("169.254.169.254")); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("monitoring policy must still block IMDS 169.254.169.254, got %v", err)
	}
	if err := mon.ValidateIP(netip.MustParseAddr("127.0.0.1")); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("monitoring policy must block loopback by default, got %v", err)
	}

	cidrs, err := ParseCIDRs("10.20.0.0/16, 127.0.0.1")
	if err != nil {
		t.Fatalf("ParseCIDRs: %v", err)
	}
	strict.AllowedCIDRs = cidrs
	strict.DeniedCIDRs = []netip.Prefix{netip.MustParsePrefix("10.20.99.0/24")}
	if err := strict.ValidateIP(netip.MustParseAddr("10.20.1.5")); err != nil {
		t.Errorf("allowed CIDR should pass, got %v", err)
	}
	if err := strict.ValidateIP(netip.MustParseAddr("10.20.99.5")); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("denied CIDR must override allowed CIDR, got %v", err)
	}
}

func TestSafeHTTPClient_BlocksLoopbackAndAllowsOptIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	strictClient := NewHTTPClient(DefaultStrictPolicy(), 3*time.Second, false)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if _, err := strictClient.Do(req); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("expected ErrBlockedAddress on loopback, got %v", err)
	}

	p := DefaultStrictPolicy()
	p.AllowLoopback = true
	loopClient := NewHTTPClient(p, 3*time.Second, false)
	resp, err := loopClient.Do(req)
	if err != nil {
		t.Fatalf("loopback opt-in failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
}

func TestPolicy_MandatoryDeniedCIDRsAndLoopbackUnmap(t *testing.T) {
	mandatory := []string{
		"fd00:ec2::254",
		"100.100.100.200",
		"169.254.169.254",
		"::ffff:169.254.169.254",
		"64:ff9b::93.184.216.34",
		"64:ff9b:1::1",
		"2002:5db8:d822::1",
		"2001:0::1",
		"::169.254.169.254",
		"::127.0.0.1",
		"fec0::1",
		"100::1",
		"0.1.2.3",
		"240.0.0.1",
		"255.255.255.255",
		"192.0.0.1",
		"198.18.0.1",
		"192.0.2.1",
		"198.51.100.1",
		"203.0.113.1",
	}
	permissive := Policy{
		AllowLoopback:  true,
		AllowPrivate:   true,
		AllowLinkLocal: true,
		AllowedCIDRs: []netip.Prefix{
			netip.MustParsePrefix("0.0.0.0/0"),
			netip.MustParsePrefix("::/0"),
		},
	}
	for _, s := range mandatory {
		ip := netip.MustParseAddr(s)
		if err := permissive.ValidateIP(ip); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("mandatory deny failed for %s even with permissive policy: got %v", s, err)
		}
	}

	// Loopback remains controlled by AllowLoopback including ::1 and ::ffff:127.0.0.1.
	loop := DefaultStrictPolicy()
	loop.AllowLoopback = true
	for _, s := range []string{"127.0.0.1", "::1", "::ffff:127.0.0.1"} {
		if err := loop.ValidateIP(netip.MustParseAddr(s)); err != nil {
			t.Errorf("expected loopback %s allowed when AllowLoopback=true, got %v", s, err)
		}
	}
}

func TestSafeHTTPClient_RedirectDefaultsAndDisable(t *testing.T) {
	mux := http.NewServeMux()
	for i := 0; i < 4; i++ {
		idx := i
		mux.HandleFunc(fmt.Sprintf("/r%d", idx), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, fmt.Sprintf("/r%d", idx+1), http.StatusFound)
		})
	}
	mux.HandleFunc("/r4", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// MaxRedirects < 0 defaults to 3 redirects: /r0 -> /r1 -> /r2 -> /r3 fails (4th redirect).
	negPol := DefaultStrictPolicy()
	negPol.AllowLoopback = true
	negPol.MaxRedirects = -1
	negClient := NewHTTPClient(negPol, 3*time.Second, false)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/r0", nil)
	if _, err := negClient.Do(req); err == nil {
		t.Fatal("expected MaxRedirects=-1 (default 3) to stop after 3 redirects")
	}
	req3, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/r1", nil)
	resp, err := negClient.Do(req3)
	if err != nil {
		t.Fatalf("expected 3 redirects to succeed under MaxRedirects=-1 default, got %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after 3 redirects, got %d", resp.StatusCode)
	}

	// DisableRedirects=true overrides positive MaxRedirects.
	disPol := negPol
	disPol.MaxRedirects = 5
	disPol.DisableRedirects = true
	disClient := NewHTTPClient(disPol, 3*time.Second, false)
	reqDis, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/r0", nil)
	respDis, err := disClient.Do(reqDis)
	if err != nil {
		t.Fatalf("DisableRedirects request error: %v", err)
	}
	_ = respDis.Body.Close()
	if respDis.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 with DisableRedirects=true, got %d", respDis.StatusCode)
	}
}

func TestPolicy_RejectsIPv6ZoneIDsAndNewIMDSAndNonUnicastUnderAllowlist(t *testing.T) {
	permissive := Policy{
		AllowLoopback:  true,
		AllowPrivate:   true,
		AllowLinkLocal: true,
		AllowedCIDRs: []netip.Prefix{
			netip.MustParsePrefix("0.0.0.0/0"),
			netip.MustParsePrefix("::/0"),
		},
	}

	// IPv6 Zone-ID SSRF bypasses must fail in ValidateIP, ValidateURL, SafeDialer, and ParseCIDRs.
	zoneAddrs := []string{
		"fd00:ec2::254%eth0",
		"fe80::1%eth0",
		"::1%lo0",
	}
	sd := NewSafeDialer(permissive)
	for _, s := range zoneAddrs {
		addr := netip.MustParseAddr(s)
		if err := permissive.ValidateIP(addr); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("ValidateIP(%q) expected ErrBlockedAddress, got %v", s, err)
		}
		if _, err := sd.DialContext(context.Background(), "tcp", "["+s+"]:80"); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("SafeDialer.DialContext(%q) expected ErrBlockedAddress, got %v", s, err)
		}
		if _, err := ParseCIDRs(s); err == nil {
			t.Errorf("ParseCIDRs(%q) expected zone-ID error, got nil", s)
		}
	}
	if _, err := permissive.ValidateURL("http://[fd00:ec2::254%25eth0]/latest/meta-data/"); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("ValidateURL with encoded IPv6 zone ID expected ErrBlockedAddress, got %v", err)
	}

	// Azure WireServer, AWS ECS Task Metadata, unspecified, and multicast must be blocked
	// even when AllowedCIDRs contains 0.0.0.0/0 and ::/0.
	mustBlock := []string{
		"168.63.129.16",
		"169.254.170.2",
		"::ffff:168.63.129.16",
		"::ffff:169.254.170.2",
		"0.0.0.0",
		"::",
		"224.0.0.1",
		"239.255.255.250",
		"ff01::1",
		"ff02::1",
		"ff0e::1",
	}
	for _, s := range mustBlock {
		if err := permissive.ValidateIP(netip.MustParseAddr(s)); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("permissive policy must block %s, got %v", s, err)
		}
	}
}

func TestPolicyAllowsPrefix(t *testing.T) {
	priv := MonitoringPolicy()
	priv.AllowLoopback = true

	// Valid private prefix allowed under MonitoringPolicy.
	if err := priv.AllowsPrefix(netip.MustParsePrefix("10.10.0.0/24")); err != nil {
		t.Errorf("expected 10.10.0.0/24 allowed, got %v", err)
	}
	// Exact IPv6 loopback allowed when AllowLoopback=true (exempt from ::/96).
	if err := priv.AllowsPrefix(netip.MustParsePrefix("::1/128")); err != nil {
		t.Errorf("expected ::1/128 allowed with AllowLoopback=true, got %v", err)
	}
	// Mandatory denied CIDRs and overlapping supernets must be rejected even with 0.0.0.0/0 allowed.
	permissive := Policy{
		AllowLoopback:  true,
		AllowPrivate:   true,
		AllowLinkLocal: true,
		AllowedCIDRs:   []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")},
	}
	blockedPrefixes := []string{
		"168.63.129.16/32",
		"168.63.129.0/24",
		"169.254.170.2/32",
		"169.254.0.0/16",
		"64:ff9b::/96",
		"64:ff9b:1::/48",
		"2002::/16",
		"2001::/32",
		"::ffff:169.254.169.254/128",
	}
	for _, s := range blockedPrefixes {
		if err := permissive.AllowsPrefix(netip.MustParsePrefix(s)); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("permissive policy must block prefix %s, got %v", s, err)
		}
	}
	// Non-matching private prefix blocked when AllowPrivate=false.
	strict := DefaultStrictPolicy()
	if err := strict.AllowsPrefix(netip.MustParsePrefix("192.168.1.0/24")); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("strict policy must block 192.168.1.0/24, got %v", err)
	}
}

func TestPolicy_ValidateIP_NormalizesIPv4MappedPrefixes(t *testing.T) {
	// L13: IPv4-mapped IPv6 prefixes in DeniedCIDRs and AllowedCIDRs must match
	// unmapped IPv4 addresses just like AllowsPrefix does.
	p := DefaultStrictPolicy()
	p.AllowedCIDRs = []netip.Prefix{netip.MustParsePrefix("::ffff:10.20.0.0/112")}
	p.DeniedCIDRs = []netip.Prefix{netip.MustParsePrefix("::ffff:10.20.99.0/120")}

	for _, allowed := range []string{"10.20.1.5", "::ffff:10.20.1.5"} {
		if err := p.ValidateIP(netip.MustParseAddr(allowed)); err != nil {
			t.Errorf("expected %s allowed via ::ffff:10.20.0.0/112, got %v", allowed, err)
		}
	}
	for _, denied := range []string{"10.20.99.5", "::ffff:10.20.99.5"} {
		if err := p.ValidateIP(netip.MustParseAddr(denied)); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("expected %s blocked via ::ffff:10.20.99.0/120, got %v", denied, err)
		}
	}

	parsed, err := ParseCIDRs("::ffff:10.40.0.0/112")
	if err != nil {
		t.Fatalf("ParseCIDRs IPv4-mapped: %v", err)
	}
	if len(parsed) != 1 || parsed[0] != netip.MustParsePrefix("10.40.0.0/16") {
		t.Fatalf("expected normalized 10.40.0.0/16, got %v", parsed)
	}
}

func TestSafeHTTPClient_RejectsHTTPSDowngradeAndStripsCrossOriginAuthHeaders(t *testing.T) {
	// 1. HTTPS -> HTTP downgrade redirect MUST be rejected unconditionally.
	httpTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer httpTarget.Close()

	httpsOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, httpTarget.URL+"/leaked", http.StatusFound)
	}))
	defer httpsOrigin.Close()

	pol := DefaultStrictPolicy()
	pol.AllowLoopback = true
	pol.MaxRedirects = 5
	client := NewHTTPClient(pol, 3*time.Second, true)

	reqDowngrade, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, httpsOrigin.URL+"/start", nil)
	reqDowngrade.Header.Set("Authorization", "Bearer top-secret")
	if _, err := client.Do(reqDowngrade); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("expected ErrBlockedAddress on HTTPS->HTTP downgrade redirect, got %v", err)
	}

	// 2. RequireHTTPS rejects initial plain HTTP requests directly.
	httpsOnlyPol := pol
	httpsOnlyPol.RequireHTTPS = true
	httpsOnlyClient := NewHTTPClient(httpsOnlyPol, 3*time.Second, true)
	reqPlain, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, httpTarget.URL+"/plain", nil)
	if _, err := httpsOnlyClient.Do(reqPlain); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("expected RequireHTTPS to block initial http:// request, got %v", err)
	}

	// 3. Cross-origin redirect strips ALL sensitive auth/cloud headers while keeping benign headers.
	var gotDestHeaders http.Header
	destSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotDestHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer destSrv.Close()

	var gotBounceHeaders http.Header
	var bounceOriginURL string
	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cross":
			http.Redirect(w, r, destSrv.URL+"/landed", http.StatusFound)
		case "/same-start":
			http.Redirect(w, r, "/same-dest", http.StatusFound)
		case "/same-dest":
			gotBounceHeaders = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		case "/bounce-start":
			http.Redirect(w, r, bounceOriginURL+"/bounce-back", http.StatusFound)
		case "/bounce-landed":
			gotBounceHeaders = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer originSrv.Close()

	bounceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, originSrv.URL+"/bounce-landed", http.StatusFound)
	}))
	defer bounceSrv.Close()
	bounceOriginURL = bounceSrv.URL

	sensitive := map[string]string{
		"Authorization":        "Bearer secret-jwt",
		"Proxy-Authorization":  "Basic cHJveHk6cGFzcw==",
		"Cookie":               "session=secret-cookie",
		"X-Auth-Token":         "scw-secret",
		"X-Api-Key":            "api-key-secret",
		"X-Ovh-Signature":      "$1$deadbeef",
		"X-Ovh-Consumer":       "ovh-consumer",
		"X-Amz-Security-Token": "aws-session-tok",
		"X-Amz-Date":           "20260101T000000Z",
		"X-Vault-Token":        "vault-tok",
		"X-Service-Key":        "svc-key",
		"X-Client-Secret":      "cli-secret",
	}

	reqCross, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, originSrv.URL+"/cross", nil)
	for k, v := range sensitive {
		reqCross.Header.Set(k, v)
	}
	reqCross.Header.Set("Accept", "application/json")
	reqCross.Header.Set("X-Trace-Id", "trace-123")

	resp, err := client.Do(reqCross)
	if err != nil {
		t.Fatalf("cross-origin redirect request failed: %v", err)
	}
	_ = resp.Body.Close()
	for k := range sensitive {
		if v := gotDestHeaders.Get(k); v != "" {
			t.Errorf("cross-origin redirect leaked sensitive header %s=%q", k, v)
		}
	}
	if gotDestHeaders.Get("Accept") != "application/json" || gotDestHeaders.Get("X-Trace-Id") != "trace-123" {
		t.Errorf("expected benign headers preserved on cross-origin redirect, got %v", gotDestHeaders)
	}

	// 4. Multi-hop cross-origin bounce A -> B -> A must NOT re-inject original auth headers.
	gotBounceHeaders = nil
	reqBounce, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, originSrv.URL+"/bounce-start", nil)
	reqBounce.Header.Set("Authorization", "Bearer bounce-secret")
	reqBounce.Header.Set("X-Auth-Token", "bounce-tok")
	respBounce, err := client.Do(reqBounce)
	if err != nil {
		t.Fatalf("bounce redirect failed: %v", err)
	}
	_ = respBounce.Body.Close()
	if gotBounceHeaders.Get("Authorization") != "" || gotBounceHeaders.Get("X-Auth-Token") != "" {
		t.Fatalf("multi-hop cross-origin bounce re-injected sensitive headers: %v", gotBounceHeaders)
	}

	// 5. Same-origin redirect preserves auth headers.
	gotBounceHeaders = nil
	reqSame, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, originSrv.URL+"/same-start", nil)
	reqSame.Header.Set("Authorization", "Bearer same-ok")
	reqSame.Header.Set("X-Auth-Token", "same-tok")
	respSame, err := client.Do(reqSame)
	if err != nil {
		t.Fatalf("same-origin redirect failed: %v", err)
	}
	_ = respSame.Body.Close()
	if gotBounceHeaders.Get("Authorization") != "Bearer same-ok" || gotBounceHeaders.Get("X-Auth-Token") != "same-tok" {
		t.Fatalf("expected same-origin redirect to preserve auth headers, got %v", gotBounceHeaders)
	}
}
