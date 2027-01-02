// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/collectors"
	"github.com/cepalle/fushinban/internal/config"
	"github.com/cepalle/fushinban/internal/discovery"
	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/fsm"
	"github.com/cepalle/fushinban/internal/livestatus"
	"github.com/cepalle/fushinban/internal/migration"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/sla"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/memory"
)

func loadOpenAPISpec(t *testing.T) map[string]any {
	t.Helper()
	specPath := filepath.Join("..", "..", "api", "openapi.yaml")
	raw, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("read %s: %v", specPath, err)
	}
	doc, err := parseYAMLDocument(string(raw))
	if err != nil {
		t.Fatalf("parse %s: %v", specPath, err)
	}
	return doc
}

func TestOpenAPI_ParsesAndValidatesOpenAPI31(t *testing.T) {
	doc := loadOpenAPISpec(t)

	if got, _ := doc["openapi"].(string); got != "3.1.0" {
		t.Fatalf("expected openapi: 3.1.0, got %q", got)
	}

	info, ok := doc["info"].(map[string]any)
	if !ok {
		t.Fatal("missing top-level info object")
	}
	if s, _ := info["title"].(string); strings.TrimSpace(s) == "" {
		t.Fatal("info.title must be non-empty")
	}
	if s, _ := info["version"].(string); strings.TrimSpace(s) == "" {
		t.Fatal("info.version must be non-empty")
	}

	components, ok := doc["components"].(map[string]any)
	if !ok {
		t.Fatal("missing top-level components object")
	}

	// Verify required security schemes.
	secSchemes, ok := components["securitySchemes"].(map[string]any)
	if !ok {
		t.Fatal("missing components.securitySchemes")
	}
	for _, wantScheme := range []string{"bearerAuth", "sessionCookie", "streamTicket", "metricsToken"} {
		if _, exists := secSchemes[wantScheme]; !exists {
			t.Fatalf("missing security scheme %q", wantScheme)
		}
	}
	if sc, _ := secSchemes["sessionCookie"].(map[string]any); sc["name"] != SessionCookieName || sc["in"] != "cookie" {
		t.Fatalf("sessionCookie scheme mismatch: %#v", sc)
	}
	if ba, _ := secSchemes["bearerAuth"].(map[string]any); ba["type"] != "http" || ba["scheme"] != "bearer" {
		t.Fatalf("bearerAuth scheme mismatch: %#v", ba)
	}

	// Validate every $ref and security scheme reference recursively across the entire document.
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch node := v.(type) {
		case map[string]any:
			if refRaw, hasRef := node["$ref"]; hasRef {
				ref, ok := refRaw.(string)
				if !ok || !strings.HasPrefix(ref, "#/components/") {
					t.Errorf("%s: invalid $ref %#v", path, refRaw)
				} else {
					parts := strings.Split(strings.TrimPrefix(ref, "#/components/"), "/")
					if len(parts) != 2 {
						t.Errorf("%s: unsupported $ref path %q", path, ref)
					} else {
						sec, _ := components[parts[0]].(map[string]any)
						if sec == nil || sec[parts[1]] == nil {
							t.Errorf("%s: unresolved $ref %q", path, ref)
						}
					}
				}
			}
			if secRaw, hasSec := node["security"]; hasSec {
				if arr, ok := secRaw.([]any); ok {
					for i, item := range arr {
						req, ok := item.(map[string]any)
						if !ok {
							t.Errorf("%s.security[%d]: expected map, got %T", path, i, item)
							continue
						}
						for schemeName := range req {
							if _, exists := secSchemes[schemeName]; !exists {
								t.Errorf("%s.security[%d]: unknown security scheme %q", path, i, schemeName)
							}
						}
					}
				}
			}
			for k, child := range node {
				walk(path+"."+k, child)
			}
		case []any:
			for i, item := range node {
				walk(fmt.Sprintf("%s[%d]", path, i), item)
			}
		}
	}
	walk("$", doc)
}

