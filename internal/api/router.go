// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"uuid"

	"golang.org/x/sync/singleflight"

	"github.com/cepalle/fushinban/internal/collectors"
	"github.com/cepalle/fushinban/internal/discovery"
	"github.com/cepalle/fushinban/internal/memlimit"
	"github.com/cepalle/fushinban/internal/netguard"
	"github.com/cepalle/fushinban/internal/packs"
	"github.com/cepalle/fushinban/internal/plugins"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/runtimemetrics"
	"github.com/cepalle/fushinban/internal/store"
)

const (
	defaultMaxSSEPerUser           = 16
	defaultMaxSSEGlobal            = 2048
	defaultMaxConcurrentScans      = 2
	defaultMaxConcurrentCheckTests = 4
	maxAPIRequestBodyBytes         = 4 << 20
	requestWriteTimeout            = 60 * time.Second
	singleflightQueryTimeout       = 10 * time.Second
	metricsQueryTimeout            = 3 * time.Second
	corsAllowHeaders               = "Authorization, Content-Type, If-Match, X-Request-ID, Last-Event-ID, X-Metrics-Token, traceparent"
	corsExposeHeaders              = "X-Request-ID, X-Total-Count, X-Next-Cursor, X-Export-Truncated, Content-Disposition, ETag, Retry-After"
)

// Options configures the public HTTP API Server.
type Options struct {
	Broker                  BrokerBackend
	ConfigFiles             ConfigFileBroker
	BulkConfigFiles         BulkConfigFileBroker
	DeleteConfigFileReq     DeleteConfigFileRequestBroker
	SHAConfigFiles          SHAProtectedConfigFileBroker
	DiscoveryRules          DiscoveryRuleProvider
	ResyncDaemon            DaemonResyncBroker
	TestNotifier            plugins.Notifier
	Readiness               BrokerReadiness
	DropMetrics             BrokerDropMetrics
	RecurringMaterializer   RecurringDowntimeMaterializer
	Store                   store.Store
	AuthStore               store.AuthStore
	Packs                   *packs.Registry
	RetentionPolicy         store.RetentionPolicy
	JWTSecret               string
	PreviousJWTSecret       string
	CORSOrigins             []string
	TrustedProxies          []netip.Prefix
	MetricsToken            string
	ProtectMetrics          bool
	AllowInsecureCookies    bool
	MaxSSEPerUser           int
	MaxSSEGlobal            int
	MaxConcurrentScans      int
	MaxConcurrentCheckTests int
	DiscoveryPolicy         *netguard.Policy
	NotifierPolicy          *netguard.Policy
	CheckTestPolicy         *netguard.Policy
	DiscoveryScanner        *discovery.Scanner
	Logger                  *slog.Logger
	LoginRateLimit          *RateLimiter
	OIDC                    *OIDCConfig
	HTPasswdFile            string
	HTPasswdDefaultRole     string
	// CGIConfigFile is the cgi.cfg that the pages of Nagios follow, "" without one.
	CGIConfigFile string
}

// Server serves the REST API, SSE event stream, Livestatus endpoint, health checks, and Prometheus metrics.
type Server struct {
	commands              CommandRouter
	topology              TopologyBroker
	config                ConfigBroker
	configFiles           ConfigFileBroker
	bulkConfigFiles       BulkConfigFileBroker
	deleteConfigFileReq   DeleteConfigFileRequestBroker
	shaConfigFiles        SHAProtectedConfigFileBroker
	discoveryRules        DiscoveryRuleProvider
	daemonResync          DaemonResyncBroker
	testNotifier          plugins.Notifier
	ownsTestNotifier      bool
	events                EventSubscriber
	readyChecker          BrokerReadiness
	dropMetrics           BrokerDropMetrics
	recurringMaterializer RecurringDowntimeMaterializer

	store                store.Store
	authStore            store.AuthStore
	tokenVersionReader   TokenVersionReader
	tokenVersionBumper   TokenVersionBumper
	stateStore           store.StateStore
	historyStore         store.HistoryStore
	historyKeysetStore   store.HistoryKeysetStore
	perfdataStore        store.PerfdataStore
	opStore              store.OperationStore
	discoveryStore       store.DiscoveryStore
	contactDTStore       store.ContactDowntimeStore
	recurringDTStore     store.RecurringDowntimeStore
	configRevStore       store.ConfigRevisionStore
	maintStore           store.MaintenanceStore
	savedViewStore       store.SavedViewStore
	slaRollupStore       store.SLARollupStore
	configDraftStore     store.ConfigDraftStore
	collectorRunStore    store.CollectorRunStore
	exportStreamStore    store.ExportStreamStore
	exportTruncProber    store.ExportTruncatedProber
	delegationStore      store.UserDelegationStore
	retentionPolicy      store.RetentionPolicy
	dictStore            store.OutputDictionaryStore
	packs                *packs.Registry
	auth                 *AuthManager
	oidc                 *OIDCProvider
	htpasswd             *htpasswdFile
	htpasswdDefaultRole  string
	loginLimiter         *RateLimiter
	logoutLimiter        *RateLimiter
	oidcLimiter          *RateLimiter
	sessionLimiter       *RateLimiter
	configLimiter        *RateLimiter
	configReadLimiter    *RateLimiter
	cgiLimiter           *RateLimiter
	impactLimiter        *RateLimiter
	discoveryLimiter     *RateLimiter
	livestatusLimiter    *RateLimiter
	commandLimiter       *RateLimiter
	ticketLimiter        *RateLimiter
	streamLimiter        *RateLimiter
	loginBackoff         *loginBackoff
	sseTickets           *sseTicketStore
	sseHub               *sseHub
	sseHeartbeatInterval time.Duration
	discoverySem         chan struct{}
	discoveryScanner     *discovery.Scanner
	discoveryPolicy      netguard.Policy
	checkTestSem         chan struct{}
	checkTestPolicy      netguard.Policy
	checkRunner          *plugins.HybridRunner
	collectorRegMu       sync.Mutex
	collectorReg         *collectors.Registry
	cors                 []string
	trustedProxies       []netip.Prefix
	metricsToken         string
	protectMetrics       bool
	allowInsecureCookies bool
	logger               *slog.Logger
	nowFunc              func() time.Time
	mux                  *http.ServeMux
	storageBackend       string
	overviewSF           singleflight.Group
	daemonSummarySF      singleflight.Group
	impactGraphSF        singleflight.Group
	configSF             singleflight.Group
	slaComplianceSF      singleflight.Group
	slaComplianceCache   slaComplianceCache
	stateCache           stateSnapshotCache
	configSnapMu         sync.RWMutex
	configSnap           *configSnapshot
	programIDMu          sync.RWMutex
	programIDStarted     time.Time
	programIDVersion     string
	programIDTotal       int
	programIDHealthy     int
	programIDExp         time.Time
	httpMetrics          httpRequestMetrics
	basicAuth            basicAuthCache
	cgiConfig            cgiConfigFile
	cgiState             cgiStateCache
	csvBatchSize         int
	csvMaxRows           int
}

