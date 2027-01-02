// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func TestInventoryFacetsHTTPAndValidation(t *testing.T) {
	srv, st, _, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Seed rich facet states on existing scoped hosts & services.
	for _, h := range []domain.HostStatus{
		{
			Name: "host-a", Realm: "Europe", HostGroups: []string{"group-a", "prod"},
			State: domain.HostDown, StateType: domain.StateSoft, Flapping: true,
			InDowntime: false, Acknowledged: false, ActiveChecksEnabled: true, NotificationsEnabled: true,
			Output: "flapping host-a", UpdatedAt: now,
		},
		{
			Name: "host-a-grp", Realm: "Europe", HostGroups: []string{"group-a"},
			State: domain.HostUp, StateType: domain.StateHard, Flapping: false,
			InDowntime: true, Acknowledged: true, ActiveChecksEnabled: false, NotificationsEnabled: false,
			Output: "muted host-a-grp", UpdatedAt: now,
		},
		{
			Name: "host-b", Realm: "US", HostGroups: []string{"group-b", "prod"},
			State: domain.HostDown, StateType: domain.StateHard, Flapping: false,
			InDowntime: false, Acknowledged: false, ActiveChecksEnabled: true, NotificationsEnabled: true,
			Output: "host-b down", UpdatedAt: now,
		},
	} {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatalf("UpsertHostStatus %s: %v", h.Name, err)
		}
	}
	for _, svc := range []domain.ServiceStatus{
		{
			HostName: "host-a", Description: "HTTP", Realm: "Europe", ServiceGroups: []string{"web"},
			State: domain.ServiceCritical, StateType: domain.StateSoft, Flapping: true,
			ActiveChecksEnabled: true, NotificationsEnabled: true, Output: "http soft flap", UpdatedAt: now,
		},
		{
			HostName: "host-a-grp", Description: "PING", Realm: "Europe", ServiceGroups: []string{"net"},
			State: domain.ServiceOK, StateType: domain.StateHard, InDowntime: true, Acknowledged: true,
			ActiveChecksEnabled: false, NotificationsEnabled: false, Output: "ping disabled", UpdatedAt: now,
		},
		{
			HostName: "host-b", Description: "DB", Realm: "US", ServiceGroups: []string{"db"},
			State: domain.ServiceCritical, StateType: domain.StateHard,
			ActiveChecksEnabled: true, NotificationsEnabled: true, Output: "db crit", UpdatedAt: now,
		},
		{
			HostName: "host-b", Description: "SHARED", Realm: "US", ServiceGroups: []string{"shared"},
			State: domain.ServiceWarning, StateType: domain.StateHard,
			ActiveChecksEnabled: true, NotificationsEnabled: false, Output: "shared warn", UpdatedAt: now,
		},
	} {
		if err := st.UpsertServiceStatus(ctx, svc); err != nil {
			t.Fatalf("UpsertServiceStatus %s/%s: %v", svc.HostName, svc.Description, err)
		}
	}

	// Host facet queries.
	rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts?flapping=true&state_type=SOFT", tokens["admin"], nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET hosts facets failed: %d %s", rec.Code, rec.Body.String())
	}
	var hosts []domain.HostStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &hosts); err != nil {
		t.Fatalf("unmarshal hosts: %v", err)
	}
	if len(hosts) != 1 || hosts[0].Name != "host-a" {
		t.Fatalf("expected [host-a], got %+v", hosts)
	}

	recMuted := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts?checks_disabled=true&notifications_disabled=true&in_downtime=true&acknowledged=true", tokens["admin"], nil)
	if recMuted.Code != http.StatusOK {
		t.Fatalf("GET muted hosts failed: %d %s", recMuted.Code, recMuted.Body.String())
	}
	hosts = nil
	if err := json.Unmarshal(recMuted.Body.Bytes(), &hosts); err != nil {
		t.Fatalf("unmarshal muted hosts: %v", err)
	}
	if len(hosts) != 1 || hosts[0].Name != "host-a-grp" {
		t.Fatalf("expected [host-a-grp], got %+v", hosts)
	}

	// Service hostgroup + facet queries.
	recSvcHG := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/services?hostgroup=prod&notifications_disabled=true", tokens["admin"], nil)
	if recSvcHG.Code != http.StatusOK {
		t.Fatalf("GET services hostgroup+facets failed: %d %s", recSvcHG.Code, recSvcHG.Body.String())
	}
	var svcs []domain.ServiceStatus
	if err := json.Unmarshal(recSvcHG.Body.Bytes(), &svcs); err != nil {
		t.Fatalf("unmarshal services: %v", err)
	}
	if len(svcs) != 1 || svcs[0].HostName != "host-b" || svcs[0].Description != "SHARED" {
		t.Fatalf("expected [host-b/SHARED], got %+v", svcs)
	}

	// Invalid bool and state_type query params return clean RFC 7807 400 Problem Details.
	for _, path := range []string{
		"/api/v1/hosts?flapping=invalid",
		"/api/v1/hosts?in_downtime=2",
		"/api/v1/hosts?state_type=bogus",
		"/api/v1/hosts?checks_disabled=nope",
		"/api/v1/hosts?notifications_disabled=maybe",
		"/api/v1/services?acknowledged=notabool",
		"/api/v1/services?state_type=unknown",
		"/api/v1/hosts/export.csv?flapping=bad",
		"/api/v1/services/export.csv?state_type=bad",
	} {
		badRec := doAuthedJSON(t, srv, http.MethodGet, path, tokens["admin"], nil)
		if badRec.Code != http.StatusBadRequest {
			t.Errorf("%s expected 400, got %d: %s", path, badRec.Code, badRec.Body.String())
		}
		if ct := badRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/problem+json") {
			t.Errorf("%s expected RFC 7807 problem+json, got %q", path, ct)
		}
	}
}

