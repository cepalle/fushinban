// SPDX-License-Identifier: AGPL-3.0-or-later

package rpc

import (
	"bytes"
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
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/memlimit"
)

const (
	TokenHeader       = "X-Fushinban-Token" // #nosec G101 -- HTTP header name constant, not a credential
	RequestIDHeader   = "X-Request-ID"
	TraceparentHeader = "traceparent"

	maxTraceHeaderLen = 128

	// gzipResponseMinBytes is the threshold above which WriteJSONForRequest
	// compresses responses when the client sends Accept-Encoding: gzip.
	gzipResponseMinBytes = 4096

	// SmallMaxRPCBodyBytes caps standard RPC JSON request bodies (4 MiB).
	SmallMaxRPCBodyBytes int64 = 4 << 20
)

// LargeBodyLimit caps large RPC JSON request bodies: 128 MiB for a process of 1 GiB, more with more
// memory. DecodeConfig accepts more once decompressed.
func LargeBodyLimit() int64 { return memlimit.Scale[int64](128 << 20) }

type rpcCtxKey string

const (
	rpcVerifiedRoleKey           rpcCtxKey = "fushinban_rpc_verified_role"
	rpcProtectedRolesKey         rpcCtxKey = "fushinban_rpc_protected_roles"
	rpcRequestIDKey              rpcCtxKey = "fushinban_rpc_request_id"
	rpcTraceparentKey            rpcCtxKey = "fushinban_rpc_traceparent"
	rpcProtocolVersionCheckedKey rpcCtxKey = "fushinban_rpc_proto_checked"
)

var (
	knownDaemonRoles = []string{
		string(domain.RoleArbiter),
		string(domain.RoleScheduler),
		string(domain.RolePoller),
		string(domain.RoleReactionner),
		string(domain.RoleBroker),
		string(domain.RoleReceiver),
	}
	knownDaemonRoleSet = map[string]bool{
		string(domain.RoleArbiter):     true,
		string(domain.RoleScheduler):   true,
		string(domain.RolePoller):      true,
		string(domain.RoleReactionner): true,
		string(domain.RoleBroker):      true,
		string(domain.RoleReceiver):    true,
	}
	sharedTokenRoleWarnMu sync.Mutex
	sharedTokenRoleWarned bool
)

// ParseRoleTokens parses comma-separated per-role RPC bearer tokens in the form
// "arbiter=tok1,scheduler=tok2,..." for the 6 canonical Fushinban daemon roles.
// Empty/whitespace-only input returns (nil, nil).
func ParseRoleTokens(raw string) (map[string]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	out := make(map[string]string)
	for part := range strings.SplitSeq(raw, ",") {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		roleRaw, tok, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("invalid role token entry %q (expected role=token)", entry)
		}
		role := strings.ToLower(strings.TrimSpace(roleRaw))
		tok = strings.TrimSpace(tok)
		if role == "" {
			return nil, fmt.Errorf("invalid role token entry %q: empty role", entry)
		}
		if !knownDaemonRoleSet[role] {
			return nil, fmt.Errorf("invalid role token entry %q: unknown daemon role %q", entry, role)
		}
		if tok == "" {
			return nil, fmt.Errorf("invalid role token entry %q: empty token for role %q", entry, role)
		}
		if _, dup := out[role]; dup {
			return nil, fmt.Errorf("duplicate role token entry for role %q", role)
		}
		out[role] = tok
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// TokenForRole returns the configured per-role RPC token for role (case-insensitive),
// falling back to fallback when roleTokens does not define a token for role.
func TokenForRole(roleTokens map[string]string, role, fallback string) string {
	norm := strings.ToLower(strings.TrimSpace(role))
	if norm != "" && len(roleTokens) > 0 {
		if tok := strings.TrimSpace(roleTokens[norm]); tok != "" {
			return tok
		}
		for k, v := range roleTokens {
			if strings.EqualFold(strings.TrimSpace(k), norm) {
				if tok := strings.TrimSpace(v); tok != "" {
					return tok
				}
			}
		}
	}
	return fallback
}

func warnSharedTokenSelfAssertedOnce() {
	sharedTokenRoleWarnMu.Lock()
	if sharedTokenRoleWarned {
		sharedTokenRoleWarnMu.Unlock()
		return
	}
	sharedTokenRoleWarned = true
	sharedTokenRoleWarnMu.Unlock()
	slog.Warn("rpc auth uses a single shared token without mTLS or per-role tokens; X-Fushinban-Role is self-asserted — configure FUSHINBAN_RPC_ROLE_TOKENS (--rpc-role-tokens) or mTLS for production")
}

// HealthHandler serves an unauthenticated HTTP liveness probe (GET /healthz).
func HealthHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
}

