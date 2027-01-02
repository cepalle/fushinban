// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/rpc"
)

func hostPort(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	addr := srv.Listener.Addr().String()
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("SplitHostPort: %v", err)
	}
	port, _ := strconv.Atoi(p)
	return h, port
}

func TestArbiter_DispatchFailoverAndHotReload(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "demo.cfg")
	validCfg := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name h1
	address 127.0.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(cfgPath, []byte(validCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu         sync.Mutex
		sparePeers rpc.PeerDirectory
	)
	makeSat := func(name string, activeOut *bool, hashOut *string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/rpc/ping" {
				rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
					Info:       domain.DaemonInfo{Name: name, Role: domain.RoleScheduler, Realm: "All", Healthy: true},
					ConfigHash: *hashOut,
				})
				return
			}
			if r.URL.Path == "/rpc/config" {
				var req rpc.PushConfigRequest
				_ = rpc.DecodeJSON(r, &req)
				*activeOut = req.Active
				*hashOut = req.ConfigHash
				if name == "sched-spare" {
					mu.Lock()
					sparePeers = req.Peers
					mu.Unlock()
				}
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
	}

	var pActive, sActive bool
	var pHash, sHash string
	primary := makeSat("sched-1", &pActive, &pHash)
	spare := makeSat("sched-spare", &sActive, &sHash)
	defer spare.Close()

	ph, pp := hostPort(t, primary)
	sh, sp := hostPort(t, spare)

	arb, err := New(Options{
		Name:      "arbiter-1",
		ConfigDir: tmp,
		MaxMissed: 2,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: ph, Port: pp, Spare: false},
			{Name: "sched-spare", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp, Spare: true},
		},
	})
	if err != nil {
		t.Fatalf("New arbiter: %v", err)
	}

	ctx := context.Background()
	arb.Reconcile(ctx)
	if !pActive || sActive {
		t.Fatalf("expected primary active and spare inactive, got p=%v s=%v", pActive, sActive)
	}

	// Kill primary -> after MaxMissed reconciles, spare must be promoted automatically
	// and dead primary must be marked inactive in both topology and pushed PeerDirectory.
	primary.Close()
	arb.Reconcile(ctx)
	arb.Reconcile(ctx)
	if !sActive {
		t.Fatalf("expected spare scheduler to take over after primary failure")
	}
	topo := arb.Topology()
	for _, dm := range topo.Daemons {
		if dm.Name == "sched-1" && (dm.Healthy || dm.Active) {
			t.Fatalf("expected dead primary sched-1 healthy=false active=false, got %+v", dm)
		}
		if dm.Name == "sched-spare" && (!dm.Healthy || !dm.Active) {
			t.Fatalf("expected promoted sched-spare healthy=true active=true, got %+v", dm)
		}
	}
	mu.Lock()
	for _, ep := range sparePeers.Schedulers {
		if ep.Name == "sched-1" && ep.Active {
			t.Fatalf("expected dead primary sched-1 to be Active=false in PeerDirectory, got %+v", ep)
		}
		if ep.Name == "sched-spare" && !ep.Active {
			t.Fatalf("expected promoted sched-spare to be Active=true in PeerDirectory, got %+v", ep)
		}
	}
	mu.Unlock()

	// Bad reload must fail without corrupting active config hash.
	oldHash := arb.Topology().ConfigHash
	if err := os.WriteFile(cfgPath, []byte("define host { host_name broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := arb.Reload(ctx); err == nil {
		t.Fatal("expected bad reload to return error")
	}
	if arb.Topology().ConfigHash != oldHash {
		t.Fatalf("expected config hash preserved across failed reload")
	}
	_ = time.Second
}

