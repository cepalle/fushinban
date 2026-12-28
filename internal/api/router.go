// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/cepalle/shinken-go/internal/discovery"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/packs"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
)

const (
	defaultMaxSSEPerUser      = 16
	defaultMaxSSEGlobal       = 2048
	defaultMaxConcurrentScans = 2
	maxAPIRequestBodyBytes    = 4 << 20
)

// Options configures the public HTTP API Server.
type Options struct {
	Broker               BrokerBackend
	ConfigFiles          ConfigFileBroker
	GlobalCommands       GlobalCommandRouter
	Readiness            BrokerReadiness
	Store                store.Store
	AuthStore            store.AuthStore
	Packs                *packs.Registry
	JWTSecret            string
	CORSOrigins          []string
	TrustedProxies       []netip.Prefix
	MetricsToken         string
	ProtectMetrics       bool
	AllowInsecureCookies bool
	MaxSSEPerUser        int
	MaxSSEGlobal         int
	MaxConcurrentScans   int
	DiscoveryPolicy      *netguard.Policy
	DiscoveryScanner     *discovery.Scanner
	Logger               *slog.Logger
	LoginRateLimit       *RateLimiter
	OIDC                 *OIDCConfig
}

// Server serves the REST API, SSE event stream, Livestatus endpoint, health checks, and Prometheus metrics.
type Server struct {
	commands       CommandRouter
	globalCmds     GlobalCommandRouter
	topology       TopologyBroker
	config         ConfigBroker
	configFiles    ConfigFileBroker
	discoveryRules DiscoveryRuleProvider
	events         EventSubscriber
	readyChecker   BrokerReadiness

	store                store.Store
	authStore            store.AuthStore
	stateStore           store.StateStore
	historyStore         store.HistoryStore
	perfdataStore        store.PerfdataStore
	opStore              store.OperationStore
	discoveryStore       store.DiscoveryStore
	contactDTStore       store.ContactDowntimeStore
	configRevStore       store.ConfigRevisionStore
	maintStore           store.MaintenanceStore
	packs                *packs.Registry
	auth                 *AuthManager
	oidc                 *OIDCProvider
	loginLimiter         *RateLimiter
	oidcLimiter          *RateLimiter
	sessionLimiter       *RateLimiter
	configLimiter        *RateLimiter
	impactLimiter        *RateLimiter
	discoveryLimiter     *RateLimiter
	livestatusLimiter    *RateLimiter
	commandLimiter       *RateLimiter
	ticketLimiter        *RateLimiter
	loginBackoff         *loginBackoff
	sseTickets           *sseTicketStore
	sseHub               *sseHub
	sseHeartbeatInterval time.Duration
	discoverySem         chan struct{}
	discoveryScanner     *discovery.Scanner
	cors                 []string
	trustedProxies       []netip.Prefix
	metricsToken         string
	protectMetrics       bool
	allowInsecureCookies bool
	logger               *slog.Logger
	mux                  *http.ServeMux
	overviewSF           singleflight.Group
}

// getOverviewSingleflight deduplicates concurrent /api/v1/overview and /metrics
// scrapes into a single SQL aggregation query without serving stale reads.
func (s *Server) getOverviewSingleflight(ctx context.Context) (store.OverviewStats, error) {
	v, err, _ := s.overviewSF.Do("overview", func() (any, error) {
		return s.stateStore.GetOverview(ctx)
	})
	if err != nil {
		return store.OverviewStats{}, err
	}
	return v.(store.OverviewStats), nil
}

