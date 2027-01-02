// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/catalog"
	"github.com/cepalle/fushinban/internal/domain"
)

func testContactScopeForSSE(t *testing.T) *catalog.Scope {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"contacts": []domain.Contact{{Name: "alice"}, {Name: "bob"}},
		"hosts": []domain.Host{
			{Name: "web-1", Contacts: []string{"alice"}},
			{Name: "db-1", Contacts: []string{"bob"}},
		},
		"services": []domain.Service{
			{HostName: "web-1", Description: "HTTP", Contacts: []string{"alice"}},
			{HostName: "db-1", Description: "SHARED", Contacts: []string{"alice"}},
			{HostName: "db-1", Description: "PG", Contacts: []string{"bob"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Read(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return cat.ScopeFor("alice")
}

func TestExtractSSEEventTargetAndEventInScope_AllStreamEventTypes(t *testing.T) {
	alice := testContactScopeForSSE(t)
	all := catalog.Everything()

	cases := []struct {
		name      string
		ev        domain.StreamEvent
		wantAlice bool
		wantAll   bool
	}{
		// Unscoped installation events.
		{name: "initial_sync", ev: domain.StreamEvent{Type: string(domain.BrokInitialSync), Data: json.RawMessage(`{}`)}, wantAlice: true, wantAll: true},
		{name: "daemon_status", ev: domain.StreamEvent{Type: string(domain.BrokDaemonStatus), Data: json.RawMessage(`{"name":"broker-1"}`)}, wantAlice: true, wantAll: true},
		{name: "config_snapshot", ev: domain.StreamEvent{Type: string(domain.BrokConfigSnapshot), Data: json.RawMessage(`{"hash":"abc"}`)}, wantAlice: true, wantAll: true},
		{name: "resync_object", ev: domain.StreamEvent{Type: resyncObjectEvent, Data: json.RawMessage(`{"reason":"oversized_event"}`)}, wantAlice: true, wantAll: true},

		// Host status.
		{name: "host_status_allowed", ev: domain.StreamEvent{Type: string(domain.BrokHostStatus), Data: json.RawMessage(`{"name":"web-1"}`)}, wantAlice: true, wantAll: true},
		{name: "host_status_denied", ev: domain.StreamEvent{Type: string(domain.BrokHostStatus), Data: json.RawMessage(`{"name":"db-1"}`)}, wantAlice: false, wantAll: true},
		{name: "host_status_empty_name", ev: domain.StreamEvent{Type: string(domain.BrokHostStatus), Data: json.RawMessage(`{}`)}, wantAlice: false, wantAll: true},
		{name: "host_status_malformed_json", ev: domain.StreamEvent{Type: string(domain.BrokHostStatus), Data: json.RawMessage(`{bad`)}, wantAlice: false, wantAll: true},
		{name: "host_status_array_json", ev: domain.StreamEvent{Type: string(domain.BrokHostStatus), Data: json.RawMessage(`[]`)}, wantAlice: false, wantAll: true},
		{name: "host_status_nil_data", ev: domain.StreamEvent{Type: string(domain.BrokHostStatus)}, wantAlice: false, wantAll: true},

		// Service status.
		{name: "service_status_allowed_via_host", ev: domain.StreamEvent{Type: string(domain.BrokServiceStatus), Data: json.RawMessage(`{"host_name":"web-1","description":"HTTP"}`)}, wantAlice: true, wantAll: true},
		{name: "service_status_allowed_explicit", ev: domain.StreamEvent{Type: string(domain.BrokServiceStatus), Data: json.RawMessage(`{"host_name":"db-1","description":"SHARED"}`)}, wantAlice: true, wantAll: true},
		{name: "service_status_denied", ev: domain.StreamEvent{Type: string(domain.BrokServiceStatus), Data: json.RawMessage(`{"host_name":"db-1","description":"PG"}`)}, wantAlice: false, wantAll: true},
		{name: "service_status_malformed", ev: domain.StreamEvent{Type: string(domain.BrokServiceStatus), Data: json.RawMessage(`"oops"`)}, wantAlice: false, wantAll: true},

		// Object-scoped operational & history events.
		{name: "state_history_allowed", ev: domain.StreamEvent{Type: string(domain.BrokStateHistory), Data: json.RawMessage(`{"object_type":"service","host_name":"db-1","service_desc":"SHARED"}`)}, wantAlice: true, wantAll: true},
		{name: "state_history_denied", ev: domain.StreamEvent{Type: string(domain.BrokStateHistory), Data: json.RawMessage(`{"object_type":"service","host_name":"db-1","service_desc":"PG"}`)}, wantAlice: false, wantAll: true},
		{name: "perfdata_allowed", ev: domain.StreamEvent{Type: string(domain.BrokPerfdata), Data: json.RawMessage(`{"object_type":"host","host_name":"web-1"}`)}, wantAlice: true, wantAll: true},
		{name: "perfdata_denied", ev: domain.StreamEvent{Type: string(domain.BrokPerfdata), Data: json.RawMessage(`{"object_type":"host","host_name":"db-1"}`)}, wantAlice: false, wantAll: true},
		{name: "downtime_allowed", ev: domain.StreamEvent{Type: string(domain.BrokDowntime), Data: json.RawMessage(`{"object_type":"service","host_name":"db-1","service_desc":"SHARED"}`)}, wantAlice: true, wantAll: true},
		{name: "downtime_denied", ev: domain.StreamEvent{Type: string(domain.BrokDowntime), Data: json.RawMessage(`{"object_type":"host","host_name":"db-1"}`)}, wantAlice: false, wantAll: true},
		{name: "acknowledgement_allowed", ev: domain.StreamEvent{Type: string(domain.BrokAcknowledgement), Data: json.RawMessage(`{"object_type":"host","host_name":"web-1"}`)}, wantAlice: true, wantAll: true},
		{name: "acknowledgement_denied", ev: domain.StreamEvent{Type: string(domain.BrokAcknowledgement), Data: json.RawMessage(`{"object_type":"service","host_name":"db-1","service_desc":"PG"}`)}, wantAlice: false, wantAll: true},
		{name: "comment_allowed", ev: domain.StreamEvent{Type: string(domain.BrokComment), Data: json.RawMessage(`{"object_type":"host","host_name":"web-1"}`)}, wantAlice: true, wantAll: true},
		{name: "comment_denied", ev: domain.StreamEvent{Type: string(domain.BrokComment), Data: json.RawMessage(`{"object_type":"host","host_name":"db-1"}`)}, wantAlice: false, wantAll: true},
		{name: "notification_allowed", ev: domain.StreamEvent{Type: string(domain.BrokNotification), Data: json.RawMessage(`{"object_type":"service","host_name":"db-1","service_desc":"SHARED"}`)}, wantAlice: true, wantAll: true},
		{name: "notification_denied", ev: domain.StreamEvent{Type: string(domain.BrokNotification), Data: json.RawMessage(`{"object_type":"service","host_name":"db-1","service_desc":"PG"}`)}, wantAlice: false, wantAll: true},
		{name: "runtime_override_allowed", ev: domain.StreamEvent{Type: string(domain.BrokRuntimeOverride), Data: json.RawMessage(`{"object_type":"host","host_name":"web-1"}`)}, wantAlice: true, wantAll: true},
		{name: "runtime_override_program_denied", ev: domain.StreamEvent{Type: string(domain.BrokRuntimeOverride), Data: json.RawMessage(`{"scope":"program","attribute":"enable_notifications"}`)}, wantAlice: false, wantAll: true},
		{name: "runtime_override_malformed", ev: domain.StreamEvent{Type: string(domain.BrokRuntimeOverride), Data: json.RawMessage(`{`)}, wantAlice: false, wantAll: true},

		// Contact downtime.
		{name: "contact_downtime_own", ev: domain.StreamEvent{Type: string(domain.BrokContactDowntime), Data: json.RawMessage(`{"contact_name":"alice"}`)}, wantAlice: true, wantAll: true},
		{name: "contact_downtime_other", ev: domain.StreamEvent{Type: string(domain.BrokContactDowntime), Data: json.RawMessage(`{"contact_name":"bob"}`)}, wantAlice: false, wantAll: true},
		{name: "contact_downtime_empty", ev: domain.StreamEvent{Type: string(domain.BrokContactDowntime), Data: json.RawMessage(`{}`)}, wantAlice: false, wantAll: true},
		{name: "contact_downtime_malformed", ev: domain.StreamEvent{Type: string(domain.BrokContactDowntime), Data: json.RawMessage(`invalid`)}, wantAlice: false, wantAll: true},

		// Unroutable / internal / unknown event types MUST fail closed for scoped callers.
		{name: "comment_delete_fail_closed", ev: domain.StreamEvent{Type: string(domain.BrokCommentDelete), Data: json.RawMessage(`{"id":"c1"}`)}, wantAlice: false, wantAll: true},
		{name: "external_command_fail_closed", ev: domain.StreamEvent{Type: string(domain.BrokExternalCommand), Data: json.RawMessage(`{"host_name":"web-1"}`)}, wantAlice: false, wantAll: true},
		{name: "perfdata_line_fail_closed", ev: domain.StreamEvent{Type: string(domain.BrokPerfdataLine), Data: json.RawMessage(`{"host_name":"web-1"}`)}, wantAlice: false, wantAll: true},
		{name: "unknown_type_fail_closed", ev: domain.StreamEvent{Type: "future_secret_event", Data: json.RawMessage(`{"host_name":"web-1"}`)}, wantAlice: false, wantAll: true},
		{name: "empty_type_fail_closed", ev: domain.StreamEvent{Type: "", Data: json.RawMessage(`{"host_name":"web-1"}`)}, wantAlice: false, wantAll: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := extractSSEEventTarget(tc.ev)
			if got := eventInScope(alice, target); got != tc.wantAlice {
				t.Errorf("scoped alice: eventInScope = %v, want %v (target=%+v)", got, tc.wantAlice, target)
			}
			if got := eventInScope(all, target); got != tc.wantAll {
				t.Errorf("unrestricted: eventInScope = %v, want %v (target=%+v)", got, tc.wantAll, target)
			}
		})
	}
}

func TestPrepareSSEEvent_ExtractsTargetAndHandlesCompaction(t *testing.T) {
	alice := testContactScopeForSSE(t)
	now := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)

	// Normal event preserves exact object target.
	ev := domain.StreamEvent{
		Type:      string(domain.BrokHostStatus),
		Source:    "sched-1",
		Timestamp: now,
		Data:      json.RawMessage(`{"name":"web-1","state":0}`),
	}
	bounded, raw, target, err := prepareSSEEvent(ev)
	if err != nil {
		t.Fatalf("prepareSSEEvent: %v", err)
	}
	if bounded.Type != string(domain.BrokHostStatus) || len(raw) == 0 {
		t.Fatalf("unexpected bounded event: %+v len=%d", bounded, len(raw))
	}
	if !target.isObject || target.objType != domain.ObjectHost || target.host != "web-1" {
		t.Fatalf("unexpected extracted target: %+v", target)
	}
	if !eventInScope(alice, target) {
		t.Error("expected alice allowed for web-1")
	}

	// Oversized event compacts to unscoped resync_object with zero leaked host payload.
	oversized := domain.StreamEvent{
		Type:      string(domain.BrokHostStatus),
		Source:    "sched-1",
		Timestamp: now,
		Data:      json.RawMessage(`{"name":"db-1","output":"` + strings.Repeat("x", maxSSEEventBytes+1024) + `"}`),
	}
	boundedBig, rawBig, targetBig, err := prepareSSEEvent(oversized)
	if err != nil {
		t.Fatalf("prepareSSEEvent oversized: %v", err)
	}
	if boundedBig.Type != resyncObjectEvent || !targetBig.unscoped || strings.Contains(string(rawBig), "db-1") {
		t.Fatalf("expected unscoped compacted resync_object without db-1, got type=%q target=%+v", boundedBig.Type, targetBig)
	}

	// Hub records target on both ring-buffered and live perfdata records.
	hub := newSSEHub(nil, 4, 16)
	defer hub.Close()
	cli, unsub, errMsg := hub.Subscribe("alice", true)
	if errMsg != "" {
		t.Fatalf("Subscribe: %s", errMsg)
	}
	defer unsub()

	hub.Record(ev)
	hub.Record(domain.StreamEvent{
		Type:      string(domain.BrokPerfdata),
		Source:    "sched-1",
		Timestamp: now,
		Data:      json.RawMessage(`{"object_type":"service","host_name":"db-1","service_desc":"PG"}`),
	})

	rec1 := <-cli.ch
	if !eventInScope(alice, rec1.target) {
		t.Errorf("expected hub record 1 target allowed for alice, got %+v", rec1.target)
	}
	rec2 := <-cli.ch
	if !rec2.Perfdata || eventInScope(alice, rec2.target) {
		t.Errorf("expected hub perfdata record 2 denied for alice, got perf=%v target=%+v", rec2.Perfdata, rec2.target)
	}
}