func generateArbiterTestTLS(t *testing.T) rpc.TLSConfig {
	t.Helper()
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "arbiter-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(dir, "node.crt")
	keyFile := filepath.Join(dir, "node.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return rpc.TLSConfig{CertFile: certFile, KeyFile: keyFile, CAFile: caFile}
}

func TestArbiter_BrokerURLModulationsDiscoveryRulesAndTLS(t *testing.T) {
	tmp := t.TempDir()
	cfgText := `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define host {
	name linux-server
	register 0
	check_command chk
}
define checkmodulation {
	checkmodulation_name z-check-mod
	check_command chk
	check_period 24x7
}
define resultmodulation {
	resultmodulation_name r-mod
	exit_codes_match 2
	exit_code_modulation 1
	modulation_period 24x7
}
define businessimpactmodulation {
	business_impact_modulation_name bi-mod
	business_impact 5
	modulation_period 24x7
}
define macromodulation {
	macromodulation_name m-mod
	modulation_period 24x7
	_WARN 50
}
define discoveryrule {
	discoveryrule_name redis-cache
	fushinban_matches_ports 6379
	fushinban_host_template linux-server
	fushinban_add_services Redis
}
define discoveryrule {
	discoveryrule_name http-web
	fushinban_matches_ports 80,443
	fushinban_host_template linux-server
	fushinban_add_services HTTP
}
define host {
	use linux-server
	host_name h1
	address 127.0.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(tmp, "mod.cfg"), []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}

	tlsCfg := generateArbiterTestTLS(t)
	srvTLS, err := tlsCfg.ServerTLSConfig()
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu           sync.Mutex
		pushedByRole = make(map[domain.DaemonRole]rpc.PeerDirectory)
	)
	makeTLSSat := func(name string, role domain.DaemonRole) *httptest.Server {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rpc/ping":
				rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
					Info: domain.DaemonInfo{Name: name, Role: role, Realm: "All", Healthy: true},
				})
			case "/rpc/config":
				var req rpc.PushConfigRequest
				_ = rpc.DecodeJSON(r, &req)
				mu.Lock()
				pushedByRole[role] = req.Peers
				mu.Unlock()
				rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		srv.TLS = srvTLS
		srv.StartTLS()
		return srv
	}

	schedSrv := makeTLSSat("sched-1", domain.RoleScheduler)
	defer schedSrv.Close()
	brkSrv := makeTLSSat("broker-1", domain.RoleBroker)
	defer brkSrv.Close()

	sh, sp := hostPort(t, schedSrv)
	bh, bp := hostPort(t, brkSrv)

	arb, err := New(Options{
		Name:      "arbiter-tls",
		ConfigDir: tmp,
		Address:   "127.0.0.1",
		Port:      7770,
		TLS:       tlsCfg,
		Satellites: []domain.SatelliteConfig{
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
			{Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: bh, Port: bp},
		},
	})
	if err != nil {
		t.Fatalf("New TLS arbiter: %v", err)
	}

	arb.Reconcile(context.Background())

	mu.Lock()
	if len(pushedByRole) != 2 {
		t.Fatalf("expected 2 config pushes (scheduler + broker), got %d", len(pushedByRole))
	}
	schedDir := pushedByRole[domain.RoleScheduler]
	brokerDir := pushedByRole[domain.RoleBroker]
	mu.Unlock()

	if !strings.HasPrefix(brokerDir.ArbiterURL, "https://") {
		t.Fatalf("expected https ArbiterURL, got %q", brokerDir.ArbiterURL)
	}
	wantBrokerURL := rpc.FormatBaseURLWithScheme("https", bh, bp)
	if brokerDir.BrokerURL != wantBrokerURL {
		t.Fatalf("expected BrokerURL=%q, got %q", wantBrokerURL, brokerDir.BrokerURL)
	}
	if !strings.HasPrefix(brokerDir.HostRoutes["h1"], "https://") {
		t.Fatalf("expected https HostRoutes[h1] on broker, got %q", brokerDir.HostRoutes["h1"])
	}
	if len(schedDir.HostRoutes) != 0 {
		t.Fatalf("expected scheduler PeerDirectory to strip HostRoutes, got %+v", schedDir.HostRoutes)
	}
	if len(brokerDir.Schedulers) != 1 || brokerDir.Schedulers[0].Scheme != "https" {
		t.Fatalf("expected PeerEndpoint.Scheme=https on scheduler, got %+v", brokerDir.Schedulers)
	}

	// Verify ConfigObjects includes sorted modulations & discovery rules.
	objs := arb.ConfigObjects()
	for _, key := range []string{
		"check_modulations",
		"result_modulations",
		"business_impact_modulations",
		"macro_modulations",
		"discovery_rules",
	} {
		if _, ok := objs[key]; !ok {
			t.Fatalf("ConfigObjects missing key %q", key)
		}
	}

	// Verify GET /rpc/discovery-rules endpoint returns sorted rules.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/rpc/discovery-rules", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	arb.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /rpc/discovery-rules status %d: %s", rec.Code, rec.Body.String())
	}
	var drResp struct {
		Rules []domain.DiscoveryRule `json:"rules"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &drResp); err != nil {
		t.Fatalf("decode discovery-rules: %v", err)
	}
	if len(drResp.Rules) != 2 || drResp.Rules[0].Name != "http-web" || drResp.Rules[1].Name != "redis-cache" {
		t.Fatalf("unexpected sorted discovery rules: %+v", drResp.Rules)
	}
}

