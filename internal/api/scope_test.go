// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/graph"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

type contactScopeBroker struct {
	mu      sync.Mutex
	objs    map[string]any
	hash    string
	cmds    []domain.ExternalCommand
	passive []rpc.PassiveCheckRequest
	subs    []chan domain.StreamEvent
}

func newContactScopeBroker() *contactScopeBroker {
	return &contactScopeBroker{
		hash: "scope-hash-v1",
		objs: map[string]any{
			"contacts": []domain.Contact{
				{Name: "alice", Alias: "Alice", ContactGroups: []string{"team-a"}},
				{Name: "bob", Alias: "Bob", ContactGroups: []string{"team-b"}},
			},
			"contact_groups": []domain.ContactGroup{
				{Name: "team-a", Alias: "Team A", Members: []string{"alice"}},
				{Name: "team-b", Alias: "Team B", Members: []string{"bob"}},
			},
			"commands": []domain.Command{
				{Name: "check_dummy", CommandLine: "builtin://check_dummy 0 OK"},
			},
			"time_periods": []domain.TimePeriod{
				{Name: "24x7", Alias: "Always"},
			},
			"hosts": []domain.Host{
				{Name: "host-a", Realm: "Europe", Contacts: []string{"alice"}},
				{Name: "host-a-grp", ContactGroups: []string{"team-a"}},
				{Name: "host-b", Realm: "US", Contacts: []string{"bob"}},
				{Name: "host-c", Realm: "Asia"},
			},
			"host_groups": []domain.HostGroup{
				{Name: "group-b", Members: []string{"host-b"}},
				{Name: "group-a", Members: []string{"host-a"}},
			},
			"services": []domain.Service{
				{HostName: "host-a", Description: "HTTP", Contacts: []string{"alice"}},
				{HostName: "host-a-grp", Description: "PING", ContactGroups: []string{"team-a"}},
				{HostName: "host-b", Description: "DB", Contacts: []string{"bob"}},
				{HostName: "host-b", Description: "SHARED", Contacts: []string{"alice", "bob"}},
			},
		},
	}
}

func (b *contactScopeBroker) SendCommand(_ context.Context, cmd domain.ExternalCommand) error {
	b.mu.Lock()
	b.cmds = append(b.cmds, cmd)
	b.mu.Unlock()
	return nil
}

func (b *contactScopeBroker) SubmitPassive(_ context.Context, req rpc.PassiveCheckRequest) error {
	b.mu.Lock()
	b.passive = append(b.passive, req)
	b.mu.Unlock()
	return nil
}

func (b *contactScopeBroker) GetTopology(_ context.Context) (rpc.TopologySnapshot, error) {
	return rpc.TopologySnapshot{ConfigHash: b.hash}, nil
}

func (b *contactScopeBroker) GetEdges(_ context.Context) ([]graph.Edge, error) {
	return []graph.Edge{
		{
			From: graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "host-a"},
			To:   graph.GraphNodeID{ObjectType: domain.ObjectHost, HostName: "host-b"},
			Kind: "parent",
		},
	}, nil
}

func (b *contactScopeBroker) ConfigObjectsJSON(_ context.Context) ([]byte, error) {
	return json.Marshal(b.objs)
}

func (b *contactScopeBroker) TriggerReload(_ context.Context) (rpc.ReloadResponse, error) {
	return rpc.ReloadResponse{OK: true, ConfigHash: b.hash}, nil
}

func (b *contactScopeBroker) Subscribe() (<-chan domain.StreamEvent, func()) {
	ch := make(chan domain.StreamEvent, 16)
	b.mu.Lock()
	b.subs = append(b.subs, ch)
	b.mu.Unlock()
	return ch, func() {}
}

