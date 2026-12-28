// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

const (
	TokenHeader       = "X-Shinken-Token" // #nosec G101 -- HTTP header name constant, not a credential
	RequestIDHeader   = "X-Request-ID"
	TraceparentHeader = "traceparent"

	maxTraceHeaderLen = 128

	// SmallMaxRPCBodyBytes caps standard RPC JSON request bodies (4 MiB).
	SmallMaxRPCBodyBytes int64 = 4 << 20
	// LargeMaxRPCBodyBytes caps large RPC JSON request bodies such as compiled
	// PushConfigRequest payloads (128 MiB).
	LargeMaxRPCBodyBytes int64 = 128 << 20
	// DefaultMaxRPCBodyBytes aliases LargeMaxRPCBodyBytes for backward compatibility
	// with DecodeJSONWithLimit callers passing maxBytes <= 0.
	DefaultMaxRPCBodyBytes int64 = LargeMaxRPCBodyBytes
)

type rpcCtxKey string

const (
	rpcVerifiedRoleKey rpcCtxKey = "shinken_rpc_verified_role"
	rpcRequestIDKey    rpcCtxKey = "shinken_rpc_request_id"
	rpcTraceparentKey  rpcCtxKey = "shinken_rpc_traceparent"
)

var knownDaemonRoles = []string{
	string(domain.RoleArbiter),
	string(domain.RoleScheduler),
	string(domain.RolePoller),
	string(domain.RoleReactionner),
	string(domain.RoleBroker),
	string(domain.RoleReceiver),
}

// WithRequestID returns a child context carrying the given request ID.
func WithRequestID(ctx context.Context, id string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, rpcRequestIDKey, strings.TrimSpace(id))
}

// RequestIDFromContext extracts the request ID stored in ctx, if any.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if id, ok := ctx.Value(rpcRequestIDKey).(string); ok {
		return id
	}
	return ""
}

// WithTraceparent returns a child context carrying the given W3C traceparent value.
func WithTraceparent(ctx context.Context, tp string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, rpcTraceparentKey, strings.TrimSpace(tp))
}

// TraceparentFromContext extracts the W3C traceparent value stored in ctx, if any.
func TraceparentFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if tp, ok := ctx.Value(rpcTraceparentKey).(string); ok {
		return tp
	}
	return ""
}

func sanitizeTraceHeader(val string, maxLen int) string {
	val = strings.TrimSpace(val)
	if val == "" || len(val) > maxLen {
		return ""
	}
	for i := 0; i < len(val); i++ {
		if val[i] < 0x20 || val[i] > 0x7e {
			return ""
		}
	}
	return val
}

func generateRequestID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("req-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf[:])
}

// RequestIDMiddleware extracts or generates X-Request-ID, echoes it on the
// response, and propagates both X-Request-ID and traceparent in request context.
func RequestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := sanitizeTraceHeader(r.Header.Get(RequestIDHeader), maxTraceHeaderLen)
		if reqID == "" {
			reqID = generateRequestID()
		}
		w.Header().Set(RequestIDHeader, reqID)

		ctx := WithRequestID(r.Context(), reqID)
		if tp := sanitizeTraceHeader(r.Header.Get(TraceparentHeader), maxTraceHeaderLen); tp != "" {
			ctx = WithTraceparent(ctx, tp)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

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

func hasVerifiedMTLS(r *http.Request) bool {
	return r != nil && r.TLS != nil && len(r.TLS.VerifiedChains) > 0
}

func verifiedLeafCert(r *http.Request) *x509.Certificate {
	if r == nil || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return nil
	}
	return r.TLS.VerifiedChains[0][0]
}

// AuthMiddleware enforces X-Shinken-Token when token is non-empty, while always
// allowing verified mTLS peers when token is empty. When token is empty and no
// verified mTLS client certificate is present, requests from non-loopback peers
// are rejected (fail-closed) unless SHINKEN_ALLOW_INSECURE_RPC=true is set.
func AuthMiddleware(token string, next http.Handler) http.Handler {
	if token != "" {
		return AuthMiddlewareWithOptions(token, AuthOptions{}, next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasVerifiedMTLS(r) {
			if certRole := extractCertRole(verifiedLeafCert(r)); certRole != "" {
				r = r.WithContext(context.WithValue(r.Context(), rpcVerifiedRoleKey, certRole))
			}
			next.ServeHTTP(w, r)
			return
		}
		if envAllowInsecureRPC() || isLoopbackRemote(r.RemoteAddr) {
			next.ServeHTTP(w, r)
			return
		}
		WriteJSON(w, http.StatusUnauthorized, map[string]string{
			"error": "rpc authentication token required for non-loopback requests",
		})
	})
}

