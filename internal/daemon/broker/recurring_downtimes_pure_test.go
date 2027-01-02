// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/downtime"
)

func TestPlanRecurringDowntimeMaterialization_Pure(t *testing.T) {
	now := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	occ1Start := time.Date(2027, 6, 1, 3, 0, 0, 0, time.UTC)
	occ2Start := time.Date(2027, 6, 2, 3, 0, 0, 0, time.UTC)

	hostSched := domain.RecurringDowntime{
		ID:              "rd-host",
		Name:            "Nightly Host",
		TargetType:      domain.RecurringTargetHost,
		HostName:        "web-01",
		ScheduleKind:    domain.ScheduleKindDaily,
		StartHour:       3,
		StartMinute:     0,
		DurationMinutes: 60,
		Timezone:        "UTC",
		Fixed:           true,
		Comment:         "Nightly patch",
		Author:          "alice",
		Enabled:         true,
	}

	// Occurrence 1 already exists (e.g. active OR cancelled); only occurrence 2 should be planned.
	existing := map[string]struct{}{
		downtime.OccurrenceID("rd-host", occ1Start): {},
	}
	items := planRecurringDowntimeMaterialization(
		[]domain.RecurringDowntime{hostSched},
		nil, nil, nil,
		existing, now, downtime.DefaultMaterializeHorizon,
	)
	if len(items) != 1 {
		t.Fatalf("expected 1 materialized item, got %d: %+v", len(items), items)
	}
	wantID := downtime.OccurrenceID("rd-host", occ2Start)
	if items[0].Downtime.ID != wantID || items[0].Command.TargetID != wantID {
		t.Fatalf("unexpected deterministic ID: dt=%q cmd=%q want=%q", items[0].Downtime.ID, items[0].Command.TargetID, wantID)
	}
	if items[0].Command.HostName != "web-01" || items[0].Command.ObjectType != domain.ObjectHost {
		t.Fatalf("unexpected command target: %+v", items[0].Command)
	}

	// Group + include_services resolves hosts and services with object-suffixed deterministic IDs.
	hosts := []domain.HostStatus{
		{Name: "db-01", HostGroups: []string{"databases"}, Realm: "eu-west"},
		{Name: "db-02", HostGroups: []string{"databases"}, Realm: "eu-west"},
		{Name: "web-01", HostGroups: []string{"web"}, Realm: "us-east"},
	}
	services := []domain.ServiceStatus{
		{HostName: "db-01", Description: "PG", ServiceGroups: []string{"pg-checks"}, Realm: "eu-west"},
		{HostName: "web-01", Description: "HTTP", ServiceGroups: []string{"web-checks"}, Realm: "us-east"},
	}
	grpSched := domain.RecurringDowntime{
		ID:              "rd-grp",
		Name:            "DB Window",
		TargetType:      domain.RecurringTargetHostgroup,
		TargetName:      "databases",
		IncludeServices: true,
		ScheduleKind:    domain.ScheduleKindDaily,
		StartHour:       3,
		StartMinute:     0,
		DurationMinutes: 30,
		Timezone:        "UTC",
		Fixed:           false,
		Author:          "ops",
		Enabled:         true,
	}
	grpItems := planRecurringDowntimeMaterialization(
		[]domain.RecurringDowntime{grpSched},
		hosts, services, nil,
		nil, now, 24*time.Hour,
	)
	// 2 hosts (db-01, db-02) + 1 service (db-01/PG) = 3 targets in 24h window.
	if len(grpItems) != 3 {
		t.Fatalf("expected 3 group items, got %d: %+v", len(grpItems), grpItems)
	}
	if grpItems[0].Downtime.Fixed || grpItems[0].Downtime.Duration != 30*time.Minute {
		t.Fatalf("expected flexible 30m downtime, got fixed=%v dur=%v", grpItems[0].Downtime.Fixed, grpItems[0].Downtime.Duration)
	}
	if grpItems[0].Downtime.Comment != "Scheduled maintenance: DB Window" {
		t.Fatalf("expected fallback comment, got %q", grpItems[0].Downtime.Comment)
	}

	// Disabled schedules produce nothing and need no inventory.
	disabled := hostSched
	disabled.Enabled = false
	needH, needS := schedulesNeedInventory([]domain.RecurringDowntime{disabled})
	if needH || needS {
		t.Fatalf("disabled schedule should not require inventory: hosts=%v svcs=%v", needH, needS)
	}
	if got := planRecurringDowntimeMaterialization([]domain.RecurringDowntime{disabled}, hosts, services, nil, nil, now, downtime.DefaultMaterializeHorizon); len(got) != 0 {
		t.Fatalf("expected 0 items for disabled schedule, got %d", len(got))
	}

	// H4: Group exceeding maxRecurringMaterializeTargets (5,000) reports exact total vs cap in Truncated.
	bigHosts := make([]domain.HostStatus, maxRecurringMaterializeTargets+5)
	for i := range bigHosts {
		bigHosts[i] = domain.HostStatus{
			Name:       "big-" + string(rune('a'+(i%26))) + "-" + time.Duration(i).String(),
			HostGroups: []string{"huge-group"},
		}
	}
	bigSched := domain.RecurringDowntime{
		ID:              "rd-huge",
		Name:            "Huge Group Window",
		TargetType:      domain.RecurringTargetHostgroup,
		TargetName:      "huge-group",
		ScheduleKind:    domain.ScheduleKindDaily,
		StartHour:       3,
		StartMinute:     0,
		DurationMinutes: 30,
		Timezone:        "UTC",
		Fixed:           true,
		Enabled:         true,
	}
	dueBig, _ := computeDueRecurringSchedules([]domain.RecurringDowntime{bigSched}, nil, "h1", now, 24*time.Hour)
	candBig := planDueRecurringDowntimeCandidates(dueBig, bigHosts, nil, nil, now)
	if len(candBig.Items) != maxRecurringMaterializeTargets {
		t.Fatalf("expected %d capped items, got %d", maxRecurringMaterializeTargets, len(candBig.Items))
	}
	if len(candBig.Truncated) != 1 || candBig.Truncated[0].TotalTargets != maxRecurringMaterializeTargets+5 || candBig.Truncated[0].Cap != maxRecurringMaterializeTargets {
		t.Fatalf("expected exact truncation metadata (total=%d cap=%d), got %+v", maxRecurringMaterializeTargets+5, maxRecurringMaterializeTargets, candBig.Truncated)
	}
}