type httpMetricKey struct {
	method  string
	pattern string
	status  int
}

const maxHTTPMetricKeys = 512

var httpOverflowMetricKey = httpMetricKey{method: "OTHER", pattern: "_overflow", status: 0}

func normalizeMetricMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	default:
		return "OTHER"
	}
}

type httpRequestMetrics struct {
	mu      sync.Mutex
	counts  map[httpMetricKey]uint64
	sumSecs map[httpMetricKey]float64
}

func (m *httpRequestMetrics) record(method, pattern string, status int, dur time.Duration) {
	if pattern == "" {
		pattern = "unmatched"
	}
	k := httpMetricKey{method: normalizeMetricMethod(method), pattern: pattern, status: status}
	m.mu.Lock()
	if m.counts == nil {
		m.counts = make(map[httpMetricKey]uint64)
		m.sumSecs = make(map[httpMetricKey]float64)
	}
	if _, exists := m.counts[k]; !exists && len(m.counts) >= maxHTTPMetricKeys {
		k = httpOverflowMetricKey
	}
	m.counts[k]++
	m.sumSecs[k] += dur.Seconds()
	m.mu.Unlock()
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusCaptureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *statusCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// getOverviewSingleflight deduplicates concurrent /api/v1/overview and /metrics
// scrapes into a single bounded SQL aggregation query without letting one
// cancelled caller poison sibling callers.
func (s *Server) getOverviewSingleflight(ctx context.Context) (store.OverviewStats, error) {
	if s.stateStore == nil {
		return store.OverviewStats{}, errors.New("state store not initialized")
	}
	return doSingleflight(ctx, &s.overviewSF, "overview", s.stateStore.GetOverview)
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
	logoutLimiter := NewRateLimiter(60, time.Minute)
	oidcLimiter := NewRateLimiter(30, time.Minute)
	sessionLimiter := NewRateLimiter(120, time.Minute)
	configLimiter := NewRateLimiter(60, time.Minute)
	configReadLimiter := NewRateLimiter(120, time.Minute)
	cgiLimiter := NewRateLimiter(300, time.Minute)
	impactLimiter := NewRateLimiter(60, time.Minute)
	discoveryLimiter := NewRateLimiter(10, time.Minute)
	livestatusLimiter := NewRateLimiter(120, time.Minute)
	commandLimiter := NewRateLimiter(120, time.Minute)
	ticketLimiter := NewRateLimiter(60, time.Minute)
	streamLimiter := NewRateLimiter(60, time.Minute)
	for _, rl := range []*RateLimiter{logoutLimiter, oidcLimiter, sessionLimiter, configLimiter, configReadLimiter, cgiLimiter, impactLimiter, discoveryLimiter, livestatusLimiter, commandLimiter, ticketLimiter, streamLimiter} {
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
	if opts.PreviousJWTSecret != "" {
		authMgr.SetPreviousSecret(opts.PreviousJWTSecret)
	}

	maxSSEUser := opts.MaxSSEPerUser
	if maxSSEUser <= 0 {
		maxSSEUser = defaultMaxSSEPerUser
	}
	maxSSEGlob := opts.MaxSSEGlobal
	if maxSSEGlob <= 0 {
		maxSSEGlob = memlimit.Scale(defaultMaxSSEGlobal)
	}
	maxScans := opts.MaxConcurrentScans
	if maxScans <= 0 {
		maxScans = defaultMaxConcurrentScans
	}
	maxCheckTests := opts.MaxConcurrentCheckTests
	if maxCheckTests <= 0 {
		maxCheckTests = defaultMaxConcurrentCheckTests
	}
	discPolicy := netguard.DefaultStrictPolicy()
	if opts.DiscoveryPolicy != nil {
		discPolicy = *opts.DiscoveryPolicy
	}
	checkTestPolicy := discPolicy
	if opts.CheckTestPolicy != nil {
		checkTestPolicy = *opts.CheckTestPolicy
	}
	checkRunner := plugins.NewHybridRunner(
		plugins.WithAllowExternal(false),
		plugins.WithNetPolicy(checkTestPolicy),
	)
	collectorReg := collectors.NewDefaultRegistry(discPolicy)
	collectorReg.HTTPClient = netguard.NewHTTPClient(discPolicy, 30*time.Second, false)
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

	htpasswdRole := strings.ToLower(strings.TrimSpace(opts.HTPasswdDefaultRole))
	if htpasswdRole == "" {
		htpasswdRole = "viewer"
	} else if !isValidRole(htpasswdRole) {
		opts.Logger.Warn("invalid HTPasswdDefaultRole; falling back to viewer", "role", opts.HTPasswdDefaultRole)
		htpasswdRole = "viewer"
	}
	var htpasswd *htpasswdFile
	if strings.TrimSpace(opts.HTPasswdFile) != "" {
		htpasswd = newHTPasswdFile(opts.HTPasswdFile, opts.Logger)
	}

	retPolicy := opts.RetentionPolicy
	if retPolicy == (store.RetentionPolicy{}) {
		retPolicy = store.DefaultRetentionPolicy()
	}

	sseTickets := newSSETicketStore(authSt, authMgr.secret, nil)
	if opts.PreviousJWTSecret != "" {
		sseTickets.SetPreviousSecret([]byte(opts.PreviousJWTSecret))
	}
	sseTickets.previousSecretFn = authMgr.previousSecretCopy

	notifierPolicy := netguard.DefaultStrictPolicy()
	if opts.NotifierPolicy != nil {
		notifierPolicy = *opts.NotifierPolicy
	}

	var (
		testNotifier     plugins.Notifier
		ownsTestNotifier bool
	)
	if !isNilInterface(opts.TestNotifier) {
		testNotifier = opts.TestNotifier
	} else {
		testNotifier = plugins.NewMultiNotifier(
			opts.Logger,
			plugins.WithNotifierAllowExternal(false),
			plugins.WithNotifierNetPolicy(notifierPolicy),
		)
		ownsTestNotifier = true
	}

	s := &Server{
		store:                st,
		authStore:            authSt,
		retentionPolicy:      retPolicy,
		packs:                packReg,
		auth:                 authMgr,
		testNotifier:         testNotifier,
		ownsTestNotifier:     ownsTestNotifier,
		oidc:                 NewOIDCProvider(oidcCfg, authSt, authMgr, opts.Logger),
		htpasswd:             htpasswd,
		htpasswdDefaultRole:  htpasswdRole,
		loginLimiter:         loginLimiter,
		logoutLimiter:        logoutLimiter,
		oidcLimiter:          oidcLimiter,
		sessionLimiter:       sessionLimiter,
		configLimiter:        configLimiter,
		configReadLimiter:    configReadLimiter,
		cgiLimiter:           cgiLimiter,
		cgiConfig:            cgiConfigFile{path: strings.TrimSpace(opts.CGIConfigFile), logger: opts.Logger},
		impactLimiter:        impactLimiter,
		discoveryLimiter:     discoveryLimiter,
		livestatusLimiter:    livestatusLimiter,
		commandLimiter:       commandLimiter,
		ticketLimiter:        ticketLimiter,
		streamLimiter:        streamLimiter,
		loginBackoff:         newLoginBackoff(nil),
		sseTickets:           sseTickets,
		sseHeartbeatInterval: defaultSSEHeartbeatInterval,
		discoverySem:         make(chan struct{}, maxScans),
		discoveryScanner:     discScanner,
		discoveryPolicy:      discPolicy,
		checkTestSem:         make(chan struct{}, maxCheckTests),
		checkTestPolicy:      checkTestPolicy,
		checkRunner:          checkRunner,
		collectorReg:         collectorReg,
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
		s.historyKeysetStore = st
		s.perfdataStore = st
		s.opStore = st
		s.discoveryStore = st
		s.contactDTStore = st
		s.recurringDTStore = st
		s.configRevStore = st
		s.maintStore = st
		s.dictStore = st
		s.savedViewStore = st
		s.slaRollupStore = st
		s.configDraftStore = st
		s.collectorRunStore = st
		if sbp, ok := st.(store.StorageBackendProvider); ok {
			s.storageBackend = sbp.StorageBackend()
		}
		if es, ok := st.(store.ExportStreamStore); ok {
			s.exportStreamStore = es
		}
		if ep, ok := st.(store.ExportTruncatedProber); ok {
			s.exportTruncProber = ep
		}
	}
	if authSt != nil {
		if ds, ok := authSt.(store.UserDelegationStore); ok {
			s.delegationStore = ds
		}
		if tvr, ok := authSt.(TokenVersionReader); ok {
			s.tokenVersionReader = tvr
		}
		if tvb, ok := authSt.(TokenVersionBumper); ok {
			s.tokenVersionBumper = tvb
		}
	}

	if !isNilInterface(opts.Broker) {
		s.commands = opts.Broker
		s.topology = opts.Broker
		s.config = opts.Broker
		s.events = opts.Broker
		if cf, ok := opts.Broker.(ConfigFileBroker); ok {
			s.configFiles = cf
		}
		if dr, ok := opts.Broker.(DiscoveryRuleProvider); ok {
			s.discoveryRules = dr
		}
		if rs, ok := opts.Broker.(DaemonResyncBroker); ok {
			s.daemonResync = rs
		}
		if rc, ok := opts.Broker.(BrokerReadiness); ok {
			s.readyChecker = rc
		}
		if dm, ok := opts.Broker.(BrokerDropMetrics); ok {
			s.dropMetrics = dm
		}
		if rm, ok := opts.Broker.(RecurringDowntimeMaterializer); ok {
			s.recurringMaterializer = rm
		}
	}
	if !isNilInterface(opts.ConfigFiles) {
		s.configFiles = opts.ConfigFiles
	}
	if !isNilInterface(opts.DiscoveryRules) {
		s.discoveryRules = opts.DiscoveryRules
	}
	if !isNilInterface(opts.ResyncDaemon) {
		s.daemonResync = opts.ResyncDaemon
	}
	if !isNilInterface(opts.Readiness) {
		s.readyChecker = opts.Readiness
	}
	if !isNilInterface(opts.DropMetrics) {
		s.dropMetrics = opts.DropMetrics
	}
	if !isNilInterface(opts.RecurringMaterializer) {
		s.recurringMaterializer = opts.RecurringMaterializer
	}
	if s.configFiles != nil {
		if delReq, ok := s.configFiles.(DeleteConfigFileRequestBroker); ok {
			s.deleteConfigFileReq = delReq
		}
		if shaCF, ok := s.configFiles.(SHAProtectedConfigFileBroker); ok {
			s.shaConfigFiles = shaCF
		}
		if bulkCF, ok := s.configFiles.(BulkConfigFileBroker); ok {
			s.bulkConfigFiles = bulkCF
		}
	}
	if !isNilInterface(opts.DeleteConfigFileReq) {
		s.deleteConfigFileReq = opts.DeleteConfigFileReq
	}
	if !isNilInterface(opts.SHAConfigFiles) {
		s.shaConfigFiles = opts.SHAConfigFiles
	}
	if !isNilInterface(opts.BulkConfigFiles) {
		s.bulkConfigFiles = opts.BulkConfigFiles
	}

	s.oidc.isHTTPS = s.isHTTPSRequest
	s.sseHub = newSSEHub(s.events, maxSSEUser, maxSSEGlob)
	s.routes()
	return s
}

func (s *Server) Auth() *AuthManager { return s.auth }

func (s *Server) nowTime() time.Time {
	if s != nil && s.nowFunc != nil {
		return s.nowFunc()
	}
	return time.Now()
}

// Close shuts down background resources held by the Server (e.g., the shared SSE upstream
// subscription and internally-owned OIDC HTTP client pools).
func (s *Server) Close() {
	if s == nil {
		return
	}
	if s.sseHub != nil {
		s.sseHub.Close()
	}
	if s.oidc != nil {
		s.oidc.Close()
	}
	s.collectorRegMu.Lock()
	reg := s.collectorReg
	s.collectorRegMu.Unlock()
	if reg != nil && reg.HTTPClient != nil {
		reg.HTTPClient.CloseIdleConnections()
	}
	if s.ownsTestNotifier {
		if closer, ok := s.testNotifier.(interface{ Close() }); ok {
			closer.Close()
		}
	}
	if s.checkRunner != nil {
		s.checkRunner.Close()
	}
}

func (s *Server) routes() {
	m := s.mux
	// Public operational endpoints.
	m.HandleFunc("GET /healthz", s.handleHealthz)
	m.HandleFunc("GET /readyz", s.handleReadyz)
	m.HandleFunc("GET /metrics", s.protectMetricsMiddleware(s.handleMetrics))

	// Auth & OIDC SSO.
	m.HandleFunc("POST /api/v1/auth/login", s.loginLimiter.Middleware(s.handleLogin))
	m.HandleFunc("POST /api/v1/auth/logout", s.logoutLimiter.Middleware(s.handleLogout))
	m.HandleFunc("GET /api/v1/auth/oidc/config", s.oidc.HandleConfig)
	m.HandleFunc("GET /api/v1/auth/oidc/login", s.oidcLimiter.Middleware(s.oidc.HandleLogin))
	m.HandleFunc("GET /api/v1/auth/oidc/callback", s.oidcLimiter.Middleware(s.oidc.HandleCallback))
	m.HandleFunc("POST /api/v1/auth/oidc/callback", s.oidcLimiter.Middleware(s.oidc.HandleCallback))
	m.HandleFunc("GET /api/v1/auth/session", s.sessionLimiter.Middleware(s.handleAuthSession))
	m.HandleFunc("GET /api/v1/auth/me", s.unscoped(s.handleMe))
	m.HandleFunc("GET /api/v1/users", s.requireRole([]string{"admin"}, s.handleListUsers))
	m.HandleFunc("POST /api/v1/users", s.configLimiter.Middleware(s.requireRole([]string{"admin"}, s.handleCreateUser)))
	m.HandleFunc("PUT /api/v1/users/{id}", s.configLimiter.Middleware(s.requireRole([]string{"admin"}, s.handleUpdateUser)))
	m.HandleFunc("PATCH /api/v1/users/{id}", s.configLimiter.Middleware(s.requireRole([]string{"admin"}, s.handleUpdateUser)))
	m.HandleFunc("DELETE /api/v1/users/{id}", s.configLimiter.Middleware(s.requireRole([]string{"admin"}, s.handleDeleteUser)))

	// Monitoring reads (viewer+).
	m.HandleFunc("GET /api/v1/overview", s.scoped(s.handleOverview))
	m.HandleFunc("GET /api/v1/hosts", s.scoped(s.handleListHosts))
	m.HandleFunc("GET /api/v1/hosts/export.csv", s.configReadLimiter.Middleware(s.scoped(s.handleExportHostsCSV)))
	m.HandleFunc("GET /api/v1/hosts/{name}", s.scoped(s.handleGetHost))
	m.HandleFunc("GET /api/v1/services", s.scoped(s.handleListServices))
	m.HandleFunc("GET /api/v1/services/export.csv", s.configReadLimiter.Middleware(s.scoped(s.handleExportServicesCSV)))
	m.HandleFunc("GET /api/v1/services/{host}/{service}", s.scoped(s.handleGetService))
	m.HandleFunc("GET /api/v1/problems", s.scoped(s.handleProblems))
	m.HandleFunc("GET /api/v1/problems/groups", s.scoped(s.handleProblemGroups))
	m.HandleFunc("GET /api/v1/explore", s.scoped(s.handleExplore))
	m.HandleFunc("GET /api/v1/diagnosis", s.scoped(s.handleDiagnosis))
	m.HandleFunc("GET /api/v1/perfdata", s.configReadLimiter.Middleware(s.scoped(s.handlePerfdata)))
	m.HandleFunc("POST /api/v1/perfdata/batch", s.configReadLimiter.Middleware(s.scoped(s.handlePerfdataBatch)))
	m.HandleFunc("GET /api/v1/history", s.configReadLimiter.Middleware(s.scoped(s.handleHistory)))
	m.HandleFunc("GET /api/v1/downtimes", s.scoped(s.handleListDowntimes))
	m.HandleFunc("POST /api/v1/downtimes/group", s.commandLimiter.Middleware(s.scopedRole([]string{"operator", "admin"}, s.handleGroupDowntime)))
	m.HandleFunc("GET /api/v1/recurring-downtimes", s.scoped(s.handleListRecurringDowntimes))
	m.HandleFunc("POST /api/v1/recurring-downtimes", s.configLimiter.Middleware(s.scopedRole([]string{"operator", "admin"}, s.handleCreateRecurringDowntime)))
	m.HandleFunc("PUT /api/v1/recurring-downtimes/{id}", s.configLimiter.Middleware(s.scopedRole([]string{"operator", "admin"}, s.handleUpdateRecurringDowntime)))
	m.HandleFunc("DELETE /api/v1/recurring-downtimes/{id}", s.configLimiter.Middleware(s.scopedRole([]string{"operator", "admin"}, s.handleDeleteRecurringDowntime)))
	m.HandleFunc("POST /api/v1/recurring-downtimes/preview", s.configReadLimiter.Middleware(s.scoped(s.handlePreviewRecurringDowntime)))
	m.HandleFunc("GET /api/v1/comments", s.scoped(s.handleListComments))
	m.HandleFunc("GET /api/v1/acknowledgements", s.scoped(s.handleListAcknowledgements))
	m.HandleFunc("GET /api/v1/contact-downtimes", s.scoped(s.handleListContactDowntimes))
	m.HandleFunc("GET /api/v1/reports/availability", s.configReadLimiter.Middleware(s.scoped(s.handleReportAvailability)))
	m.HandleFunc("GET /api/v1/reports/sla-compliance", s.configReadLimiter.Middleware(s.scoped(s.handleReportSLACompliance)))
	m.HandleFunc("GET /api/v1/reports/sla-trend", s.configReadLimiter.Middleware(s.scoped(s.handleReportSLATrend)))
	m.HandleFunc("GET /api/v1/reports/summary", s.configReadLimiter.Middleware(s.scoped(s.handleReportSummary)))
	m.HandleFunc("GET /api/v1/reports/histogram", s.configReadLimiter.Middleware(s.scoped(s.handleReportHistogram)))

	// Portals/saved views, service weather, event console & BP rule builder.
	m.HandleFunc("GET /api/v1/views", s.unscoped(s.handleListSavedViews))
	m.HandleFunc("POST /api/v1/views", s.configLimiter.Middleware(s.unscoped(s.handleCreateSavedView)))
	m.HandleFunc("GET /api/v1/views/default", s.unscoped(s.handleDefaultSavedView))
	m.HandleFunc("GET /api/v1/views/{id}", s.unscoped(s.handleGetSavedView))
	m.HandleFunc("PUT /api/v1/views/{id}", s.configLimiter.Middleware(s.unscoped(s.handleUpdateSavedView)))
	m.HandleFunc("DELETE /api/v1/views/{id}", s.configLimiter.Middleware(s.unscoped(s.handleDeleteSavedView)))
	m.HandleFunc("GET /api/v1/weather", s.scoped(s.handleWeather))
	m.HandleFunc("GET /api/v1/events", s.scoped(s.handleEventConsole))
	m.HandleFunc("POST /api/v1/bp-rules/preview", s.configReadLimiter.Middleware(s.scoped(s.handleBPRulePreview)))
	m.HandleFunc("POST /api/v1/checks/inspect", s.configReadLimiter.Middleware(s.scoped(s.handleCheckInspect)))
	m.HandleFunc("POST /api/v1/notifications/simulate", s.configReadLimiter.Middleware(s.scoped(s.handleSimulateNotification)))

	// Nagios Core 4 compatible JSON CGIs (authenticated, contact-scoped, role-redacted).
	m.HandleFunc("GET /cgi-bin/statusjson.cgi", s.nagiosJSON(statusJSON))
	m.HandleFunc("GET /cgi-bin/objectjson.cgi", s.nagiosJSON(objectJSON))
	m.HandleFunc("GET /cgi-bin/archivejson.cgi", s.nagiosJSON(archiveJSON))
	m.HandleFunc("GET /nagios/cgi-bin/statusjson.cgi", s.nagiosJSON(statusJSON))
	m.HandleFunc("GET /nagios/cgi-bin/objectjson.cgi", s.nagiosJSON(objectJSON))
	m.HandleFunc("GET /nagios/cgi-bin/archivejson.cgi", s.nagiosJSON(archiveJSON))
	// And its HTML ones.
	s.nagiosRoutes(m)
	m.HandleFunc("POST /api/v1/livestatus", s.livestatusLimiter.Middleware(s.scoped(s.handleLivestatus)))
	m.HandleFunc("POST /api/v1/stream/ticket", s.ticketLimiter.Middleware(s.unscoped(s.handleCreateStreamTicket)))
	m.HandleFunc("GET /api/v1/stream", s.streamLimiter.Middleware(s.requireStreamAuth(s.handleStream)))

	// Topology, impact graph & config.
	adminOnly := []string{"admin"}
	m.HandleFunc("GET /api/v1/topology", s.unscoped(s.handleTopology))
	m.HandleFunc("POST /api/v1/topology/daemons/{name}/resync", s.configLimiter.Middleware(s.requireRole(adminOnly, s.handleResyncDaemon)))
	m.HandleFunc("GET /api/v1/impact-graph", s.impactLimiter.Middleware(s.scoped(s.handleImpactGraph)))
	m.HandleFunc("GET /api/v1/config", s.configReadLimiter.Middleware(s.scoped(s.handleGetConfig)))
	m.HandleFunc("GET /api/v1/config/contacts", s.configReadLimiter.Middleware(s.scoped(s.handleListConfigContacts)))
	m.HandleFunc("GET /api/v1/config/filter-values", s.configReadLimiter.Middleware(s.scoped(s.handleConfigFilterValues)))
	m.HandleFunc("POST /api/v1/config/validate", s.configLimiter.Middleware(s.unscoped(s.handleValidateConfig)))
	m.HandleFunc("POST /api/v1/config/migrate", s.configLimiter.Middleware(s.unscoped(s.handleMigrateConfig)))
	m.HandleFunc("POST /api/v1/config/reload", s.configLimiter.Middleware(s.requireRole(adminOnly, s.handleReloadConfig)))
	m.HandleFunc("GET /api/v1/config/files", s.configReadLimiter.Middleware(s.requireConfigEditor(s.handleListConfigFiles)))
	m.HandleFunc("GET /api/v1/config/file", s.configReadLimiter.Middleware(s.requireConfigEditor(s.handleGetConfigFile)))
	m.HandleFunc("PUT /api/v1/config/file", s.configLimiter.Middleware(s.requireConfigEditor(s.handleSaveConfigFile)))
	m.HandleFunc("DELETE /api/v1/config/file", s.configLimiter.Middleware(s.requireConfigEditor(s.handleDeleteConfigFile)))
	m.HandleFunc("GET /api/v1/config/revisions", s.configReadLimiter.Middleware(s.requireRole(adminOnly, s.handleListConfigRevisions)))
	m.HandleFunc("POST /api/v1/config/revisions/{id}/rollback", s.configLimiter.Middleware(s.requireConfigEditor(s.handleRollbackConfigRevision)))
	// Structured form config editor, inheritance provenance & change drafts (Lot 4).
	m.HandleFunc("GET /api/v1/config/object-schema", s.configReadLimiter.Middleware(s.requireConfigEditor(s.handleConfigObjectSchema)))
	m.HandleFunc("GET /api/v1/config/provenance", s.configReadLimiter.Middleware(s.requireConfigEditor(s.handleConfigProvenance)))
	m.HandleFunc("POST /api/v1/config/render-block", s.configReadLimiter.Middleware(s.requireConfigEditor(s.handleRenderConfigBlock)))
	m.HandleFunc("GET /api/v1/config/drafts", s.configReadLimiter.Middleware(s.requireConfigEditor(s.handleListConfigDrafts)))
	m.HandleFunc("POST /api/v1/config/drafts", s.configLimiter.Middleware(s.requireConfigEditor(s.handleCreateConfigDraft)))
	m.HandleFunc("POST /api/v1/config/drafts/bulk", s.configLimiter.Middleware(s.requireConfigEditor(s.handleBulkConfigDraft)))
	m.HandleFunc("GET /api/v1/config/drafts/{id}", s.configReadLimiter.Middleware(s.requireConfigEditor(s.handleGetConfigDraft)))
	m.HandleFunc("PUT /api/v1/config/drafts/{id}", s.configLimiter.Middleware(s.requireConfigEditor(s.handleUpdateConfigDraft)))
	m.HandleFunc("DELETE /api/v1/config/drafts/{id}", s.configLimiter.Middleware(s.requireConfigEditor(s.handleDeleteConfigDraft)))
	m.HandleFunc("POST /api/v1/config/drafts/{id}/validate", s.configReadLimiter.Middleware(s.requireConfigEditor(s.handleValidateConfigDraft)))
	m.HandleFunc("POST /api/v1/config/drafts/{id}/submit", s.configLimiter.Middleware(s.requireConfigEditor(s.handleSubmitConfigDraft)))
	m.HandleFunc("POST /api/v1/config/drafts/{id}/apply", s.configLimiter.Middleware(s.requireConfigEditor(s.handleApplyConfigDraft)))

	// Monitoring packs.
	m.HandleFunc("GET /api/v1/packs", s.unscoped(s.handleListPacks))
	m.HandleFunc("POST /api/v1/packs/{name}/install", s.configLimiter.Middleware(s.requireRole(adminOnly, s.handleInstallPack)))

	// Storage retention & maintenance (admin-only).
	m.HandleFunc("GET /api/v1/admin/maintenance/stats", s.requireRole(adminOnly, s.handleMaintenanceStats))
	m.HandleFunc("POST /api/v1/admin/maintenance/prune", s.configLimiter.Middleware(s.requireRole(adminOnly, s.handleMaintenancePrune)))
	m.HandleFunc("DELETE /api/v1/admin/output-dictionaries/{id}", s.configLimiter.Middleware(s.requireRole(adminOnly, s.handleDeleteOutputDictionary)))
	m.HandleFunc("POST /api/v1/admin/notifications/test", s.configLimiter.Middleware(s.requireRole(adminOnly, s.handleTestNotification)))
	m.HandleFunc("POST /api/v1/admin/checks/test", s.configLimiter.Middleware(s.requireRole(adminOnly, s.handleCheckTest)))

	// Operator commands (operator+, rate limited).
	opRoles := []string{"operator", "admin"}
	m.HandleFunc("POST /api/v1/commands/force-check", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleForceCheck)))
	m.HandleFunc("POST /api/v1/commands/acknowledge", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleAcknowledge)))
	m.HandleFunc("POST /api/v1/commands/remove-ack", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleRemoveAck)))
	m.HandleFunc("POST /api/v1/commands/problems", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleProblemCommand)))
	m.HandleFunc("POST /api/v1/commands/bulk", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleBulkCommands)))
	m.HandleFunc("POST /api/v1/commands/downtime", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleScheduleDowntime)))
	m.HandleFunc("DELETE /api/v1/commands/downtime/{id}", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleCancelDowntime)))
	m.HandleFunc("POST /api/v1/commands/contact-downtime", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleScheduleContactDowntime)))
	m.HandleFunc("DELETE /api/v1/commands/contact-downtime/{id}", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleCancelContactDowntime)))
	m.HandleFunc("POST /api/v1/commands/comment", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleAddComment)))
	m.HandleFunc("DELETE /api/v1/commands/comment/{id}", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleDeleteComment)))
	m.HandleFunc("POST /api/v1/commands/toggle", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleToggle)))
	m.HandleFunc("POST /api/v1/commands/raw", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handleRawExternalCommand)))
	m.HandleFunc("POST /api/v1/passive", s.commandLimiter.Middleware(s.scopedRole(opRoles, s.handlePassive)))

	// Network discovery (admin-only + rate limited + bounded concurrency).
	m.HandleFunc("POST /api/v1/discovery/scan", s.discoveryLimiter.Middleware(s.requireRole(adminOnly, s.handleDiscoveryScan)))
	m.HandleFunc("GET /api/v1/discovery/runs", s.requireRole(adminOnly, s.handleListDiscoveryRuns))
	m.HandleFunc("GET /api/v1/discovery/rules", s.requireRole(adminOnly, s.handleListDiscoveryRules))
	m.HandleFunc("POST /api/v1/discovery/analyze", s.discoveryLimiter.Middleware(s.requireRole(adminOnly, s.handleDiscoveryAnalyze)))
	m.HandleFunc("POST /api/v1/discovery/host-analyze", s.discoveryLimiter.Middleware(s.requireRole(adminOnly, s.handleHostAnalyze)))
	m.HandleFunc("GET /api/v1/sources", s.requireRole(adminOnly, s.handleListSources))
	m.HandleFunc("GET /api/v1/sources/runs", s.requireRole(adminOnly, s.handleListCollectorRuns))
	m.HandleFunc("POST /api/v1/sources/{name}/run", s.discoveryLimiter.Middleware(s.requireRole(adminOnly, s.handleRunSource)))
}