func TestOpenAPI_CoversAllRouterEndpoints(t *testing.T) {
	doc := loadOpenAPISpec(t)

	// Extract every route registered in router.go via Go AST parsing.
	routerRoutes := extractRouterEndpoints(t, "router.go")
	if len(routerRoutes) == 0 {
		t.Fatal("failed to extract any routes from router.go")
	}

	pathsObj, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatal("missing top-level paths object in openapi.yaml")
	}

	httpMethods := map[string]bool{
		"get": true, "post": true, "put": true, "patch": true, "delete": true, "head": true, "options": true,
	}

	declaredTags := make(map[string]bool)
	if rawTags, ok := doc["tags"].([]any); ok {
		for _, item := range rawTags {
			if tm, ok := item.(map[string]any); ok {
				if name, _ := tm["name"].(string); name != "" {
					declaredTags[name] = true
				}
			}
		}
	}

	specRoutes := make(map[string]map[string]any)
	opIDs := make(map[string]string)

	for pathStr, rawItem := range pathsObj {
		pathItem, ok := rawItem.(map[string]any)
		if !ok {
			t.Fatalf("path %q must be a mapping", pathStr)
		}
		for method, rawOp := range pathItem {
			mLower := strings.ToLower(method)
			if !httpMethods[mLower] {
				continue
			}
			op, ok := rawOp.(map[string]any)
			if !ok {
				t.Fatalf("%s %s operation must be a mapping", strings.ToUpper(mLower), pathStr)
			}
			key := strings.ToUpper(mLower) + " " + pathStr
			specRoutes[key] = op

			if summary, _ := op["summary"].(string); strings.TrimSpace(summary) == "" {
				t.Errorf("%s: missing summary", key)
			}
			opID, _ := op["operationId"].(string)
			if strings.TrimSpace(opID) == "" {
				t.Errorf("%s: missing operationId", key)
			} else if prev, dup := opIDs[opID]; dup {
				t.Errorf("duplicate operationId %q used by both %s and %s", opID, prev, key)
			} else {
				opIDs[opID] = key
			}
			if tags, _ := op["tags"].([]any); len(tags) == 0 {
				t.Errorf("%s: missing tags", key)
			} else {
				for _, tag := range tags {
					if name, _ := tag.(string); !declaredTags[name] {
						t.Errorf("%s: tag %q is not declared in top-level tags", key, name)
					}
				}
			}
			if resps, _ := op["responses"].(map[string]any); len(resps) == 0 {
				t.Errorf("%s: missing responses", key)
			}
		}
	}

	// Bidirectional route parity: router.go <-> api/openapi.yaml.
	var missingFromSpec []string
	for route := range routerRoutes {
		if _, exists := specRoutes[route]; !exists {
			missingFromSpec = append(missingFromSpec, route)
		}
	}
	sort.Strings(missingFromSpec)
	if len(missingFromSpec) > 0 {
		t.Errorf("routes registered in router.go but missing from api/openapi.yaml:\n  %s", strings.Join(missingFromSpec, "\n  "))
	}

	var extraInSpec []string
	for route := range specRoutes {
		if !routerRoutes[route] {
			extraInSpec = append(extraInSpec, route)
		}
	}
	sort.Strings(extraInSpec)
	if len(extraInSpec) > 0 {
		t.Errorf("routes documented in api/openapi.yaml but not registered in router.go:\n  %s", strings.Join(extraInSpec, "\n  "))
	}

	// Verify critical query/header parameters on key endpoints.
	components := doc["components"].(map[string]any)
	paramComponents := components["parameters"].(map[string]any)

	resolveOpParams := func(route string) map[string]string {
		op := specRoutes[route]
		if op == nil {
			return nil
		}
		out := make(map[string]string)
		rawParams, _ := op["parameters"].([]any)
		for _, p := range rawParams {
			pm, _ := p.(map[string]any)
			if pm == nil {
				continue
			}
			if ref, ok := pm["$ref"].(string); ok {
				name := strings.TrimPrefix(ref, "#/components/parameters/")
				pm, _ = paramComponents[name].(map[string]any)
			}
			if pm != nil {
				name, _ := pm["name"].(string)
				in, _ := pm["in"].(string)
				if name != "" {
					out[name] = in
				}
			}
		}
		return out
	}

	for _, paginatedRoute := range []string{"GET /api/v1/hosts", "GET /api/v1/services", "GET /api/v1/problems"} {
		params := resolveOpParams(paginatedRoute)
		for _, want := range []string{"limit", "cursor", "envelope"} {
			if params[want] != "query" {
				t.Errorf("%s: missing query parameter %q", paginatedRoute, want)
			}
		}
	}

	facetParams := []string{"flapping", "in_downtime", "acknowledged", "state_type", "checks_disabled", "notifications_disabled"}
	for _, route := range []string{"GET /api/v1/hosts", "GET /api/v1/hosts/export.csv", "GET /api/v1/services", "GET /api/v1/services/export.csv"} {
		params := resolveOpParams(route)
		for _, want := range facetParams {
			if params[want] != "query" {
				t.Errorf("%s: missing facet query parameter %q", route, want)
			}
		}
	}
	for _, svcRoute := range []string{"GET /api/v1/services", "GET /api/v1/services/export.csv"} {
		params := resolveOpParams(svcRoute)
		if params["hostgroup"] != "query" {
			t.Errorf("%s: missing query parameter %q", svcRoute, "hostgroup")
		}
	}

	impactParams := resolveOpParams("GET /api/v1/impact-graph")
	for _, want := range []string{"root", "radius", "max_nodes"} {
		if impactParams[want] != "query" {
			t.Errorf("GET /api/v1/impact-graph: missing query parameter %q", want)
		}
	}

	saveCfgParams := resolveOpParams("PUT /api/v1/config/file")
	if saveCfgParams["If-Match"] != "header" {
		t.Errorf("PUT /api/v1/config/file: missing header parameter If-Match")
	}

	streamParams := resolveOpParams("GET /api/v1/stream")
	if streamParams["Last-Event-ID"] != "header" || streamParams["ticket"] != "query" || streamParams["include_perfdata"] != "query" {
		t.Errorf("GET /api/v1/stream: missing expected stream params, got %v", streamParams)
	}
}

