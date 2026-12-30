// Package netguard provides SSRF-safe network dialing and HTTP client helpers
// that validate resolved IP addresses post-DNS to prevent DNS rebinding and
// unauthorized access to loopback, link-local (cloud IMDS), multicast, or
// private network ranges.
package netguard

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// ErrBlockedAddress is returned when a target IP or scheme is denied by policy.
var ErrBlockedAddress = errors.New("netguard: target address blocked by network policy")

// Policy configures which network destinations are permitted by SafeDialer.
type Policy struct {
	// AllowLoopback permits 127.0.0.0/8 and ::1. Default false.
	AllowLoopback bool
	// AllowPrivate permits RFC1918 (10/8, 172.16/12, 192.168/16) and ULA (fc00::/7).
	// Default false for untrusted surfaces (OIDC, webhooks, discovery); callers may
	// opt in explicitly or allowlist specific CIDRs via AllowedCIDRs.
	AllowPrivate bool
	// AllowLinkLocal permits 169.254.0.0/16 and fe80::/10 (cloud IMDS!). Default false.
	AllowLinkLocal bool
	// AllowedCIDRs explicitly permits destinations within these CIDRs even if they
	// fall into private/loopback ranges (still subject to DeniedCIDRs).
	AllowedCIDRs []netip.Prefix
	// DeniedCIDRs explicitly denies destinations within these CIDRs (takes precedence
	// over AllowedCIDRs and AllowPrivate).
	DeniedCIDRs []netip.Prefix
	// AllowedSchemes limits HTTP/HTTPS URL schemes (defaults to {"http","https"}).
	AllowedSchemes []string
	// RequireHTTPS restricts HTTP requests to https:// only.
	RequireHTTPS bool
	// MaxRedirects limits HTTP redirects (0 disables redirects). Default 3 if negative.
	MaxRedirects int
	// DisableRedirects explicitly disables following HTTP redirects even if MaxRedirects > 0.
	DisableRedirects bool
	// DialTimeout bounds TCP dial duration (default 10s).
	DialTimeout time.Duration
	// KeepAlive sets TCP keep-alive period (default 30s).
	KeepAlive time.Duration
}

// ParseCIDRs parses a comma-separated list of CIDR prefixes (e.g. "10.0.0.0/8,192.168.1.0/24").
func ParseCIDRs(csv string) ([]netip.Prefix, error) {
	if strings.TrimSpace(csv) == "" {
		return nil, nil
	}
	parts := strings.Split(csv, ",")
	out := make([]netip.Prefix, 0, len(parts))
	for _, raw := range parts {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(s)
		if err != nil {
			// Also accept single IPs for convenience.
			if addr, aerr := netip.ParseAddr(s); aerr == nil {
				if addr.Zone() != "" {
					return nil, fmt.Errorf("invalid CIDR %q: IPv6 zone identifier forbidden", s)
				}
				u := addr.WithZone("").Unmap()
				out = append(out, netip.PrefixFrom(u, u.BitLen()))
				continue
			}
			return nil, fmt.Errorf("invalid CIDR %q: %w", s, err)
		}
		out = append(out, normalizePrefix(pfx))
	}
	return out, nil
}

// DefaultStrictPolicy denies loopback, link-local (IMDS), multicast, unspecified,
// CGNAT, and RFC1918 private addresses unless explicitly allowlisted.
func DefaultStrictPolicy() Policy {
	return Policy{
		AllowLoopback:  false,
		AllowPrivate:   false,
		AllowLinkLocal: false,
		MaxRedirects:   0,
		DialTimeout:    10 * time.Second,
		KeepAlive:      30 * time.Second,
	}
}

// MonitoringPolicy allows RFC1918 private networks (common for internal infrastructure
// monitoring probes), while still blocking cloud IMDS / link-local (169.254.0.0/16,
// fe80::/10), unspecified, and multicast by default. Loopback requires explicit opt-in.
func MonitoringPolicy() Policy {
	return Policy{
		AllowLoopback:  false,
		AllowPrivate:   true,
		AllowLinkLocal: false,
		MaxRedirects:   5,
		DialTimeout:    10 * time.Second,
		KeepAlive:      30 * time.Second,
	}
}