func TestCSVExport_StreamingNeutralizationRedactionScopeAndTruncation(t *testing.T) {
	srv, st, _, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:                 "host-a",
		Alias:                "=CMD|' /C calc'!A0",
		Address:              "10.0.0.1",
		Realm:                "Europe",
		HostGroups:           []string{"prod"},
		State:                domain.HostDown,
		StateType:            domain.StateSoft,
		Flapping:             true,
		ActiveChecksEnabled:  true,
		NotificationsEnabled: true,
		Output:               "  +SUM(A1) password=topsecretpass",
		UpdatedAt:            now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:                 "host-b",
		Alias:                "secret-bob-host",
		Realm:                "US",
		HostGroups:           []string{"prod"},
		State:                domain.HostDown,
		StateType:            domain.StateSoft,
		Flapping:             true,
		ActiveChecksEnabled:  true,
		NotificationsEnabled: true,
		Output:               "bob-only",
		UpdatedAt:            now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:             "host-a",
		Description:          "HTTP",
		DisplayName:          "\t@EVIL",
		Realm:                "Europe",
		ServiceGroups:        []string{"web"},
		State:                domain.ServiceCritical,
		StateType:            domain.StateHard,
		ActiveChecksEnabled:  false,
		NotificationsEnabled: true,
		Output:               "-2+3 token=ghp_abcdef1234567890",
		UpdatedAt:            now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:             "host-b",
		Description:          "SHARED",
		Realm:                "US",
		ServiceGroups:        []string{"shared"},
		State:                domain.ServiceWarning,
		StateType:            domain.StateHard,
		ActiveChecksEnabled:  true,
		NotificationsEnabled: true,
		Output:               "warn-shared",
		UpdatedAt:            now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:             "host-b",
		Description:          "DB",
		Realm:                "US",
		ServiceGroups:        []string{"db"},
		State:                domain.ServiceCritical,
		StateType:            domain.StateHard,
		ActiveChecksEnabled:  false,
		NotificationsEnabled: true,
		Output:               "bob-db-secret",
		UpdatedAt:            now,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Scoped viewer exports hosts with facets -> sees only host-a (never host-b),
	// formula cells neutralized, secret redacted, proper headers set.
	recH := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts/export.csv?flapping=true&state_type=soft", tokens["alice_viewer"], nil)
	if recH.Code != http.StatusOK {
		t.Fatalf("hosts CSV export failed: %d %s", recH.Code, recH.Body.String())
	}
	if got := recH.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := recH.Header().Get("Content-Disposition"); got != `attachment; filename="fushinban-hosts.csv"` {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := recH.Header().Get("X-Export-Truncated"); got != "false" {
		t.Fatalf("X-Export-Truncated = %q, want false", got)
	}
	if got := recH.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if !bytes.HasPrefix(recH.Body.Bytes(), []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("hosts CSV missing UTF-8 BOM prefix: %x", recH.Body.Bytes()[:min(8, recH.Body.Len())])
	}
	if !strings.Contains(recH.Body.String(), "\r\n") {
		t.Fatal("expected RFC 4180 CRLF line endings")
	}
	if strings.Contains(recH.Body.String(), "topsecretpass") || strings.Contains(recH.Body.String(), "host-b") {
		t.Fatalf("hosts CSV leaked secret or out-of-scope host: %s", recH.Body.String())
	}
	rowsH, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(recH.Body.String(), csvUTF8BOM))).ReadAll()
	if err != nil || len(rowsH) != 2 {
		t.Fatalf("expected header + 1 host row, got rows=%v err=%v", rowsH, err)
	}
	if !slices.Equal(rowsH[0], HostCSVHeaders()) {
		t.Fatalf("host CSV headers mismatch after BOM strip: %v", rowsH[0])
	}
	if rowsH[1][0] != "host-a" || rowsH[1][1] != `'=CMD|' /C calc'!A0` || !strings.HasPrefix(rowsH[1][len(rowsH[1])-1], "'  +SUM(A1)") {
		t.Fatalf("host CSV neutralization mismatch: %#v", rowsH[1])
	}

	// 2. Scoped viewer exports services filtered by hostgroup + checks_disabled:
	// host-a/HTTP matches (in scope, prod, checks disabled); host-b/SHARED is excluded by checks_disabled=true;
	// host-b/DB has checks disabled and is in prod, but MUST be excluded by Alice's contact scope.
	recS := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/services/export.csv?hostgroup=prod&checks_disabled=true", tokens["alice_viewer"], nil)
	if recS.Code != http.StatusOK {
		t.Fatalf("services CSV export failed: %d %s", recS.Code, recS.Body.String())
	}
	if !bytes.HasPrefix(recS.Body.Bytes(), []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("services CSV missing UTF-8 BOM prefix: %x", recS.Body.Bytes()[:min(8, recS.Body.Len())])
	}
	if got := recS.Header().Get("Content-Disposition"); got != `attachment; filename="fushinban-services.csv"` {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if strings.Contains(recS.Body.String(), "ghp_abcdef1234567890") || strings.Contains(recS.Body.String(), "bob-db-secret") {
		t.Fatalf("services CSV leaked token or out-of-scope service to viewer: %s", recS.Body.String())
	}
	rowsS, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(recS.Body.String(), csvUTF8BOM))).ReadAll()
	if err != nil || len(rowsS) != 2 {
		t.Fatalf("expected header + 1 service row, got rows=%v err=%v", rowsS, err)
	}
	if !slices.Equal(rowsS[0], ServiceCSVHeaders()) {
		t.Fatalf("service CSV headers mismatch after BOM strip: %v", rowsS[0])
	}
	if rowsS[1][0] != "host-a" || rowsS[1][2] != "'\t@EVIL" || !strings.HasPrefix(rowsS[1][len(rowsS[1])-1], "'-2+3") {
		t.Fatalf("service CSV neutralization mismatch: %#v", rowsS[1])
	}

	// 3. Multi-chunk keyset streaming + exact cap vs truncation (X-Export-Truncated: false vs true).
	for i := range 9 {
		if err := st.UpsertHostStatus(ctx, domain.HostStatus{
			Name: fmt.Sprintf("stream-host-%02d", i), Realm: "Stream",
			State: domain.HostUp, StateType: domain.StateHard, ActiveChecksEnabled: true, NotificationsEnabled: true,
			Output: fmt.Sprintf("ok-%02d", i), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{
			HostName: fmt.Sprintf("stream-host-%02d", i), Description: "CHECK", Realm: "Stream",
			State: domain.ServiceOK, StateType: domain.StateHard, ActiveChecksEnabled: true, NotificationsEnabled: true,
			Output: fmt.Sprintf("svc-ok-%02d", i), UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	srv.csvBatchSize = 2
	srv.csvMaxRows = 9
	recExact := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts/export.csv?realm=Stream", tokens["admin"], nil)
	if recExact.Code != http.StatusOK || recExact.Header().Get("X-Export-Truncated") != "false" {
		t.Fatalf("exact-cap export expected 200 + X-Export-Truncated=false, got %d truncated=%q", recExact.Code, recExact.Header().Get("X-Export-Truncated"))
	}
	rowsExact, err := csv.NewReader(strings.NewReader(recExact.Body.String())).ReadAll()
	if err != nil || len(rowsExact) != 10 {
		t.Fatalf("expected header + 9 streamed host rows, got %d err=%v", len(rowsExact), err)
	}

	srv.csvMaxRows = 5
	recTrunc := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts/export.csv?realm=Stream", tokens["admin"], nil)
	if recTrunc.Code != http.StatusOK {
		t.Fatalf("truncated CSV export failed: %d %s", recTrunc.Code, recTrunc.Body.String())
	}
	if got := recTrunc.Header().Get("X-Export-Truncated"); got != "true" {
		t.Fatalf("expected X-Export-Truncated=true, got %q", got)
	}
	rowsTrunc, err := csv.NewReader(strings.NewReader(recTrunc.Body.String())).ReadAll()
	if err != nil || len(rowsTrunc) != 6 { // 1 header + 5 capped rows
		t.Fatalf("expected header + 5 truncated rows across multi-chunk keyset stream, got %d err=%v", len(rowsTrunc), err)
	}
	if rowsTrunc[1][0] != "stream-host-00" || rowsTrunc[5][0] != "stream-host-04" {
		t.Fatalf("unexpected streamed row order: first=%v last=%v", rowsTrunc[1][0], rowsTrunc[5][0])
	}

	recSvcTrunc := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/services/export.csv?realm=Stream", tokens["admin"], nil)
	if recSvcTrunc.Code != http.StatusOK || recSvcTrunc.Header().Get("X-Export-Truncated") != "true" {
		t.Fatalf("truncated service CSV export failed: %d truncated=%q", recSvcTrunc.Code, recSvcTrunc.Header().Get("X-Export-Truncated"))
	}
	rowsSvcTrunc, err := csv.NewReader(strings.NewReader(recSvcTrunc.Body.String())).ReadAll()
	if err != nil || len(rowsSvcTrunc) != 6 {
		t.Fatalf("expected header + 5 truncated service rows, got %d err=%v", len(rowsSvcTrunc), err)
	}

	// 4. Mid-stream context cancellation stops streaming cleanly after chunk 1 without writing remaining chunks.
	srv.csvBatchSize = 2
	srv.csvMaxRows = 9
	streamCtx, cancelStream := context.WithCancel(context.Background())
	defer cancelStream()
	recCancel := &cancelOnFirstFlushRecorder{
		ResponseRecorder: httptest.NewRecorder(),
		cancel:           cancelStream,
	}
	reqCancel := httptest.NewRequest(http.MethodGet, "/api/v1/hosts/export.csv?realm=Stream", nil).WithContext(streamCtx)
	reqCancel.Header.Set("Authorization", "Bearer "+tokens["admin"])
	srv.Handler().ServeHTTP(recCancel, reqCancel)
	if recCancel.Code != http.StatusOK {
		t.Fatalf("mid-stream cancel expected 200 before cancel, got %d: %s", recCancel.Code, recCancel.Body.String())
	}
	rowsCancelled, err := csv.NewReader(strings.NewReader(recCancel.Body.String())).ReadAll()
	if err != nil || len(rowsCancelled) != 3 { // header + first 2-row chunk only
		t.Fatalf("expected header + 2 rows before mid-stream cancel, got %d err=%v", len(rowsCancelled), err)
	}
}

type cancelOnFirstFlushRecorder struct {
	*httptest.ResponseRecorder
	cancel  context.CancelFunc
	flushed bool
}

func (r *cancelOnFirstFlushRecorder) Flush() {
	r.ResponseRecorder.Flush()
	if !r.flushed {
		r.flushed = true
		r.cancel()
	}
}

// keysetFailMidStreamStore embeds the store.Store interface (not *memory.Store) so
// ExportStreamStore is not promoted, exercising the keyset streaming path + bounded probe
// and failing on batch 2 to prove mid-stream HTTP abort via panic(http.ErrAbortHandler).
type keysetFailMidStreamStore struct {
	store.Store
	failOnCall     int32
	keysetCalls    atomic.Int32
	sawSkipFalse   atomic.Bool
	sawNonCompact  atomic.Bool
	probeCallCount atomic.Int32
}

func (s *keysetFailMidStreamStore) ListHostsKeyset(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, string, int, error) {
	if !f.SkipCount {
		s.sawSkipFalse.Store(true)
	}
	if !f.CompactExport {
		s.sawNonCompact.Store(true)
	}
	call := s.keysetCalls.Add(1)
	if s.failOnCall > 0 && call >= s.failOnCall {
		return nil, "", 0, errors.New("simulated mid-stream database failure")
	}
	return s.Store.ListHostsKeyset(ctx, f)
}

func (s *keysetFailMidStreamStore) HasMoreHostsThan(ctx context.Context, f store.HostFilter, maxRows int) (bool, error) {
	s.probeCallCount.Add(1)
	f.Limit = maxRows + 1
	items, err := s.ListHosts(ctx, f)
	if err != nil {
		return false, err
	}
	return len(items) > maxRows, nil
}

func (s *keysetFailMidStreamStore) HasMoreServicesThan(ctx context.Context, f store.ServiceFilter, maxRows int) (bool, error) {
	s.probeCallCount.Add(1)
	f.Limit = maxRows + 1
	items, err := s.ListServices(ctx, f)
	if err != nil {
		return false, err
	}
	return len(items) > maxRows, nil
}

func TestCSVExport_MidStreamErrorAbortsHTTPTransferAndSkipsCount(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	defer mem.Close()
	now := time.Now().UTC().Truncate(time.Second)

	for i := range 9 {
		if err := mem.UpsertHostStatus(ctx, domain.HostStatus{
			Name: fmt.Sprintf("abort-host-%02d", i), Realm: "EU",
			State: domain.HostUp, StateType: domain.StateHard, ActiveChecksEnabled: true, NotificationsEnabled: true,
			Output: "x;=cmd", UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	wrapped := &keysetFailMidStreamStore{Store: mem, failOnCall: 2}
	srv := NewServer(Options{
		Broker:    newContactScopeBroker(),
		Store:     wrapped,
		JWTSecret: "test-secret-for-csv-abort-test-32b!",
	})
	defer srv.Close()
	srv.csvBatchSize = 2
	srv.csvMaxRows = 5

	adminUser, err := mem.CreateUser(ctx, store.User{Username: "admin_abort", Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := srv.issueSessionToken(ctx, adminUser)
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/hosts/export.csv?realm=EU", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("HTTP request failed before headers: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected initial 200 before mid-stream failure, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Export-Truncated"); got != "true" {
		t.Fatalf("X-Export-Truncated = %q, want true from bounded probe", got)
	}
	_, readErr := io.ReadAll(resp.Body)
	if readErr == nil {
		t.Fatal("expected mid-stream HTTP transfer abort error (e.g. unexpected EOF), got clean EOF")
	}
	if wrapped.sawSkipFalse.Load() {
		t.Fatal("CSV keyset export must set SkipCount=true on every batch including batch 1")
	}
	if wrapped.sawNonCompact.Load() {
		t.Fatal("CSV keyset export must set CompactExport=true on every batch")
	}
	if wrapped.probeCallCount.Load() != 1 {
		t.Fatalf("expected exactly 1 bounded truncation probe, got %d", wrapped.probeCallCount.Load())
	}
}

type singlePassSpyStore struct {
	*memory.Store
	streamHostCalls atomic.Int32
	keysetHostCalls atomic.Int32
}

func (s *singlePassSpyStore) StreamHostsExport(ctx context.Context, f store.HostFilter, batchSize, maxRows int, onHeader func(bool) error, onBatch func([]domain.HostStatus) error) error {
	s.streamHostCalls.Add(1)
	return s.Store.StreamHostsExport(ctx, f, batchSize, maxRows, onHeader, onBatch)
}

func (s *singlePassSpyStore) ListHostsKeyset(ctx context.Context, f store.HostFilter) ([]domain.HostStatus, string, int, error) {
	s.keysetHostCalls.Add(1)
	return s.Store.ListHostsKeyset(ctx, f)
}

func TestCSVExport_MemoryStoreUsesSingleSnapshotPass(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	defer mem.Close()
	now := time.Now().UTC().Truncate(time.Second)

	for i := range 12 {
		if err := mem.UpsertHostStatus(ctx, domain.HostStatus{
			Name: fmt.Sprintf("snap-host-%02d", i), Realm: "EU",
			State: domain.HostUp, StateType: domain.StateHard, ActiveChecksEnabled: true, NotificationsEnabled: true,
			Output: "x;=cmd; +1+1", UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	spy := &singlePassSpyStore{Store: mem}
	srv := NewServer(Options{
		Broker:    newContactScopeBroker(),
		Store:     spy,
		JWTSecret: "test-secret-for-single-pass-csv-32b!",
	})
	defer srv.Close()
	srv.csvBatchSize = 2
	srv.csvMaxRows = 5

	adminUser, err := mem.CreateUser(ctx, store.User{Username: "admin_snap", Role: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := srv.issueSessionToken(ctx, adminUser)
	if err != nil {
		t.Fatal(err)
	}

	rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts/export.csv?realm=EU", tok, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Export-Truncated") != "true" {
		t.Fatalf("single-pass export failed: status=%d truncated=%q", rec.Code, rec.Header().Get("X-Export-Truncated"))
	}
	if spy.streamHostCalls.Load() != 1 || spy.keysetHostCalls.Load() != 0 {
		t.Fatalf("expected 1 single-pass StreamHostsExport call and 0 repeated keyset scans, got stream=%d keyset=%d",
			spy.streamHostCalls.Load(), spy.keysetHostCalls.Load())
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(rec.Body.String(), csvUTF8BOM))).ReadAll()
	if err != nil || len(rows) != 6 {
		t.Fatalf("expected header + 5 rows, got %d err=%v", len(rows), err)
	}
	if rows[1][len(rows[1])-1] != "x;'=cmd;' +1+1" {
		t.Fatalf("semicolon formula injection not neutralized in streamed CSV: %q", rows[1][len(rows[1])-1])
	}
}