func TestOpenAPI_SchemasMatchGoStructJSONTags(t *testing.T) {
	doc := loadOpenAPISpec(t)
	components := doc["components"].(map[string]any)
	schemas, ok := components["schemas"].(map[string]any)
	if !ok {
		t.Fatal("missing components.schemas")
	}

	assertSchemaMatchesStruct := func(schemaName string, sample any) {
		t.Helper()
		rawSchema, exists := schemas[schemaName]
		if !exists {
			t.Errorf("missing component schema %q", schemaName)
			return
		}
		schemaObj, ok := rawSchema.(map[string]any)
		if !ok {
			t.Errorf("schema %q is not an object", schemaName)
			return
		}
		props, ok := schemaObj["properties"].(map[string]any)
		if !ok {
			t.Errorf("schema %q missing properties", schemaName)
			return
		}

		goFields := structJSONFields(reflect.TypeOf(sample))
		for field := range goFields {
			if _, ok := props[field]; !ok {
				t.Errorf("schema %q missing Go struct JSON field %q", schemaName, field)
			}
		}
		for prop := range props {
			if !goFields[prop] {
				t.Errorf("schema %q has extra property %q not present on Go struct %T", schemaName, prop, sample)
			}
		}
	}

	assertSchemaMatchesStruct("HostStatus", domain.HostStatus{})
	assertSchemaMatchesStruct("ExploreAddress", ExploreAddress{})
	assertSchemaMatchesStruct("ExploreObject", ExploreObject{})
	assertSchemaMatchesStruct("ExploreNode", ExploreNode{})
	assertSchemaMatchesStruct("ExploreResponse", ExploreResponse{})
	assertSchemaMatchesStruct("ProblemCommon", ProblemCommon{})
	assertSchemaMatchesStruct("ProblemGroup", ProblemGroup{})
	assertSchemaMatchesStruct("ProblemCommandRequest", ProblemCommandRequest{})
	assertSchemaMatchesStruct("ProblemCommandResponse", ProblemCommandResponse{})
	assertSchemaMatchesStruct("BulkCommandTarget", BulkCommandTarget{})
	assertSchemaMatchesStruct("BulkCommandRequest", BulkCommandRequest{})
	assertSchemaMatchesStruct("BulkCommandResult", BulkCommandResult{})
	assertSchemaMatchesStruct("BulkCommandResponse", BulkCommandResponse{})
	assertSchemaMatchesStruct("ProblemGroupsResponse", ProblemGroupsResponse{})
	assertSchemaMatchesStruct("Diagnosis", Diagnosis{})
	assertSchemaMatchesStruct("DiagnosisTarget", DiagnosisTarget{})
	assertSchemaMatchesStruct("DiagnosisFinding", DiagnosisFinding{})
	assertSchemaMatchesStruct("DiagnosisMeasure", DiagnosisMeasure{})
	assertSchemaMatchesStruct("DiagnosisObjects", DiagnosisObjects{})
	assertSchemaMatchesStruct("DiagnosisSimilar", DiagnosisSimilar{})
	assertSchemaMatchesStruct("DiagnosisEvent", DiagnosisEvent{})
	assertSchemaMatchesStruct("ServiceStatus", domain.ServiceStatus{})
	assertSchemaMatchesStruct("PerfMetric", domain.PerfMetric{})
	assertSchemaMatchesStruct("PerfdataPoint", domain.PerfdataPoint{})
	assertSchemaMatchesStruct("OverviewStats", store.OverviewStats{})
	assertSchemaMatchesStruct("ProblemSummary", store.ProblemSummary{})
	assertSchemaMatchesStruct("ProblemDetails", ProblemDetails{})
	assertSchemaMatchesStruct("ValidationIssue", config.ValidationIssue{})
	assertSchemaMatchesStruct("ValidationResult", config.ValidationResult{})
	assertSchemaMatchesStruct("ConfigFileEntry", domain.ConfigFileEntry{})
	assertSchemaMatchesStruct("ConfigRevision", domain.ConfigRevision{})
	assertSchemaMatchesStruct("User", store.User{})
	assertSchemaMatchesStruct("StreamEvent", domain.StreamEvent{})
	assertSchemaMatchesStruct("EffectiveRetentionPolicy", domain.EffectiveRetentionPolicy{})
	assertSchemaMatchesStruct("RetentionStats", domain.RetentionStats{})
	assertSchemaMatchesStruct("BPRuleDependency", bpRuleDepDTO{})
	assertSchemaMatchesStruct("BPRulePreview", bpRulePreviewResponse{})
	assertSchemaMatchesStruct("DiscoveryRun", domain.DiscoveryRun{})
	assertSchemaMatchesStruct("DiscoveryHostResult", domain.DiscoveryHostResult{})
	assertSchemaMatchesStruct("PackManifest", domain.PackManifest{})
	assertSchemaMatchesStruct("Downtime", domain.Downtime{})
	assertSchemaMatchesStruct("ContactDowntime", domain.ContactDowntime{})
	assertSchemaMatchesStruct("RecurringDowntime", domain.RecurringDowntime{})
	assertSchemaMatchesStruct("GroupDowntimeRequest", GroupDowntimeRequest{})
	assertSchemaMatchesStruct("GroupDowntimeResponse", GroupDowntimeResponse{})
	assertSchemaMatchesStruct("RecurringDowntimeRequest", RecurringDowntimeRequest{})
	assertSchemaMatchesStruct("RecurringDowntimePreviewRequest", RecurringDowntimePreviewRequest{})
	assertSchemaMatchesStruct("RecurringDowntimeOccurrence", RecurringDowntimeOccurrence{})
	assertSchemaMatchesStruct("RecurringDowntimePreviewResponse", RecurringDowntimePreviewResponse{})
	assertSchemaMatchesStruct("Acknowledgement", domain.Acknowledgement{})
	assertSchemaMatchesStruct("Comment", domain.Comment{})
	assertSchemaMatchesStruct("StateHistoryEntry", domain.StateHistoryEntry{})
	assertSchemaMatchesStruct("NotificationLogEntry", domain.NotificationLogEntry{})
	assertSchemaMatchesStruct("AuditEntry", domain.AuditEntry{})
	assertSchemaMatchesStruct("TopologySnapshot", rpc.TopologySnapshot{})
	assertSchemaMatchesStruct("ReloadResponse", rpc.ReloadResponse{})
	assertSchemaMatchesStruct("PassiveCheckRequest", rpc.PassiveCheckRequest{})
	assertSchemaMatchesStruct("AvailabilityReport", AvailabilityReport{})
	assertSchemaMatchesStruct("AvailabilityEntry", sla.Availability{})
	assertSchemaMatchesStruct("AlertSummaryReport", AlertSummaryReport{})
	assertSchemaMatchesStruct("AlertSummaryEntry", sla.AlertCount{})
	assertSchemaMatchesStruct("HistogramReport", HistogramReport{})
	assertSchemaMatchesStruct("HistogramBucket", sla.Bucket{})
	assertSchemaMatchesStruct("LivestatusResult", livestatus.Result{})
	assertSchemaMatchesStruct("MigrationReport", migration.MigrationReport{})
	assertSchemaMatchesStruct("MigrationItem", migration.MigrationItem{})
	assertSchemaMatchesStruct("MigratedFile", migration.MigratedFile{})
	assertSchemaMatchesStruct("Realm", domain.Realm{})
	assertSchemaMatchesStruct("DaemonInfo", domain.DaemonInfo{})
	assertSchemaMatchesStruct("DaemonStats", domain.DaemonStats{})
	assertSchemaMatchesStruct("SavedView", store.SavedView{})
	assertSchemaMatchesStruct("ConfigDraft", store.ConfigDraft{})
	assertSchemaMatchesStruct("ConfigDraftChange", store.ConfigDraftChange{})
	assertSchemaMatchesStruct("WeatherTile", WeatherTile{})
	assertSchemaMatchesStruct("ConsoleEvent", ConsoleEvent{})
	assertSchemaMatchesStruct("CollectorSource", domain.CollectorSource{})
	assertSchemaMatchesStruct("CollectorRun", store.CollectorRun{})
	assertSchemaMatchesStruct("SLADailyRollup", store.SLADailyRollup{})
	assertSchemaMatchesStruct("ComplianceResult", sla.ComplianceResult{})
	assertSchemaMatchesStruct("SLAComplianceItem", sla.Compliance{})
	assertSchemaMatchesStruct("SLABurnRateSummary", sla.BurnRateSummary{})
	assertSchemaMatchesStruct("SLAComplianceSummary", sla.ComplianceSummary{})
	assertSchemaMatchesStruct("SLAComplianceAlert", sla.ComplianceAlert{})
	assertSchemaMatchesStruct("ObjectProvenance", config.ObjectProvenance{})
	assertSchemaMatchesStruct("FieldProvenance", config.FieldProvenance{})
	assertSchemaMatchesStruct("BlockKey", config.BlockKey{})
	assertSchemaMatchesStruct("FormFieldSchema", config.FormFieldSchema{})
	assertSchemaMatchesStruct("DiscoveryRule", domain.DiscoveryRule{})
	assertSchemaMatchesStruct("InventoryAsset", discovery.InventoryAsset{})
	assertSchemaMatchesStruct("HostAnalyzeRequest", collectors.HostAnalyzeRequest{})
	assertSchemaMatchesStruct("HostAnalysisResult", collectors.HostAnalysisResult{})
	assertSchemaMatchesStruct("SyncOutcome", collectors.SyncOutcome{})
	assertSchemaMatchesStruct("PerfdataBatchTarget", perfdataBatchTarget{})
	assertSchemaMatchesStruct("PerfdataBatchSeries", perfdataBatchSeries{})
	assertSchemaMatchesStruct("NotificationSimulateRequest", NotificationSimulateRequest{})
	assertSchemaMatchesStruct("SimulatedContactRoute", fsm.SimulatedContactRoute{})
	assertSchemaMatchesStruct("NotificationSimulationResult", fsm.NotificationSimulationResult{})
	assertSchemaMatchesStruct("NotificationTestRequest", NotificationTestRequest{})
	assertSchemaMatchesStruct("NotificationTestResponse", NotificationTestResponse{})
	assertSchemaMatchesStruct("ResyncDaemonResponse", rpc.ResyncDaemonResponse{})
	assertSchemaMatchesStruct("CheckInspectRequest", CheckInspectRequest{})
	assertSchemaMatchesStruct("CheckMacroResolution", CheckMacroResolution{})
	assertSchemaMatchesStruct("CheckInspectResponse", CheckInspectResponse{})
	assertSchemaMatchesStruct("CheckTestRequest", CheckTestRequest{})
	assertSchemaMatchesStruct("CheckPerfdataMetric", CheckPerfdataMetric{})
	assertSchemaMatchesStruct("CheckTestResponse", CheckTestResponse{})

	// Verify PaginatedResponse, SaveConfigFileRequest, User requests & enterprise envelope contract fields.
	for schemaName, wantFields := range map[string][]string{
		"PaginatedResponse":        {"items", "total", "limit", "next_cursor"},
		"SaveConfigFileRequest":    {"path", "content", "message", "expected_sha256"},
		"PerfdataPoint":            {"time", "host_name", "metric", "value", "min", "max"},
		"OverviewStats":            {"storage_backend", "top_impacts", "hosts_by_state", "services_by_state"},
		"ProblemDetails":           {"type", "title", "status", "detail", "code", "request_id", "errors"},
		"CreateUserRequest":        {"username", "password", "role", "display_name", "contact_name", "can_manage_config"},
		"UpdateUserRequest":        {"role", "display_name", "contact_name", "can_manage_config", "password"},
		"PerfdataBatchResponse":    {"from", "to", "series"},
		"BPRulePreview":            {"normalized", "state", "explanation", "dependencies", "resolved_refs", "generated_cfg"},
		"EventConsoleResponse":     {"total", "open_problems_count", "next_cursor", "events"},
		"WeatherResponse":          {"group_by", "generated_at", "tiles"},
		"SLATrendResponse":         {"from", "to", "window", "points"},
		"SLABurnRateSummary":       {"status", "burn_rate_1h", "burn_rate_6h", "burn_rate_24h", "avail_1h_pct", "avail_6h_pct", "avail_24h_pct", "error_budget_total_sec", "error_budget_remaining_sec", "error_budget_consumed_pct", "hours_to_exhaustion", "estimated_exhaustion_at"},
		"ApplyConfigDraftResponse": {"ok", "draft", "applied_paths"},
		"BulkCommandRequest":       {"action", "targets", "comment", "sticky", "notify", "persistent", "expire_time", "start_time", "end_time", "duration_sec", "duration", "fixed"},
		"BulkCommandResponse":      {"action", "requested", "succeeded", "failed", "denied", "results"},
		"CheckInspectRequest":      {"host_name", "service_desc", "command_override"},
		"CheckMacroResolution":     {"token", "source", "value", "redacted"},
		"CheckInspectResponse":     {"host_name", "command_name", "command_line_redacted", "resolved_argv_redacted", "macros", "is_builtin", "can_test_builtin"},
		"CheckTestRequest":         {"host_name", "service_desc", "command_override", "timeout_sec"},
		"CheckPerfdataMetric":      {"label", "value", "status"},
		"CheckTestResponse":        {"ok", "exit_code", "state", "blocked_by_policy", "duration_ms", "output", "long_output", "resolved_argv", "command_name", "builtin_plugin", "perfdata"},
	} {
		schemaObj, _ := schemas[schemaName].(map[string]any)
		props, _ := schemaObj["properties"].(map[string]any)
		for _, f := range wantFields {
			if props[f] == nil {
				t.Errorf("schema %q missing required contract property %q", schemaName, f)
			}
		}
	}

	// Ensure no endpoint under paths still uses an untyped bare `type: object` stub.
	pathsObj, _ := doc["paths"].(map[string]any)
	var checkNoBareObject func(loc string, node any)
	checkNoBareObject = func(loc string, node any) {
		switch m := node.(type) {
		case map[string]any:
			if tVal, _ := m["type"].(string); tVal == "object" {
				_, hasProps := m["properties"]
				_, hasAdd := m["additionalProperties"]
				if !hasProps && !hasAdd {
					t.Errorf("bare untyped `type: object` stub found at %s", loc)
				}
			}
			for k, v := range m {
				checkNoBareObject(loc+"."+k, v)
			}
		case []any:
			for i, v := range m {
				checkNoBareObject(fmt.Sprintf("%s[%d]", loc, i), v)
			}
		}
	}
	checkNoBareObject("paths", pathsObj)
}

