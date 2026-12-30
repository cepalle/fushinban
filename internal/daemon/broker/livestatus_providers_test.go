// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/livestatus"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestWave3_LivestatusProvidersAndContactFilter(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	defer st.Close()

	now := time.Now().UTC()
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "web-1", State: domain.HostUp})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{Name: "db-1", State: domain.HostUp})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "web-1", Description: "HTTP", State: domain.ServiceOK})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "db-1", Description: "PG", State: domain.ServiceOK})
	_ = st.AppendNotification(ctx, domain.NotificationLogEntry{
		ObjectType:       domain.ObjectHost,
		HostName:         "web-1",
		NotificationType: domain.NotificationProblem,
		State:            "DOWN",
		ContactName:      "alice",
		CommandName:      "notify-host",
		Output:           "down",
		OccurredAt:       now,
	})
	_ = st.UpsertDowntime(ctx, domain.Downtime{
		ID:         "dt-1",
		ObjectType: domain.ObjectHost,
		HostName:   "web-1",
		Author:     "alice",
		Comment:    "maintenance",
		StartTime:  now,
		EndTime:    now.Add(time.Hour),
		Active:     true,
		CreatedAt:  now,
	})

	brk, err := New(Options{
		Name:    "broker-ls-test",
		Realm:   "All",
		Address: "127.0.0.1",
		Port:    7772,
		Store:   st,
	})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}

	ls := brk.LivestatusStore()
	ls.idx = buildLivestatusConfigIndex("hash-1", map[string]any{
		"contacts": []domain.Contact{
			{Name: "alice", Email: "alice@example.com"},
			{Name: "bob", Email: "bob@example.com"},
		},
		"contact_groups": []domain.ContactGroup{
			{Name: "web-ops", Members: []string{"alice"}},
		},
		"commands": []domain.Command{
			{Name: "check_http", CommandLine: "builtin://check_http"},
		},
		"time_periods": []domain.TimePeriod{
			{Name: "24x7", Alias: "Always"},
		},
		"hosts": []domain.Host{
			{Name: "web-1", ContactGroups: []string{"web-ops"}},
			{Name: "db-1", Contacts: []string{"bob"}},
		},
		"services": []domain.Service{
			{HostName: "web-1", Description: "HTTP"},
			{HostName: "db-1", Description: "PG", Contacts: []string{"alice"}},
		},
	})
	brk.configHash = "hash-1"

	contacts, err := ls.ListContacts(ctx)
	if err != nil || len(contacts) != 2 {
		t.Fatalf("ListContacts: len=%d err=%v", len(contacts), err)
	}
	cgs, err := ls.ListContactGroups(ctx)
	if err != nil || len(cgs) != 1 {
		t.Fatalf("ListContactGroups: len=%d err=%v", len(cgs), err)
	}
	cmds, err := ls.ListCommands(ctx)
	if err != nil || len(cmds) != 1 {
		t.Fatalf("ListCommands: len=%d err=%v", len(cmds), err)
	}
	tps, err := ls.ListTimePeriods(ctx)
	if err != nil || len(tps) != 1 {
		t.Fatalf("ListTimePeriods: len=%d err=%v", len(tps), err)
	}

	hc, hcg := ls.HostContacts(ctx, "web-1")
	if len(hc) != 0 || len(hcg) != 1 || hcg[0] != "web-ops" {
		t.Fatalf("HostContacts(web-1): contacts=%v groups=%v", hc, hcg)
	}

	// Alice sees web-1 (via web-ops group), web-1/HTTP (inherited from host), and db-1/PG (direct).
	hosts, svcs, restricted, err := ls.VisibleObjectsForContact(ctx, "alice")
	if err != nil || !restricted {
		t.Fatalf("VisibleObjectsForContact(alice): restricted=%v err=%v", restricted, err)
	}
	if !hosts["web-1"] || hosts["db-1"] {
		t.Fatalf("unexpected visible hosts for alice: %+v", hosts)
	}
	if !svcs[domain.ServiceKey{HostName: "web-1", Description: "HTTP"}] || !svcs[domain.ServiceKey{HostName: "db-1", Description: "PG"}] {
		t.Fatalf("unexpected visible services for alice: %+v", svcs)
	}

	ps, err := ls.ProgramStatus(ctx)
	if err != nil {
		t.Fatalf("ProgramStatus: %v", err)
	}
	if ps["num_hosts"] != 2 || ps["num_services"] != 2 {
		t.Fatalf("ProgramStatus counts mismatch: %+v", ps)
	}

	extra, err := ls.ListExtraLogs(ctx, 10)
	if err != nil || len(extra) != 2 {
		t.Fatalf("ListExtraLogs: len=%d err=%v", len(extra), err)
	}

	// CommandExecutor rejects viewer with 403.
	exec := brk.LivestatusCommandExecutor()
	err = exec(ctx, "[1700000000] DISABLE_HOST_NOTIFICATIONS;web-1", "viewer")
	var qe *livestatus.QueryError
	if !errors.As(err, &qe) || qe.Code != 403 {
		t.Fatalf("expected 403 QueryError for viewer, got %v", err)
	}
	_ = store.ErrNotFound
}
