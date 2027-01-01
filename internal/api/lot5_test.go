// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/collectors"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/netguard"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestLot5_SourcesRunCreatesDraftAndHostAnalyze(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	// Mock vCenter + WinRM HTTP server.
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/vcenter/vm":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"value": []map[string]any{
					{"vm": "vm-7", "name": "shop-web-01", "power_state": "POWERED_ON", "guest_os": "Ubuntu Linux", "ip_address": "10.90.1.7", "folder": "Prod/Shop"},
				},
			})
		case "/wsman":
			buf := make([]byte, 4096)
			n, _ := r.Body.Read(buf)
			q := string(buf[:n])
			w.Header().Set("Content-Type", "application/soap+xml")
			if strings.Contains(q, "Win32_OperatingSystem") {
				_, _ = w.Write([]byte(`<Envelope><Body><Items><OS><Caption>Windows Server 2022</Caption></OS></Items></Body></Envelope>`))
			} else if strings.Contains(q, "Win32_LogicalDisk") {
				_, _ = w.Write([]byte(`<Envelope><Body><Items><D><DeviceID>C:</DeviceID></D></Items></Body></Envelope>`))
			} else {
				_, _ = w.Write([]byte(`<Envelope><Body><Items><S><Name>Spooler</Name></S></Items></Body></Envelope>`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockSrv.Close()

	broker := &lot2BrokerStub{
		stubEnterpriseBroker: stubEnterpriseBroker{savedFiles: map[string]string{"shinken.cfg": "", "team-web.cfg": ""}},
		objects: map[string]any{
			"hash": "lot5",
			"collector_sources": []domain.CollectorSource{{
				Name:       "vcenter-shop",
				SourceType: "vmware",
				Address:    mockSrv.URL,
				Interval:   15 * time.Minute,
				OutputFile: "sources/vcenter-shop.cfg",
				Realm:      "eu-west",
				Enabled:    true,
			}},
			"discovery_rules": []domain.DiscoveryRule{{
				Name:          "shop-linux",
				OS:            "linux",
				MatchesFolder: "Prod/Shop",
				HostTemplate:  "pack-linux-host",
				AddHostGroups: []string{"shop"},
			}},
		},
	}

	srv := NewServer(Options{
		Broker:      broker,
		ConfigFiles: broker,
		Store:       st,
		JWTSecret:   "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()
	srv.collectorReg = &collectors.Registry{HTTPClient: mockSrv.Client(), Policy: netguard.Policy{AllowLoopback: true}}
	srv.discoveryPolicy = netguard.Policy{AllowLoopback: true}

	adminUser, _ := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin", DisplayName: "Admin"})
	tok, _, _ := srv.Auth().IssueToken(adminUser)

	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Trigger source sync -> persists CollectorRun AND stages Lot 4 ConfigDraft!
	w := doReq(http.MethodPost, "/api/v1/sources/vcenter-shop/run", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("run source status=%d body=%s", w.Code, w.Body.String())
	}
	var outcome collectors.SyncOutcome
	_ = json.Unmarshal(w.Body.Bytes(), &outcome)
	if outcome.Run.AddedCount != 1 || outcome.Draft == nil || !strings.Contains(outcome.ProposedCfg, "pack-linux-host") {
		t.Fatalf("unexpected sync outcome: %+v", outcome)
	}

	// 2. List sources & runs reflect the completed run.
	w = doReq(http.MethodGet, "/api/v1/sources", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "vcenter-shop") {
		t.Fatalf("list sources status=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(http.MethodGet, "/api/v1/sources/runs?source=vcenter-shop", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), outcome.Run.ID) {
		t.Fatalf("list runs status=%d body=%s", w.Code, w.Body.String())
	}

	// 3. Verify staged Lot 4 draft is visible in /api/v1/config/drafts.
	w = doReq(http.MethodGet, "/api/v1/config/drafts", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), outcome.Draft.ID) {
		t.Fatalf("expected staged collector draft in /api/v1/config/drafts, got %d %s", w.Code, w.Body.String())
	}

	// 4. Single-host WinRM analyzer endpoint proposes disks, services & pack-windows-host.
	w = doReq(http.MethodPost, "/api/v1/discovery/host-analyze", map[string]any{
		"host_name": "win-dc-01",
		"address":   mockSrv.URL + "/wsman",
		"protocol":  "winrm",
		"username":  "admin",
		"password":  "secret",
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "pack-windows-host") || !strings.Contains(w.Body.String(), "C:") {
		t.Fatalf("host-analyze status=%d body=%s", w.Code, w.Body.String())
	}
}