func TestOpenAPI_LivePayloadsNonNullableAndSecurityContracts(t *testing.T) {
	st := memory.New()
	brk := &stubBroker{cfgObjs: map[string]any{}}
	srv := NewServer(Options{
		Broker:         brk,
		Store:          st,
		JWTSecret:      strings.Repeat("n", 32),
		LoginRateLimit: NewRateLimiter(100, 60_000_000_000),
		OIDC:           &OIDCConfig{},
	})
	_, _, viewerTok := seedTestUsers(t, srv, st)
	h := srv.Handler()

	// OverviewStats.top_impacts, hosts_by_state, services_by_state must serialize non-null.
	ovRec := doAPIReq(h, http.MethodGet, "/api/v1/overview", viewerTok, nil)
	if ovRec.Code != http.StatusOK || strings.Contains(ovRec.Body.String(), `"top_impacts":null`) {
		t.Fatalf("unexpected overview payload: %d %s", ovRec.Code, ovRec.Body.String())
	}

	// ValidationResult.warnings and counts must serialize non-null even on syntax error.
	valRec := doAPIReq(h, http.MethodPost, "/api/v1/config/validate", viewerTok, map[string]string{
		"filename": "broken.cfg",
		"content":  "define host { broken",
	})
	if valRec.Code != http.StatusOK {
		t.Fatalf("validate failed: %d %s", valRec.Code, valRec.Body.String())
	}
	vBody := valRec.Body.String()
	if strings.Contains(vBody, `"warnings":null`) || strings.Contains(vBody, `"counts":null`) || strings.Contains(vBody, `"errors":null`) {
		t.Fatalf("ValidationResult contains null array/map: %s", vBody)
	}

	// TopologySnapshot.realms and daemons must serialize non-null.
	topoRec := doAPIReq(h, http.MethodGet, "/api/v1/topology", viewerTok, nil)
	if topoRec.Code != http.StatusOK || strings.Contains(topoRec.Body.String(), `"realms":null`) || strings.Contains(topoRec.Body.String(), `"daemons":null`) {
		t.Fatalf("TopologySnapshot contains null array: %d %s", topoRec.Code, topoRec.Body.String())
	}

	// GET /api/v1/config/contacts returns non-null [] when empty.
	contactsRec := doAPIReq(h, http.MethodGet, "/api/v1/config/contacts", viewerTok, nil)
	if contactsRec.Code != http.StatusOK || strings.TrimSpace(contactsRec.Body.String()) != "[]" {
		t.Fatalf("expected [] from empty /api/v1/config/contacts, got %d %s", contactsRec.Code, contactsRec.Body.String())
	}

	// Viewer audit access denied with 403.
	if rec := doAPIReq(h, http.MethodGet, "/api/v1/history?type=audit", viewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer audit log, got %d", rec.Code)
	}

	// Viewer denied on admin-only check test endpoint with 403.
	if rec := doAPIReq(h, http.MethodPost, "/api/v1/admin/checks/test", viewerTok, map[string]string{"host_name": "web-01"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer on /api/v1/admin/checks/test, got %d", rec.Code)
	}
}

func structJSONFields(rt reflect.Type) map[string]bool {
	for rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	out := make(map[string]bool)
	for f := range rt.Fields() {
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			for k := range structJSONFields(f.Type) {
				out[k] = true
			}
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[name] = true
	}
	return out
}

func extractRouterEndpoints(t *testing.T, routerFile string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, routerFile, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", routerFile, err)
	}

	routes := make(map[string]bool)
	ast.Inspect(file, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name == nil || fn.Name.Name != "routes" {
			return true
		}
		ast.Inspect(fn.Body, func(inner ast.Node) bool {
			call, ok := inner.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "HandleFunc" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			pattern, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatalf("unquote route pattern %s: %v", lit.Value, err)
			}
			parts := strings.Fields(pattern)
			if len(parts) != 2 {
				t.Fatalf("unexpected route pattern %q (expected 'METHOD /path')", pattern)
			}
			routes[strings.ToUpper(parts[0])+" "+parts[1]] = true
			return true
		})
		return false
	})
	return routes
}

