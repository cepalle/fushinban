// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/livestatus"
	"github.com/cepalle/fushinban/internal/rpc"
	"github.com/cepalle/fushinban/internal/store"
)

func TestCatalogOutlivesTheArbiter(t *testing.T) {
	brk, _, arb := newModuleBroker(t, map[string]any{"hash": "one", "contacts": []domain.Contact{{Name: "alice"}}})
	first, err := brk.Catalog(t.Context())
	if err != nil || len(first.Contacts()) != 1 {
		t.Fatalf("contacts: %v, %v", first.Contacts(), err)
	}
	if again, err := brk.Catalog(t.Context()); err != nil || again != first {
		t.Fatalf("the same configuration was parsed twice (%v)", err)
	}
	arb.publish(brk, "v2", map[string]any{"hash": "two"})
	second, err := brk.Catalog(t.Context())
	if err != nil || second.Hash() != "two" || len(second.Contacts()) != 0 {
		t.Fatalf("after a change: %q, %v", second.Hash(), err)
	}

	arb.publish(brk, "v3", map[string]any{})
	arb.Close()
	for range 2 { // the second time, without trying again
		if c, err := brk.Catalog(t.Context()); err != nil || c != second {
			t.Fatalf("without an Arbiter: %v, %v", c.Hash(), err)
		}
	}
}

func TestCatalogUnknown(t *testing.T) {
	brk := mustNew(t, Options{Name: "broker-1", Realm: "All"})
	if c, err := brk.Catalog(t.Context()); err != nil || c != nil {
		t.Fatalf("without an Arbiter: %v, %v", c, err)
	}
	if gs := brk.settings(t.Context()); gs.LogNotifications != nil {
		t.Fatalf("settings: %+v", gs)
	}
	brk, _, arb := newModuleBroker(t, nil)
	arb.Close()
	for range 2 {
		if c, err := brk.Catalog(t.Context()); err == nil {
			t.Fatalf("an Arbiter that never answered gave %v", c)
		}
	}
}

func TestLivestatusStoreReadsTheCatalog(t *testing.T) {
	brk, _, _ := newModuleBroker(t, map[string]any{
		"contacts": []domain.Contact{{Name: "alice"}, {Name: "bob"}},
		"hosts":    []domain.Host{{Name: "web", Contacts: []string{"alice"}}},
	})
	for user, want := range map[string]int{"alice": 1, "bob": 0, "nobody": 0} {
		res, err := livestatus.Execute(t.Context(), brk.LivestatusStore(), "GET hosts\nColumns: name\nAuthUser: "+user+"\n")
		if err != nil || len(res.Rows) != want {
			t.Errorf("%s sees %v (%v), want %d host", user, res.Rows, err, want)
		}
	}

	err := brk.LivestatusCommandExecutor()(t.Context(), "[1700000000] DISABLE_HOST_NOTIFICATIONS;web", "viewer")
	var qe *livestatus.QueryError
	if !errors.As(err, &qe) || qe.Code != 403 {
		t.Fatalf("a viewer sent a command: %v", err)
	}
}

func TestLivestatusCommandExecutor_PassiveRoutingAndAudit(t *testing.T) {
	ctx := t.Context()
	brk, st, _ := newModuleBroker(t, map[string]any{
		"hosts": []domain.Host{{Name: "web"}},
	})

	var (
		passiveHits atomic.Int64
		cmdHits     atomic.Int64
		gotPassive  rpc.PassiveCheckRequest
		gotCmd      domain.ExternalCommand
	)
	recvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/passive" {
			if err := json.NewDecoder(r.Body).Decode(&gotPassive); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			passiveHits.Add(1)
			rpc.WriteJSON(w, http.StatusOK, map[string]string{"status": "accepted"})
			return
		}
		http.NotFound(w, r)
	}))
	defer recvSrv.Close()

	schedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rpc/command" {
			if err := json.NewDecoder(r.Body).Decode(&gotCmd); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			cmdHits.Add(1)
			rpc.WriteJSON(w, http.StatusOK, map[string]string{"status": "accepted"})
			return
		}
		http.NotFound(w, r)
	}))
	defer schedSrv.Close()

	rh, rp := hostPortOf(t, recvSrv)
	sh, sp := hostPortOf(t, schedSrv)
	brkSrv := httptest.NewServer(brk.Handler())
	defer brkSrv.Close()
	cli := newRoleClient("", domain.RoleArbiter)
	if err := cli.PushConfig(ctx, brkSrv.URL, rpc.PushConfigRequest{
		ConfigHash: "cfg-ls",
		Active:     true,
		Peers: rpc.PeerDirectory{
			Receivers:  []rpc.PeerEndpoint{{Name: "recv-1", Role: domain.RoleReceiver, Address: rh, Port: rp, Active: true}},
			Schedulers: []rpc.PeerEndpoint{{Name: "sched-1", Role: domain.RoleScheduler, Address: sh, Port: sp, Active: true}},
		},
	}); err != nil {
		t.Fatalf("PushConfig: %v", err)
	}

	exec := brk.LivestatusCommandExecutor()

	// 1. Passive check result routes to SubmitPassive (Receiver) and writes an audit log entry.
	if err := exec(ctx, "[1700000000] PROCESS_SERVICE_CHECK_RESULT;web;HTTP;2;CRITICAL - 500", "operator"); err != nil {
		t.Fatalf("passive livestatus command failed: %v", err)
	}
	if passiveHits.Load() != 1 || cmdHits.Load() != 0 {
		t.Fatalf("expected passive check routed to SubmitPassive (passive=%d cmd=%d)", passiveHits.Load(), cmdHits.Load())
	}
	if gotPassive.HostName != "web" || gotPassive.ServiceDesc != "HTTP" || gotPassive.ExitCode != 2 || gotPassive.Output != "CRITICAL - 500" {
		t.Fatalf("unexpected passive payload: %+v", gotPassive)
	}

	// 2. Standard command routes to SendCommand (Scheduler) and writes an audit log entry.
	if err := exec(ctx, "[1700000000] DISABLE_HOST_NOTIFICATIONS;web", "admin"); err != nil {
		t.Fatalf("standard livestatus command failed: %v", err)
	}
	if cmdHits.Load() != 1 || gotCmd.HostName != "web" {
		t.Fatalf("expected standard command routed to Scheduler (cmd=%d got=%+v)", cmdHits.Load(), gotCmd)
	}

	// 3. Viewer is rejected with 403 and writes NO audit log entry.
	if err := exec(ctx, "[1700000000] DISABLE_HOST_NOTIFICATIONS;web", "viewer"); err == nil {
		t.Fatal("expected viewer command to fail with 403")
	}

	audits, err := st.ListAudit(ctx, store.HistoryFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(audits) != 2 {
		t.Fatalf("expected exactly 2 audit entries for 2 executed livestatus commands, got %d: %+v", len(audits), audits)
	}
	// ListAudit returns newest first: standard command first, then passive check result.
	if audits[0].Actor != "livestatus:admin" || audits[0].Target != "web" || !strings.Contains(string(audits[0].Details), `"source":"livestatus"`) {
		t.Fatalf("unexpected admin command audit entry: %+v details=%s", audits[0], string(audits[0].Details))
	}
	if audits[1].Actor != "livestatus:operator" || audits[1].Action != "LIVESTATUS_PASSIVE_CHECK_RESULT" || audits[1].Target != "web/HTTP" {
		t.Fatalf("unexpected passive command audit entry: %+v details=%s", audits[1], string(audits[1].Details))
	}
}