func (b *contactScopeBroker) Publish(ev domain.StreamEvent) {
	b.mu.Lock()
	subs := append([]chan domain.StreamEvent(nil), b.subs...)
	b.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func setupContactScopeTestServer(t *testing.T) (*Server, *memory.Store, *contactScopeBroker, map[string]string) {
	t.Helper()
	st := memory.New()
	br := newContactScopeBroker()
	srv := NewServer(Options{
		Broker:    br,
		Store:     st,
		JWTSecret: "test-secret-for-contact-scope-32bytes!",
	})
	t.Cleanup(srv.Close)

	ctx := context.Background()
	now := time.Now().UTC()

	for _, h := range []domain.HostStatus{
		{Name: "host-a", State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, BusinessImpact: 3, EffectiveBusinessImpact: 3, Realm: "All", Output: "down-a", UpdatedAt: now},
		{Name: "host-a-grp", State: domain.HostUp, StateType: domain.StateHard, BusinessImpact: 2, EffectiveBusinessImpact: 2, Realm: "All", Output: "up-a-grp", UpdatedAt: now},
		{Name: "host-b", State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, BusinessImpact: 5, EffectiveBusinessImpact: 5, Realm: "All", Output: "down-b", UpdatedAt: now},
	} {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatalf("upsert host %s: %v", h.Name, err)
		}
	}
	for _, s := range []domain.ServiceStatus{
		{HostName: "host-a", Description: "HTTP", State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true, BusinessImpact: 3, EffectiveBusinessImpact: 3, Realm: "All", Output: "crit-a", UpdatedAt: now},
		{HostName: "host-a-grp", Description: "PING", State: domain.ServiceOK, StateType: domain.StateHard, BusinessImpact: 2, EffectiveBusinessImpact: 2, Realm: "All", Output: "ok-a-grp", UpdatedAt: now},
		{HostName: "host-b", Description: "DB", State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true, BusinessImpact: 5, EffectiveBusinessImpact: 5, Realm: "All", Output: "crit-b", UpdatedAt: now},
		{HostName: "host-b", Description: "SHARED", State: domain.ServiceWarning, StateType: domain.StateHard, IsProblem: true, BusinessImpact: 2, EffectiveBusinessImpact: 2, Realm: "All", Output: "warn-shared", UpdatedAt: now},
	} {
		if err := st.UpsertServiceStatus(ctx, s); err != nil {
			t.Fatalf("upsert service %s/%s: %v", s.HostName, s.Description, err)
		}
	}
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{ObjectType: domain.ObjectHost, HostName: "host-a", State: "DOWN", Output: "a", OccurredAt: now})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{ObjectType: domain.ObjectHost, HostName: "host-b", State: "DOWN", Output: "b", OccurredAt: now})
	_ = st.AppendNotification(ctx, store.NotificationLogEntry{ObjectType: domain.ObjectHost, HostName: "host-a", ContactName: "alice", State: "DOWN", Output: "n-a", OccurredAt: now})
	_ = st.AppendNotification(ctx, store.NotificationLogEntry{ObjectType: domain.ObjectHost, HostName: "host-b", ContactName: "bob", State: "DOWN", Output: "n-b", OccurredAt: now})
	_ = st.UpsertContactDowntime(ctx, domain.ContactDowntime{ID: "cdt-a", ContactName: "alice", StartTime: now, EndTime: now.Add(time.Hour), Active: true, CreatedAt: now})
	_ = st.UpsertContactDowntime(ctx, domain.ContactDowntime{ID: "cdt-b", ContactName: "bob", StartTime: now, EndTime: now.Add(time.Hour), Active: true, CreatedAt: now})

	createToken := func(username, role, contactName string) string {
		u, err := st.CreateUser(ctx, store.User{
			Username:    username,
			Role:        role,
			DisplayName: username,
			ContactName: contactName,
		})
		if err != nil {
			t.Fatalf("create user %s: %v", username, err)
		}
		tok, _, err := srv.issueSessionToken(ctx, u)
		if err != nil {
			t.Fatalf("issue token %s: %v", username, err)
		}
		return tok
	}

	tokens := map[string]string{
		"admin":        createToken("admin", "admin", ""),
		"op_global":    createToken("op_global", "operator", ""),
		"alice_op":     createToken("alice_op", "operator", "alice"),
		"alice_viewer": createToken("alice_viewer", "viewer", "alice"),
	}
	return srv, st, br, tokens
}