// --- Self-contained strict YAML 1.2 subset parser (zero external dependencies) ---

type yamlLine struct {
	num     int
	indent  int
	content string
}

type yamlParser struct {
	lines []yamlLine
	pos   int
}

func parseYAMLDocument(src string) (map[string]any, error) {
	rawLines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	lines := make([]yamlLine, 0, len(rawLines))
	for i, raw := range rawLines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || trimmed == "---" || trimmed == "..." {
			continue
		}
		indent := 0
	indentLoop:
		for indent < len(raw) {
			switch raw[indent] {
			case ' ':
				indent++
			case '\t':
				return nil, fmt.Errorf("line %d: tabs are not allowed in YAML indentation", i+1)
			default:
				break indentLoop
			}
		}
		content := stripYAMLComment(raw[indent:])
		content = strings.TrimRight(content, " ")
		if content == "" {
			continue
		}
		lines = append(lines, yamlLine{num: i + 1, indent: indent, content: content})
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("empty YAML document")
	}
	p := &yamlParser{lines: lines}
	val, err := p.parseBlock(lines[0].indent)
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.lines) {
		return nil, fmt.Errorf("line %d: unexpected trailing content %q", p.lines[p.pos].num, p.lines[p.pos].content)
	}
	root, ok := val.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("YAML root must be a mapping, got %T", val)
	}
	return root, nil
}

