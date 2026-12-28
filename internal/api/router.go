// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/cepalle/shinken-go/internal/daemon/broker"
	"github.com/cepalle/shinken-go/internal/store"
)

// Options configures the public HTTP API Server.
type Options struct {
	Broker         *broker.Daemon
	Store          store.Store
	JWTSecret      string
	CORSOrigins    []string
	Logger         *slog.Logger
	LoginRateLimit *RateLimiter
	OIDC           *OIDCConfig
}

// Server serves the REST API, SSE event stream, Livestatus endpoint, health checks, and Prometheus metrics.
type Server struct {
	broker       *broker.Daemon
	store        store.Store
	auth         *AuthManager
	oidc         *OIDCProvider
	loginLimiter *RateLimiter
	cors         []string
	logger       *slog.Logger
	mux          *http.ServeMux
	overviewSF   singleflight.Group

	// Optional test hooks overriding broker capability assertions.
	configFiles configFileBroker
	globalCmds  globalCommandBroker
}

// getOverviewSingleflight deduplicates concurrent /api/v1/overview and /metrics
// scrapes into a single SQL aggregation query without serving stale reads.
func (s *Server) getOverviewSingleflight(ctx context.Context) (store.OverviewStats, error) {
	v, err, _ := s.overviewSF.Do("overview", func() (any, error) {
		return s.store.GetOverview(ctx)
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
	loginLimiter := opts.LoginRateLimit
	if loginLimiter == nil {
		loginLimiter = NewRateLimiter(20, time.Minute)
	}
	var oidcCfg OIDCConfig
	if opts.OIDC != nil {
		oidcCfg = *opts.OIDC
	} else {
		oidcCfg = OIDCConfigFromEnv()
	}
	authMgr := NewAuthManager(opts.JWTSecret, 24*time.Hour)
	s := &Server{
		broker:       opts.Broker,
		store:        opts.Store,
		auth:         authMgr,
		oidc:         NewOIDCProvider(oidcCfg, opts.Store, authMgr, opts.Logger),
		loginLimiter: loginLimiter,
		cors:         opts.CORSOrigins,
		logger:       opts.Logger,
		mux:          http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) Auth() *AuthManager { return s.auth }

func (s *Server) routes() {
	m := s.mux
	// Public operational endpoints.
	m.HandleFunc("GET /healthz", s.handleHealthz)
	m.HandleFunc("GET /readyz", s.handleReadyz)
	m.HandleFunc("GET /metrics", s.handleMetrics)

	// Auth & OIDC SSO.
	m.HandleFunc("POST /api/v1/auth/login", s.loginLimiter.Middleware(s.handleLogin))
	m.HandleFunc("GET /api/v1/auth/oidc/config", s.oidc.HandleConfig)
	m.HandleFunc("GET /api/v1/auth/oidc/login", s.oidc.HandleLogin)
	m.HandleFunc("GET /api/v1/auth/oidc/callback", s.oidc.HandleCallback)
	m.HandleFunc("POST /api/v1/auth/oidc/callback", s.oidc.HandleCallback)
	m.HandleFunc("GET /api/v1/auth/me", s.requireAuth(s.handleMe))
	m.HandleFunc("GET /api/v1/users", s.requireRole([]string{"admin"}, s.handleListUsers))
	m.HandleFunc("POST /api/v1/users", s.requireRole([]string{"admin"}, s.handleCreateUser))
	m.HandleFunc("PUT /api/v1/users/{id}", s.requireRole([]string{"admin"}, s.handleUpdateUser))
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
	m.HandleFunc("POST /api/v1/livestatus", s.requireAuth(s.handleLivestatus))
	m.HandleFunc("GET /api/v1/stream", s.requireAuth(s.handleStream))

	// Topology, impact graph & config.
	m.HandleFunc("GET /api/v1/topology", s.requireAuth(s.handleTopology))
	m.HandleFunc("GET /api/v1/impact-graph", s.requireAuth(s.handleImpactGraph))
	m.HandleFunc("GET /api/v1/config", s.requireAuth(s.handleGetConfig))
	m.HandleFunc("POST /api/v1/config/validate", s.requireAuth(s.handleValidateConfig))
	m.HandleFunc("POST /api/v1/config/migrate", s.requireAuth(s.handleMigrateConfig))
	m.HandleFunc("POST /api/v1/config/reload", s.requireRole([]string{"admin"}, s.handleReloadConfig))
	m.HandleFunc("GET /api/v1/config/files", s.requireAuth(s.handleListConfigFiles))
	m.HandleFunc("GET /api/v1/config/file", s.requireAuth(s.handleGetConfigFile))
	m.HandleFunc("PUT /api/v1/config/file", s.requireRole([]string{"admin"}, s.handleSaveConfigFile))
	m.HandleFunc("DELETE /api/v1/config/file", s.requireRole([]string{"admin"}, s.handleDeleteConfigFile))
	m.HandleFunc("GET /api/v1/config/revisions", s.requireAuth(s.handleListConfigRevisions))
	m.HandleFunc("POST /api/v1/config/revisions/{id}/rollback", s.requireRole([]string{"admin"}, s.handleRollbackConfigRevision))

	// Monitoring packs.
	m.HandleFunc("GET /api/v1/packs", s.requireAuth(s.handleListPacks))
	m.HandleFunc("POST /api/v1/packs/{name}/install", s.requireRole([]string{"admin"}, s.handleInstallPack))

	// Storage retention & maintenance.
	m.HandleFunc("GET /api/v1/admin/maintenance/stats", s.requireAuth(s.handleMaintenanceStats))
	m.HandleFunc("POST /api/v1/admin/maintenance/prune", s.requireRole([]string{"admin"}, s.handleMaintenancePrune))

	// Operator commands (operator+).
	opRoles := []string{"operator", "admin"}
	m.HandleFunc("POST /api/v1/commands/force-check", s.requireRole(opRoles, s.handleForceCheck))
	m.HandleFunc("POST /api/v1/commands/acknowledge", s.requireRole(opRoles, s.handleAcknowledge))
	m.HandleFunc("POST /api/v1/commands/remove-ack", s.requireRole(opRoles, s.handleRemoveAck))
	m.HandleFunc("POST /api/v1/commands/downtime", s.requireRole(opRoles, s.handleScheduleDowntime))
	m.HandleFunc("DELETE /api/v1/commands/downtime/{id}", s.requireRole(opRoles, s.handleCancelDowntime))
	m.HandleFunc("POST /api/v1/commands/contact-downtime", s.requireRole(opRoles, s.handleScheduleContactDowntime))
	m.HandleFunc("DELETE /api/v1/commands/contact-downtime/{id}", s.requireRole(opRoles, s.handleCancelContactDowntime))
	m.HandleFunc("POST /api/v1/commands/comment", s.requireRole(opRoles, s.handleAddComment))
	m.HandleFunc("DELETE /api/v1/commands/comment/{id}", s.requireRole(opRoles, s.handleDeleteComment))
	m.HandleFunc("POST /api/v1/commands/toggle", s.requireRole(opRoles, s.handleToggle))
	m.HandleFunc("POST /api/v1/commands/raw", s.requireRole(opRoles, s.handleRawExternalCommand))
	m.HandleFunc("POST /api/v1/passive", s.requireRole(opRoles, s.handlePassive))

	// Network discovery.
	m.HandleFunc("POST /api/v1/discovery/scan", s.requireRole(opRoles, s.handleDiscoveryScan))
	m.HandleFunc("GET /api/v1/discovery/runs", s.requireAuth(s.handleListDiscoveryRuns))
}

func (s *Server) Handler() http.Handler {
	var h http.Handler = s.mux
	h = s.corsMiddleware(h)
	h = s.recoverMiddleware(h)
	return h
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unready", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	ov, err := s.getOverviewSingleflight(r.Context())
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, err.Error())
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
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if len(s.cors) == 0 {
				w.Header().Set("Access-Control-Allow-Origin", origin)
			} else {
				for _, allowed := range s.cors {
					if allowed == "*" || allowed == origin {
						w.Header().Set("Access-Control-Allow-Origin", origin)
						break
					}
				}
			}
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		}
		if r.Method == http.MethodOptions {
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
				s.logger.Error("http panic recovered", "path", r.URL.Path, "panic", rec)
				writeProblem(w, http.StatusInternalServerError, "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeProblem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": status,
		"title":  http.StatusText(status),
		"detail": detail,
	})
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20)).Decode(dst)
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func nonNilSlice[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}