func (s *Server) Handler() http.Handler {
	var h http.Handler = s.mux
	h = gzipResponseMiddleware(h)
	h = s.recoverMiddleware(h)
	h = s.metricsMiddleware(h)
	h = s.writeDeadlineMiddleware(h)
	h = s.corsMiddleware(h)
	h = s.securityHeadersMiddleware(h)
	h = s.requestIDMiddleware(h)
	return h
}

const gzipMinBytes = 4096

var apiGzipWriterPool = sync.Pool{
	New: func() any {
		gw, err := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		if err != nil {
			panic(err)
		}
		return gw
	},
}

func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	for part := range strings.SplitSeq(header, ",") {
		enc, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		if strings.Contains(strings.ReplaceAll(strings.ToLower(params), " ", ""), "q=0") &&
			!strings.Contains(strings.ReplaceAll(strings.ToLower(params), " ", ""), "q=0.") {
			return false
		}
		return true
	}
	return false
}

type gzipResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	decided     bool
	useGzip     bool
	gw          *gzip.Writer
	buf         []byte
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.status = code
	g.wroteHeader = true
	if code == http.StatusNoContent || code == http.StatusNotModified || (code >= 100 && code < 200) {
		g.decided = true
		g.ResponseWriter.WriteHeader(code)
	}
}

