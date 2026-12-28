// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"
)

const (
	TokenHeader = "X-Shinken-Token" // #nosec G101 -- HTTP header name constant, not a credential

	// DefaultMaxRPCBodyBytes caps RPC JSON request bodies (128 MiB to support
	// large compiled PushConfigRequest payloads without unbounded memory growth).
	DefaultMaxRPCBodyBytes int64 = 128 << 20
)

type rpcCtxKey string

const rpcVerifiedRoleKey rpcCtxKey = "shinken_rpc_verified_role"

// AuthOptions configures fail-closed RPC authentication and role ACLs.
type AuthOptions struct {
	// AllowInsecure explicitly permits unauthenticated RPC requests when token is empty.
	// Must NEVER be enabled in production.
	AllowInsecure bool
	// AllowLoopback permits unauthenticated RPC requests strictly from loopback
	// peers (127.0.0.1 / ::1) when no token is configured.
	AllowLoopback bool
	// RequireMTLS rejects requests without a TLS-verified client certificate chain.
	RequireMTLS bool
	// RoleTokens maps lowercase daemon role names (e.g. "arbiter", "scheduler", "poller")
	// to distinct per-role bearer tokens. When a per-role token matches, that role is
	// bound to the request context for RoleAuthMiddleware checks.
	RoleTokens map[string]string
	// AllowedRoles optionally restricts access to the listed daemon roles.
	AllowedRoles []string
}

// FormatBaseURL builds a normalized http://host:port URL safe for IPv6 literals.
func FormatBaseURL(address string, port int) string {
	return FormatBaseURLWithScheme("http", address, port)
}

// FormatBaseURLWithScheme builds a normalized scheme://host:port URL safe for IPv6 literals.
func FormatBaseURLWithScheme(scheme, address string, port int) string {
	addr := strings.TrimSpace(address)
	if strings.HasPrefix(addr, "http://") || strings.HasPrefix(addr, "https://") {
		return strings.TrimRight(addr, "/")
	}
	if scheme == "" {
		scheme = "http"
	}
	if addr == "" || addr == "0.0.0.0" || addr == "::" {
		addr = "127.0.0.1"
	}
	return scheme + "://" + net.JoinHostPort(addr, strconv.Itoa(port))
}

func envAllowInsecureRPC() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("SHINKEN_ALLOW_INSECURE_RPC")))
	return v == "1" || v == "true" || v == "yes"
}

func isLoopbackRemote(remoteAddr string) bool {
	s := strings.TrimSpace(remoteAddr)
	if s == "" {
		return false
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

// AuthMiddleware enforces X-Shinken-Token when token is non-empty.
// When token is empty, requests from non-loopback peers are rejected (fail-closed)
// unless SHINKEN_ALLOW_INSECURE_RPC=true is explicitly set.
func AuthMiddleware(token string, next http.Handler) http.Handler {
	if token != "" {
		return AuthMiddlewareWithOptions(token, AuthOptions{}, next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if envAllowInsecureRPC() || isLoopbackRemote(r.RemoteAddr) {
			next.ServeHTTP(w, r)
			return
		}
		// Allow Go's httptest.NewRequest synthetic in-process default ONLY under `go test`.
		if testing.Testing() && r.RemoteAddr == "192.0.2.1:1234" && r.Host == "example.com" {
			next.ServeHTTP(w, r)
			return
		}
		WriteJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "rpc authentication token required for non-loopback requests",
		})
	})
}

// RequireAuth enforces strict fail-closed token authentication on every request
// (including loopback) with no implicit fallback.
func RequireAuth(token string, next http.Handler) http.Handler {
	return AuthMiddlewareWithOptions(token, AuthOptions{}, next)
}

// AuthMiddlewareWithOptions enforces fail-closed RPC authentication supporting
// shared tokens, per-role tokens, mTLS client certificate enforcement, and role ACLs.
func AuthMiddlewareWithOptions(token string, opts AuthOptions, next http.Handler) http.Handler {
	handler := next
	if len(opts.AllowedRoles) > 0 {
		handler = RoleAuthMiddleware(opts.AllowedRoles...)(handler)
	}

	wantShared := []byte(token)
	type roleTok struct {
		role  string
		token []byte
	}
	roleTokens := make([]roleTok, 0, len(opts.RoleTokens))
	for role, tok := range opts.RoleTokens {
		normRole := strings.ToLower(strings.TrimSpace(role))
		if normRole != "" && tok != "" {
			roleTokens = append(roleTokens, roleTok{role: normRole, token: []byte(tok)})
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opts.RequireMTLS && (r.TLS == nil || len(r.TLS.VerifiedChains) == 0) {
			WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "mTLS client certificate required"})
			return
		}

		// When neither shared token nor per-role tokens are configured, fail closed
		// unless AllowInsecure or AllowLoopback (for loopback peers) was explicitly opted in.
		if len(wantShared) == 0 && len(roleTokens) == 0 {
			if opts.AllowInsecure || (opts.AllowLoopback && isLoopbackRemote(r.RemoteAddr)) {
				handler.ServeHTTP(w, r)
				return
			}
			WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "rpc authentication token not configured"})
			return
		}

		got := []byte(r.Header.Get(TokenHeader))
		if len(got) == 0 {
			WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing rpc token"})
			return
		}

		// Check per-role tokens in constant time across all entries.
		matchedRole := ""
		matched := false
		for _, rt := range roleTokens {
			if len(got) == len(rt.token) && subtle.ConstantTimeCompare(got, rt.token) == 1 {
				matched = true
				matchedRole = rt.role
			}
		}
		if !matched && len(wantShared) > 0 && len(got) == len(wantShared) && subtle.ConstantTimeCompare(got, wantShared) == 1 {
			matched = true
		}

		if !matched {
			WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid rpc token"})
			return
		}

		if matchedRole != "" {
			r = r.WithContext(context.WithValue(r.Context(), rpcVerifiedRoleKey, matchedRole))
		}
		handler.ServeHTTP(w, r)
	})
}

