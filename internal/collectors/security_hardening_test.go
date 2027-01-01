// SPDX-License-Identifier: AGPL-3.0-or-later

package collectors

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/netguard"
)

func TestCollectors_SSRFBlockedForLDAPAndSNMP(t *testing.T) {
	ctx := context.Background()
	reg := NewDefaultRegistry(netguard.DefaultStrictPolicy())
	defer reg.Close()

	ldapCol, err := reg.For("ldap")
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"ldap://127.0.0.1:389", "ldaps://127.0.0.1:636", "ldap://169.254.169.254:389"} {
		_, err := ldapCol.Collect(ctx, domain.CollectorSource{
			Name:       "evil-ldap",
			SourceType: "ldap",
			Address:    addr,
			Options:    map[string]string{"base_dn": "dc=example,dc=com"},
		}, Credentials{})
		if !errors.Is(err, netguard.ErrBlockedAddress) {
			t.Errorf("ldap %s expected ErrBlockedAddress, got %v", addr, err)
		}
	}

	for _, addr := range []string{"127.0.0.1", "169.254.169.254"} {
		_, err := AnalyzeHost(ctx, HostAnalyzeRequest{
			HostName:  "evil-snmp",
			Address:   addr,
			Port:      161,
			Protocol:  "snmp",
			Community: "public",
		}, nil, netguard.DefaultStrictPolicy())
		if !errors.Is(err, netguard.ErrBlockedAddress) {
			t.Errorf("snmp AnalyzeHost(%s) expected ErrBlockedAddress, got %v", addr, err)
		}
	}
}