// RequireAuth enforces strict fail-closed authentication on every request
// (including loopback) with no implicit fallback. Verified mTLS client
// certificates authenticate the peer even when token is empty.
func RequireAuth(token string, next http.Handler) http.Handler {
	return AuthMiddlewareWithOptions(token, AuthOptions{}, next)
}

// AuthMiddlewareWithOptions enforces fail-closed RPC authentication supporting
// pure mTLS client certificates, shared tokens, per-role tokens, and role ACLs.
//
// Authentication rules:
//   - If opts.RequireMTLS is true, requests without a verified TLS client
//     certificate chain are rejected with 401.
//   - If a verified mTLS client certificate chain is present:
//   - When no shared or per-role tokens are configured, the peer is
//     authenticated by mTLS alone.
//   - When opts.RequireMTLS is true and X-Shinken-Token is absent, the peer
//     is authenticated by mTLS alone (a supplied token is still validated and
//     rejected with 401 if invalid).
//   - When neither shared nor per-role tokens are configured and no verified
//     mTLS chain is present, requests fail closed unless opts.AllowInsecure or
//     (opts.AllowLoopback && loopback peer) is set.
//
// Role binding precedence (enforced by RoleAuthMiddleware):
//  1. Verified mTLS client certificate role (SAN URI spiffe://.../role/<r> or
//     role:<r>, then OU, CN, SAN DNSNames matching role:<r> or a canonical
//     daemon role / shinken-<role>) — never overridable by header or token.
//  2. Verified per-role token role bound by this middleware.
//  3. X-Shinken-Role header (only when the verified mTLS cert carries no role
//     or when authenticated with a shared token without mTLS).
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
		mtlsVerified := hasVerifiedMTLS(r)
		if opts.RequireMTLS && !mtlsVerified {
			WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "mTLS client certificate required"})
			return
		}

		certRole := ""
		if mtlsVerified {
			certRole = extractCertRole(verifiedLeafCert(r))
		}

		// When neither shared token nor per-role tokens are configured, accept
		// verified mTLS peers directly; otherwise fail closed unless explicitly
		// opted in via AllowInsecure or AllowLoopback.
		if len(wantShared) == 0 && len(roleTokens) == 0 {
			if mtlsVerified {
				if certRole != "" {
					r = r.WithContext(context.WithValue(r.Context(), rpcVerifiedRoleKey, certRole))
				}
				handler.ServeHTTP(w, r)
				return
			}
			if opts.AllowInsecure || (opts.AllowLoopback && isLoopbackRemote(r.RemoteAddr)) {
				handler.ServeHTTP(w, r)
				return
			}
			WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "rpc authentication token not configured"})
			return
		}

		got := []byte(r.Header.Get(TokenHeader))
		if len(got) == 0 {
			if opts.RequireMTLS && mtlsVerified {
				if certRole != "" {
					r = r.WithContext(context.WithValue(r.Context(), rpcVerifiedRoleKey, certRole))
				}
				handler.ServeHTTP(w, r)
				return
			}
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

		// Verified mTLS cert role always takes precedence over per-role token role.
		if certRole != "" {
			r = r.WithContext(context.WithValue(r.Context(), rpcVerifiedRoleKey, certRole))
		} else if matchedRole != "" {
			r = r.WithContext(context.WithValue(r.Context(), rpcVerifiedRoleKey, matchedRole))
		}
		handler.ServeHTTP(w, r)
	})
}