func (g *gzipResponseWriter) shouldCompress() bool {
	if g.ResponseWriter.Header().Get("Content-Encoding") != "" {
		return false
	}
	ct := strings.ToLower(g.ResponseWriter.Header().Get("Content-Type"))
	return strings.HasPrefix(ct, "application/json")
}

func (g *gzipResponseWriter) startPlain() {
	g.decided = true
	g.useGzip = false
	if g.wroteHeader {
		g.ResponseWriter.WriteHeader(g.status)
	} else {
		g.wroteHeader = true
		g.ResponseWriter.WriteHeader(http.StatusOK)
	}
}

func (g *gzipResponseWriter) startGzip() {
	g.decided = true
	g.useGzip = true
	h := g.Header()
	h.Set("Content-Encoding", "gzip")
	h.Add("Vary", "Accept-Encoding")
	h.Del("Content-Length")
	if !g.wroteHeader {
		g.status = http.StatusOK
		g.wroteHeader = true
	}
	g.ResponseWriter.WriteHeader(g.status)
	gw := apiGzipWriterPool.Get().(*gzip.Writer)
	gw.Reset(g.ResponseWriter)
	g.gw = gw
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.decided {
		if !g.shouldCompress() {
			g.startPlain()
			return g.ResponseWriter.Write(p)
		}
		if len(g.buf)+len(p) < gzipMinBytes {
			g.buf = append(g.buf, p...)
			return len(p), nil
		}
		g.startGzip()
		if len(g.buf) > 0 {
			if _, err := g.gw.Write(g.buf); err != nil {
				return 0, err
			}
			g.buf = g.buf[:0]
		}
		return g.gw.Write(p)
	}
	if g.useGzip {
		return g.gw.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if !g.decided {
		g.startPlain()
		if len(g.buf) > 0 {
			_, _ = g.ResponseWriter.Write(g.buf) //nolint:errcheck // best-effort HTTP response flush
			g.buf = g.buf[:0]
		}
	} else if g.useGzip && g.gw != nil {
		_ = g.gw.Flush() //nolint:errcheck // best-effort HTTP gzip flush
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipResponseWriter) finish() {
	if !g.decided {
		if g.wroteHeader {
			g.ResponseWriter.WriteHeader(g.status)
		}
		if len(g.buf) > 0 {
			_, _ = g.ResponseWriter.Write(g.buf) //nolint:errcheck // best-effort HTTP response write
			g.buf = g.buf[:0]
		}
		return
	}
	if g.useGzip && g.gw != nil {
		_ = g.gw.Close()
		g.gw.Reset(io.Discard)
		apiGzipWriterPool.Put(g.gw)
		g.gw = nil
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func gzipResponseMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || r.URL.Path == "/api/v1/stream" || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w, status: http.StatusOK}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}

func (s *Server) metricsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		cw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(cw, r)
		s.httpMetrics.record(r.Method, r.Pattern, cw.status, time.Since(start))
	})
}