// ReadyHandler serves an unauthenticated HTTP readiness probe (GET /readyz).
// When readyCheck is nil, the handler always reports ready (200 OK).
func ReadyHandler(readyCheck func() bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if readyCheck != nil && !readyCheck() {
			WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
			return
		}
		WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
}

// RegisterHealthEndpoints mounts unauthenticated GET /healthz and GET /readyz on mux.
func RegisterHealthEndpoints(mux *http.ServeMux, readyCheck func() bool) {
	mux.Handle("GET /healthz", HealthHandler())
	mux.Handle("GET /readyz", ReadyHandler(readyCheck))
}

// ParseWaitParam parses an optional ?wait=<duration> query parameter (e.g. "2s" or "500ms")
// clamped to [0, maxWait]. Invalid or non-positive values return 0.
func ParseWaitParam(r *http.Request, maxWait time.Duration) time.Duration {
	if r == nil || maxWait <= 0 {
		return 0
	}
	raw := strings.TrimSpace(r.URL.Query().Get("wait"))
	if raw == "" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0
	}
	if d > maxWait {
		return maxWait
	}
	return d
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

func sanitizeTraceHeader(val string) string {
	val = strings.TrimSpace(val)
	if val == "" || len(val) > maxTraceHeaderLen {
		return ""
	}
	for i := 0; i < len(val); i++ {
		if val[i] < 0x20 || val[i] > 0x7e {
			return ""
		}
	}
	return val
}

var (
	reqIDPrefix = func() string {
		var buf [8]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return fmt.Sprintf("r%x", time.Now().UnixNano())
		}
		return hex.EncodeToString(buf[:])
	}()
	reqIDCounter atomic.Uint64
)

func generateRequestID() string {
	var buf [32]byte
	b := append(buf[:0], reqIDPrefix...)
	b = append(b, '-')
	b = strconv.AppendUint(b, reqIDCounter.Add(1), 16)
	return string(b)
}

type verifiedRole struct {
	name          string
	exactOnly     bool
	fromRoleToken bool
}

var (
	// emptyGzipBytes is a valid 20-byte empty gzip stream (header + empty deflate
	// block + trailer) used to reset pooled gzip.Readers so readHeader() succeeds
	// and resets z.decompressor onto a tiny static reader, detaching all prior
	// HTTP ResponseWriter / Request / resp.Body / bufio.Reader references.
	emptyGzipBytes = func() []byte {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		if err := gw.Close(); err != nil {
			panic(err)
		}
		return buf.Bytes()
	}()
	gzipWriterPool = sync.Pool{
		New: func() any {
			gw, err := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
			if err != nil {
				panic(err)
			}
			return gw
		},
	}
	gzipReaderPool sync.Pool
)

func acquireGzipWriter(w io.Writer) *gzip.Writer {
	gw := gzipWriterPool.Get().(*gzip.Writer)
	gw.Reset(w)
	return gw
}

func releaseGzipWriter(gw *gzip.Writer) {
	if gw == nil {
		return
	}
	gw.Reset(io.Discard)
	gzipWriterPool.Put(gw)
}