func stripYAMLComment(s string) string {
	var quote byte
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if quote == '"' && c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return s[:i]
		}
	}
	return s
}

func (p *yamlParser) parseBlock(indent int) (any, error) {
	if p.pos >= len(p.lines) {
		return nil, nil
	}
	ln := p.lines[p.pos]
	if ln.indent < indent {
		return nil, nil
	}
	if isYAMLSeqLine(ln.content) {
		return p.parseSequence(ln.indent)
	}
	return p.parseMapping(ln.indent)
}

func isYAMLSeqLine(s string) bool {
	return s == "-" || strings.HasPrefix(s, "- ")
}

func (p *yamlParser) parseSequence(indent int) ([]any, error) {
	var out []any
	for p.pos < len(p.lines) {
		ln := p.lines[p.pos]
		if ln.indent < indent {
			break
		}
		if ln.indent > indent {
			return nil, fmt.Errorf("line %d: unexpected sequence indentation %d (want %d)", ln.num, ln.indent, indent)
		}
		if !isYAMLSeqLine(ln.content) {
			break
		}
		p.pos++
		rest := ""
		if len(ln.content) > 1 {
			rest = strings.TrimSpace(ln.content[2:])
		}
		if rest == "" {
			if p.pos < len(p.lines) && p.lines[p.pos].indent > indent {
				child, err := p.parseBlock(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				out = append(out, child)
			} else {
				out = append(out, nil)
			}
			continue
		}
		// Inline mapping item starting on the same line as "- key: val".
		if key, valStr, ok := splitYAMLMapping(rest); ok {
			itemMap := make(map[string]any)
			val, err := p.parseMappingValue(ln.num, indent+2, valStr)
			if err != nil {
				return nil, err
			}
			itemMap[key] = val
			if p.pos < len(p.lines) && p.lines[p.pos].indent > indent {
				subIndent := p.lines[p.pos].indent
				if subIndent < indent+2 {
					return nil, fmt.Errorf("line %d: invalid nested mapping indent under sequence", p.lines[p.pos].num)
				}
				extra, err := p.parseMapping(subIndent)
				if err != nil {
					return nil, err
				}
				for k, v := range extra {
					if _, dup := itemMap[k]; dup {
						return nil, fmt.Errorf("line %d: duplicate mapping key %q", ln.num, k)
					}
					itemMap[k] = v
				}
			}
			out = append(out, itemMap)
			continue
		}
		scalar, err := parseYAMLScalar(rest)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", ln.num, err)
		}
		out = append(out, scalar)
	}
	return out, nil
}