func (s *Server) writeDeadlineMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/stream" {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(requestWriteTimeout))
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) protectMetricsMiddleware(next http.HandlerFunc) http.HandlerFunc {
	if s.metricsToken != "" {
		return func(w http.ResponseWriter, r *http.Request) {
			if !rpc.ValidMetricsToken(r, s.metricsToken) {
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
	if s.stateStore == nil {
		writeProblemReq(w, r, http.StatusServiceUnavailable, "service_unavailable", "store is not initialized")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), metricsQueryTimeout)
	defer cancel()
	var b strings.Builder

	// Without the database, the metrics this process knows by itself still tell what happens.
	ov, err := s.getOverviewSingleflight(ctx)
	if err != nil {
		s.logger.Warn("metrics overview query failed", "request_id", RequestIDFromContext(r.Context()), "err", err)
	}
	b.WriteString("# HELP fushinban_database_up Whether the database answers.\n# TYPE fushinban_database_up gauge\n")
	if err == nil {
		b.WriteString("fushinban_database_up 1\n")
		writeOverviewMetrics(&b, ov)
	} else {
		b.WriteString("fushinban_database_up 0\n")
	}
	s.writeProcessMetrics(&b)
	if err == nil {
		s.writeDaemonMetrics(ctx, &b)
	}
	s.writeHTTPMetrics(&b)

	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = w.Write([]byte(b.String())) //nolint:errcheck // best-effort HTTP metrics body write
}

func writeOverviewMetrics(b *strings.Builder, ov store.OverviewStats) {
	hostStates := make([]string, 0, len(ov.HostsByState))
	for st := range ov.HostsByState {
		hostStates = append(hostStates, st)
	}
	sort.Strings(hostStates)
	b.WriteString("# HELP fushinban_hosts_by_state Number of monitored hosts by state.\n# TYPE fushinban_hosts_by_state gauge\n")
	for _, st := range hostStates {
		fmt.Fprintf(b, "fushinban_hosts_by_state{state=%q} %d\n", st, ov.HostsByState[st])
	}

	svcStates := make([]string, 0, len(ov.ServicesByState))
	for st := range ov.ServicesByState {
		svcStates = append(svcStates, st)
	}
	sort.Strings(svcStates)
	b.WriteString("# HELP fushinban_services_by_state Number of monitored services by state.\n# TYPE fushinban_services_by_state gauge\n")
	for _, st := range svcStates {
		fmt.Fprintf(b, "fushinban_services_by_state{state=%q} %d\n", st, ov.ServicesByState[st])
	}

	b.WriteString("# HELP fushinban_root_problems Number of active root problems.\n# TYPE fushinban_root_problems gauge\n")
	fmt.Fprintf(b, "fushinban_root_problems %d\n", ov.RootProblems)
	b.WriteString("# HELP fushinban_impacted_nodes Number of nodes impacted by active root problems.\n# TYPE fushinban_impacted_nodes gauge\n")
	fmt.Fprintf(b, "fushinban_impacted_nodes %d\n", ov.ImpactedNodes)
	b.WriteString("# HELP fushinban_unhandled_problems Number of unhandled host and service problems.\n# TYPE fushinban_unhandled_problems gauge\n")
	fmt.Fprintf(b, "fushinban_unhandled_problems %d\n", ov.UnhandledProblems)
	b.WriteString("# HELP fushinban_daemons_healthy Number of healthy cluster daemons.\n# TYPE fushinban_daemons_healthy gauge\n")
	fmt.Fprintf(b, "fushinban_daemons_healthy %d\n", ov.DaemonsHealthy)
	b.WriteString("# HELP fushinban_daemons_total Total number of known cluster daemons.\n# TYPE fushinban_daemons_total gauge\n")
	fmt.Fprintf(b, "fushinban_daemons_total %d\n", ov.DaemonsTotal)
}

// writeProcessMetrics writes what this process counts by itself.
func (s *Server) writeProcessMetrics(b *strings.Builder) {
	if s.sseHub != nil {
		b.WriteString("# HELP fushinban_sse_active_connections Current number of active SSE client connections.\n# TYPE fushinban_sse_active_connections gauge\n")
		fmt.Fprintf(b, "fushinban_sse_active_connections %d\n", s.sseHub.ActiveClients())
		b.WriteString("# HELP fushinban_sse_client_drops_total Total number of SSE frames dropped for slow clients (each drop triggers a slow_consumer resync).\n# TYPE fushinban_sse_client_drops_total counter\n")
		fmt.Fprintf(b, "fushinban_sse_client_drops_total %d\n", s.sseHub.DroppedClients())
	}

	if dm := s.dropMetrics; dm != nil {
		b.WriteString("# HELP fushinban_eventbus_dropped_publish_total Total events dropped during EventBus publishing.\n# TYPE fushinban_eventbus_dropped_publish_total counter\n")
		fmt.Fprintf(b, "fushinban_eventbus_dropped_publish_total %d\n", dm.DroppedPublish())
		b.WriteString("# HELP fushinban_broker_dropped_dispatch_total Total broks dropped during module dispatch.\n# TYPE fushinban_broker_dropped_dispatch_total counter\n")
		fmt.Fprintf(b, "fushinban_broker_dropped_dispatch_total %d\n", dm.DroppedDispatch())
		b.WriteString("# HELP fushinban_broker_dropped_local_sse_total Total events dropped on local broker SSE fan-out.\n# TYPE fushinban_broker_dropped_local_sse_total counter\n")
		fmt.Fprintf(b, "fushinban_broker_dropped_local_sse_total %d\n", dm.DroppedLocalSSE())
		b.WriteString("# HELP fushinban_broker_dead_lettered_total Total broks dead-lettered by the broker.\n# TYPE fushinban_broker_dead_lettered_total counter\n")
		fmt.Fprintf(b, "fushinban_broker_dead_lettered_total %d\n", dm.DeadLettered())
		b.WriteString("# HELP fushinban_broker_unknown_events_total Total events skipped because this version does not know their type.\n# TYPE fushinban_broker_unknown_events_total counter\n")
		fmt.Fprintf(b, "fushinban_broker_unknown_events_total %d\n", dm.UnknownBroks())
		b.WriteString("# HELP fushinban_ingest_lag_seconds Age of the oldest data shown, because a scheduler or the database does not answer.\n# TYPE fushinban_ingest_lag_seconds gauge\n")
		fmt.Fprintf(b, "fushinban_ingest_lag_seconds %.3f\n", dm.IngestLag().Seconds())
	}

	runtimemetrics.WritePrometheus(b)
}

// writeDaemonMetrics adds up what the daemons last reported.
func (s *Server) writeDaemonMetrics(ctx context.Context, b *strings.Builder) {
	if s.store != nil {
		if daemons, dErr := s.store.ListDaemons(ctx); dErr == nil && len(daemons) > 0 {
			var checksScheduled, checksExecuted, passiveReceived, broksEmitted, broksProcessed, daemonErrors, overdueChecks, timeouts1m int64
			for _, d := range daemons {
				checksScheduled += d.Stats.ChecksScheduled
				checksExecuted += d.Stats.ChecksExecuted
				passiveReceived += d.Stats.PassiveReceived
				broksEmitted += d.Stats.BroksEmitted
				broksProcessed += d.Stats.BroksProcessed
				daemonErrors += d.Stats.Errors
				overdueChecks += d.Stats.OverdueChecks
				timeouts1m += d.Stats.Timeouts1m
			}
			b.WriteString("# HELP fushinban_daemon_checks_scheduled_total Aggregated checks scheduled across known daemons.\n# TYPE fushinban_daemon_checks_scheduled_total counter\n")
			fmt.Fprintf(b, "fushinban_daemon_checks_scheduled_total %d\n", checksScheduled)
			b.WriteString("# HELP fushinban_daemon_checks_executed_total Aggregated checks executed across known daemons.\n# TYPE fushinban_daemon_checks_executed_total counter\n")
			fmt.Fprintf(b, "fushinban_daemon_checks_executed_total %d\n", checksExecuted)
			b.WriteString("# HELP fushinban_daemon_passive_received_total Aggregated passive check results received across known daemons.\n# TYPE fushinban_daemon_passive_received_total counter\n")
			fmt.Fprintf(b, "fushinban_daemon_passive_received_total %d\n", passiveReceived)
			b.WriteString("# HELP fushinban_daemon_broks_emitted_total Aggregated broks emitted across known daemons.\n# TYPE fushinban_daemon_broks_emitted_total counter\n")
			fmt.Fprintf(b, "fushinban_daemon_broks_emitted_total %d\n", broksEmitted)
			b.WriteString("# HELP fushinban_daemon_broks_processed_total Aggregated broks processed across known daemons.\n# TYPE fushinban_daemon_broks_processed_total counter\n")
			fmt.Fprintf(b, "fushinban_daemon_broks_processed_total %d\n", broksProcessed)
			b.WriteString("# HELP fushinban_daemon_errors_total Aggregated runtime errors across known daemons.\n# TYPE fushinban_daemon_errors_total counter\n")
			fmt.Fprintf(b, "fushinban_daemon_errors_total %d\n", daemonErrors)
			b.WriteString("# HELP fushinban_daemon_overdue_checks Aggregated overdue active checks across schedulers.\n# TYPE fushinban_daemon_overdue_checks gauge\n")
			fmt.Fprintf(b, "fushinban_daemon_overdue_checks %d\n", overdueChecks)
			b.WriteString("# HELP fushinban_daemon_timeouts_1m Aggregated check timeouts over the last 1 minute across pollers.\n# TYPE fushinban_daemon_timeouts_1m gauge\n")
			fmt.Fprintf(b, "fushinban_daemon_timeouts_1m %d\n", timeouts1m)
		}
	}
}

func (s *Server) writeHTTPMetrics(b *strings.Builder) {
	s.httpMetrics.mu.Lock()
	defer s.httpMetrics.mu.Unlock()
	keys := make([]httpMetricKey, 0, len(s.httpMetrics.counts))
	for k := range s.httpMetrics.counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].pattern != keys[j].pattern {
			return keys[i].pattern < keys[j].pattern
		}
		if keys[i].method != keys[j].method {
			return keys[i].method < keys[j].method
		}
		return keys[i].status < keys[j].status
	})
	if len(keys) > 0 {
		b.WriteString("# HELP fushinban_http_requests_total Total HTTP requests handled by method, pattern, and status code.\n# TYPE fushinban_http_requests_total counter\n")
		for _, k := range keys {
			fmt.Fprintf(b, "fushinban_http_requests_total{method=%q,pattern=%q,status=%q} %d\n", k.method, k.pattern, strconv.Itoa(k.status), s.httpMetrics.counts[k])
		}
		b.WriteString("# HELP fushinban_http_request_duration_seconds_sum Cumulative HTTP request duration in seconds.\n# TYPE fushinban_http_request_duration_seconds_sum counter\n")
		for _, k := range keys {
			fmt.Fprintf(b, "fushinban_http_request_duration_seconds_sum{method=%q,pattern=%q,status=%q} %.6f\n", k.method, k.pattern, strconv.Itoa(k.status), s.httpMetrics.sumSecs[k])
		}
	}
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
	return slices.Contains(s.cors, "*")
}

