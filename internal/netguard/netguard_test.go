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