// RoleAuthMiddleware restricts an RPC handler to callers holding one of allowedRoles.
// Role resolution precedence:
//  1. Verified mTLS client certificate role (SAN URI spiffe://.../role/<r> or
//     role:<r>, then OU, CN, SAN DNSNames matching role:<r> or a canonical
//     daemon role / shinken-<role>) — never overridable by header or token.
//  2. Verified per-role token role stored by AuthMiddlewareWithOptions.
//  3. X-Shinken-Role header (for mTLS peers whose cert carries no role, or
//     shared-token deployments without mTLS).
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
	// 1. Verified mTLS client certificate role takes strict precedence.
	if leaf := verifiedLeafCert(r); leaf != nil {
		if certRole := extractCertRole(leaf); certRole != "" {
			return matchesAllowedRole(certRole, allowed)
		}
	}

	// 2. Verified role bound in context (from cert or per-role token).
	if verifiedRole, ok := r.Context().Value(rpcVerifiedRoleKey).(string); ok && verifiedRole != "" {
		return matchesAllowedRole(verifiedRole, allowed)
	}

	// 3. Explicit X-Shinken-Role header (role-less mTLS cert or shared-token without mTLS).
	if hdrRole := strings.ToLower(strings.TrimSpace(r.Header.Get(RoleHeader))); hdrRole != "" {
		return allowed[hdrRole]
	}

	return false
}

// extractCertRole extracts a daemon role from a verified client leaf certificate.
// Precedence: SAN URI (spiffe://.../role/<r> or role:<r>), Subject OU, Subject CN,
// then SAN DNSNames.
func extractCertRole(leaf *x509.Certificate) string {
	if leaf == nil {
		return ""
	}
	for _, u := range leaf.URIs {
		if role := extractRoleFromURI(u); role != "" {
			return role
		}
	}
	for _, ou := range leaf.Subject.OrganizationalUnit {
		if role := extractRoleFromName(ou); role != "" {
			return role
		}
	}
	if role := extractRoleFromName(leaf.Subject.CommonName); role != "" {
		return role
	}
	for _, dns := range leaf.DNSNames {
		if role := extractRoleFromName(dns); role != "" {
			return role
		}
	}
	return ""
}

func extractRoleFromURI(u *url.URL) string {
	if u == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(u.Scheme)) {
	case "spiffe":
		parts := strings.Split(strings.ToLower(u.Path), "/")
		for i := 0; i+1 < len(parts); i++ {
			if parts[i] == "role" {
				if r := strings.TrimSpace(parts[i+1]); r != "" {
					return r
				}
			}
		}
	case "role":
		if r := strings.TrimSpace(strings.ToLower(u.Opaque)); r != "" {
			return r
		}
	}
	return ""
}

func extractRoleFromName(candidate string) string {
	c := strings.ToLower(strings.TrimSpace(candidate))
	if c == "" {
		return ""
	}
	if strings.HasPrefix(c, "role:") {
		return strings.TrimSpace(strings.TrimPrefix(c, "role:"))
	}
	trimmed := strings.TrimPrefix(c, "shinken-")
	for _, role := range knownDaemonRoles {
		if matchesRoleToken(trimmed, role) {
			return role
		}
	}
	return ""
}

func matchesRoleToken(candidate, role string) bool {
	return candidate == role ||
		strings.HasPrefix(candidate, role+"-") ||
		strings.HasPrefix(candidate, role+".")
}

// matchesAllowedRole checks exact role matches ("scheduler"), prefixed forms
// ("role:scheduler", "shinken-scheduler"), and instance names ("scheduler-1",
// "scheduler.shinken.local", "shinken-scheduler-1").
func matchesAllowedRole(candidate string, allowed map[string]bool) bool {
	c := strings.ToLower(strings.TrimSpace(candidate))
	if c == "" {
		return false
	}
	c = strings.TrimPrefix(c, "role:")
	if allowed[c] {
		return true
	}
	trimmed := strings.TrimPrefix(c, "shinken-")
	for role := range allowed {
		if matchesRoleToken(c, role) || matchesRoleToken(trimmed, role) {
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
// up to SmallMaxRPCBodyBytes (4 MiB). Callers accepting large payloads such as
// PushConfigRequest should use DecodeJSONWithLimit with LargeMaxRPCBodyBytes.
func DecodeJSON(r *http.Request, dst any) error {
	return DecodeJSONWithLimit(nil, r, dst, SmallMaxRPCBodyBytes)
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