var (
	cgnatPrefix    = netip.MustParsePrefix("100.64.0.0/10")
	ipv4MappedIMDS = netip.MustParsePrefix("169.254.0.0/16")
	ipv4CompatV6   = netip.MustParsePrefix("::/96")

	// defaultDeniedCIDRs are unconditionally blocked before AllowPrivate,
	// AllowLinkLocal, or AllowedCIDRs are evaluated.
	// Note: loopback (127.0.0.0/8, ::1/128) is controlled solely by AllowLoopback;
	// addresses are unmapped via addr.Unmap() before checking this list so
	// ::ffff:127.0.0.1 honors AllowLoopback while ::ffff:169.254.169.254 is
	// always blocked, and ::1 is exempted from ::/96.
	defaultDeniedCIDRs = []netip.Prefix{
		// Cloud metadata endpoints
		netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IPv6 IMDS
		netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud IMDS
		netip.MustParsePrefix("169.254.169.254/32"), // AWS/GCP/Azure link-local IMDS
		netip.MustParsePrefix("169.254.170.2/32"),   // AWS ECS Task Metadata
		netip.MustParsePrefix("168.63.129.16/32"),   // Azure WireServer
		// IPv6 transition and special-use prefixes
		netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 well-known prefix
		netip.MustParsePrefix("64:ff9b:1::/48"),  // NAT64 local-use prefix
		netip.MustParsePrefix("2002::/16"),       // 6to4
		netip.MustParsePrefix("2001::/32"),       // Teredo
		ipv4CompatV6,                             // Deprecated IPv4-compatible IPv6 (::1 skipped)
		netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-mapped IPv6 (unmapped first)
		netip.MustParsePrefix("fec0::/10"),       // Deprecated site-local
		netip.MustParsePrefix("100::/64"),        // Discard-only
		// IPv4 special-use / reserved / documentation / benchmarking prefixes
		netip.MustParsePrefix("0.0.0.0/8"),          // "This network"
		netip.MustParsePrefix("240.0.0.0/4"),        // Reserved for future use
		netip.MustParsePrefix("255.255.255.255/32"), // Limited broadcast
		netip.MustParsePrefix("192.0.0.0/24"),       // IETF protocol assignments
		netip.MustParsePrefix("198.18.0.0/15"),      // Benchmarking
		netip.MustParsePrefix("192.0.2.0/24"),       // TEST-NET-1
		netip.MustParsePrefix("198.51.100.0/24"),    // TEST-NET-2
		netip.MustParsePrefix("203.0.113.0/24"),     // TEST-NET-3
	}

	prefixNonUnicastCIDRs = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("ff00::/8"),
	}
	prefixLoopbackCIDRs = []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
	}
	prefixPrivateCIDRs = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("fc00::/7"),
		cgnatPrefix,
	}
	prefixLinkLocalCIDRs = []netip.Prefix{
		ipv4MappedIMDS,
		netip.MustParsePrefix("fe80::/10"),
	}
	ipv6LoopbackPrefix = netip.MustParsePrefix("::1/128")
	ipv4MappedPrefix   = netip.MustParsePrefix("::ffff:0:0:0/96")
)

func normalizePrefix(pfx netip.Prefix) netip.Prefix {
	pfx = netip.PrefixFrom(pfx.Addr().WithZone(""), pfx.Bits()).Masked()
	addr := pfx.Addr()
	if addr.Is4In6() {
		bits := pfx.Bits() - 96
		if bits < 0 {
			bits = 0
		}
		return netip.PrefixFrom(addr.Unmap(), bits).Masked()
	}
	return pfx
}

func prefixLastAddr(pfx netip.Prefix) netip.Addr {
	pfx = pfx.Masked()
	addr := pfx.Addr()
	if addr.Is4() {
		b := addr.As4()
		hostBits := 32 - pfx.Bits()
		for i := 3; i >= 0 && hostBits > 0; i-- {
			if hostBits >= 8 {
				b[i] = 0xff
				hostBits -= 8
			} else {
				b[i] |= byte((1 << hostBits) - 1)
				hostBits = 0
			}
		}
		return netip.AddrFrom4(b)
	}
	b := addr.As16()
	hostBits := 128 - pfx.Bits()
	for i := 15; i >= 0 && hostBits > 0; i-- {
		if hostBits >= 8 {
			b[i] = 0xff
			hostBits -= 8
		} else {
			b[i] |= byte((1 << hostBits) - 1)
			hostBits = 0
		}
	}
	return netip.AddrFrom16(b)
}