func TestArbiter_SparePromotionAndStandDownOnRecovery(t *testing.T) {
	tmp := t.TempDir()
	cfgText := `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
	monday 00:00-24:00
	tuesday 00:00-24:00
	wednesday 00:00-24:00
	thursday 00:00-24:00
	friday 00:00-24:00
	saturday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define command {
	command_name notify_log
	command_line builtin://notify_log
}
define notificationway {
	notificationway_name z-way
	host_notification_period 24x7
	host_notification_commands notify_log
	min_business_impact 2
}
define notificationway {
	notificationway_name a-way
	host_notification_period 24x7
	host_notification_commands notify_log
	min_business_impact 4
}
define fushinban_trigger {
	trigger_name z-trig
	condition exit_code == 2
	action set_output
	value $OUTPUT$ [z]
	enabled 1
}
define fushinban_trigger {
	trigger_name a-trig
	condition exit_code == 1
	action set_output
	value $OUTPUT$ [a]
	enabled 1
}
define host {
	host_name h1
	address 127.0.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.WriteFile(filepath.Join(tmp, "ha.cfg"), []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu             sync.Mutex
		pushedArbiters []string
		lastPeers      rpc.PeerDirectory
		satHash        string
	)
	satSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rpc/ping":
			mu.Lock()
			h := satHash
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, rpc.PingResponse{
				Info:       domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Healthy: true},
				ConfigHash: h,
			})
		case "/rpc/config":
			var req rpc.PushConfigRequest
			_ = rpc.DecodeJSON(r, &req)
			mu.Lock()
			satHash = req.ConfigHash
			pushedArbiters = append(pushedArbiters, req.Peers.ArbiterURL)
			lastPeers = req.Peers
			mu.Unlock()
			rpc.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer satSrv.Close()
	sh, sp := hostPort(t, satSrv)

	st := newHAMemoryStore()
	spareDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(spareDir, "ha.cfg"), []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}

	var primaryArb *Daemon
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryArb.Handler().ServeHTTP(w, r)
	}))
	defer primarySrv.Close()
	ph, pp := hostPort(t, primarySrv)

	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Spare Arbiter without LeaseStore MUST be rejected cleanly.
	if _, err := New(Options{
		Name:      "arbiter-spare-nodb",
		ConfigDir: spareDir,
		Spare:     true,
		Logger:    discardLogger,
	}); err == nil || !strings.Contains(err.Error(), "database-url") {
		t.Fatalf("expected error requiring --database-url for spare arbiter without LeaseStore, got %v", err)
	}

	var err error
	primaryArb, err = New(Options{
		Name:      "arbiter-1",
		ConfigDir: tmp,
		Address:   ph,
		Port:      pp,
		MaxMissed: 2,
		LeaseTTL:  5 * time.Second,
		Store:     st,
		Logger:    discardLogger,
		Satellites: []domain.SatelliteConfig{
			{Name: "arbiter-1", Role: domain.RoleArbiter, Realm: "All", Address: ph, Port: pp, Spare: false},
			{Name: "arbiter-spare", Role: domain.RoleArbiter, Realm: "All", Address: "127.0.0.1", Port: 17799, Spare: true},
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
		},
	})
	if err != nil {
		t.Fatalf("New primary arbiter: %v", err)
	}

	spareArb, err := New(Options{
		Name:      "arbiter-spare",
		ConfigDir: spareDir,
		Address:   "127.0.0.1",
		Port:      17799,
		Spare:     true,
		MaxMissed: 2,
		LeaseTTL:  5 * time.Second,
		Store:     st,
		Logger:    discardLogger,
		Satellites: []domain.SatelliteConfig{
			{Name: "arbiter-1", Role: domain.RoleArbiter, Realm: "All", Address: ph, Port: pp, Spare: false},
			{Name: "arbiter-spare", Role: domain.RoleArbiter, Realm: "All", Address: "127.0.0.1", Port: 17799, Spare: true},
			{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Address: sh, Port: sp},
		},
	})
	if err != nil {
		t.Fatalf("New spare arbiter: %v", err)
	}

	// Both HA Arbiters start standby until the DB leader lease is acquired.
	if primaryArb.Active() || spareArb.Active() {
		t.Fatalf("expected both HA arbiters inactive before lease acquisition, got primary=%v spare=%v", primaryArb.Active(), spareArb.Active())
	}

	// Verify ConfigObjects exposes sorted notification_ways and triggers.
	objs := primaryArb.ConfigObjects()
	nws, ok := objs["notification_ways"].([]domain.NotificationWay)
	if !ok || len(nws) != 2 || nws[0].Name != "a-way" || nws[1].Name != "z-way" {
		t.Fatalf("expected sorted notification_ways [a-way, z-way], got %+v", objs["notification_ways"])
	}
	trigs, ok := objs["triggers"].([]domain.Trigger)
	if !ok || len(trigs) != 2 || trigs[0].Name != "a-trig" || trigs[1].Name != "z-trig" {
		t.Fatalf("expected sorted triggers [a-trig, z-trig], got %+v", objs["triggers"])
	}

	ctx := context.Background()

	// Primary reconciles, acquires LeaseStore leader lease (epoch 1), and dispatches config.
	primaryArb.Reconcile(ctx)
	if !primaryArb.Active() || primaryArb.LeaderEpoch() != 1 {
		t.Fatalf("expected primary active with epoch 1, got active=%v epoch=%d", primaryArb.Active(), primaryArb.LeaderEpoch())
	}
	mu.Lock()
	if len(pushedArbiters) != 1 || pushedArbiters[0] != primarySrv.URL {
		t.Fatalf("expected primary to push config with ArbiterURL=%s, got %v", primarySrv.URL, pushedArbiters)
	}
	if len(lastPeers.Arbiters) != 2 {
		t.Fatalf("expected PeerDirectory.Arbiters to contain primary + spare, got %+v", lastPeers.Arbiters)
	}
	mu.Unlock()

	// Verify Topology includes peer Arbiter too.
	topo := primaryArb.Topology()
	arbCount := 0
	for _, dm := range topo.Daemons {
		if dm.Role == domain.RoleArbiter {
			arbCount++
		}
	}
	if arbCount != 2 {
		t.Fatalf("expected 2 arbiters in Topology(), got %d (%+v)", arbCount, topo.Daemons)
	}

	// While primary holds the DB lease, spare stays standby and must NOT push to satellites.
	spareArb.Reconcile(ctx)
	spareArb.Reconcile(ctx)
	if spareArb.Active() {
		t.Fatal("expected spare arbiter to stay standby while primary holds lease")
	}
	mu.Lock()
	if len(pushedArbiters) != 1 {
		t.Fatalf("expected spare NOT to push while standby, pushes=%v", pushedArbiters)
	}
	mu.Unlock()

	// Primary releases leader lease -> spare immediately acquires lease (epoch 2) and dispatches!
	primaryArb.releaseLeaderLease(ctx)
	if primaryArb.Active() {
		t.Fatal("expected primary inactive after releasing lease")
	}
	spareArb.Reconcile(ctx)
	if !spareArb.Active() || spareArb.LeaderEpoch() != 2 {
		t.Fatalf("expected spare arbiter promoted with epoch 2, got active=%v epoch=%d", spareArb.Active(), spareArb.LeaderEpoch())
	}
	wantSpareURL := rpc.FormatBaseURL("127.0.0.1", 17799)
	mu.Lock()
	if len(pushedArbiters) != 2 || pushedArbiters[1] != wantSpareURL {
		t.Fatalf("expected promoted spare to dispatch config advertising %s, got pushes=%v", wantSpareURL, pushedArbiters)
	}
	mu.Unlock()

	// While spare holds lease, primary stays standby and cannot split-brain push.
	primaryArb.Reconcile(ctx)
	if primaryArb.Active() {
		t.Fatal("expected primary to remain standby while spare holds DB lease")
	}
	// Spare releases lease -> primary reacquires (epoch 3) and spare stands down on next reconcile.
	spareArb.releaseLeaderLease(ctx)
	primaryArb.Reconcile(ctx)
	if !primaryArb.Active() || primaryArb.LeaderEpoch() != 3 {
		t.Fatalf("expected primary to reacquire lease at epoch 3, got active=%v epoch=%d", primaryArb.Active(), primaryArb.LeaderEpoch())
	}
	spareArb.Reconcile(ctx)
	if spareArb.Active() {
		t.Fatal("expected spare to remain standby after primary reacquired lease")
	}
}

func TestArbiter_ConfigFileCRUDAndValidation(t *testing.T) {
	tmp := t.TempDir()
	fushinbanCfg := "cfg_file=base.cfg\ncfg_dir=extra\n"
	baseCfg := `
define timeperiod {
	timeperiod_name 24x7
	monday 00:00-24:00
}
define command {
	command_name chk
	command_line builtin://check_dummy 0 OK
}
define host {
	host_name h1
	address 127.0.0.1
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	if err := os.MkdirAll(filepath.Join(tmp, "extra"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "shinken.cfg"), []byte(fushinbanCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "base.cfg"), []byte(baseCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	arb, err := New(Options{
		Name:      "arbiter-crud",
		ConfigDir: tmp,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New arbiter: %v", err)
	}
	h := arb.Handler()

	// 1. GET /rpc/files lists sorted .cfg files with SHA-256 and size.
	rec := httptest.NewRecorder()
	listReq := httptest.NewRequest(http.MethodGet, "/rpc/files", nil)
	listReq.RemoteAddr = "127.0.0.1:1234"
	h.ServeHTTP(rec, listReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /rpc/files status %d: %s", rec.Code, rec.Body.String())
	}
	var listResp rpc.ConfigFilesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Files) != 2 || listResp.Files[0].Path != "base.cfg" || listResp.Files[1].Path != "shinken.cfg" ||
		listResp.Files[0].SHA256 == "" || listResp.Files[0].Size == 0 {
		t.Fatalf("unexpected file list: %+v", listResp.Files)
	}

	// 2. GET /rpc/files?path=base.cfg returns file content.
	rec = httptest.NewRecorder()
	getReq := httptest.NewRequest(http.MethodGet, "/rpc/files?path=base.cfg", nil)
	getReq.RemoteAddr = "127.0.0.1:1234"
	h.ServeHTTP(rec, getReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /rpc/files?path=base.cfg status %d: %s", rec.Code, rec.Body.String())
	}
	var fileEntry domain.ConfigFileEntry
	if err := json.Unmarshal(rec.Body.Bytes(), &fileEntry); err != nil {
		t.Fatalf("decode file entry: %v", err)
	}
	if fileEntry.Path != "base.cfg" || !strings.Contains(fileEntry.Content, "host_name h1") {
		t.Fatalf("unexpected file entry: %+v", fileEntry)
	}

	// 3. PUT /rpc/files saves valid new .cfg in extra/ and reloads Arbiter.
	oldHash := arb.Topology().ConfigHash
	newHostCfg := `
define host {
	host_name h2
	address 127.0.0.2
	check_command chk
	check_period 24x7
	notification_period 24x7
}
`
	putReq := func(payload rpc.SaveConfigFileRequest) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/rpc/files", bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rr, req)
		return rr
	}

	rec = putReq(rpc.SaveConfigFileRequest{Path: "extra/h2.cfg", Content: newHostCfg, Author: "admin", Message: "add h2"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid file status %d: %s", rec.Code, rec.Body.String())
	}
	var saveResp rpc.SaveConfigFileResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &saveResp); err != nil {
		t.Fatalf("decode save resp: %v", err)
	}
	if !saveResp.OK || saveResp.Path != "extra/h2.cfg" || saveResp.PreviousContent != "" || saveResp.SHA256 == "" || saveResp.ConfigHash == oldHash {
		t.Fatalf("unexpected save response: %+v (oldHash=%s)", saveResp, oldHash)
	}
	if arb.Topology().Counts["hosts"] != 2 {
		t.Fatalf("expected 2 hosts after save+reload, got %d", arb.Topology().Counts["hosts"])
	}

	// 4. PUT invalid .cfg must return 422 without modifying disk or active config hash.
	hashAfterValid := arb.Topology().ConfigHash
	rec = putReq(rpc.SaveConfigFileRequest{
		Path:    "extra/h2.cfg",
		Content: "define host {\n\thost_name h2\n\tcheck_command nonexistent_cmd\n}\n",
	})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected HTTP 422 for invalid config, got %d: %s", rec.Code, rec.Body.String())
	}
	diskBytes, err := os.ReadFile(filepath.Join(tmp, "extra", "h2.cfg"))
	if err != nil || string(diskBytes) != newHostCfg {
		t.Fatalf("invalid PUT modified disk! err=%v content=%q", err, string(diskBytes))
	}
	if arb.Topology().ConfigHash != hashAfterValid {
		t.Fatal("invalid PUT altered active config hash")
	}

	// 5. Reject path traversal, absolute paths, and non-.cfg files without modifying disk.
	for _, badPath := range []string{"../evil.cfg", "extra/../../evil.cfg", "/etc/evil.cfg", "extra/readme.txt", ""} {
		rec = putReq(rpc.SaveConfigFileRequest{Path: badPath, Content: newHostCfg})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400 for unsafe path %q, got %d: %s", badPath, rec.Code, rec.Body.String())
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(tmp), "evil.cfg")); !os.IsNotExist(err) {
		t.Fatal("path traversal wrote file outside ConfigDir")
	}

	// 6. DELETE shinken.cfg must be rejected.
	rec = httptest.NewRecorder()
	delShinken := httptest.NewRequest(http.MethodDelete, "/rpc/files?path=shinken.cfg", nil)
	delShinken.RemoteAddr = "127.0.0.1:1234"
	h.ServeHTTP(rec, delShinken)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 deleting shinken.cfg, got %d: %s", rec.Code, rec.Body.String())
	}

	// 7. DELETE extra/h2.cfg validates staging without it, deletes from disk, and reloads.
	rec = httptest.NewRecorder()
	delH2 := httptest.NewRequest(http.MethodDelete, "/rpc/files?path=extra/h2.cfg", nil)
	delH2.RemoteAddr = "127.0.0.1:1234"
	h.ServeHTTP(rec, delH2)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE extra/h2.cfg status %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(tmp, "extra", "h2.cfg")); !os.IsNotExist(err) {
		t.Fatal("expected extra/h2.cfg to be deleted from disk")
	}
	if arb.Topology().Counts["hosts"] != 1 {
		t.Fatalf("expected 1 host after delete+reload, got %d", arb.Topology().Counts["hosts"])
	}
}