func (p *yamlParser) parseMapping(indent int) (map[string]any, error) {
	out := make(map[string]any)
	for p.pos < len(p.lines) {
		ln := p.lines[p.pos]
		if ln.indent < indent {
			break
		}
		if ln.indent > indent {
			return nil, fmt.Errorf("line %d: unexpected mapping indentation %d (want %d)", ln.num, ln.indent, indent)
		}
		if isYAMLSeqLine(ln.content) {
			break
		}
		key, valStr, ok := splitYAMLMapping(ln.content)
		if !ok {
			return nil, fmt.Errorf("line %d: expected 'key: value', got %q", ln.num, ln.content)
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("line %d: duplicate key %q", ln.num, key)
		}
		p.pos++
		val, err := p.parseMappingValue(ln.num, indent, valStr)
		if err != nil {
			return nil, err
		}
		out[key] = val
	}
	return out, nil
}

func (p *yamlParser) parseMappingValue(lineNum, parentIndent int, valStr string) (any, error) {
	if valStr == "" {
		if p.pos < len(p.lines) && p.lines[p.pos].indent > parentIndent {
			return p.parseBlock(p.lines[p.pos].indent)
		}
		return nil, nil
	}
	if valStr == ">" || valStr == ">-" || valStr == "|" || valStr == "|-" {
		var parts []string
		for p.pos < len(p.lines) && p.lines[p.pos].indent > parentIndent {
			parts = append(parts, p.lines[p.pos].content)
			p.pos++
		}
		sep := "\n"
		if strings.HasPrefix(valStr, ">") {
			sep = " "
		}
		return strings.Join(parts, sep), nil
	}
	scalar, err := parseYAMLScalar(valStr)
	if err != nil {
		return nil, fmt.Errorf("line %d: %w", lineNum, err)
	}
	return scalar, nil
}