func doAuthedJSON(t *testing.T, srv *Server, method, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestContactScope_VisibilityAndBackwardsCompat(t *testing.T) {
	srv, _, _, tokens := setupContactScopeTestServer(t)

	// 1. Admin sees all 3 hosts and 4 services.
	rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts", tokens["admin"], nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin hosts status=%d body=%s", rec.Code, rec.Body.String())
	}
	var adminHosts []domain.HostStatus
	_ = json.Unmarshal(rec.Body.Bytes(), &adminHosts)
	if len(adminHosts) != 3 {
		t.Fatalf("expected 3 hosts for admin, got %d", len(adminHosts))
	}

	// 2. Non-admin WITHOUT contact_name sees all 3 hosts (backwards compat).
	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts", tokens["op_global"], nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("op_global hosts status=%d", rec.Code)
	}
	var globalHosts []domain.HostStatus
	_ = json.Unmarshal(rec.Body.Bytes(), &globalHosts)
	if len(globalHosts) != 3 {
		t.Fatalf("expected 3 hosts for unrestricted operator, got %d", len(globalHosts))
	}

	// 3. Contact-scoped alice sees ONLY host-a (direct) and host-a-grp (via team-a).
	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts", tokens["alice_viewer"], nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("alice hosts status=%d body=%s", rec.Code, rec.Body.String())
	}
	var aliceHosts []domain.HostStatus
	_ = json.Unmarshal(rec.Body.Bytes(), &aliceHosts)
	if len(aliceHosts) != 2 {
		t.Fatalf("expected 2 hosts for alice, got %d: %+v", len(aliceHosts), aliceHosts)
	}

	// 4. Alice sees HTTP (host-a), PING (host-a-grp), SHARED (host-b), NOT host-b/DB.
	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/services", tokens["alice_viewer"], nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("alice services status=%d body=%s", rec.Code, rec.Body.String())
	}
	var aliceSvcs []domain.ServiceStatus
	_ = json.Unmarshal(rec.Body.Bytes(), &aliceSvcs)
	if len(aliceSvcs) != 3 {
		t.Fatalf("expected 3 services for alice, got %d: %+v", len(aliceSvcs), aliceSvcs)
	}
	for _, s := range aliceSvcs {
		if s.HostName == "host-b" && s.Description == "DB" {
			t.Fatalf("alice must not see host-b/DB")
		}
	}

	// 5. Direct detail access to out-of-scope host/service returns 403.
	if rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts/host-b", tokens["alice_viewer"], nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for host-b detail, got %d", rec.Code)
	}
	if rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/services/host-b/DB", tokens["alice_viewer"], nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for host-b/DB detail, got %d", rec.Code)
	}
	if rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/services/host-b/SHARED", tokens["alice_viewer"], nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for host-b/SHARED detail, got %d", rec.Code)
	}

	// 6. Overview, Problems, History, Notifications, ContactDowntimes, ImpactGraph, ConfigContacts are scoped.
	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/overview", tokens["alice_viewer"], nil)
	var ov store.OverviewStats
	_ = json.Unmarshal(rec.Body.Bytes(), &ov)
	if ov.TotalHosts != 2 || ov.TotalServices != 3 || ov.RootProblems != 3 {
		t.Fatalf("unexpected scoped overview: %+v", ov)
	}

	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/problems", tokens["alice_viewer"], nil)
	var probs []store.ProblemSummary
	_ = json.Unmarshal(rec.Body.Bytes(), &probs)
	for _, p := range probs {
		if p.HostName == "host-b" && p.ServiceDesc != "SHARED" {
			t.Fatalf("out-of-scope problem leaked: %+v", p)
		}
	}

	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/history?type=state", tokens["alice_viewer"], nil)
	if strings.Contains(rec.Body.String(), "host-b") {
		t.Fatalf("out-of-scope state history leaked: %s", rec.Body.String())
	}

	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/history?type=notification", tokens["alice_viewer"], nil)
	if strings.Contains(rec.Body.String(), "host-b") {
		t.Fatalf("out-of-scope notification leaked: %s", rec.Body.String())
	}

	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/contact-downtimes", tokens["alice_viewer"], nil)
	if strings.Contains(rec.Body.String(), "bob") || !strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("contact downtimes not scoped properly: %s", rec.Body.String())
	}

	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/config/contacts", tokens["alice_viewer"], nil)
	if strings.Contains(rec.Body.String(), "bob") || !strings.Contains(rec.Body.String(), "alice") {
		t.Fatalf("config contacts not scoped properly: %s", rec.Body.String())
	}

	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/config/filter-values", tokens["alice_viewer"], nil)
	if want := `{"realms":["Europe","US"],"host_groups":["group-a"],"service_groups":[]}`; rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("filter values not scoped properly: %d %s, want %s", rec.Code, rec.Body.String(), want)
	}
	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/config/filter-values", tokens["op_global"], nil)
	if want := `{"realms":["Asia","Europe","US"],"host_groups":["group-a","group-b"],"service_groups":[]}`; strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("filter values: %d %s, want %s", rec.Code, rec.Body.String(), want)
	}

	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/impact-graph", tokens["alice_viewer"], nil)
	if strings.Contains(rec.Body.String(), `"host:host-b"`) {
		t.Fatalf("impact graph leaked out-of-scope host-b: %s", rec.Body.String())
	}
}