func acquireGzipReader(r io.Reader) (*gzip.Reader, error) {
	if pooled := gzipReaderPool.Get(); pooled != nil {
		gr := pooled.(*gzip.Reader)
		if err := gr.Reset(r); err != nil {
			// Do not recycle gr on error so it cannot retain a reference to r.
			return nil, err
		}
		return gr, nil
	}
	return gzip.NewReader(r)
}

func releaseGzipReader(gr *gzip.Reader) {
	if gr == nil {
		return
	}
	_ = gr.Close()
	if err := gr.Reset(bytes.NewReader(emptyGzipBytes)); err != nil {
		return
	}
	gzipReaderPool.Put(gr)
}

// isSupportedProtocolVersion reports whether raw is empty or matches the
// supported RPC major version (currently ProtocolVersion == "1").
func isSupportedProtocolVersion(raw string) bool {
	v := strings.TrimSpace(raw)
	if v == "" {
		return true
	}
	major, minor, hasDot := strings.Cut(v, ".")
	if hasDot {
		if minor == "" {
			return false
		}
		for i := 0; i < len(minor); i++ {
			if minor[i] < '0' || minor[i] > '9' {
				return false
			}
		}
	}
	return major == ProtocolVersion
}

// ProtocolVersionMiddleware rejects requests carrying an unsupported
// X-Fushinban-RPC-Version major version with HTTP 400. Empty headers are accepted.
// A context flag prevents redundant validation when chained behind RequestIDMiddleware.
func ProtocolVersionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if checked, _ := r.Context().Value(rpcProtocolVersionCheckedKey).(bool); checked {
			next.ServeHTTP(w, r)
			return
		}
		if !isSupportedProtocolVersion(r.Header.Get(ProtocolVersionHeader)) {
			WriteJSON(w, http.StatusBadRequest, map[string]string{
				"error": fmt.Sprintf("unsupported %s header value %q (supported major version: %s)", ProtocolVersionHeader, strings.TrimSpace(r.Header.Get(ProtocolVersionHeader)), ProtocolVersion),
			})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), rpcProtocolVersionCheckedKey, true)))
	})
}

// RequestIDMiddleware validates X-Fushinban-RPC-Version, extracts or generates
// X-Request-ID, echoes it on the response, and propagates both X-Request-ID
// and traceparent in request context.
func RequestIDMiddleware(next http.Handler) http.Handler {
	return ProtocolVersionMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := sanitizeTraceHeader(r.Header.Get(RequestIDHeader))
		if reqID == "" {
			reqID = generateRequestID()
		}
		w.Header().Set(RequestIDHeader, reqID)

		ctx := WithRequestID(r.Context(), reqID)
		if tp := sanitizeTraceHeader(r.Header.Get(TraceparentHeader)); tp != "" {
			ctx = WithTraceparent(ctx, tp)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	}))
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
	// MetricsToken gives access to GET /metrics and nothing else.
	MetricsToken string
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
	v := strings.ToLower(strings.TrimSpace(os.Getenv("FUSHINBAN_ALLOW_INSECURE_RPC")))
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