func splitYAMLMapping(s string) (key, val string, ok bool) {
	var quote byte
	escaped := false
	colonIdx := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if quote == '"' && c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == ':' && (i+1 == len(s) || s[i+1] == ' ') {
			colonIdx = i
			break
		}
	}
	if colonIdx <= 0 {
		return "", "", false
	}
	rawKey := strings.TrimSpace(s[:colonIdx])
	k, err := unquoteYAMLString(rawKey)
	if err != nil {
		return "", "", false
	}
	val = strings.TrimSpace(s[colonIdx+1:])
	return k, val, true
}

func parseYAMLScalar(s string) (any, error) {
	s = strings.TrimSpace(s)
	switch s {
	case "{}":
		return map[string]any{}, nil
	case "[]":
		return []any{}, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null", "~":
		return nil, nil
	}
	if strings.HasPrefix(s, "\"") || strings.HasPrefix(s, "'") {
		return unquoteYAMLString(s)
	}
	if strings.Contains(s, ": ") || strings.HasSuffix(s, ":") {
		return nil, fmt.Errorf("unquoted plain scalar %q contains ':' mapping indicator (must be quoted)", s)
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f, nil
	}
	return s, nil
}

func unquoteYAMLString(s string) (string, error) {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return strconv.Unquote(s)
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	}
	return s, nil
}