func TestContactScope_CommandsAndUserCRUD(t *testing.T) {
	srv, _, _, tokens := setupContactScopeTestServer(t)

	// In-scope command succeeds for alice_op.
	rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/force-check", tokens["alice_op"], map[string]any{
		"object_type": "host",
		"host_name":   "host-a",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on in-scope command, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Out-of-scope command returns 403.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/force-check", tokens["alice_op"], map[string]any{
		"object_type": "host",
		"host_name":   "host-b",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on out-of-scope command, got %d", rec.Code)
	}

	// Global command via /commands/raw returns 403 for contact-scoped user.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/raw", tokens["alice_op"], map[string]any{
		"command": "DISABLE_NOTIFICATIONS",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on global raw command, got %d", rec.Code)
	}

	// Passive check on out-of-scope service returns 403.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/passive", tokens["alice_op"], map[string]any{
		"host_name":    "host-b",
		"service_desc": "DB",
		"exit_code":    0,
		"output":       "spoofed",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on out-of-scope passive check, got %d", rec.Code)
	}

	// User CRUD & /me expose contact_name.
	rec = doAuthedJSON(t, srv, http.MethodGet, "/api/v1/auth/me", tokens["alice_op"], nil)
	if !strings.Contains(rec.Body.String(), `"contact_name":"alice"`) {
		t.Fatalf("expected /me to include contact_name=alice, got %s", rec.Body.String())
	}
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/users", tokens["admin"], map[string]any{
		"username":     "charlie",
		"password":     "strongpassword123",
		"role":         "viewer",
		"display_name": "Charlie",
		"contact_name": "alice",
	})
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"contact_name":"alice"`) {
		t.Fatalf("expected 201 with contact_name=alice, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestContactScope_LivestatusAuthUserAndSpoofBlocked(t *testing.T) {
	srv, _, _, tokens := setupContactScopeTestServer(t)

	// 1. Alice querying hosts sees only host-a and host-a-grp.
	rec := doAuthedJSON(t, srv, http.MethodPost, "/api/v1/livestatus", tokens["alice_viewer"], map[string]any{
		"query": "GET hosts\nColumns: name",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("livestatus status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "host-b") || !strings.Contains(rec.Body.String(), "host-a") {
		t.Fatalf("livestatus hosts not filtered by contact scope: %s", rec.Body.String())
	}

	// 2. Spoofing AuthUser: bob returns 403.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/livestatus", tokens["alice_viewer"], map[string]any{
		"query": "GET hosts\nColumns: name\nAuthUser: bob",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on spoofed AuthUser, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 3. Config tables served via optional providers.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/livestatus", tokens["admin"], map[string]any{
		"query": "GET contacts\nColumns: name",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "alice") || !strings.Contains(rec.Body.String(), "bob") {
		t.Fatalf("expected admin GET contacts to include alice & bob, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. Scoped operator COMMAND on out-of-scope host is rejected.
	rec = doAuthedJSON(t, srv, http.MethodPost, "/api/v1/livestatus", tokens["alice_op"], map[string]any{
		"query": "COMMAND [1700000000] SCHEDULE_FORCED_HOST_CHECK;host-b;1700000000",
	})
	if rec.Code < 400 {
		t.Fatalf("expected error on out-of-scope Livestatus COMMAND, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestContactScope_SSEFiltered(t *testing.T) {
	srv, _, br, tokens := setupContactScopeTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tokens["alice_viewer"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE connect failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReader(resp.Body)
	for range 4 { // the "connected" frame
		if _, err := reader.ReadString('\n'); err != nil {
			t.Fatalf("read initial SSE frame: %v", err)
		}
	}

	publish := func(kind domain.BrokType, data string) {
		br.Publish(domain.StreamEvent{Type: string(kind), Source: "sched", Timestamp: time.Now().UTC(), Data: json.RawMessage(data)})
	}
	publish(domain.BrokHostStatus, `{"name":"host-b","output":"hidden"}`)
	publish(domain.BrokServiceStatus, `{"host_name":"host-b","description":"DB","output":"hidden"}`)
	publish(domain.BrokContactDowntime, `{"contact_name":"bob","comment":"hidden"}`)
	publish("something_new", `{"host_name":"host-a","output":"hidden"}`) // nobody knows what it is about
	publish(domain.BrokDaemonStatus, `{"name":"poller-1"}`)
	publish(domain.BrokServiceStatus, `{"host_name":"host-b","description":"SHARED","output":"shared"}`)
	publish(domain.BrokContactDowntime, `{"contact_name":"alice","comment":"mine"}`)
	publish(domain.BrokHostStatus, `{"name":"host-a","output":"last"}`)

	var received strings.Builder
	for !strings.Contains(received.String(), "last") {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("%v; received %s", err, received.String())
		}
		received.WriteString(line)
	}
	for _, want := range []string{"poller-1", "shared", "mine"} {
		if !strings.Contains(received.String(), want) {
			t.Errorf("%q was not sent: %s", want, received.String())
		}
	}
	if strings.Contains(received.String(), "hidden") {
		t.Errorf("an event out of reach was sent: %s", received.String())
	}
}

// Every route that reads something must limit its answer to what the contact may see. The routes
// are read from the router, so that a new one is covered without thinking of it.
func TestContactScope_NoReadRouteLeaks(t *testing.T) {
	source, err := os.ReadFile("router.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`"GET (/[^"]*)"`).FindAllStringSubmatch(string(source), -1)
	if len(routes) < 40 {
		t.Fatalf("only %d routes found", len(routes))
	}
	srv, st, br, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()
	now := time.Now().UTC()
	const secret = "bob-only"
	for _, err := range []error{
		st.UpsertHostStatus(ctx, domain.HostStatus{Name: "host-b", Alias: secret, State: domain.HostDown, StateType: domain.StateHard, IsProblem: true, Output: secret, PerfdataRaw: "x=1", UpdatedAt: now}),
		st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "host-b", Description: "DB", DisplayName: secret, State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true, Output: secret, UpdatedAt: now}),
		st.UpsertDowntime(ctx, domain.Downtime{ID: "dt-b", ObjectType: domain.ObjectHost, HostName: "host-b", Author: "bob", Comment: secret, StartTime: now, EndTime: now.Add(time.Hour), Active: true}),
		st.UpsertComment(ctx, domain.Comment{ID: "c-b", ObjectType: domain.ObjectHost, HostName: "host-b", Author: "bob", Content: secret, CreatedAt: now}),
		st.UpsertAcknowledgement(ctx, domain.Acknowledgement{ID: "a-b", ObjectType: domain.ObjectHost, HostName: "host-b", Author: "bob", Comment: secret, Active: true, CreatedAt: now}),
		st.AppendStateHistory(ctx, domain.StateHistoryEntry{ObjectType: domain.ObjectService, HostName: "host-b", ServiceDesc: "DB", State: "CRITICAL", StateType: domain.StateHard, Output: secret, OccurredAt: now.Add(-time.Minute)}),
		st.AppendNotification(ctx, store.NotificationLogEntry{ObjectType: domain.ObjectHost, HostName: "host-b", ContactName: "bob", State: "DOWN", Output: secret, OccurredAt: now.Add(-time.Minute)}),
		st.UpsertContactDowntime(ctx, domain.ContactDowntime{ID: "cdt-c", ContactName: "bob", Comment: secret, StartTime: now, EndTime: now.Add(time.Hour), Active: true}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	br.objs["contacts"] = []domain.Contact{{Name: "alice", ContactGroups: []string{"team-a"}}, {Name: "bob", Alias: secret, Email: secret}}
	br.objs["contact_groups"] = []domain.ContactGroup{{Name: "team-a", Members: []string{"alice"}}, {Name: "team-b", Alias: secret, Members: []string{"bob"}}}
	br.objs["services"] = []domain.Service{{HostName: "host-a", Description: "HTTP"}, {HostName: "host-b", Description: "SHARED", Contacts: []string{"alice"}}, {HostName: "host-b", Description: "DB", Contacts: []string{"bob"}}}
	br.objs["host_groups"] = []domain.HostGroup{{Name: secret, Members: []string{"host-b"}}}
	br.objs["host_escalations"] = []domain.HostEscalation{{HostName: "host-b", Contacts: []string{secret}}}
	br.objs["service_dependencies"] = []domain.ServiceDependency{{HostName: "host-b", ServiceDescription: "DB", DependentHostName: "host-b", DependentServiceDescription: secret}}

	fill := strings.NewReplacer("{host}", "host-b", "{name}", "host-b", "{service}", "DB", "{description}", "DB", "{desc}", "DB", "{id}", "1", "{path...}", "x")
	tried := 0
	for _, route := range routes {
		path := fill.Replace(route[1])
		if strings.Contains(path, "{") {
			t.Errorf("the test does not know the parameters of %s", route[1])
		}
		if path == "/api/v1/stream" || strings.HasPrefix(path, "/api/v1/auth/oidc/") {
			continue // the stream has its own test, and signing in tells nothing
		}
		requests := []string{path}
		for _, cgi := range []*nagiosCGI{statusJSON, objectJSON, archiveJSON} {
			if strings.HasSuffix(path, cgi.name) {
				requests = nil
				for query := range cgi.queries {
					requests = append(requests, path+"?details=true&query="+query)
				}
			}
		}
		if path == "/api/v1/history" {
			requests = append(requests, path+"?type=notification", path+"?offset=0", path+"?type=notification&offset=0")
		}
		for _, request := range requests {
			for _, user := range []string{"alice_viewer", "alice_op"} {
				tried++
				req := httptest.NewRequest(http.MethodGet, request, nil)
				req.RemoteAddr = fmt.Sprintf("10.0.%d.%d:1000", tried/250, tried%250+1) // each caller has its own rate limit
				req.Header.Set("Authorization", "Bearer "+tokens[user])
				rec := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rec, req)
				if rec.Code == http.StatusTooManyRequests || rec.Code >= http.StatusInternalServerError {
					t.Errorf("GET %s was not tested: %d %s", request, rec.Code, rec.Body)
				}
				if body := rec.Body.String(); strings.Contains(body, secret) || strings.Contains(body, `"bob"`) {
					t.Errorf("GET %s shows %s what only bob may see: %s", request, user, body)
				}
			}
		}
	}
	// What the test looks for does exist.
	if rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts", tokens["admin"], nil); !strings.Contains(rec.Body.String(), secret) {
		t.Errorf("not even an administrator sees host-b: %s", rec.Body)
	}
	t.Logf("%d requests", tried)
}