// AuthMiddleware enforces X-Fushinban-Token when token is non-empty, while always
// allowing verified mTLS peers when token is empty. When token is empty and no
// verified mTLS client certificate is present, requests from non-loopback peers
// are rejected (fail-closed) unless FUSHINBAN_ALLOW_INSECURE_RPC=true is set.
func AuthMiddleware(token string, next http.Handler) http.Handler {
	if token != "" {
		return AuthMiddlewareWithOptions(token, AuthOptions{}, next)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasVerifiedMTLS(r) {
			if certRole, exactOnly := extractCertRoleInfo(verifiedLeafCert(r)); certRole != "" {
				r = r.WithContext(context.WithValue(r.Context(), rpcVerifiedRoleKey, verifiedRole{name: certRole, exactOnly: exactOnly}))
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

// DaemonAuthMiddleware unifies daemon RPC authentication, protocol version
// checking, and fail-closed role ACL enforcement.
//
// When no authentication mode is configured (empty token, no role tokens,
// RequireMTLS false, AllowInsecure false, and AllowLoopback false), it defaults
// to AllowLoopback (plus AllowInsecure when FUSHINBAN_ALLOW_INSECURE_RPC is truthy).
// Whenever authentication is active (shared token, role tokens, mTLS, or
// opts.AllowedRoles) and allowedRoles is non-empty, role ACLs fail closed even
// when X-Fushinban-Role is omitted.
func DaemonAuthMiddleware(token string, opts AuthOptions, allowedRoles ...string) func(http.Handler) http.Handler {
	effOpts := opts
	effOpts.AllowedRoles = slices.Clone(opts.AllowedRoles)
	if token == "" && len(effOpts.RoleTokens) == 0 && !effOpts.RequireMTLS && !effOpts.AllowInsecure && !effOpts.AllowLoopback {
		effOpts.AllowLoopback = true
		if envAllowInsecureRPC() {
			effOpts.AllowInsecure = true
		}
	}

	roles := slices.Clone(allowedRoles)
	enforceRoles := len(roles) > 0 && (token != "" || len(effOpts.RoleTokens) > 0 || effOpts.RequireMTLS || len(effOpts.AllowedRoles) > 0)
	if enforceRoles {
		effOpts.AllowedRoles = roles
	}

	return func(next http.Handler) http.Handler {
		inner := next
		if len(roles) > 0 && !enforceRoles {
			roleGuard := RoleAuthMiddleware(roles...)(next)
			inner = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.TrimSpace(r.Header.Get(RoleHeader)) != "" || hasVerifiedMTLS(r) {
					roleGuard.ServeHTTP(w, r)
					return
				}
				next.ServeHTTP(w, r)
			})
		}
		return ProtocolVersionMiddleware(AuthMiddlewareWithOptions(token, effOpts, inner))
	}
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
//   - When opts.RequireMTLS is true and X-Fushinban-Token is absent, the peer
//     is authenticated by mTLS alone (a supplied token is still validated and
//     rejected with 401 if invalid).
//   - When neither shared nor per-role tokens are configured and no verified
//     mTLS chain is present, requests fail closed unless opts.AllowInsecure or
//     (opts.AllowLoopback && loopback peer) is set.
//
// Role binding precedence (enforced by RoleAuthMiddleware):
//  1. Verified mTLS client certificate role (SAN URI spiffe://.../role/<r> or
//     role:<r>, then OU, CN, SAN DNSNames matching role:<r> or a canonical
//     daemon role / fushinban-<role>) — never overridable by header or token.
//  2. Verified per-role token role bound by this middleware.
//  3. X-Fushinban-Role header (only when the verified mTLS cert carries no role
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
	protectedRoles := make(map[string]bool, len(opts.RoleTokens))
	for role, tok := range opts.RoleTokens {
		normRole := strings.ToLower(strings.TrimSpace(role))
		if normRole != "" && tok != "" {
			roleTokens = append(roleTokens, roleTok{role: normRole, token: []byte(tok)})
			protectedRoles[normRole] = true
		}
	}
	if len(wantShared) > 0 && len(roleTokens) == 0 && !opts.RequireMTLS {
		warnSharedTokenSelfAssertedOnce()
	}
	slices.SortFunc(roleTokens, func(a, b roleTok) int {
		return strings.Compare(a.role, b.role)
	})
	seenTokens := make(map[string]string, len(roleTokens))
	for _, rt := range roleTokens {
		if prevRole, dup := seenTokens[string(rt.token)]; dup {
			slog.Warn("duplicate rpc role token configured; first sorted role wins on collision", "role", rt.role, "existing_role", prevRole)
		} else {
			seenTokens[string(rt.token)] = rt.role
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mtlsVerified := hasVerifiedMTLS(r)
		if opts.RequireMTLS && !mtlsVerified {
			WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "mTLS client certificate required"})
			return
		}

		certRole := ""
		certExact := false
		if mtlsVerified {
			certRole, certExact = extractCertRoleInfo(verifiedLeafCert(r))
		}

		// When neither shared token nor per-role tokens are configured, accept
		// verified mTLS peers directly; otherwise fail closed unless explicitly
		// opted in via AllowInsecure or AllowLoopback.
		if len(wantShared) == 0 && len(roleTokens) == 0 {
			if mtlsVerified {
				if certRole != "" {
					r = r.WithContext(context.WithValue(r.Context(), rpcVerifiedRoleKey, verifiedRole{name: certRole, exactOnly: certExact}))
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

		gotStr := r.Header.Get(TokenHeader)
		if gotStr == "" {
			if auth := strings.TrimSpace(r.Header.Get("Authorization")); len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
				gotStr = strings.TrimSpace(auth[7:])
			}
		}
		got := []byte(gotStr)
		if len(got) == 0 {
			if opts.RequireMTLS && mtlsVerified {
				if certRole != "" {
					r = r.WithContext(context.WithValue(r.Context(), rpcVerifiedRoleKey, verifiedRole{name: certRole, exactOnly: certExact}))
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
				if !matched {
					matchedRole = rt.role
				}
				matched = true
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
		ctx := r.Context()
		if len(protectedRoles) > 0 {
			ctx = context.WithValue(ctx, rpcProtectedRolesKey, protectedRoles)
		}
		if certRole != "" {
			ctx = context.WithValue(ctx, rpcVerifiedRoleKey, verifiedRole{name: certRole, exactOnly: certExact})
		} else if matchedRole != "" {
			ctx = context.WithValue(ctx, rpcVerifiedRoleKey, verifiedRole{name: matchedRole, exactOnly: true, fromRoleToken: true})
		}
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RoleAuthMiddleware restricts an RPC handler to callers holding one of allowedRoles.
// Role resolution precedence:
//  1. Verified mTLS client certificate role (SAN URI spiffe://.../role/<r> or
//     role:<r>, then OU, CN, SAN DNSNames matching role:<r> or a canonical
//     daemon role / fushinban-<role>) — never overridable by header or token.
//  2. Verified per-role token role stored by AuthMiddlewareWithOptions.
//  3. X-Fushinban-Role header (for mTLS peers whose cert carries no role, or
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
	hdrRole := strings.ToLower(strings.TrimSpace(r.Header.Get(RoleHeader)))

	// 1. Verified role bound in context by AuthMiddlewareWithOptions (mTLS cert
	// role takes precedence over per-role token role).
	if vr, ok := r.Context().Value(rpcVerifiedRoleKey).(verifiedRole); ok && vr.name != "" {
		normVR := strings.ToLower(strings.TrimSpace(vr.name))
		// If authenticated via a per-role token and the caller explicitly claims a
		// different role in X-Fushinban-Role, reject the spoofing attempt.
		if vr.fromRoleToken && hdrRole != "" && hdrRole != normVR {
			return false
		}
		if vr.exactOnly {
			return allowed[normVR]
		}
		return matchesAllowedRole(vr.name, allowed)
	}

	// 2. Direct mTLS cert check fallback when RoleAuthMiddleware runs standalone.
	if leaf := verifiedLeafCert(r); leaf != nil {
		if certRole, exactOnly := extractCertRoleInfo(leaf); certRole != "" {
			if exactOnly {
				return allowed[strings.ToLower(strings.TrimSpace(certRole))]
			}
			return matchesAllowedRole(certRole, allowed)
		}
	}

	// 3. Explicit X-Fushinban-Role header (role-less mTLS cert or shared-token without mTLS).
	// When per-role tokens are configured, refuse header-only role claims for any
	// role governed by RoleTokens so a shared fallback token cannot spoof that role.
	if hdrRole != "" {
		if protected, ok := r.Context().Value(rpcProtectedRolesKey).(map[string]bool); ok && protected[hdrRole] {
			return false
		}
		return allowed[hdrRole]
	}

	return false
}

// extractCertRoleInfo returns the extracted role and whether it must be matched
// strictly (true for URI /role/<r> and role:<r> identities, false for bare CN/OU/DNS
// hostnames that permit "-"/"." instance suffixes).
func extractCertRoleInfo(leaf *x509.Certificate) (string, bool) {
	if leaf == nil {
		return "", false
	}
	for _, u := range leaf.URIs {
		if role := extractRoleFromURI(u); role != "" {
			return role, true
		}
	}
	for _, ou := range leaf.Subject.OrganizationalUnit {
		if role, exactOnly := extractRoleFromName(ou); role != "" {
			return role, exactOnly
		}
	}
	if role, exactOnly := extractRoleFromName(leaf.Subject.CommonName); role != "" {
		return role, exactOnly
	}
	for _, dns := range leaf.DNSNames {
		if role, exactOnly := extractRoleFromName(dns); role != "" {
			return role, exactOnly
		}
	}
	return "", false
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

func extractRoleFromName(candidate string) (string, bool) {
	c := strings.ToLower(strings.TrimSpace(candidate))
	if c == "" {
		return "", false
	}
	if after, ok := strings.CutPrefix(c, "role:"); ok {
		return strings.TrimSpace(after), true
	}
	trimmed := strings.TrimPrefix(c, "fushinban-")
	for _, role := range knownDaemonRoles {
		if matchesRoleToken(trimmed, role) {
			return role, false
		}
	}
	return "", false
}

func matchesRoleToken(candidate, role string) bool {
	return candidate == role ||
		strings.HasPrefix(candidate, role+"-") ||
		strings.HasPrefix(candidate, role+".")
}

// matchesAllowedRole requires exact matching for URI roles ("spiffe://.../role/<r>")
// and "role:<r>" identities so values like "role:arbiter-readonly" never match
// "arbiter" by prefix. Instance suffixes ("-"/"." ) are allowed only for bare
// CN/DNS hostnames such as "scheduler-1" or "fushinban-scheduler-1".
func matchesAllowedRole(candidate string, allowed map[string]bool) bool {
	c := strings.ToLower(strings.TrimSpace(candidate))
	if c == "" {
		return false
	}
	if strings.HasPrefix(c, "spiffe://") {
		u, err := url.Parse(c)
		if err != nil {
			return false
		}
		r := extractRoleFromURI(u)
		return r != "" && allowed[r]
	}
	if after, ok := strings.CutPrefix(c, "role:"); ok {
		r := strings.TrimSpace(after)
		return r != "" && allowed[r]
	}
	if allowed[c] {
		return true
	}
	trimmed := strings.TrimPrefix(c, "fushinban-")
	for role := range allowed {
		if matchesRoleToken(c, role) || matchesRoleToken(trimmed, role) {
			return true
		}
	}
	return false
}

// WriteJSON serializes v as JSON with status code.
var okJSONBytes = []byte("{\"ok\":true}\n")

// WriteOK writes a static HTTP 200 {"ok":true} JSON response with zero allocations.
func WriteOK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(okJSONBytes) //nolint:errcheck // best-effort HTTP JSON response write after status sent
}

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) //nolint:errcheck // best-effort HTTP JSON response write after status sent
}

func acceptsGzip(r *http.Request) bool {
	if r == nil {
		return false
	}
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		enc, params, hasParams := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		if !hasParams {
			return true
		}
		qZero := false
		for p := range strings.SplitSeq(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && q <= 0 {
					qZero = true
				}
			}
		}
		if !qZero {
			return true
		}
	}
	return false
}

// gzipThresholdWriter buffers at most gzipResponseMinBytes before deciding whether
// to stream the response through gzip or plain HTTP, avoiding full-snapshot buffering.
type gzipThresholdWriter struct {
	w          http.ResponseWriter
	status     int
	useGzip    bool
	started    bool
	gz         *gzip.Writer
	buf        []byte
	minBytes   int
	wroteError bool
}

func (tw *gzipThresholdWriter) Write(p []byte) (int, error) {
	if tw.started {
		if tw.gz != nil {
			return tw.gz.Write(p)
		}
		return tw.w.Write(p)
	}
	if len(tw.buf)+len(p) <= tw.minBytes {
		tw.buf = append(tw.buf, p...)
		return len(p), nil
	}
	tw.started = true
	tw.w.Header().Set("Content-Type", "application/json")
	if tw.useGzip {
		tw.w.Header().Set("Content-Encoding", "gzip")
		tw.w.Header().Add("Vary", "Accept-Encoding")
		tw.w.WriteHeader(tw.status)
		tw.gz = acquireGzipWriter(tw.w)
		if len(tw.buf) > 0 {
			if _, err := tw.gz.Write(tw.buf); err != nil {
				tw.wroteError = true
				return 0, err
			}
			tw.buf = nil
		}
		n, err := tw.gz.Write(p)
		if err != nil {
			tw.wroteError = true
		}
		return n, err
	}
	tw.w.WriteHeader(tw.status)
	if len(tw.buf) > 0 {
		if _, err := tw.w.Write(tw.buf); err != nil {
			tw.wroteError = true
			return 0, err
		}
		tw.buf = nil
	}
	n, err := tw.w.Write(p)
	if err != nil {
		tw.wroteError = true
	}
	return n, err
}

func (tw *gzipThresholdWriter) finish() {
	if !tw.started {
		tw.started = true
		tw.w.Header().Set("Content-Type", "application/json")
		tw.w.WriteHeader(tw.status)
		if len(tw.buf) > 0 {
			_, _ = tw.w.Write(tw.buf) //nolint:errcheck // best-effort HTTP JSON response write after status sent
		}
		return
	}
	if tw.gz != nil {
		err := tw.gz.Close()
		releaseGzipWriter(tw.gz)
		tw.gz = nil
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}

// WriteJSONForRequest streams v as JSON without HTML escaping, compressing responses larger than
// 4 KiB on the fly with gzip when the client advertises Accept-Encoding: gzip.
// On encode failure before headers are flushed, HTTP 500 is written; on encode failure after
// streaming has started, the handler aborts via http.ErrAbortHandler without closing gzip over
// truncated JSON.
func WriteJSONForRequest(w http.ResponseWriter, r *http.Request, status int, v any) {
	tw := &gzipThresholdWriter{
		w:        w,
		status:   status,
		useGzip:  acceptsGzip(r),
		minBytes: gzipResponseMinBytes,
		buf:      make([]byte, 0, min(512, gzipResponseMinBytes)),
	}
	enc := json.NewEncoder(tw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		if tw.gz != nil {
			// Do NOT call tw.gz.Close() here: closing gzip over truncated JSON would
			// write a valid gzip trailer and mislead clients into accepting partial output.
			releaseGzipWriter(tw.gz)
			tw.gz = nil
		}
		if !tw.started {
			WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to encode json response"})
			return
		}
		panic(http.ErrAbortHandler)
	}
	tw.finish()
}

// DecodeJSON decodes a bounded JSON request body (supporting optional gzip compression)
// up to SmallMaxRPCBodyBytes (4 MiB). Callers accepting large payloads should use
// DecodeJSONWithLimit with LargeBodyLimit, or DecodeConfig for a PushConfigRequest.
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
		maxBytes = LargeBodyLimit()
	}

	var reader io.Reader = http.MaxBytesReader(w, r.Body, maxBytes)
	if isGzip(r.Header) {
		gz, err := acquireGzipReader(reader)
		if err != nil {
			return fmt.Errorf("invalid gzip payload: %w", err)
		}
		defer releaseGzipReader(gz)
		reader = &boundedReader{r: gz, remaining: maxBytes, limit: maxBytes}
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
	limit     int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.r.Read(probe[:])
		if n > 0 {
			return 0, &http.MaxBytesError{Limit: b.limit}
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