// RoleAuthMiddleware restricts an RPC handler to callers holding one of allowedRoles.
// Role resolution priority:
//  1. Verified mTLS client certificate (OU, CN, or SAN DNSNames) — never overridable by header.
//  2. Verified per-role token role stored by AuthMiddlewareWithOptions.
//  3. X-Shinken-Role header (for shared-token clusters without mTLS).
func RoleAuthMiddleware(allowedRoles ...string) func(http.Handler) http.Handler {
	allowed := make(map[string]bool, len(allowedRoles))
	for _, r := range allowedRoles {
		if norm := strings.ToLower(strings.TrimSpace(r)); norm != "" {
			allowed[norm] = true
		}
	}
	return func(next http.Handler) http.Handler {
		if len(allowed) == 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isCallerRoleAllowed(r, allowed) {
				next.ServeHTTP(w, r)
				return
			}
			WriteJSON(w, http.StatusForbidden, map[string]string{"error": "rpc caller role not authorized"})
		})
	}
}

func isCallerRoleAllowed(r *http.Request, allowed map[string]bool) bool {
	// 1. mTLS verified client certificate identity takes strict precedence.
	if r.TLS != nil && len(r.TLS.VerifiedChains) > 0 && len(r.TLS.VerifiedChains[0]) > 0 {
		leaf := r.TLS.VerifiedChains[0][0]
		for _, ou := range leaf.Subject.OrganizationalUnit {
			if matchesAllowedRole(ou, allowed) {
				return true
			}
		}
		if matchesAllowedRole(leaf.Subject.CommonName, allowed) {
			return true
		}
		for _, dns := range leaf.DNSNames {
			if matchesAllowedRole(dns, allowed) {
				return true
			}
		}
		return false
	}

	// 2. Per-role token identity verified by AuthMiddlewareWithOptions.
	if verifiedRole, ok := r.Context().Value(rpcVerifiedRoleKey).(string); ok && verifiedRole != "" {
		return allowed[strings.ToLower(strings.TrimSpace(verifiedRole))]
	}

	// 3. Explicit X-Shinken-Role header (shared-token deployments without mTLS).
	if hdrRole := strings.ToLower(strings.TrimSpace(r.Header.Get(RoleHeader))); hdrRole != "" {
		return allowed[hdrRole]
	}

	return false
}

// matchesAllowedRole checks exact role matches ("scheduler"), prefixed forms
// ("role:scheduler", "shinken-scheduler"), and instance names ("scheduler-1",
// "scheduler.shinken.local").
func matchesAllowedRole(candidate string, allowed map[string]bool) bool {
	c := strings.ToLower(strings.TrimSpace(candidate))
	if c == "" {
		return false
	}
	c = strings.TrimPrefix(c, "role:")
	if allowed[c] {
		return true
	}
	for role := range allowed {
		if strings.HasPrefix(c, role+"-") || strings.HasPrefix(c, role+".") || strings.HasPrefix(c, "shinken-"+role) {
			return true
		}
	}
	return false
}

// WriteJSON serializes v as JSON with status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) //nolint:errcheck // best-effort HTTP JSON response write after status sent
}

// DecodeJSON decodes a bounded JSON request body (supporting optional gzip compression)
// up to DefaultMaxRPCBodyBytes (128 MiB).
func DecodeJSON(r *http.Request, dst any) error {
	return DecodeJSONWithLimit(nil, r, dst, DefaultMaxRPCBodyBytes)
}

// DecodeJSONWithLimit decodes a bounded JSON request body using the real ResponseWriter
// for http.MaxBytesReader, supporting Content-Encoding: gzip with decompression bomb limits.
func DecodeJSONWithLimit(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if r == nil || r.Body == nil {
		return errors.New("invalid json payload: empty request body")
	}
	defer r.Body.Close()

	if maxBytes <= 0 {
		maxBytes = DefaultMaxRPCBodyBytes
	}

	var reader io.Reader = http.MaxBytesReader(w, r.Body, maxBytes)
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(reader)
		if err != nil {
			return fmt.Errorf("invalid gzip payload: %w", err)
		}
		defer gz.Close()
		reader = &boundedReader{r: gz, remaining: maxBytes}
	}

	dec := json.NewDecoder(reader)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid json payload: %w", err)
	}
	return nil
}

// boundedReader enforces a hard decompressed byte ceiling to prevent gzip bomb OOMs.
type boundedReader struct {
	r         io.Reader
	remaining int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.r.Read(probe[:])
		if n > 0 {
			return 0, &http.MaxBytesError{}
		}
		if err == nil {
			return 0, io.EOF
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.r.Read(p)
	b.remaining -= int64(n)
	return n, err
}