func TestContactScope_CommandsByReference(t *testing.T) {
	srv, st, br, tokens := setupContactScopeTestServer(t)
	ctx := context.Background()
	now := time.Now().UTC()
	mine := domain.Comment{ID: "c-a", ObjectType: domain.ObjectHost, HostName: "host-a", Content: "mine", CreatedAt: now}
	other := domain.Comment{ID: "c-b", ObjectType: domain.ObjectHost, HostName: "host-b", Content: "other", CreatedAt: now}
	if err := errors.Join(st.UpsertComment(ctx, mine), st.UpsertComment(ctx, other)); err != nil {
		t.Fatal(err)
	}
	send := func(command string) int {
		return doAuthedJSON(t, srv, http.MethodPost, "/api/v1/commands/raw", tokens["alice_op"], map[string]any{"command": command}).Code
	}
	for command, want := range map[string]int{
		fmt.Sprintf("DEL_HOST_COMMENT;%d", mine.Number()):  http.StatusOK,
		fmt.Sprintf("DEL_HOST_COMMENT;%d", other.Number()): http.StatusForbidden,
		"DEL_HOST_COMMENT;424242":                          http.StatusForbidden,
		"DISABLE_HOSTGROUP_HOST_CHECKS;web":                http.StatusForbidden,
		"SCHEDULE_CONTACT_DOWNTIME;alice;1;2;alice;mine":   http.StatusOK,
		"SCHEDULE_CONTACT_DOWNTIME;bob;1;2;alice;theirs":   http.StatusForbidden,
		"NOT_A_COMMAND;host-a":                             http.StatusBadRequest,
	} {
		if got := send(command); got != want {
			t.Errorf("%s: %d, want %d", command, got, want)
		}
	}
	for id, want := range map[string]int{"cdt-a": http.StatusOK, "cdt-b": http.StatusForbidden} {
		if rec := doAuthedJSON(t, srv, http.MethodDelete, "/api/v1/commands/contact-downtime/"+id, tokens["alice_op"], nil); rec.Code != want {
			t.Errorf("cancel %s: %d %s, want %d", id, rec.Code, rec.Body, want)
		}
	}
	br.mu.Lock()
	defer br.mu.Unlock()
	for _, cmd := range br.cmds {
		if cmd.HostName == "host-b" || cmd.ContactName == "bob" {
			t.Errorf("sent %+v", cmd)
		}
	}
	if len(br.cmds) != 3 {
		t.Errorf("%d commands sent, want 3", len(br.cmds))
	}
}

