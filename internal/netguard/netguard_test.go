package netguard

import (
	"context"
	"errors"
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
