// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import "testing"

func TestOIDCJWSPure_ClaimsAndSanitizers(t *testing.T) {
	if got := sanitizeOIDCReturnTo("/hosts?state=DOWN"); got != "/hosts?state=DOWN" {
		t.Fatalf("safe returnTo changed: %q", got)
	}
	for _, bad := range []string{"https://evil.example", "//evil.example", "/login", "/api/v1/hosts", "/foo\\bar"} {
		if got := sanitizeOIDCReturnTo(bad); got != "/" {
			t.Errorf("sanitizeOIDCReturnTo(%q) = %q, want /", bad, got)
		}
	}

	enc := encodeOIDCCookieBinding("bind123", "/hosts")
	b, rt := decodeOIDCCookieBinding(enc)
	if b != "bind123" || rt != "/hosts" {
		t.Fatalf("decodeOIDCCookieBinding = (%q, %q), want (bind123, /hosts)", b, rt)
	}

	if !acceptHeaderWantsJSON([]string{"application/json"}) {
		t.Fatal("expected application/json to want JSON")
	}
	if acceptHeaderWantsJSON([]string{"text/html,application/json;q=0.8"}) {
		t.Fatal("expected browser Accept header to prefer HTML redirect")
	}

	nowUnix := int64(1700000000)
	validClaims := &oidcIDTokenClaims{
		Iss:   "https://idp.example",
		Sub:   "user-1",
		Aud:   oidcStringList{"fushinban"},
		Exp:   nowUnix + 300,
		Iat:   nowUnix - 10,
		Nonce: "n-1",
	}
	if err := validateOIDCIDTokenClaims(validClaims, "https://idp.example", "https://idp.example", "fushinban", "n-1", nowUnix); err != nil {
		t.Fatalf("expected valid claims, got %v", err)
	}
	if err := validateOIDCIDTokenClaims(validClaims, "https://idp.example", "https://idp.example", "fushinban", "wrong", nowUnix); err == nil {
		t.Fatal("expected nonce mismatch error")
	}

	if role := mapOIDCGroupsToRole([]string{"ops"}, []string{"admins"}, []string{"OPS"}, "viewer"); role != "operator" {
		t.Fatalf("mapOIDCGroupsToRole = %q, want operator", role)
	}
}