func TestArbiter_ConfigObjectsIncludesUserMacrosCopy(t *testing.T) {
	tmp := t.TempDir()
	mustWrite := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("resource.cfg", "$USER1$=builtin://\n$USER2$=ArbiterSecretUserMacro99\n")
	mustWrite("shinken.cfg", "resource_file=resource.cfg\ncfg_file=objects.cfg\n")
	mustWrite("objects.cfg", `
define timeperiod {
	timeperiod_name 24x7
	sunday 00:00-24:00
}
define command {
	command_name check_tcp_app
	command_line $USER1$check_tcp -H $HOSTADDRESS$ -p $ARG1$
}
define host {
	host_name app-01
	address 10.0.0.10
	check_command check_tcp_app!443
	check_period 24x7
}
`)

	arb, err := New(Options{Name: "arb-um", ConfigDir: tmp})
	if err != nil {
		t.Fatalf("arbiter.New: %v", err)
	}

	objs := arb.ConfigObjects()
	um, ok := objs["user_macros"].(map[string]string)
	if !ok {
		t.Fatalf("ConfigObjects missing map[string]string user_macros: %#v", objs["user_macros"])
	}
	if um["$USER1$"] != "builtin://" || um["$USER2$"] != "ArbiterSecretUserMacro99" {
		t.Fatalf("unexpected user_macros: %+v", um)
	}

	// Mutating the returned map must not mutate the arbiter's immutable snapshot.
	um["$USER2$"] = "mutated"
	objs2 := arb.ConfigObjects()
	um2 := objs2["user_macros"].(map[string]string)
	if um2["$USER2$"] != "ArbiterSecretUserMacro99" {
		t.Fatalf("ConfigObjects returned shared user_macros map: %+v", um2)
	}
}