func prefixContainsPrefix(outer, inner netip.Prefix) bool {
	outer = normalizePrefix(outer)
	inner = normalizePrefix(inner)
	if outer.Addr().Is4() != inner.Addr().Is4() {
		return false
	}
	return outer.Bits() <= inner.Bits() && outer.Contains(inner.Addr())
}

// AllowsPrefix checks whether the entire CIDR prefix pfx is permitted under policy,
// rejecting any overlap with mandatory denied CIDRs, policy DeniedCIDRs, non-unicast
// ranges, or disallowed loopback/private/link-local ranges.
func (p Policy) AllowsPrefix(pfx netip.Prefix) error {
	if !pfx.IsValid() {
		return fmt.Errorf("%w: invalid prefix", ErrBlockedAddress)
	}
	if pfx.Addr().Zone() != "" {
		return fmt.Errorf("%w: IPv6 zone identifier forbidden in %s", ErrBlockedAddress, pfx)
	}
	norm := normalizePrefix(pfx)
	for _, d := range defaultDeniedCIDRs {
		if d == ipv4CompatV6 && norm == ipv6LoopbackPrefix {
			continue
		}
		if d == ipv4MappedPrefix {
			// IPv4-mapped prefixes have already been unmapped by normalizePrefix.
			continue
		}
		if norm.Overlaps(d) {
			return fmt.Errorf("%w: prefix %s overlaps mandatory denied CIDR %s", ErrBlockedAddress, norm, d)
		}
	}
	for _, d := range p.DeniedCIDRs {
		if !d.IsValid() {
			continue
		}
		nd := normalizePrefix(d)
		if norm.Overlaps(nd) {
			return fmt.Errorf("%w: prefix %s overlaps denied CIDR %s", ErrBlockedAddress, norm, nd)
		}
	}
	for _, nu := range prefixNonUnicastCIDRs {
		if norm.Overlaps(nu) {
			return fmt.Errorf("%w: prefix %s overlaps non-unicast/unspecified CIDR %s", ErrBlockedAddress, norm, nu)
		}
	}
	for _, allowed := range p.AllowedCIDRs {
		if allowed.IsValid() && prefixContainsPrefix(allowed, norm) {
			return nil
		}
	}
	if !p.AllowLinkLocal {
		for _, ll := range prefixLinkLocalCIDRs {
			if norm.Overlaps(ll) {
				return fmt.Errorf("%w: prefix %s overlaps link-local/IMDS CIDR %s", ErrBlockedAddress, norm, ll)
			}
		}
	}
	if !p.AllowLoopback {
		for _, lb := range prefixLoopbackCIDRs {
			if norm.Overlaps(lb) {
				return fmt.Errorf("%w: prefix %s overlaps loopback CIDR %s", ErrBlockedAddress, norm, lb)
			}
		}
	}
	if !p.AllowPrivate {
		for _, priv := range prefixPrivateCIDRs {
			if norm.Overlaps(priv) {
				return fmt.Errorf("%w: prefix %s overlaps private CIDR %s", ErrBlockedAddress, norm, priv)
			}
		}
	}
	if err := p.ValidateIP(norm.Addr()); err != nil {
		return err
	}
	return p.ValidateIP(prefixLastAddr(norm))
}