type unreadableUsers struct{ store.Store }

func (unreadableUsers) GetUserByID(context.Context, int64) (*store.User, error) {
	return nil, errors.New("database is down")
}

// Not knowing whether a user is bound to a contact must not lift the restriction.
func TestContactScope_UnreadableUserSeesNothing(t *testing.T) {
	srv, _, _, tokens := setupContactScopeTestServer(t)
	srv.authStore = unreadableUsers{srv.store}
	rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts", tokens["alice_viewer"], nil)
	if rec.Code < 500 || strings.Contains(rec.Body.String(), "host-") {
		t.Errorf("hosts: %d %s", rec.Code, rec.Body)
	}
}

func TestScopeOfUnwrappedRouteIsEmpty(t *testing.T) {
	scope := scopeOf(httptest.NewRequest(http.MethodGet, "/", nil))
	if scope.Unrestricted() || scope.Hosts() == nil || scope.Services() == nil || scope.AllowsHost("host-a") {
		t.Errorf("a route without a scope sees %+v", scope)
	}
}

func TestHostDetail_KeepsTheHostsOwnChangesBesideThoseOfItsServices(t *testing.T) {
	srv, st, _, tokens := setupContactScopeTestServer(t)
	later := time.Now().UTC().Add(time.Second)
	for i := range 40 {
		_ = st.AppendStateHistory(context.Background(), domain.StateHistoryEntry{
			ObjectType: domain.ObjectService, HostName: "host-a", ServiceDesc: "HTTP", State: "CRITICAL",
			Output: "flap", OccurredAt: later.Add(time.Duration(i) * time.Second),
		})
	}
	rec := doAuthedJSON(t, srv, http.MethodGet, "/api/v1/hosts/host-a", tokens["admin"], nil)
	var detail struct {
		History     []domain.StateHistoryEntry `json:"history"`
		HostHistory []domain.StateHistoryEntry `json:"host_history"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	if len(detail.History) != 30 || detail.History[0].ServiceDesc != "HTTP" {
		t.Fatalf("history should list the 30 latest changes of the host and its services, got %+v", detail.History)
	}
	if len(detail.HostHistory) != 1 || detail.HostHistory[0].Output != "a" {
		t.Fatalf("host_history should hold the change of the host alone, got %+v", detail.HostHistory)
	}
}