func (s *Server) isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if len(s.trustedProxies) > 0 {
		if addr, ok := parseAddrCandidate(r.RemoteAddr); ok && ipInPrefixes(addr, s.trustedProxies) {
			if last := lastCommaToken(r.Header.Values("X-Forwarded-Proto")); strings.EqualFold(last, "https") {
				return true
			}
		}
	}
	return false
}

func lastCommaToken(values []string) string {
	if len(values) == 0 {
		return ""
	}
	joined := strings.Join(values, ",")
	parts := strings.Split(joined, ",")
	for _, part := range slices.Backward(parts) {
		if s := strings.TrimSpace(part); s != "" {
			return s
		}
	}
	return ""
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
			reqID = uuid.New().String()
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
				w.Header().Set("Access-Control-Allow-Headers", corsAllowHeaders)
				w.Header().Set("Access-Control-Expose-Headers", corsExposeHeaders)
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				allowed = true
			} else if s.hasWildcardCORS() {
				w.Header().Set("Access-Control-Allow-Origin", "*")
				w.Header().Set("Access-Control-Allow-Headers", corsAllowHeaders)
				w.Header().Set("Access-Control-Expose-Headers", corsExposeHeaders)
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
		defer func(req *http.Request) {
			if rec := recover(); rec != nil {
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(http.ErrAbortHandler)
				}
				s.logger.Error("http panic recovered",
					"request_id", RequestIDFromContext(req.Context()),
					"path", req.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				if cw, ok := w.(*statusCaptureWriter); ok && cw.wroteHeader {
					return
				}
				writeProblemReq(w, req, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}(r)
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) { writeIndentedJSON(w, status, v, "") }

func writeIndentedJSON(w http.ResponseWriter, status int, v any, indent string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	e := json.NewEncoder(w)
	e.SetIndent("", indent)
	_ = e.Encode(v) //nolint:errcheck // best-effort HTTP JSON response write after status sent
}

func decodeJSONWithWriter(w http.ResponseWriter, r *http.Request, dst any) error {
	defer r.Body.Close()
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAPIRequestBodyBytes)).Decode(dst)
}

func writeDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	writeDecodeErrorWithCode(w, r, err, "invalid_json", "invalid request body")
}

func writeDecodeErrorWithCode(w http.ResponseWriter, r *http.Request, err error, code, detail string) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeProblemReq(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum allowed size")
		return
	}
	writeProblemReq(w, r, http.StatusBadRequest, code, detail)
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