// ValidateIP checks whether addr is permitted under policy.
func (p Policy) ValidateIP(addr netip.Addr) error {
	if !addr.IsValid() {
		return fmt.Errorf("%w: invalid IP", ErrBlockedAddress)
	}
	if addr.Zone() != "" {
		return fmt.Errorf("%w: IPv6 zone identifier forbidden in %s", ErrBlockedAddress, addr)
	}
	addr = addr.WithZone("").Unmap()

	for _, d := range defaultDeniedCIDRs {
		if d == ipv4CompatV6 && addr.IsLoopback() {
			continue
		}
		if d.Contains(addr) {
			return fmt.Errorf("%w: %s matches mandatory denied CIDR %s", ErrBlockedAddress, addr, d)
		}
	}
	for _, d := range p.DeniedCIDRs {
		if !d.IsValid() {
			continue
		}
		nd := normalizePrefix(d)
		if nd.Contains(addr) {
			return fmt.Errorf("%w: %s matches denied CIDR %s", ErrBlockedAddress, addr, nd)
		}
	}
	if addr.IsUnspecified() || addr.IsMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsLinkLocalMulticast() {
		return fmt.Errorf("%w: non-unicast/unspecified address %s", ErrBlockedAddress, addr)
	}
	for _, a := range p.AllowedCIDRs {
		if !a.IsValid() {
			continue
		}
		if normalizePrefix(a).Contains(addr) {
			return nil
		}
	}

	if addr.IsLinkLocalUnicast() || ipv4MappedIMDS.Contains(addr) {
		if !p.AllowLinkLocal {
			return fmt.Errorf("%w: link-local/IMDS address %s", ErrBlockedAddress, addr)
		}
		return nil
	}
	if addr.IsLoopback() {
		if !p.AllowLoopback {
			return fmt.Errorf("%w: loopback address %s", ErrBlockedAddress, addr)
		}
		return nil
	}
	if addr.IsPrivate() || cgnatPrefix.Contains(addr) {
		if !p.AllowPrivate {
			return fmt.Errorf("%w: private address %s", ErrBlockedAddress, addr)
		}
		return nil
	}
	return nil
}

// ValidateURL checks URL scheme and host syntax (IP validation also runs at dial time).
func (p Policy) ValidateURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if p.RequireHTTPS {
		if scheme != "https" {
			return nil, fmt.Errorf("%w: scheme %q forbidden (https required)", ErrBlockedAddress, scheme)
		}
	} else {
		allowed := p.AllowedSchemes
		if len(allowed) == 0 {
			allowed = []string{"http", "https"}
		}
		ok := false
		for _, s := range allowed {
			if strings.EqualFold(s, scheme) {
				ok = true
				break
			}
		}
		if !ok {
			return nil, fmt.Errorf("%w: scheme %q not allowed", ErrBlockedAddress, scheme)
		}
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("%w: empty URL host", ErrBlockedAddress)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if err := p.ValidateIP(ip); err != nil {
			return nil, err
		}
	}
	return u, nil
}

// SafeDialer wraps net.Dialer and enforces Policy on every resolved IP right
// before opening the socket, preventing DNS rebinding attacks.
type SafeDialer struct {
	Policy   Policy
	Dialer   *net.Dialer
	Resolver *net.Resolver
}

// NewSafeDialer builds a SafeDialer for the given Policy.
func NewSafeDialer(p Policy) *SafeDialer {
	dt := p.DialTimeout
	if dt <= 0 {
		dt = 10 * time.Second
	}
	ka := p.KeepAlive
	if ka <= 0 {
		ka = 30 * time.Second
	}
	return &SafeDialer{
		Policy: p,
		Dialer: &net.Dialer{
			Timeout:   dt,
			KeepAlive: ka,
		},
		Resolver: net.DefaultResolver,
	}
}

// DialContext resolves host, validates all candidate IPs against Policy, and
// dials only validated IP literals directly (preventing second-lookup DNS rebinding).
func (d *SafeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return nil, fmt.Errorf("%w: IPv6 zone identifier forbidden in %s", ErrBlockedAddress, ip)
		}
		if err := d.Policy.ValidateIP(ip); err != nil {
			return nil, err
		}
		return d.dialer().DialContext(ctx, network, net.JoinHostPort(ip.WithZone("").Unmap().String(), port))
	}

	resolver := d.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	ips, err := resolver.LookupNetIP(ctx, ipNetwork(network), host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("netguard: no IPs resolved for %q", host)
	}

	// Validate every resolved IP before dialing any candidate so dual-record
	// DNS rebinding/poisoning cannot slip an internal IP through.
	for _, ip := range ips {
		if err := d.Policy.ValidateIP(ip); err != nil {
			return nil, fmt.Errorf("host %q resolved to blocked IP: %w", host, err)
		}
	}

	var lastErr error
	for _, ip := range ips {
		conn, err := d.dialer().DialContext(ctx, network, net.JoinHostPort(ip.WithZone("").Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (d *SafeDialer) dialer() *net.Dialer {
	if d.Dialer != nil {
		return d.Dialer
	}
	return &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
}

func ipNetwork(network string) string {
	switch network {
	case "tcp4", "udp4", "ip4":
		return "ip4"
	case "tcp6", "udp6", "ip6":
		return "ip6"
	default:
		return "ip"
	}
}

// NewTransport creates a pooled *http.Transport wired with SafeDialer and TLS >= 1.2.
func NewTransport(p Policy, insecureSkipVerify bool) *http.Transport {
	sd := NewSafeDialer(p)
	return &http.Transport{
		DialContext:         sd.DialContext,
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 16,
		MaxConnsPerHost:     64,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: insecureSkipVerify, // #nosec G402 -- explicit caller opt-in for probe -k flag
			ClientSessionCache: tls.NewLRUClientSessionCache(256),
		},
	}
}

type policyTransport struct {
	base   http.RoundTripper
	policy Policy
}

func (t *policyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("%w: empty request URL", ErrBlockedAddress)
	}
	if _, err := t.policy.ValidateURL(req.URL.String()); err != nil {
		return nil, err
	}
	return t.base.RoundTrip(req)
}

func (t *policyTransport) CloseIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

func canonicalOrigin(u *url.URL) (scheme, host, port string) {
	if u == nil {
		return "", "", ""
	}
	scheme = strings.ToLower(u.Scheme)
	host = strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.WithZone("").Unmap().String()
	}
	port = u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return scheme, host, port
}

