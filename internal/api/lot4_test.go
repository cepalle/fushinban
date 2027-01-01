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

	"github.com/cepalle/shinken-go/internal/config"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

type lot4ConfigBroker struct {
	stubEnterpriseBroker
}

func (b *lot4ConfigBroker) ListConfigFiles(context.Context) ([]domain.ConfigFileEntry, error) {
	out := make([]domain.ConfigFileEntry, 0, len(b.savedFiles))
	for p, c := range b.savedFiles {
		out = append(out, domain.ConfigFileEntry{Path: p, Size: int64(len(c)), SHA256: "sha-" + p})
	}
	return out, nil
}

func (b *lot4ConfigBroker) GetConfigFile(_ context.Context, path string) (*domain.ConfigFileEntry, error) {
	c, ok := b.savedFiles[path]
	if !ok {
		return nil, store.ErrNotFound
	}
	return &domain.ConfigFileEntry{Path: path, Content: c, SHA256: "sha-" + path}, nil
}

func TestLot4_FormRenderProvenanceDraftLifecycleAndBulkEdit(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	broker := &lot4ConfigBroker{}
	broker.savedFiles = map[string]string{
		"base.cfg": `
define timeperiod {
    timeperiod_name 24x7
    alias           24x7
    monday          00:00-24:00
}
define command {
    command_name    check_icmp
    command_line    builtin://check_icmp -H $HOSTADDRESS$
}
define contact {
    contact_name    web-lead
    alias           Web Lead
    email           web@example.com
}
define host {
    name                linux-base
    register            0
    check_command       check_icmp
    check_interval      60s
    max_check_attempts  3
    check_period        24x7
    notification_period 24x7
}
`,
		"team-web.cfg": `# Keep this comment
define host {
    use        linux-base
    host_name  web-01
    address    10.0.1.10
    contacts   web-lead
}
`,
	}

	srv := NewServer(Options{
		Broker:      broker,
		ConfigFiles: broker,
		Store:       st,
		JWTSecret:   "0123456789abcdef0123456789abcdef",
	})
	defer srv.Close()

	adminUser, _ := st.CreateUser(ctx, store.User{Username: "admin", Role: "admin", DisplayName: "Admin"})
	adminTok, _, _ := srv.Auth().IssueToken(adminUser)
	delUser, _ := st.CreateUser(ctx, store.User{Username: "weblead", Role: "operator", ContactName: "web-lead", CanManageConfig: true})
	delTok, _, _ := srv.Auth().IssueToken(delUser)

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
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Fetch schema & templates without reading raw files.
	w := doReq(http.MethodGet, "/api/v1/config/object-schema", adminTok, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "linux-base") {
		t.Fatalf("object-schema status=%d body=%s", w.Code, w.Body.String())
	}

	// 2. Render surgical block addition for web-02 using linux-base template.
	w = doReq(http.MethodPost, "/api/v1/config/render-block", delTok, map[string]any{
		"path":        "team-web.cfg",
		"action":      "upsert",
		"object_type": "host",
		"name":        "web-02",
		"directives": map[string]string{
			"use":       "linux-base",
			"host_name": "web-02",
			"address":   "10.0.1.20",
			"contacts":  "web-lead",
		},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("render-block status=%d body=%s", w.Code, w.Body.String())
	}
	var rendered struct {
		Content        string `json:"content"`
		ExpectedSHA256 string `json:"expected_sha256"`
		Diff           string `json:"diff"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &rendered)
	if !strings.Contains(rendered.Content, "# Keep this comment") || !strings.Contains(rendered.Content, "web-02") || rendered.Diff == "" {
		t.Fatalf("unexpected rendered block: %+v", rendered)
	}

	// 3. Stage as a ConfigDraft -> Validate -> Submit for review -> Admin Applies!
	w = doReq(http.MethodPost, "/api/v1/config/drafts", delTok, map[string]any{
		"title": "Add web-02 host",
		"changes": []map[string]any{{
			"path":            "team-web.cfg",
			"action":          "upsert",
			"content":         rendered.Content,
			"expected_sha256": rendered.ExpectedSHA256,
		}},
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("create draft status=%d body=%s", w.Code, w.Body.String())
	}
	var draft store.ConfigDraft
	_ = json.Unmarshal(w.Body.Bytes(), &draft)

	w = doReq(http.MethodPost, "/api/v1/config/drafts/"+draft.ID+"/validate", delTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("validate draft status=%d body=%s", w.Code, w.Body.String())
	}
	var valResp struct {
		Valid bool `json:"valid"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &valResp)
	if !valResp.Valid {
		t.Fatalf("expected valid draft, got %s", w.Body.String())
	}

	w = doReq(http.MethodPost, "/api/v1/config/drafts/"+draft.ID+"/submit", delTok, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "pending_review") {
		t.Fatalf("submit draft status=%d body=%s", w.Code, w.Body.String())
	}

	w = doReq(http.MethodPost, "/api/v1/config/drafts/"+draft.ID+"/apply", adminTok, map[string]string{"review_note": "LGTM"})
	if w.Code != http.StatusOK {
		t.Fatalf("apply draft status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(broker.savedFiles["team-web.cfg"], "web-02") {
		t.Fatalf("expected team-web.cfg updated with web-02, got:\n%s", broker.savedFiles["team-web.cfg"])
	}

	// 4. Provenance on newly added web-02 shows check_command inherited from linux-base!
	w = doReq(http.MethodGet, "/api/v1/config/provenance?type=host&name=web-02", adminTok, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("provenance status=%d body=%s", w.Code, w.Body.String())
	}
	var prov config.ObjectProvenance
	_ = json.Unmarshal(w.Body.Bytes(), &prov)
	foundInherited := false
	for _, f := range prov.Fields {
		if f.Key == "check_command" && f.SourceType == "template" && f.SourceName == "linux-base" {
			foundInherited = true
		}
	}
	if !foundInherited {
		t.Fatalf("expected check_command provenance from linux-base, got %+v", prov)
	}

	// 5. Bulk edit stages SLA target across web-01 and web-02 into a single draft!
	w = doReq(http.MethodPost, "/api/v1/config/drafts/bulk", adminTok, map[string]any{
		"title":       "Enable 99.9% SLA on web tier",
		"object_type": "host",
		"targets": []map[string]string{
			{"name": "web-01"},
			{"name": "web-02"},
		},
		"set_directives": map[string]string{"sla_target": "99.9"},
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("bulk draft status=%d body=%s", w.Code, w.Body.String())
	}
	var bulkDraft store.ConfigDraft
	_ = json.Unmarshal(w.Body.Bytes(), &bulkDraft)
	if len(bulkDraft.Changes) != 1 || strings.Count(bulkDraft.Changes[0].Content, "sla_target") != 2 {
		t.Fatalf("expected both hosts updated with sla_target in bulk draft, got %+v", bulkDraft)
	}
}