func NewServer(opts Options) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	trusted := append([]netip.Prefix(nil), opts.TrustedProxies...)

	loginLimiter := opts.LoginRateLimit
	if loginLimiter == nil {
		loginLimiter = NewRateLimiter(20, time.Minute)
	}
	if len(trusted) > 0 {
		loginLimiter.SetTrustedProxies(trusted)
	}
	oidcLimiter := NewRateLimiter(30, time.Minute)
	sessionLimiter := NewRateLimiter(120, time.Minute)
	configLimiter := NewRateLimiter(60, time.Minute)
	impactLimiter := NewRateLimiter(60, time.Minute)
	discoveryLimiter := NewRateLimiter(10, time.Minute)
	livestatusLimiter := NewRateLimiter(120, time.Minute)
	commandLimiter := NewRateLimiter(120, time.Minute)
	ticketLimiter := NewRateLimiter(60, time.Minute)
	for _, rl := range []*RateLimiter{oidcLimiter, sessionLimiter, configLimiter, impactLimiter, discoveryLimiter, livestatusLimiter, commandLimiter, ticketLimiter} {
		rl.SetTrustedProxies(trusted)
	}

	var oidcCfg OIDCConfig
	if opts.OIDC != nil {
		oidcCfg = *opts.OIDC
	} else {
		oidcCfg = OIDCConfigFromEnv()
	}
	if opts.AllowInsecureCookies {
		oidcCfg.AllowInsecureCookies = true
	}

	authMgr := NewAuthManager(opts.JWTSecret, 24*time.Hour)

	maxSSEUser := opts.MaxSSEPerUser
	if maxSSEUser <= 0 {
		maxSSEUser = defaultMaxSSEPerUser
	}
	maxSSEGlob := opts.MaxSSEGlobal
	if maxSSEGlob <= 0 {
		maxSSEGlob = defaultMaxSSEGlobal
	}
	maxScans := opts.MaxConcurrentScans
	if maxScans <= 0 {
		maxScans = defaultMaxConcurrentScans
	}
	discScanner := opts.DiscoveryScanner
	if discScanner == nil {
		discScanner = discovery.NewScanner(discovery.ScannerOptions{
			Policy:             opts.DiscoveryPolicy,
			MaxConcurrentScans: maxScans,
			MaxScanTimeout:     maxDiscoveryTotalDur,
			MaxProbeTimeout:    maxDiscoveryProbeMs * time.Millisecond,
		})
	}

	var st store.Store
	if !isNilInterface(opts.Store) {
		st = opts.Store
	}
	authSt := opts.AuthStore
	if isNilInterface(authSt) {
		authSt = st
	}
	packReg := opts.Packs
	if packReg == nil {
		if embedded, err := packs.NewEmbeddedRegistry(); err == nil {
			packReg = embedded
		} else {
			opts.Logger.Warn("failed to initialize embedded monitoring packs registry", "err", err)
		}
	}

	s := &Server{
		store:                st,
		authStore:            authSt,
		packs:                packReg,
		auth:                 authMgr,
		oidc:                 NewOIDCProvider(oidcCfg, authSt, authMgr, opts.Logger),
		loginLimiter:         loginLimiter,
		oidcLimiter:          oidcLimiter,
		sessionLimiter:       sessionLimiter,
		configLimiter:        configLimiter,
		impactLimiter:        impactLimiter,
		discoveryLimiter:     discoveryLimiter,
		livestatusLimiter:    livestatusLimiter,
		commandLimiter:       commandLimiter,
		ticketLimiter:        ticketLimiter,
		loginBackoff:         newLoginBackoff(nil),
		sseTickets:           newSSETicketStore(authSt, authMgr.secret, nil),
		sseHeartbeatInterval: defaultSSEHeartbeatInterval,
		discoverySem:         make(chan struct{}, maxScans),
		discoveryScanner:     discScanner,
		cors:                 append([]string(nil), opts.CORSOrigins...),
		trustedProxies:       trusted,
		metricsToken:         strings.TrimSpace(opts.MetricsToken),
		protectMetrics:       opts.ProtectMetrics,
		allowInsecureCookies: opts.AllowInsecureCookies,
		logger:               opts.Logger,
		mux:                  http.NewServeMux(),
	}
	if st != nil {
		s.stateStore = st
		s.historyStore = st
		s.perfdataStore = st
		s.opStore = st
		s.discoveryStore = st
		s.contactDTStore = st
		s.configRevStore = st
		s.maintStore = st
	}

	if !isNilInterface(opts.Broker) {
		s.commands = opts.Broker
		s.topology = opts.Broker
		s.config = opts.Broker
		s.events = opts.Broker
		if g, ok := any(opts.Broker).(GlobalCommandRouter); ok {
			s.globalCmds = g
		}
		if cf, ok := any(opts.Broker).(ConfigFileBroker); ok {
			s.configFiles = cf
		}
		if dr, ok := any(opts.Broker).(DiscoveryRuleProvider); ok {
			s.discoveryRules = dr
		}
		if rc, ok := any(opts.Broker).(BrokerReadiness); ok {
			s.readyChecker = rc
		}
	}
	if !isNilInterface(opts.ConfigFiles) {
		s.configFiles = opts.ConfigFiles
	}
	if !isNilInterface(opts.GlobalCommands) {
		s.globalCmds = opts.GlobalCommands
	}
	if !isNilInterface(opts.Readiness) {
		s.readyChecker = opts.Readiness
	}

	s.sseHub = newSSEHub(s.events, maxSSEUser, maxSSEGlob)
	s.routes()
	return s
}