func sameOrigin(a, b *url.URL) bool {
	sa, ha, pa := canonicalOrigin(a)
	sb, hb, pb := canonicalOrigin(b)
	return sa != "" && ha != "" && sa == sb && ha == hb && pa == pb
}

func isCrossOriginRedirect(via []*http.Request, target *url.URL) bool {
	for _, prev := range via {
		if prev == nil || !sameOrigin(prev.URL, target) {
			return true
		}
	}
	return false
}

func isSensitiveRedirectHeader(name string) bool {
	lk := strings.ToLower(strings.TrimSpace(name))
	switch lk {
	case "authorization", "proxy-authorization", "cookie", "cookie2", "x-auth-token", "x-api-key":
		return true
	}
	if strings.HasPrefix(lk, "x-ovh-") || strings.HasPrefix(lk, "x-amz-") {
		return true
	}
	if strings.HasPrefix(lk, "x-") &&
		(strings.HasSuffix(lk, "-token") || strings.HasSuffix(lk, "-key") || strings.HasSuffix(lk, "-secret")) {
		return true
	}
	return false
}

func stripSensitiveRedirectHeaders(h http.Header) {
	for k := range h {
		if isSensitiveRedirectHeader(k) {
			delete(h, k)
		}
	}
}

// NewHTTPClient creates an *http.Client using SafeDialer and hardened redirect policy checks.
func NewHTTPClient(p Policy, timeout time.Duration, insecureSkipVerify bool) *http.Client {
	return NewHTTPClientWithTransport(p, NewTransport(p, insecureSkipVerify), timeout)
}

// NewHTTPClientWithTransport wraps base with URL policy enforcement on initial requests
// and hardened redirect policy checks (disabling redirects when configured, unconditionally
// rejecting HTTPS downgrades, and stripping sensitive auth headers on cross-origin redirects).
func NewHTTPClientWithTransport(p Policy, base http.RoundTripper, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if base == nil {
		base = NewTransport(p, false)
	}
	maxRedirects := p.MaxRedirects
	if p.DisableRedirects {
		maxRedirects = 0
	} else if maxRedirects < 0 {
		maxRedirects = 3
	}
	return &http.Client{
		Transport: &policyTransport{base: base, policy: p},
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if maxRedirects == 0 {
				return http.ErrUseLastResponse
			}
			if len(via) > maxRedirects {
				return fmt.Errorf("netguard: stopped after %d redirects", maxRedirects)
			}
			for _, prev := range via {
				if prev != nil && prev.URL != nil &&
					strings.EqualFold(prev.URL.Scheme, "https") &&
					!strings.EqualFold(req.URL.Scheme, "https") {
					return fmt.Errorf("%w: HTTPS to %s redirect downgrade forbidden", ErrBlockedAddress, strings.ToLower(req.URL.Scheme))
				}
			}
			if _, err := p.ValidateURL(req.URL.String()); err != nil {
				return err
			}
			if isCrossOriginRedirect(via, req.URL) {
				stripSensitiveRedirectHeaders(req.Header)
			}
			return nil
		},
	}
}
