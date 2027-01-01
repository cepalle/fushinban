// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/graph"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

type stubEnterpriseBroker struct {
	savedFiles map[string]string
	rules      []domain.DiscoveryRule
}

func (b *stubEnterpriseBroker) SendCommand(context.Context, domain.ExternalCommand) error {
	return nil
}
func (b *stubEnterpriseBroker) SubmitPassive(context.Context, rpc.PassiveCheckRequest) error {
	return nil
}
func (b *stubEnterpriseBroker) GetTopology(context.Context) (rpc.TopologySnapshot, error) {
	return rpc.TopologySnapshot{}, nil
}
func (b *stubEnterpriseBroker) GetEdges(context.Context) ([]graph.Edge, error) { return nil, nil }
func (b *stubEnterpriseBroker) GetConfigObjects(context.Context) (map[string]any, error) {
	return map[string]any{
		"hash": "abc",
		"contacts": []map[string]any{
			{"name": "web-lead"},
			{"name": "db-team"},
		},
		"hosts": []map[string]any{
			{"name": "web-01", "contacts": []string{"web-lead"}, "sla_target": 99.9},
			{"name": "db-01", "contacts": []string{"db-team"}, "sla_target": 99.5},
		},
		"services": []map[string]any{
			{"host_name": "web-01", "description": "HTTP", "contacts": []string{"web-lead"}},
			{"host_name": "db-01", "description": "Postgres", "contacts": []string{"db-team"}},
		},
	}, nil
}
func (b *stubEnterpriseBroker) ConfigObjectsJSON(ctx context.Context) ([]byte, error) {
	objects, err := b.GetConfigObjects(ctx)
	if err != nil {
		return nil, err
	}
	return json.Marshal(objects)
}
func (b *stubEnterpriseBroker) TriggerReload(context.Context) (rpc.ReloadResponse, error) {
	return rpc.ReloadResponse{OK: true}, nil
}
func (b *stubEnterpriseBroker) Subscribe() (<-chan domain.StreamEvent, func()) {
	ch := make(chan domain.StreamEvent)
	return ch, func() { close(ch) }
}

func (b *stubEnterpriseBroker) GetDiscoveryRules(context.Context) ([]domain.DiscoveryRule, error) {
	return b.rules, nil
}

func (b *stubEnterpriseBroker) ListConfigFiles(context.Context) ([]domain.ConfigFileEntry, error) {
	return []domain.ConfigFileEntry{
		{Path: "shinken.cfg", Size: 120, SHA256: "aaa"},
		{Path: "team-web.cfg", Size: 200, SHA256: "bbb"},
	}, nil
}

func (b *stubEnterpriseBroker) GetConfigFile(_ context.Context, path string) (*domain.ConfigFileEntry, error) {
	content, ok := b.savedFiles[path]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &domain.ConfigFileEntry{Path: path, Content: content, SHA256: "bbb"}, nil
}

func (b *stubEnterpriseBroker) SaveConfigFile(_ context.Context, req rpc.SaveConfigFileRequest) (rpc.SaveConfigFileResponse, error) {
	if b.savedFiles == nil {
		b.savedFiles = make(map[string]string)
	}
	prev := b.savedFiles[req.Path]
	b.savedFiles[req.Path] = req.Content
	return rpc.SaveConfigFileResponse{OK: true, Path: req.Path, PreviousContent: prev, SHA256: "ccc"}, nil
}

func (b *stubEnterpriseBroker) SaveConfigFiles(ctx context.Context, req rpc.SaveConfigFilesRequest) (rpc.SaveConfigFilesResponse, error) {
	return saveEach(ctx, b, req)
}

func (b *stubEnterpriseBroker) DeleteConfigFile(context.Context, string) error {
	return nil
}