func (s *Server) Auth() *AuthManager { return s.auth }

func (s *Server) routes() {
	m := s.mux
	// Public operational endpoints.
	m.HandleFunc("GET /healthz", s.handleHealthz)
	m.HandleFunc("GET /readyz", s.handleReadyz)
	m.HandleFunc("GET /metrics", s.protectMetricsMiddleware(s.handleMetrics))

	// Auth & OIDC SSO.
	m.HandleFunc("POST /api/v1/auth/login", s.loginLimiter.Middleware(s.handleLogin))
	m.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	m.HandleFunc("GET /api/v1/auth/oidc/config", s.oidc.HandleConfig)
	m.HandleFunc("GET /api/v1/auth/oidc/login", s.oidcLimiter.Middleware(s.oidc.HandleLogin))
	m.HandleFunc("GET /api/v1/auth/oidc/callback", s.oidcLimiter.Middleware(s.oidc.HandleCallback))
	m.HandleFunc("POST /api/v1/auth/oidc/callback", s.oidcLimiter.Middleware(s.oidc.HandleCallback))
	m.HandleFunc("GET /api/v1/auth/session", s.sessionLimiter.Middleware(s.handleAuthSession))
	m.HandleFunc("GET /api/v1/auth/me", s.requireAuth(s.handleMe))
	m.HandleFunc("GET /api/v1/users", s.requireRole([]string{"admin"}, s.handleListUsers))
	m.HandleFunc("POST /api/v1/users", s.requireRole([]string{"admin"}, s.handleCreateUser))
	m.HandleFunc("PUT /api/v1/users/{id}", s.requireRole([]string{"admin"}, s.handleUpdateUser))
	m.HandleFunc("PATCH /api/v1/users/{id}", s.requireRole([]string{"admin"}, s.handleUpdateUser))
	m.HandleFunc("DELETE /api/v1/users/{id}", s.requireRole([]string{"admin"}, s.handleDeleteUser))

	// Monitoring reads (viewer+).
	m.HandleFunc("GET /api/v1/overview", s.requireAuth(s.handleOverview))
	m.HandleFunc("GET /api/v1/hosts", s.requireAuth(s.handleListHosts))
	m.HandleFunc("GET /api/v1/hosts/{name}", s.requireAuth(s.handleGetHost))
	m.HandleFunc("GET /api/v1/services", s.requireAuth(s.handleListServices))
	m.HandleFunc("GET /api/v1/services/{host}/{service}", s.requireAuth(s.handleGetService))
	m.HandleFunc("GET /api/v1/problems", s.requireAuth(s.handleProblems))
	m.HandleFunc("GET /api/v1/perfdata", s.requireAuth(s.handlePerfdata))
	m.HandleFunc("GET /api/v1/history", s.requireAuth(s.handleHistory))
	m.HandleFunc("GET /api/v1/contact-downtimes", s.requireAuth(s.handleListContactDowntimes))
	m.HandleFunc("POST /api/v1/livestatus", s.livestatusLimiter.Middleware(s.requireAuth(s.handleLivestatus)))
	m.HandleFunc("POST /api/v1/stream/ticket", s.ticketLimiter.Middleware(s.requireAuth(s.handleCreateStreamTicket)))
	m.HandleFunc("GET /api/v1/stream", s.requireStreamAuth(s.handleStream))

	// Topology, impact graph & config.
	adminOnly := []string{"admin"}
	m.HandleFunc("GET /api/v1/topology", s.requireAuth(s.handleTopology))
	m.HandleFunc("GET /api/v1/impact-graph", s.impactLimiter.Middleware(s.requireAuth(s.handleImpactGraph)))
	m.HandleFunc("GET /api/v1/config", s.requireAuth(s.handleGetConfig))
	m.HandleFunc("GET /api/v1/config/contacts", s.requireAuth(s.handleListConfigContacts))
	m.HandleFunc("POST /api/v1/config/validate", s.configLimiter.Middleware(s.requireAuth(s.handleValidateConfig)))
	m.HandleFunc("POST /api/v1/config/migrate", s.configLimiter.Middleware(s.requireAuth(s.handleMigrateConfig)))
	m.HandleFunc("POST /api/v1/config/reload", s.requireRole(adminOnly, s.handleReloadConfig))
	m.HandleFunc("GET /api/v1/config/files", s.requireRole(adminOnly, s.handleListConfigFiles))
	m.HandleFunc("GET /api/v1/config/file", s.requireRole(adminOnly, s.handleGetConfigFile))
	m.HandleFunc("PUT /api/v1/config/file", s.requireRole(adminOnly, s.handleSaveConfigFile))
	m.HandleFunc("DELETE /api/v1/config/file", s.requireRole(adminOnly, s.handleDeleteConfigFile))
	m.HandleFunc("GET /api/v1/config/revisions", s.requireRole(adminOnly, s.handleListConfigRevisions))
	m.HandleFunc("POST /api/v1/config/revisions/{id}/rollback", s.requireRole(adminOnly, s.handleRollbackConfigRevision))

	// Monitoring packs.
	m.HandleFunc("GET /api/v1/packs", s.requireAuth(s.handleListPacks))
	m.HandleFunc("POST /api/v1/packs/{name}/install", s.requireRole(adminOnly, s.handleInstallPack))

	// Storage retention & maintenance (admin-only).
	m.HandleFunc("GET /api/v1/admin/maintenance/stats", s.requireRole(adminOnly, s.handleMaintenanceStats))
	m.HandleFunc("POST /api/v1/admin/maintenance/prune", s.requireRole(adminOnly, s.handleMaintenancePrune))

	// Operator commands (operator+, rate limited).
	opRoles := []string{"operator", "admin"}
	m.HandleFunc("POST /api/v1/commands/force-check", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleForceCheck)))
	m.HandleFunc("POST /api/v1/commands/acknowledge", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleAcknowledge)))
	m.HandleFunc("POST /api/v1/commands/remove-ack", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleRemoveAck)))
	m.HandleFunc("POST /api/v1/commands/downtime", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleScheduleDowntime)))
	m.HandleFunc("DELETE /api/v1/commands/downtime/{id}", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleCancelDowntime)))
	m.HandleFunc("POST /api/v1/commands/contact-downtime", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleScheduleContactDowntime)))
	m.HandleFunc("DELETE /api/v1/commands/contact-downtime/{id}", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleCancelContactDowntime)))
	m.HandleFunc("POST /api/v1/commands/comment", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleAddComment)))
	m.HandleFunc("DELETE /api/v1/commands/comment/{id}", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleDeleteComment)))
	m.HandleFunc("POST /api/v1/commands/toggle", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleToggle)))
	m.HandleFunc("POST /api/v1/commands/raw", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handleRawExternalCommand)))
	m.HandleFunc("POST /api/v1/passive", s.commandLimiter.Middleware(s.requireRole(opRoles, s.handlePassive)))

	// Network discovery (admin-only + rate limited + bounded concurrency).
	m.HandleFunc("POST /api/v1/discovery/scan", s.discoveryLimiter.Middleware(s.requireRole(adminOnly, s.handleDiscoveryScan)))
	m.HandleFunc("GET /api/v1/discovery/runs", s.requireRole(adminOnly, s.handleListDiscoveryRuns))
}

