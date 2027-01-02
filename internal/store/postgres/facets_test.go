// SPDX-License-Identifier: AGPL-3.0-or-later

package postgres

import (
	"strings"
	"testing"

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
)

func TestBuildHostFilterWhere_Facets(t *testing.T) {
	tVal := true
	fVal := false

	where, args, needsMeta := buildHostFilterWhere(store.HostFilter{
		Flapping:              &tVal,
		InDowntime:            &fVal,
		Acknowledged:          &tVal,
		StateType:             "SOFT",
		ChecksDisabled:        &tVal,
		NotificationsDisabled: &fVal,
	})
	if needsMeta {
		t.Fatalf("facet-only host filter should not require host_metadata join")
	}
	for _, want := range []string{
		"hs.flapping = TRUE",
		"hs.in_downtime = FALSE",
		"hs.acknowledged = TRUE",
		"hs.state_type = $1",
		"hs.active_checks_enabled = FALSE",
		"hs.notifications_enabled = TRUE",
	} {
		if !strings.Contains(where, want) {
			t.Errorf("host WHERE missing %q: %s", want, where)
		}
	}
	if len(args) != 1 || args[0] != int(domain.StateSoft) {
		t.Fatalf("unexpected host args: %#v", args)
	}

	// Invalid state_type produces an unsatisfiable FALSE clause.
	whereInvalid, argsInvalid, _ := buildHostFilterWhere(store.HostFilter{StateType: "invalid"})
	if !strings.Contains(whereInvalid, "FALSE") || len(argsInvalid) != 0 {
		t.Fatalf("invalid host state_type expected FALSE clause, got where=%q args=%v", whereInvalid, argsInvalid)
	}
}

func TestBuildServiceFilterWhere_FacetsAndHostGroup(t *testing.T) {
	tVal := true
	fVal := false

	where, args, needsMeta := buildServiceFilterWhere(store.ServiceFilter{
		HostGroup:             "prod-linux",
		Flapping:              &fVal,
		InDowntime:            &tVal,
		Acknowledged:          &fVal,
		StateType:             "hard",
		ChecksDisabled:        &fVal,
		NotificationsDisabled: &tVal,
	})
	if needsMeta {
		t.Fatalf("hostgroup subquery + facets should not require service_metadata join in count query")
	}
	for _, want := range []string{
		"ss.host_name IN (SELECT hm_hg.name FROM host_metadata hm_hg WHERE hm_hg.host_groups @> $1::jsonb)",
		"ss.flapping = FALSE",
		"ss.in_downtime = TRUE",
		"ss.acknowledged = FALSE",
		"ss.state_type = $2",
		"ss.active_checks_enabled = TRUE",
		"ss.notifications_enabled = FALSE",
	} {
		if !strings.Contains(where, want) {
			t.Errorf("service WHERE missing %q: %s", want, where)
		}
	}
	if len(args) != 2 || args[0] != `["prod-linux"]` || args[1] != int(domain.StateHard) {
		t.Fatalf("unexpected service args: %#v", args)
	}

	// Verify count SQL works without service_metadata join when only HostGroup + facets are set.
	countSQL := serviceCountSQL(where, needsMeta)
	if strings.Contains(countSQL, "LEFT JOIN service_metadata") {
		t.Fatalf("unexpected service_metadata join in countSQL: %s", countSQL)
	}

	// Verify keyset SQL embeds the HostGroup + facet baseWhere cleanly across all 3 UNION ALL branches.
	for _, sortKey := range []string{"name", "impact", "state"} {
		sql, kArgs := buildServiceKeysetSQL(
			store.ServiceFilter{Sort: sortKey, Limit: 25, OmitLongOutput: true},
			sortKey,
			where,
			args,
			true,
			store.ServiceCursor{Sort: sortKey, Impact: 3, State: 2, HostName: "h1", Description: "HTTP"},
		)
		if !strings.Contains(sql, "hm_hg.host_groups @> $1::jsonb") || !strings.Contains(sql, "ss.notifications_enabled = FALSE") {
			t.Errorf("service keyset(%s) lost facet/hostgroup WHERE: %s", sortKey, sql)
		}
		if len(kArgs) <= len(args) {
			t.Errorf("service keyset(%s) missing cursor args: %v", sortKey, kArgs)
		}
	}

	// Invalid state_type produces FALSE.
	whereInvalid, _, _ := buildServiceFilterWhere(store.ServiceFilter{StateType: "bogus"})
	if !strings.Contains(whereInvalid, "FALSE") {
		t.Fatalf("invalid service state_type expected FALSE clause, got %q", whereInvalid)
	}
}