func TestEnterpriseEndpoints(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", Realm: "eu-west", HostGroups: []string{"web"},
		State: domain.HostUp, StateType: domain.StateHard, BusinessImpact: 4, EffectiveBusinessImpact: 4,
		LastStateChange: ptrTime(now.Add(-2 * time.Hour)),
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "db-01", Realm: "us-east", HostGroups: []string{"db"},
		State: domain.HostDown, StateType: domain.StateHard, IsProblem: true,
		BusinessImpact: 5, EffectiveBusinessImpact: 5, Output: "Connection refused",
		LastStateChange: ptrTime(now.Add(-30 * time.Minute)),
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "web-01", Description: "HTTP", Realm: "eu-west", ServiceGroups: []string{"frontend"},
		State: domain.ServiceOK, StateType: domain.StateHard, BusinessImpact: 3, EffectiveBusinessImpact: 3,
		LastStateChange: ptrTime(now.Add(-2 * time.Hour)),
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "db-01", Description: "Postgres", Realm: "us-east", ServiceGroups: []string{"storage"},
		State: domain.ServiceCritical, StateType: domain.StateHard, IsProblem: true,
		BusinessImpact: 5, EffectiveBusinessImpact: 5, Output: "pg down",
		LastStateChange: ptrTime(now.Add(-30 * time.Minute)),
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType: domain.ObjectService, HostName: "db-01", ServiceDesc: "Postgres",
		State: "CRITICAL", StateType: domain.StateHard, Attempt: 3, Output: "pg down",
		OccurredAt: now.Add(-30 * time.Minute),
	})

	broker := &stubEnterpriseBroker{
		savedFiles: map[string]string{
			"shinken.cfg":  "cfg_dir=objects\n",
			"team-web.cfg": "define host {\n host_name web-01\n contacts web-lead\n}\n",
		},
		rules: []domain.DiscoveryRule{
			{Name: "web-rule", MatchesPorts: []int{443}, HostTemplate: "linux-web", AddHostGroups: []string{"web"}, AddServices: []string{"HTTPS"}},
		},
	}

	srv := NewServer(Options{
		Broker:      broker,
		ConfigFiles: broker,
		Store:       st,
		JWTSecret:   "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()
	handler := srv.Handler()

	adminUser, _ := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin", DisplayName: "Admin"})
	adminTok, _, err := srv.Auth().IssueToken(adminUser)
	if err != nil {
		t.Fatal(err)
	}
	delegatedUser, _ := st.CreateUser(ctx, store.User{
		Username: "weblead", Role: "operator", DisplayName: "Web Lead",
		ContactName: "web-lead", CanManageConfig: true,
	})
	delegatedTok, _, err := srv.Auth().IssueToken(delegatedUser)
	if err != nil {
		t.Fatal(err)
	}

	doReq := func(method, path, token string, body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// 1. SLA Compliance
	w := doReq(http.MethodGet, "/api/v1/reports/sla-compliance?from=2h&target_pct=99.0", adminTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("sla-compliance status=%d body=%s", w.Code, w.Body.String())
	}
	var slaResp struct {
		Summary struct {
			Total    int `json:"total"`
			Breached int `json:"breached"`
		} `json:"summary"`
		Alerts []any `json:"alerts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &slaResp); err != nil {
		t.Fatal(err)
	}
	if slaResp.Summary.Total < 4 || slaResp.Summary.Breached < 1 || len(slaResp.Alerts) < 1 {
		t.Fatalf("unexpected sla-compliance response: %+v", slaResp)
	}

	// 2. Saved/Shared Views (Portals)
	w = doReq(http.MethodPost, "/api/v1/views", adminTok, map[string]any{
		"name": "Core Platform Portal", "kind": "portal", "team": "platform", "shared": true,
		"filters": map[string]any{"realm": "eu-west"},
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("create view status=%d body=%s", w.Code, w.Body.String())
	}
	var createdView store.SavedView
	_ = json.Unmarshal(w.Body.Bytes(), &createdView)

	w = doReq(http.MethodGet, "/api/v1/views", delegatedTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list shared views status=%d", w.Code)
	}
	// Non-owner cannot delete admin's shared view.
	w = doReq(http.MethodDelete, "/api/v1/views/"+createdView.ID, delegatedTok, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 deleting other user's view, got %d", w.Code)
	}

	// 3. Service Weather
	w = doReq(http.MethodGet, "/api/v1/weather?group_by=realm", adminTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("weather status=%d body=%s", w.Code, w.Body.String())
	}
	var weatherResp struct {
		Tiles []WeatherTile `json:"tiles"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &weatherResp)
	if len(weatherResp.Tiles) != 2 || weatherResp.Tiles[0].Weather != "storm" || weatherResp.Tiles[1].Weather != "sun" {
		t.Fatalf("unexpected weather tiles: %+v", weatherResp.Tiles)
	}

	// 4. Event Console
	w = doReq(http.MethodGet, "/api/v1/events?kind=problem", adminTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("events status=%d body=%s", w.Code, w.Body.String())
	}
	var evResp struct {
		Total  int            `json:"total"`
		Events []ConsoleEvent `json:"events"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &evResp)
	if evResp.Total != 2 {
		t.Fatalf("expected 2 problem events, got %d (%s)", evResp.Total, w.Body.String())
	}

	// 5. Business Rule Preview
	w = doReq(http.MethodPost, "/api/v1/bp-rules/preview", adminTok, map[string]any{
		"host_name": "biz", "service_description": "Checkout",
		"expression": "(web-01,HTTP | db-01,Postgres)", "business_impact": 5,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("bp-rule preview status=%d body=%s", w.Code, w.Body.String())
	}
	var bpResp struct {
		State        string `json:"state"`
		GeneratedCfg string `json:"generated_cfg"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &bpResp)
	if bpResp.State != "OK" || bpResp.GeneratedCfg == "" {
		t.Fatalf("unexpected bp preview: %+v", bpResp)
	}

	// 6. Discovery Rules & Inventory Analyze
	w = doReq(http.MethodGet, "/api/v1/discovery/rules", adminTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("discovery rules status=%d body=%s", w.Code, w.Body.String())
	}
	w = doReq(http.MethodPost, "/api/v1/discovery/analyze", adminTok, map[string]any{
		"assets": []map[string]any{
			{"host_name": "edge-01", "address": "10.1.0.5", "open_ports": []int{443}},
		},
		"omit_defaults": true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("discovery analyze status=%d body=%s", w.Code, w.Body.String())
	}

	// 7. Delegated Config Editing (D2 & D3)
	// Global file denied.
	w = doReq(http.MethodGet, "/api/v1/config/file?path=shinken.cfg", delegatedTok, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 reading shinken.cfg as delegated user, got %d", w.Code)
	}
	// D3: secret file not in old filename blocklist denied!
	broker.savedFiles["objects/passwords.cfg"] = "$USER9$=hunter2\n"
	w = doReq(http.MethodGet, "/api/v1/config/file?path=objects/passwords.cfg", delegatedTok, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("D3 expected 403 reading objects/passwords.cfg as delegated user, got %d", w.Code)
	}
	// D2: hijacking another team's host db-01 by adding contacts=web-lead denied!
	w = doReq(http.MethodPut, "/api/v1/config/file", delegatedTok, map[string]any{
		"path":    "team-web.cfg",
		"content": "define host {\n host_name db-01\n contacts web-lead\n}\n",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("D2 expected 403 hijacking db-01, got %d body=%s", w.Code, w.Body.String())
	}
	// D2: template override denied!
	w = doReq(http.MethodPut, "/api/v1/config/file", delegatedTok, map[string]any{
		"path":    "team-web.cfg",
		"content": "define host {\n name generic-host\n register 0\n contacts web-lead\n}\n",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("D2 expected 403 overriding template, got %d body=%s", w.Code, w.Body.String())
	}
	// D2: event_handler denied!
	w = doReq(http.MethodPut, "/api/v1/config/file", delegatedTok, map[string]any{
		"path":    "team-web.cfg",
		"content": "define host {\n host_name web-02\n contacts web-lead\n event_handler any_cmd\n}\n",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("D2 expected 403 setting event_handler, got %d body=%s", w.Code, w.Body.String())
	}
	// Editing a host outside contact scope denied.
	w = doReq(http.MethodPut, "/api/v1/config/file", delegatedTok, map[string]any{
		"path":    "team-web.cfg",
		"content": "define host {\n host_name rogue-01\n contacts other-team\n}\n",
	})
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 writing out-of-scope host, got %d body=%s", w.Code, w.Body.String())
	}
	// Editing a host inside contact scope allowed.
	w = doReq(http.MethodPut, "/api/v1/config/file", delegatedTok, map[string]any{
		"path":    "team-web.cfg",
		"content": "define host {\n host_name web-01\n contacts web-lead\n}\ndefine host {\n host_name web-02\n contacts web-lead\n}\n",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 writing in-scope host, got %d body=%s", w.Code, w.Body.String())
	}

	// The content of files of others must not come back from any endpoint of the editor.
	const secret = "s3cr3t-of-db"
	broker.savedFiles["shinken.cfg"] = "define host {\n host_name db-01\n contacts db-team\n _PASSWORD " + secret + "\n}\n" +
		"define command {\n command_name c\n command_line x " + secret + "\n}\n" +
		"define host {\n name tpl\n register 0\n _PASSWORD " + secret + "\n}\n"
	broker.savedFiles["team-web.cfg"] = "define host {\n use tpl\n host_name web-01\n contacts web-lead\n}\n"
	w = doReq(http.MethodPost, "/api/v1/config/drafts", delegatedTok, map[string]any{
		"title": "peek", "changes": []map[string]any{{"path": "shinken.cfg", "action": "delete"}},
	})
	var peek store.ConfigDraft
	if err := json.Unmarshal(w.Body.Bytes(), &peek); err != nil || peek.ID == "" {
		t.Fatalf("create draft: %d %s", w.Code, w.Body.String())
	}
	for name, tc := range map[string]struct {
		method, path string
		body         any
		want         int
	}{
		"render":     {http.MethodPost, "/api/v1/config/render-block", map[string]any{"path": "shinken.cfg", "object_type": "host", "name": "x", "directives": map[string]string{"host_name": "x"}}, http.StatusForbidden},
		"bulk":       {http.MethodPost, "/api/v1/config/drafts/bulk", map[string]any{"object_type": "host", "targets": []map[string]any{{"name": "db-01"}}, "set_directives": map[string]string{"alias": "x"}}, http.StatusForbidden},
		"validate":   {http.MethodPost, "/api/v1/config/drafts/" + peek.ID + "/validate", nil, http.StatusOK},
		"apply":      {http.MethodPost, "/api/v1/config/drafts/" + peek.ID + "/apply", nil, http.StatusUnprocessableEntity},
		"command":    {http.MethodGet, "/api/v1/config/provenance?type=command&name=c", nil, http.StatusForbidden},
		"template":   {http.MethodGet, "/api/v1/config/provenance?type=service&name=tpl", nil, http.StatusForbidden},
		"other host": {http.MethodGet, "/api/v1/config/provenance?type=host&name=db-01", nil, http.StatusForbidden},
		"own host":   {http.MethodGet, "/api/v1/config/provenance?type=host&name=web-01", nil, http.StatusOK},
	} {
		w = doReq(tc.method, tc.path, delegatedTok, tc.body)
		if w.Code != tc.want || strings.Contains(w.Body.String(), secret) {
			t.Errorf("%s: got %d, want %d without the secret: %s", name, w.Code, tc.want, w.Body.String())
		}
	}
	// Bringing a deleted file back is a write of its content, not of the empty one of the revision.
	if _, err := st.SaveConfigRevision(ctx, domain.ConfigRevision{
		Path: "gone.cfg", PreviousContent: "define host {\n host_name db-01\n contacts db-team\n}\n", Author: "admin",
	}); err != nil {
		t.Fatal(err)
	}
	revs, err := st.ListConfigRevisions(ctx, "gone.cfg", 1)
	if err != nil || len(revs) != 1 {
		t.Fatalf("%d revisions, %v", len(revs), err)
	}
	rollback := fmt.Sprintf("/api/v1/config/revisions/%d/rollback", revs[0].ID)
	if w = doReq(http.MethodPost, rollback, delegatedTok, nil); w.Code != http.StatusForbidden || broker.savedFiles["gone.cfg"] != "" {
		t.Errorf("a delegated user brought back the file of another team: %d %s", w.Code, w.Body.String())
	}
	if w = doReq(http.MethodPost, rollback, adminTok, nil); w.Code != http.StatusOK || !strings.Contains(broker.savedFiles["gone.cfg"], "db-01") {
		t.Errorf("an administrator cannot bring a deleted file back: %d %s", w.Code, w.Body.String())
	}
	// A draft that changes after it was submitted has to be submitted again.
	doReq(http.MethodPost, "/api/v1/config/drafts/"+peek.ID+"/submit", delegatedTok, nil)
	w = doReq(http.MethodPut, "/api/v1/config/drafts/"+peek.ID, delegatedTok, map[string]any{"changes": []map[string]any{}})
	if err := json.Unmarshal(w.Body.Bytes(), &peek); err != nil || peek.Status != "draft" {
		t.Errorf("a submitted draft that changes must go back to draft, got %q (%d)", peek.Status, w.Code)
	}

	// Clean up saved view as admin.
	w = doReq(http.MethodDelete, "/api/v1/views/"+createdView.ID, adminTok, nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("expected 204 deleting view as admin, got %d", w.Code)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