func (s *Server) Handler() http.Handler {
	var h http.Handler = s.mux
	h = s.corsMiddleware(h)
	h = s.securityHeadersMiddleware(h)
	h = s.recoverMiddleware(h)
	h = s.requestIDMiddleware(h)
	return h
}

func (s *Server) protectMetricsMiddleware(next http.HandlerFunc) http.HandlerFunc {
	if s.metricsToken != "" {
		want := []byte(s.metricsToken)
		return func(w http.ResponseWriter, r *http.Request) {
			got := ""
			auth := strings.TrimSpace(r.Header.Get("Authorization"))
			if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
				got = strings.TrimSpace(auth[7:])
			}
			if got == "" {
				got = strings.TrimSpace(r.Header.Get("X-Metrics-Token"))
			}
			gotB := []byte(got)
			if len(gotB) != len(want) || subtle.ConstantTimeCompare(gotB, want) != 1 {
				writeProblemReq(w, r, http.StatusUnauthorized, "unauthorized", "metrics authentication required")
				return
			}
			next(w, r)
		}
	}
	if s.protectMetrics {
		return s.requireAuth(next)
	}
	return next
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "unready",
			"reason": "store not initialized",
		})
		return
	}
	if err := s.store.Ping(r.Context()); err != nil {
		s.logger.Warn("readiness store ping failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "unready",
			"reason": "database unavailable",
		})
		return
	}
	if s.readyChecker != nil {
		if err := s.readyChecker.Ready(r.Context()); err != nil {
			s.logger.Warn("readiness broker check failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "unready",
				"reason": "broker not ready",
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	ov, err := s.getOverviewSingleflight(r.Context())
	if err != nil {
		s.writeInternalError(w, r, "metrics overview query failed", err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	var b strings.Builder
	b.WriteString("# HELP shinken_hosts_by_state Number of monitored hosts by state.\n# TYPE shinken_hosts_by_state gauge\n")
	for st, cnt := range ov.HostsByState {
		fmt.Fprintf(&b, "shinken_hosts_by_state{state=%q} %d\n", st, cnt)
	}
	b.WriteString("# HELP shinken_services_by_state Number of monitored services by state.\n# TYPE shinken_services_by_state gauge\n")
	for st, cnt := range ov.ServicesByState {
		fmt.Fprintf(&b, "shinken_services_by_state{state=%q} %d\n", st, cnt)
	}
	fmt.Fprintf(&b, "# TYPE shinken_root_problems gauge\nshinken_root_problems %d\n", ov.RootProblems)
	fmt.Fprintf(&b, "# TYPE shinken_impacted_nodes gauge\nshinken_impacted_nodes %d\n", ov.ImpactedNodes)
	fmt.Fprintf(&b, "# TYPE shinken_unhandled_problems gauge\nshinken_unhandled_problems %d\n", ov.UnhandledProblems)
	fmt.Fprintf(&b, "# TYPE shinken_daemons_healthy gauge\nshinken_daemons_healthy %d\n", ov.DaemonsHealthy)
	fmt.Fprintf(&b, "# TYPE shinken_daemons_total gauge\nshinken_daemons_total %d\n", ov.DaemonsTotal)
	_, _ = w.Write([]byte(b.String())) //nolint:errcheck // best-effort HTTP metrics body write
}

func (s *Server) isExplicitCORSOrigin(origin string) bool {
	for _, allowed := range s.cors {
		if allowed != "*" && allowed == origin {
			return true
		}
	}
	return false
}

func (s *Server) hasWildcardCORS() bool {
	for _, allowed := range s.cors {
		if allowed == "*" {
			return true
		}
	}
	return false
}

func (s *Server) isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if len(s.trustedProxies) > 0 {
		if addr, ok := parseAddrCandidate(r.RemoteAddr); ok && ipInPrefixes(addr, s.trustedProxies) {
			if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
				return true
			}
		}
	}
	return false
}

func sanitizeRequestID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 128 {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < 0x21 || c > 0x7e {
			return ""
		}
	}
	return raw
}

func (s *Server) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := sanitizeRequestID(r.Header.Get(rpc.RequestIDHeader))
		if reqID == "" {
			reqID = uuid.NewString()
		}
		w.Header().Set(rpc.RequestIDHeader, reqID)
		ctx := rpc.WithRequestID(r.Context(), reqID)
		ctx = context.WithValue(ctx, requestIDKey, reqID)
		if tp := sanitizeRequestID(r.Header.Get(rpc.TraceparentHeader)); tp != "" {
			ctx = rpc.WithTraceparent(ctx, tp)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if s.isHTTPSRequest(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		allowed := false
		if origin != "" && len(s.cors) > 0 {
			if s.isExplicitCORSOrigin(origin) {
				w.Header().Add("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match, X-Request-ID")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				allowed = true
			} else if s.hasWildcardCORS() {
				w.Header().Set("Access-Control-Allow-Origin", "*")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-Match, X-Request-ID")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				allowed = true
			}
		}
		if r.Method == http.MethodOptions {
			if origin != "" && !allowed {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("http panic recovered",
					"request_id", RequestIDFromContext(r.Context()),
					"path", r.URL.Path,
					"panic", rec,
				)
				writeProblemReq(w, r, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) //nolint:errcheck // best-effort HTTP JSON response write after status sent
}

func decodeJSONWithWriter(w http.ResponseWriter, r *http.Request, dst any) error {
	defer r.Body.Close()
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAPIRequestBodyBytes)).Decode(dst)
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}

func nonNilSlice[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}