func TestCollectors_FileConfinementAndSizeCaps(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	outside := t.TempDir()

	credFile := filepath.Join(root, "creds.txt")
	if err := os.WriteFile(credFile, []byte("alice:s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideCred := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideCred, []byte("root:pw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bigCred := filepath.Join(root, "huge.txt")
	if err := os.WriteFile(bigCred, make([]byte, maxCredentialsFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}

	// Fail closed when CredentialsDir is unset.
	if _, err := LoadCredentials(domain.CollectorSource{CredentialsFile: credFile}); err == nil {
		t.Fatal("expected LoadCredentials without CredentialsDir to fail closed")
	}

	reg := NewDefaultRegistry(netguard.DefaultStrictPolicy())
	defer reg.Close()
	reg.CredentialsDir = root

	// Confined relative and absolute paths succeed.
	creds, err := reg.LoadCredentials(domain.CollectorSource{CredentialsFile: "creds.txt"})
	if err != nil || creds.Username != "alice" || creds.Password != "s3cret" {
		t.Fatalf("confined relative credentials failed: %+v err=%v", creds, err)
	}
	creds, err = reg.LoadCredentials(domain.CollectorSource{CredentialsFile: credFile})
	if err != nil || creds.Username != "alice" {
		t.Fatalf("confined absolute credentials failed: %+v err=%v", creds, err)
	}

	// Traversal & outside paths rejected.
	if _, err := reg.LoadCredentials(domain.CollectorSource{CredentialsFile: "../" + filepath.Base(outside) + "/secret.txt"}); err == nil {
		t.Fatal("expected path traversal credentials_file to fail")
	}
	if _, err := reg.LoadCredentials(domain.CollectorSource{CredentialsFile: outsideCred}); err == nil {
		t.Fatal("expected outside absolute credentials_file to fail")
	}

	// Oversized credentials file rejected.
	if _, err := reg.LoadCredentials(domain.CollectorSource{CredentialsFile: "huge.txt"}); err == nil {
		t.Fatal("expected oversized credentials_file to fail")
	}

	// CSV confinement & size cap.
	csvPath := filepath.Join(root, "hosts.csv")
	if err := os.WriteFile(csvPath, []byte("host_name,address\napp-1,10.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideCSV := filepath.Join(outside, "leak.csv")
	if err := os.WriteFile(outsideCSV, []byte("host_name,address\nleak,10.0.0.2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	csvCol, _ := reg.For("csv")
	// Fail closed when AllowedCSVDir is unset.
	if _, err := csvCol.Collect(ctx, domain.CollectorSource{Name: "c", SourceType: "csv", Address: csvPath}, Credentials{}); err == nil {
		t.Fatal("expected csvCollector without AllowedCSVDir to fail closed")
	}
	reg.AllowedCSVDir = root
	assets, err := csvCol.Collect(ctx, domain.CollectorSource{Name: "c", SourceType: "csv", Address: "hosts.csv"}, Credentials{})
	if err != nil || len(assets) != 1 || assets[0].HostName != "app-1" {
		t.Fatalf("confined csv failed: assets=%+v err=%v", assets, err)
	}
	if _, err := csvCol.Collect(ctx, domain.CollectorSource{Name: "c", SourceType: "csv", Address: outsideCSV}, Credentials{}); err == nil {
		t.Fatal("expected outside csv path to be rejected")
	}
	if _, err := csvCol.Collect(ctx, domain.CollectorSource{Name: "c", SourceType: "csv", Address: "../" + filepath.Base(outside) + "/leak.csv"}, Credentials{}); err == nil {
		t.Fatal("expected traversal csv path to be rejected")
	}
}

func TestRegistry_PolicyPreservedAndTransportReused(t *testing.T) {
	// RequireHTTPS only (AllowLoopback/AllowPrivate/AllowedCIDRs all false/empty) must NOT be discarded.
	regHTTPS := NewDefaultRegistry(netguard.Policy{RequireHTTPS: true})
	defer regHTTPS.Close()
	c1 := regHTTPS.httpClient(false)
	c2 := regHTTPS.httpClient(false)
	if regHTTPS.strictTransport == nil {
		t.Fatal("expected shared strictTransport to be initialized")
	}
	trBefore := regHTTPS.strictTransport
	_ = regHTTPS.httpClient(false)
	if regHTTPS.strictTransport != trBefore {
		t.Fatal("expected httpClient to reuse shared *http.Transport")
	}
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/", nil)
	if _, err := c1.Do(req); !errors.Is(err, netguard.ErrBlockedAddress) {
		t.Fatalf("expected RequireHTTPS policy preserved and http:// blocked, got %v", err)
	}
	_ = c2

	// DeniedCIDRs only must also NOT be discarded.
	denied := netip.MustParsePrefix("93.184.216.0/24")
	regDeny := NewDefaultRegistry(netguard.Policy{DeniedCIDRs: []netip.Prefix{denied}})
	defer regDeny.Close()
	req2, _ := http.NewRequest(http.MethodGet, "https://93.184.216.34/", nil)
	if _, err := regDeny.httpClient(false).Do(req2); !errors.Is(err, netguard.ErrBlockedAddress) {
		t.Fatalf("expected DeniedCIDRs policy preserved, got %v", err)
	}
}

func TestCollectors_InjectionSanitization(t *testing.T) {
	ctx := context.Background()

	// 1. cleanCfgVal strips backslashes and escapes '$' to '$$'.
	if got := cleanCfgVal(`foo\$USER1$\bar`); got != `foo$$USER1$$bar` {
		t.Fatalf("cleanCfgVal = %q, want %q", got, `foo$$USER1$$bar`)
	}

	// 2. kubernetesCollector path-escapes namespace.
	var k8sPaths []string
	k8sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k8sPaths = append(k8sPaths, r.URL.EscapedPath())
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer k8sSrv.Close()
	reg := &Registry{HTTPClient: k8sSrv.Client()}
	k8sCol, _ := reg.For("kubernetes")
	_, err := k8sCol.Collect(ctx, domain.CollectorSource{
		Name:       "k8s",
		SourceType: "kubernetes",
		Address:    k8sSrv.URL,
		Options:    map[string]string{"namespace": "../secrets"},
	}, Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	if len(k8sPaths) < 2 || k8sPaths[1] != "/api/v1/namespaces/..%2Fsecrets/services" {
		t.Fatalf("expected escaped namespace path, got %v", k8sPaths)
	}

	// 3. vmwareCollector query-escapes folder.
	var vmQuery string
	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vmQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"value":[]}`))
	}))
	defer vmSrv.Close()
	vmReg := &Registry{HTTPClient: vmSrv.Client()}
	vmCol, _ := vmReg.For("vmware")
	_, err = vmCol.Collect(ctx, domain.CollectorSource{
		Name:       "vc",
		SourceType: "vmware",
		Address:    vmSrv.URL,
		Options:    map[string]string{"folder": "Prod/Pay&filter.power_states.1=POWERED_OFF"},
	}, Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	if vmQuery != "filter.folders.1=Prod%2FPay%26filter.power_states.1%3DPOWERED_OFF" {
		t.Fatalf("expected query-escaped folder, got %q", vmQuery)
	}

	// 4. queryWinRMWQL XML-escapes endpoint and WQL.
	var gotBody string
	winSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = w.Write([]byte(`<Envelope><Body><Items></Items></Body></Envelope>`))
	}))
	defer winSrv.Close()
	_, err = queryWinRMWQL(ctx, winSrv.Client(), winSrv.URL+"/?a=1&b=2", "u", "p", "SELECT * FROM Win32_Service WHERE Name='<evil>&1'")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, "a=1&amp;b=2") {
		t.Fatalf("expected XML-escaped endpoint in SOAP header, got:\n%s", gotBody)
	}
	if !strings.Contains(gotBody, "Name='&lt;evil&gt;&amp;1'") {
		t.Fatalf("expected XML-escaped WQL in SOAP filter, got:\n%s", gotBody)
	}
}

func TestMatchRulesForAsset_UnifiedWithDiscovery(t *testing.T) {
	rules := []domain.DiscoveryRule{
		{
			Name:          "web-or-ports",
			MatchesPorts:  []int{80, 443}, // OR semantics: port 443 alone must match
			AddHostGroups: []string{"web"},
		},
		{
			Name:         "db-regex-service-only",
			CreationType: "service",
			PortsPattern: "^5432$",
			HostTemplate: "ignored-on-service-rule",
			AddServices:  []string{"PostgreSQL"},
		},
	}
	matched := MatchRulesForAsset(CollectedAsset{
		HostName:  "app-01",
		OpenPorts: []int{443, 5432},
	}, rules)
	if !slices.Equal(matched.MatchedRules, []string{"web-or-ports", "db-regex-service-only"}) {
		t.Fatalf("matched rules = %v", matched.MatchedRules)
	}
	if len(matched.Templates) != 0 {
		t.Fatalf("service-only rule must not apply HostTemplate, got %v", matched.Templates)
	}
	if !slices.Equal(matched.HostGroups, []string{"web"}) || !slices.Equal(matched.Services, []string{"PostgreSQL"}) {
		t.Fatalf("unexpected rule output: %+v", matched)
	}
}

func TestCollectors_HTTPFetchHardening_AndVMwareSessionCleanup(t *testing.T) {
	ctx := context.Background()

	// 1. VMware CIS session DELETE is sent on exit even when VM fetch fails.
	var deletedSession string
	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/com/vmware/cis/session" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"value":"cis-sess-42"}`))
		case r.URL.Path == "/rest/com/vmware/cis/session" && r.Method == http.MethodDelete:
			deletedSession = r.Header.Get("vmware-api-session-id")
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/vcenter/vm":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("vcenter maintenance"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer vmSrv.Close()

	reg := &Registry{HTTPClient: vmSrv.Client()}
	vmCol, _ := reg.For("vmware")
	_, err := vmCol.Collect(ctx, domain.CollectorSource{Name: "vc", SourceType: "vmware", Address: vmSrv.URL}, Credentials{Username: "u", Password: "p"})
	if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("expected HTTP 503 error, got %v", err)
	}
	if deletedSession != "cis-sess-42" {
		t.Fatalf("expected DELETE /rest/com/vmware/cis/session with cis-sess-42, got %q", deletedSession)
	}

	// 2. Cloud collector sends provider-appropriate auth header (Scaleway -> X-Auth-Token, AWS -> Bearer).
	var gotAuth, gotXAuth string
	hdrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotXAuth = r.Header.Get("X-Auth-Token")
		_, _ = w.Write([]byte(`{"servers":[],"Reservations":[]}`))
	}))
	defer hdrSrv.Close()

	hdrReg := &Registry{HTTPClient: hdrSrv.Client()}
	scwCol, _ := hdrReg.For("scaleway")
	if _, err := scwCol.Collect(ctx, domain.CollectorSource{Name: "scw", SourceType: "scaleway", Address: hdrSrv.URL}, Credentials{Token: "scw-tok"}); err != nil {
		t.Fatalf("scaleway collect: %v", err)
	}
	if gotXAuth != "scw-tok" || gotAuth != "" {
		t.Fatalf("scaleway headers: Authorization=%q X-Auth-Token=%q", gotAuth, gotXAuth)
	}

	awsCol, _ := hdrReg.For("aws")
	if _, err := awsCol.Collect(ctx, domain.CollectorSource{Name: "aws", SourceType: "aws", Address: hdrSrv.URL}, Credentials{Token: "aws-tok"}); err != nil {
		t.Fatalf("aws collect: %v", err)
	}
	if gotAuth != "Bearer aws-tok" || gotXAuth != "" {
		t.Fatalf("aws headers: Authorization=%q X-Auth-Token=%q", gotAuth, gotXAuth)
	}

	// 3. fetchHTTP enforces maxBytes explicitly (returns error instead of silently truncating).
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 1024)))
	}))
	defer bigSrv.Close()
	bigReg := &Registry{HTTPClient: bigSrv.Client()}
	if _, err := bigReg.fetchHTTP(ctx, domain.CollectorSource{Name: "big"}, bigSrv.URL, Credentials{}, withHTTPLabel("test"), withHTTPMaxBytes(128)); err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("expected explicit size-limit error, got %v", err)
	}
}