func TestBuildCompactExportKeysetSQL_SkipsUnusedJSONBAndAckComment(t *testing.T) {
	tVal := true
	hWhere, hArgs, _ := buildHostFilterWhere(store.HostFilter{Flapping: &tVal})
	for _, sortKey := range []string{"name", "impact", "state"} {
		for _, hasCursor := range []bool{false, true} {
			sql, _ := buildHostKeysetSQL(
				store.HostFilter{Sort: sortKey, Limit: 1000, OmitLongOutput: true, CompactExport: true},
				sortKey,
				hWhere,
				hArgs,
				hasCursor,
				store.HostCursor{Sort: sortKey, Impact: 3, State: 1, Name: "h-1"},
			)
			for _, want := range []string{
				"hs.name", "hm.alias", "hm.address", "hs.realm", "hm.host_groups",
				"hs.state", "hs.state_type", "hs.attempt", "hs.max_attempts",
				"hs.business_impact", "hs.effective_business_impact",
				"hs.acknowledged", "hs.in_downtime", "hs.flapping",
				"hs.active_checks_enabled", "hs.notifications_enabled",
				"hs.is_problem", "hs.is_impact", "hs.last_check", "hs.last_state_change", "hs.output",
			} {
				if !strings.Contains(sql, want) {
					t.Errorf("host compact export SQL (sort=%s, cursor=%v) missing %q: %s", sortKey, hasCursor, want, sql)
				}
			}
			for _, forbid := range []string{
				"perfdata", "state_history", "source_problems", "impacts",
				"active_modulations", "parents", "custom_vars", "ack_comment", "long_output",
			} {
				if strings.Contains(sql, forbid) {
					t.Errorf("host compact export SQL (sort=%s, cursor=%v) must omit %q: %s", sortKey, hasCursor, forbid, sql)
				}
			}
		}
	}

	sWhere, sArgs, _ := buildServiceFilterWhere(store.ServiceFilter{Flapping: &tVal})
	for _, sortKey := range []string{"name", "impact", "state"} {
		for _, hasCursor := range []bool{false, true} {
			sql, _ := buildServiceKeysetSQL(
				store.ServiceFilter{Sort: sortKey, Limit: 1000, OmitLongOutput: true, CompactExport: true},
				sortKey,
				sWhere,
				sArgs,
				hasCursor,
				store.ServiceCursor{Sort: sortKey, Impact: 3, State: 2, HostName: "h-1", Description: "HTTP"},
			)
			for _, want := range []string{
				"ss.host_name", "ss.description", "sm.display_name", "ss.realm", "sm.service_groups",
				"ss.state", "ss.state_type", "ss.attempt", "ss.max_attempts",
				"ss.business_impact", "ss.effective_business_impact",
				"ss.acknowledged", "ss.in_downtime", "ss.flapping",
				"ss.active_checks_enabled", "ss.notifications_enabled",
				"ss.is_problem", "ss.is_impact", "sm.bp_rule", "ss.last_check", "ss.last_state_change", "ss.output",
			} {
				if !strings.Contains(sql, want) {
					t.Errorf("service compact export SQL (sort=%s, cursor=%v) missing %q: %s", sortKey, hasCursor, want, sql)
				}
			}
			for _, forbid := range []string{
				"perfdata", "state_history", "source_problems", "impacts",
				"active_modulations", "custom_vars", "ack_comment", "long_output",
			} {
				if strings.Contains(sql, forbid) {
					t.Errorf("service compact export SQL (sort=%s, cursor=%v) must omit %q: %s", sortKey, hasCursor, forbid, sql)
				}
			}
		}
	}
}

func TestBuildHasMoreSQL_BoundedExistsWithoutCount(t *testing.T) {
	whereNoMeta, argsNoMeta, needsMeta := buildHostFilterWhere(store.HostFilter{Realm: "EU"})
	if needsMeta {
		t.Fatal("realm-only host filter should not require metadata join")
	}
	sqlNoMeta, probeArgs := buildHostHasMoreSQL(whereNoMeta, needsMeta, argsNoMeta, 50_000)
	if strings.Contains(sqlNoMeta, "COUNT(") || strings.Contains(sqlNoMeta, "LEFT JOIN host_metadata") {
		t.Fatalf("unexpected COUNT or metadata join in bounded host probe: %s", sqlNoMeta)
	}
	if !strings.Contains(sqlNoMeta, "SELECT EXISTS (SELECT 1 FROM host_states hs") || !strings.Contains(sqlNoMeta, "LIMIT 1 OFFSET $2)") {
		t.Fatalf("unexpected bounded host probe SQL: %s", sqlNoMeta)
	}
	if len(probeArgs) != 2 || probeArgs[1] != 50_000 {
		t.Fatalf("unexpected host probe args: %#v", probeArgs)
	}

	sWhere, sArgs, sNeedsMeta := buildServiceFilterWhere(store.ServiceFilter{ServiceGroup: "web"})
	if !sNeedsMeta {
		t.Fatal("servicegroup filter must require service_metadata join")
	}
	sSQL, sProbeArgs := buildServiceHasMoreSQL(sWhere, sNeedsMeta, sArgs, 50_000)
	if strings.Contains(sSQL, "COUNT(") || !strings.Contains(sSQL, "LEFT JOIN service_metadata") || !strings.Contains(sSQL, "LIMIT 1 OFFSET $2)") {
		t.Fatalf("unexpected bounded service probe SQL: %s", sSQL)
	}
	if len(sProbeArgs) != 2 || sProbeArgs[1] != 50_000 {
		t.Fatalf("unexpected service probe args: %#v", sProbeArgs)
	}
}
