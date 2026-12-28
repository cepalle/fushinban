// SPDX-License-Identifier: AGPL-3.0-or-later

package arbiter

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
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

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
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
	businessimpactmodulation_name bi-mod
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
	matches_ports 6379
	host_template linux-server
	add_services Redis
}
define discoveryrule {
	discoveryrule_name http-web
	matches_ports 80,443
	host_template linux-server
	add_services HTTP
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
		mu         sync.Mutex
		pushedDirs []rpc.PeerDirectory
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
				pushedDirs = append(pushedDirs, req.Peers)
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
	if len(pushedDirs) != 2 {
		t.Fatalf("expected 2 config pushes (scheduler + broker), got %d", len(pushedDirs))
	}
	dir := pushedDirs[0]
	mu.Unlock()

	if !strings.HasPrefix(dir.ArbiterURL, "https://") {
		t.Fatalf("expected https ArbiterURL, got %q", dir.ArbiterURL)
	}
	wantBrokerURL := rpc.FormatBaseURLWithScheme("https", bh, bp)
	if dir.BrokerURL != wantBrokerURL {
		t.Fatalf("expected BrokerURL=%q, got %q", wantBrokerURL, dir.BrokerURL)
	}
	if !strings.HasPrefix(dir.HostRoutes["h1"], "https://") {
		t.Fatalf("expected https HostRoutes[h1], got %q", dir.HostRoutes["h1"])
	}
	if len(dir.Schedulers) != 1 || dir.Schedulers[0].Scheme != "https" {
		t.Fatalf("expected PeerEndpoint.Scheme=https on scheduler, got %+v", dir.Schedulers)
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
