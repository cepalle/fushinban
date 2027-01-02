// SPDX-License-Identifier: AGPL-3.0-or-later

package storetest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func boolPtr(v bool) *bool { return &v }

func hostNames(hosts []domain.HostStatus) []string {
	out := make([]string, len(hosts))
	for i := range hosts {
		out[i] = hosts[i].Name
	}
	return out
}

func serviceIDs(svcs []domain.ServiceStatus) []string {
	out := make([]string, len(svcs))
	for i := range svcs {
		out[i] = svcs[i].HostName + "/" + svcs[i].Description
	}
	return out
}

func testInventoryFacets(t *testing.T, st FullStore) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	hosts := []domain.HostStatus{
		{
			Name:                    "h-flap-soft",
			Realm:                   "All",
			HostGroups:              []string{"linux", "prod"},
			State:                   domain.HostDown,
			StateType:               domain.StateSoft,
			Flapping:                true,
			InDowntime:              false,
			Acknowledged:            false,
			ActiveChecksEnabled:     true,
			NotificationsEnabled:    true,
			EffectiveBusinessImpact: domain.ImpactCritical,
			Output:                  "flapping soft",
			UpdatedAt:               now,
		},
		{
			Name:                    "h-dt-ack-hard",
			Realm:                   "All",
			HostGroups:              []string{"linux", "staging"},
			State:                   domain.HostDown,
			StateType:               domain.StateHard,
			Flapping:                false,
			InDowntime:              true,
			Acknowledged:            true,
			ActiveChecksEnabled:     true,
			NotificationsEnabled:    false,
			EffectiveBusinessImpact: domain.ImpactHigh,
			Output:                  "downtime ack no-notif",
			UpdatedAt:               now,
		},
		{
			Name:                    "h-checks-off",
			Realm:                   "All",
			HostGroups:              []string{"db", "prod"},
			State:                   domain.HostUp,
			StateType:               domain.StateHard,
			Flapping:                false,
			InDowntime:              false,
			Acknowledged:            false,
			ActiveChecksEnabled:     false,
			NotificationsEnabled:    true,
			EffectiveBusinessImpact: domain.ImpactMedium,
			Output:                  "checks disabled",
			UpdatedAt:               now,
		},
		{
			Name:                    "h-clean",
			Realm:                   "All",
			HostGroups:              []string{"web"},
			State:                   domain.HostUp,
			StateType:               domain.StateHard,
			Flapping:                false,
			InDowntime:              false,
			Acknowledged:            false,
			ActiveChecksEnabled:     true,
			NotificationsEnabled:    true,
			EffectiveBusinessImpact: domain.ImpactLow,
			Output:                  "all nominal",
			UpdatedAt:               now,
		},
	}
	for _, h := range hosts {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatalf("UpsertHostStatus %s: %v", h.Name, err)
		}
	}

	svcs := []domain.ServiceStatus{
		{
			HostName:                "h-flap-soft",
			Description:             "HTTP",
			Realm:                   "All",
			ServiceGroups:           []string{"web-svcs"},
			State:                   domain.ServiceCritical,
			StateType:               domain.StateSoft,
			Flapping:                true,
			InDowntime:              false,
			Acknowledged:            false,
			ActiveChecksEnabled:     true,
			NotificationsEnabled:    true,
			EffectiveBusinessImpact: domain.ImpactCritical,
			Output:                  "svc flapping soft",
			UpdatedAt:               now,
		},
		{
			HostName:                "h-dt-ack-hard",
			Description:             "CPU",
			Realm:                   "All",
			ServiceGroups:           []string{"sys-svcs"},
			State:                   domain.ServiceWarning,
			StateType:               domain.StateHard,
			Flapping:                false,
			InDowntime:              true,
			Acknowledged:            true,
			ActiveChecksEnabled:     true,
			NotificationsEnabled:    false,
			EffectiveBusinessImpact: domain.ImpactHigh,
			Output:                  "svc dt ack no-notif",
			UpdatedAt:               now,
		},
		{
			HostName:                "h-checks-off",
			Description:             "PG",
			Realm:                   "All",
			ServiceGroups:           []string{"db-svcs"},
			State:                   domain.ServiceOK,
			StateType:               domain.StateHard,
			Flapping:                false,
			InDowntime:              false,
			Acknowledged:            false,
			ActiveChecksEnabled:     false,
			NotificationsEnabled:    true,
			EffectiveBusinessImpact: domain.ImpactMedium,
			Output:                  "svc checks disabled",
			UpdatedAt:               now,
		},
		{
			HostName:                "h-clean",
			Description:             "PING",
			Realm:                   "All",
			ServiceGroups:           []string{"web-svcs"},
			State:                   domain.ServiceOK,
			StateType:               domain.StateHard,
			Flapping:                false,
			InDowntime:              false,
			Acknowledged:            false,
			ActiveChecksEnabled:     true,
			NotificationsEnabled:    true,
			EffectiveBusinessImpact: domain.ImpactLow,
			Output:                  "svc nominal",
			UpdatedAt:               now,
		},
	}
	for _, svc := range svcs {
		if err := st.UpsertServiceStatus(ctx, svc); err != nil {
			t.Fatalf("UpsertServiceStatus %s/%s: %v", svc.HostName, svc.Description, err)
		}
	}

	hostCases := []struct {
		name   string
		filter store.HostFilter
		want   []string
	}{
		{"flapping=true", store.HostFilter{Flapping: boolPtr(true)}, []string{"h-flap-soft"}},
		{"flapping=false", store.HostFilter{Flapping: boolPtr(false)}, []string{"h-checks-off", "h-clean", "h-dt-ack-hard"}},
		{"in_downtime=true", store.HostFilter{InDowntime: boolPtr(true)}, []string{"h-dt-ack-hard"}},
		{"in_downtime=false", store.HostFilter{InDowntime: boolPtr(false)}, []string{"h-checks-off", "h-clean", "h-flap-soft"}},
		{"acknowledged=true", store.HostFilter{Acknowledged: boolPtr(true)}, []string{"h-dt-ack-hard"}},
		{"acknowledged=false", store.HostFilter{Acknowledged: boolPtr(false)}, []string{"h-checks-off", "h-clean", "h-flap-soft"}},
		{"state_type=soft", store.HostFilter{StateType: "SOFT"}, []string{"h-flap-soft"}},
		{"state_type=hard", store.HostFilter{StateType: "hard"}, []string{"h-checks-off", "h-clean", "h-dt-ack-hard"}},
		{"state_type=invalid", store.HostFilter{StateType: "bogus"}, []string{}},
		{"checks_disabled=true", store.HostFilter{ChecksDisabled: boolPtr(true)}, []string{"h-checks-off"}},
		{"checks_disabled=false", store.HostFilter{ChecksDisabled: boolPtr(false)}, []string{"h-clean", "h-dt-ack-hard", "h-flap-soft"}},
		{"notifications_disabled=true", store.HostFilter{NotificationsDisabled: boolPtr(true)}, []string{"h-dt-ack-hard"}},
		{"notifications_disabled=false", store.HostFilter{NotificationsDisabled: boolPtr(false)}, []string{"h-checks-off", "h-clean", "h-flap-soft"}},
		{"combined_hostgroup_and_facets", store.HostFilter{
			HostGroup:      "prod",
			StateType:      "hard",
			ChecksDisabled: boolPtr(true),
		}, []string{"h-checks-off"}},
	}

	for _, tc := range hostCases {
		t.Run("Host/"+tc.name, func(t *testing.T) {
			list, err := st.ListHosts(ctx, tc.filter)
			if err != nil {
				t.Fatalf("ListHosts: %v", err)
			}
			if got := hostNames(list); !slices.Equal(got, tc.want) {
				t.Fatalf("ListHosts got %v, want %v", got, tc.want)
			}

			page, total, err := st.ListHostsPage(ctx, tc.filter)
			if err != nil {
				t.Fatalf("ListHostsPage: %v", err)
			}
			if total != len(tc.want) || !slices.Equal(hostNames(page), tc.want) {
				t.Fatalf("ListHostsPage got %v (total=%d), want %v", hostNames(page), total, tc.want)
			}

			// Keyset pagination with Limit=1 across all matching rows.
			var collected []string
			cur := ""
			firstTotal := -99
			for {
				f := tc.filter
				f.Limit = 1
				f.Cursor = cur
				f.SkipCount = cur != ""
				chunk, nextCur, tot, err := st.ListHostsKeyset(ctx, f)
				if err != nil {
					t.Fatalf("ListHostsKeyset(cursor=%q): %v", cur, err)
				}
				if cur == "" {
					firstTotal = tot
				} else if tot != -1 {
					t.Fatalf("expected SkipCount total=-1, got %d", tot)
				}
				collected = append(collected, hostNames(chunk)...)
				if nextCur == "" {
					break
				}
				cur = nextCur
			}
			if firstTotal != len(tc.want) || !slices.Equal(collected, tc.want) {
				t.Fatalf("ListHostsKeyset collected %v (total=%d), want %v", collected, firstTotal, tc.want)
			}
		})
	}

	svcCases := []struct {
		name   string
		filter store.ServiceFilter
		want   []string
	}{
		{"flapping=true", store.ServiceFilter{Flapping: boolPtr(true)}, []string{"h-flap-soft/HTTP"}},
		{"flapping=false", store.ServiceFilter{Flapping: boolPtr(false)}, []string{"h-checks-off/PG", "h-clean/PING", "h-dt-ack-hard/CPU"}},
		{"in_downtime=true", store.ServiceFilter{InDowntime: boolPtr(true)}, []string{"h-dt-ack-hard/CPU"}},
		{"in_downtime=false", store.ServiceFilter{InDowntime: boolPtr(false)}, []string{"h-checks-off/PG", "h-clean/PING", "h-flap-soft/HTTP"}},
		{"acknowledged=true", store.ServiceFilter{Acknowledged: boolPtr(true)}, []string{"h-dt-ack-hard/CPU"}},
		{"acknowledged=false", store.ServiceFilter{Acknowledged: boolPtr(false)}, []string{"h-checks-off/PG", "h-clean/PING", "h-flap-soft/HTTP"}},
		{"state_type=soft", store.ServiceFilter{StateType: "soft"}, []string{"h-flap-soft/HTTP"}},
		{"state_type=hard", store.ServiceFilter{StateType: "HARD"}, []string{"h-checks-off/PG", "h-clean/PING", "h-dt-ack-hard/CPU"}},
		{"state_type=invalid", store.ServiceFilter{StateType: "nope"}, []string{}},
		{"checks_disabled=true", store.ServiceFilter{ChecksDisabled: boolPtr(true)}, []string{"h-checks-off/PG"}},
		{"checks_disabled=false", store.ServiceFilter{ChecksDisabled: boolPtr(false)}, []string{"h-clean/PING", "h-dt-ack-hard/CPU", "h-flap-soft/HTTP"}},
		{"notifications_disabled=true", store.ServiceFilter{NotificationsDisabled: boolPtr(true)}, []string{"h-dt-ack-hard/CPU"}},
		{"notifications_disabled=false", store.ServiceFilter{NotificationsDisabled: boolPtr(false)}, []string{"h-checks-off/PG", "h-clean/PING", "h-flap-soft/HTTP"}},
		{"hostgroup=prod", store.ServiceFilter{HostGroup: "prod"}, []string{"h-checks-off/PG", "h-flap-soft/HTTP"}},
		{"hostgroup=linux", store.ServiceFilter{HostGroup: "linux"}, []string{"h-dt-ack-hard/CPU", "h-flap-soft/HTTP"}},
		{"hostgroup=nonexistent", store.ServiceFilter{HostGroup: "does-not-exist"}, []string{}},
		{"hostgroup_and_servicegroup", store.ServiceFilter{HostGroup: "prod", ServiceGroup: "web-svcs"}, []string{"h-flap-soft/HTTP"}},
		{"hostgroup_and_facets", store.ServiceFilter{
			HostGroup:             "linux",
			InDowntime:            boolPtr(true),
			NotificationsDisabled: boolPtr(true),
		}, []string{"h-dt-ack-hard/CPU"}},
	}

	for _, tc := range svcCases {
		t.Run("Service/"+tc.name, func(t *testing.T) {
			list, err := st.ListServices(ctx, tc.filter)
			if err != nil {
				t.Fatalf("ListServices: %v", err)
			}
			if got := serviceIDs(list); !slices.Equal(got, tc.want) {
				t.Fatalf("ListServices got %v, want %v", got, tc.want)
			}

			page, total, err := st.ListServicesPage(ctx, tc.filter)
			if err != nil {
				t.Fatalf("ListServicesPage: %v", err)
			}
			if total != len(tc.want) || !slices.Equal(serviceIDs(page), tc.want) {
				t.Fatalf("ListServicesPage got %v (total=%d), want %v", serviceIDs(page), total, tc.want)
			}

			// Keyset pagination with Limit=1 across all matching rows (also test impact sort with hostgroup).
			var collected []string
			cur := ""
			firstTotal := -99
			for {
				f := tc.filter
				f.Limit = 1
				f.Cursor = cur
				f.SkipCount = cur != ""
				chunk, nextCur, tot, err := st.ListServicesKeyset(ctx, f)
				if err != nil {
					t.Fatalf("ListServicesKeyset(cursor=%q): %v", cur, err)
				}
				if cur == "" {
					firstTotal = tot
				} else if tot != -1 {
					t.Fatalf("expected SkipCount total=-1, got %d", tot)
				}
				collected = append(collected, serviceIDs(chunk)...)
				if nextCur == "" {
					break
				}
				cur = nextCur
			}
			if firstTotal != len(tc.want) || !slices.Equal(collected, tc.want) {
				t.Fatalf("ListServicesKeyset collected %v (total=%d), want %v", collected, firstTotal, tc.want)
			}
		})
	}

	// Verify mixed-direction keyset sort ("impact" and "state") with HostGroup + facets on services.
	for _, sortKey := range []string{"impact", "state"} {
		f := store.ServiceFilter{
			HostGroup: "prod",
			Sort:      sortKey,
			Limit:     1,
		}
		p1, cur, tot, err := st.ListServicesKeyset(ctx, f)
		if err != nil || tot != 2 || cur == "" || len(p1) != 1 || p1[0].HostName != "h-flap-soft" {
			t.Fatalf("ListServicesKeyset(sort=%s, hostgroup=prod) p1 mismatch: %+v cur=%q tot=%d err=%v", sortKey, p1, cur, tot, err)
		}
		f.Cursor = cur
		f.SkipCount = true
		p2, cur2, tot2, err := st.ListServicesKeyset(ctx, f)
		if err != nil || tot2 != -1 || cur2 != "" || len(p2) != 1 || p2[0].HostName != "h-checks-off" {
			t.Fatalf("ListServicesKeyset(sort=%s, hostgroup=prod) p2 mismatch: %+v cur=%q tot=%d err=%v", sortKey, p2, cur2, tot2, err)
		}
	}

	// Verify CompactExport projection preserves all CSV-emitted fields across every store backend.
	compactHosts, _, _, err := st.ListHostsKeyset(ctx, store.HostFilter{
		HostGroup:     "prod",
		CompactExport: true,
		SkipCount:     true,
		Limit:         10,
	})
	if err != nil || len(compactHosts) != 2 {
		t.Fatalf("CompactExport ListHostsKeyset got %d err=%v", len(compactHosts), err)
	}
	if compactHosts[0].Name != "h-checks-off" || compactHosts[0].ActiveChecksEnabled || !compactHosts[0].NotificationsEnabled || !slices.Contains(compactHosts[0].HostGroups, "prod") {
		t.Fatalf("CompactExport host lost emitted field: %+v", compactHosts[0])
	}

	compactSvcs, _, _, err := st.ListServicesKeyset(ctx, store.ServiceFilter{
		HostGroup:     "prod",
		CompactExport: true,
		SkipCount:     true,
		Limit:         10,
	})
	if err != nil || len(compactSvcs) != 2 {
		t.Fatalf("CompactExport ListServicesKeyset got %d err=%v", len(compactSvcs), err)
	}
	if compactSvcs[0].HostName != "h-checks-off" || compactSvcs[0].Description != "PG" || compactSvcs[0].ActiveChecksEnabled || !slices.Contains(compactSvcs[0].ServiceGroups, "db-svcs") {
		t.Fatalf("CompactExport service lost emitted field: %+v", compactSvcs[0])
	}

	// Verify single-pass snapshot streaming parity on memory / docstore backends.
	if es, ok := any(st).(store.ExportStreamStore); ok {
		var gotTrunc bool
		var streamed []string
		if err := es.StreamHostsExport(ctx, store.HostFilter{Sort: "name"}, 1, 2,
			func(trunc bool) error { gotTrunc = trunc; return nil },
			func(batch []domain.HostStatus) error {
				streamed = append(streamed, hostNames(batch)...)
				return nil
			},
		); err != nil {
			t.Fatalf("StreamHostsExport: %v", err)
		}
		if !gotTrunc || !slices.Equal(streamed, []string{"h-checks-off", "h-clean"}) {
			t.Fatalf("StreamHostsExport mismatch: trunc=%v streamed=%v", gotTrunc, streamed)
		}

		var svcTrunc bool
		var streamedSvcs []string
		if err := es.StreamServicesExport(ctx, store.ServiceFilter{HostGroup: "prod", Sort: "name"}, 1, 2,
			func(trunc bool) error { svcTrunc = trunc; return nil },
			func(batch []domain.ServiceStatus) error {
				streamedSvcs = append(streamedSvcs, serviceIDs(batch)...)
				return nil
			},
		); err != nil {
			t.Fatalf("StreamServicesExport: %v", err)
		}
		if svcTrunc || !slices.Equal(streamedSvcs, []string{"h-checks-off/PG", "h-flap-soft/HTTP"}) {
			t.Fatalf("StreamServicesExport mismatch: trunc=%v streamed=%v", svcTrunc, streamedSvcs)
		}
	}
}
