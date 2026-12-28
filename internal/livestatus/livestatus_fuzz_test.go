// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"bufio"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func newFuzzStore() store.Store {
	ctx := context.Background()
	st := memory.New()
	now := time.Unix(1700000000, 0).UTC()

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", Alias: "Web 01", Address: "10.0.0.1", Realm: "Europe",
		HostGroups: []string{"web", "prod"}, State: domain.HostUp, StateType: domain.StateHard,
		Output: "OK - host alive", BusinessImpact: domain.ImpactHigh, EffectiveBusinessImpact: domain.ImpactHigh,
		LastCheck: &now, UpdatedAt: now,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "gw-01", Alias: "Gateway", Address: "10.0.0.254", Realm: "US",
		HostGroups: []string{"network"}, State: domain.HostDown, StateType: domain.StateHard,
		Output: "CRITICAL - link down", IsProblem: true, BusinessImpact: domain.ImpactCritical,
		EffectiveBusinessImpact: domain.ImpactCritical, LastCheck: &now, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "web-01", Description: "HTTP", DisplayName: "HTTP", Realm: "Europe",
		ServiceGroups: []string{"http"}, State: domain.ServiceOK, StateType: domain.StateHard,
		Output: "HTTP OK 12ms", LatencyMs: 12.5, BusinessImpact: domain.ImpactHigh,
		EffectiveBusinessImpact: domain.ImpactHigh, LastCheck: &now, UpdatedAt: now,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "gw-01", Description: "BGP", DisplayName: "BGP", Realm: "US",
		ServiceGroups: []string{"net"}, State: domain.ServiceCritical, StateType: domain.StateHard,
		Output: "CRITICAL - peer down", IsProblem: true, BusinessImpact: domain.ImpactCritical,
		EffectiveBusinessImpact: domain.ImpactCritical, LastCheck: &now, UpdatedAt: now,
	})
	_ = st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-1", ObjectType: domain.ObjectHost, HostName: "web-01", Author: "admin",
		Comment: "maintenance", StartTime: now, EndTime: now.Add(time.Hour), Active: true, CreatedAt: now,
	})
	_ = st.UpsertComment(ctx, domain.Comment{
		ID: "c-1", ObjectType: domain.ObjectHost, HostName: "gw-01", Author: "ops",
		Content: "investigating", Persistent: true, CreatedAt: now,
	})
	_ = st.UpsertDaemon(ctx, domain.DaemonInfo{
		Name: "broker-1", Role: domain.RoleBroker, Realm: "All", Address: "127.0.0.1", Port: 7772,
		Active: true, Healthy: true, Version: "2.0.0", LastHeartbeat: now, StartedAt: now,
	})
	return st
}

func FuzzParseLivestatusQuery(f *testing.F) {
	seeds := []string{
		"GET hosts\nColumns: name state output\nFilter: state = 1\nOutputFormat: json\nLimit: 10\n",
		"GET hosts\r\nColumns: name groups\r\nFilter: state = 0\r\nFilter: state = 1\r\nOr: 2\r\nFilter: groups >= prod\r\nResponseHeader: fixed16\r\nKeepAlive: on\r\nColumnHeaders: on\r\n\r\n",
		"GET services\nFilter: description ~ ^http\nFilter: host_name !~ gw\nAnd: 2\nOutputFormat: csv\nColumnHeaders: on\n",
		"GET services\nStats: state = 0\nStats: state = 2\nStatsOr: 2\nStats: is_problem = 1\nStatsAnd: 2\n",
		"GET hostgroups\nColumns: name num_hosts num_services_crit\nFilter: num_hosts >= 1\n",
		"GET servicegroups\nColumns: name members worst_service_state\n",
		"GET downtimes\nFilter: active = 1\n",
		"GET comments\nFilter: persistent = 1\n",
		"GET status\nColumns: total_hosts total_services root_problems livestatus_version\n",
		"GET daemons\nFilter: healthy = 1\n",

		// Malformed / boundary queries
		"",
		"\n\n\r\n",
		"POST hosts\n",
		"GET\n",
		"GET hosts extra\n",
		"GET nonexistent\n",
		"GET hosts\nColumns:\n",
		"GET hosts\nColumns: name unknown_col\n",
		"GET hosts\nNoColonHeader\n",
		"GET hosts\nUnknownHeader: value\n",
		"GET hosts\nFilter: onlyone\n",
		"GET hosts\nFilter: state ?? 1\n",
		"GET hosts\nFilter: name ~ [unclosed\n",
		"GET hosts\nFilter: name ~ " + strings.Repeat("a", maxFilterRegexLen+10) + "\n",
		"GET hosts\nOr: 2\n",
		"GET hosts\nFilter: state = 0\nAnd: 0\n",
		"GET hosts\nFilter: state = 0\nAnd: -1\n",
		"GET hosts\nFilter: state = 0\nOr: 5\n",
		"GET hosts\nLimit: -5\n",
		"GET hosts\nLimit: abc\n",
		"GET hosts\nLimit: 999999999999\n",
		"GET hosts\nOutputFormat: xml\n",
		"GET hosts\nResponseHeader: bogus\n",
		"GET hosts\nKeepAlive: maybe\n",
		"GET hosts\nColumnHeaders: maybe\n",
		"GET hosts\n" + strings.Repeat("Filter: state = 0\n", maxQueryFilters+2),
		strings.Repeat("X", 5000),
		"GET hosts\nFilter: name = \x00\xff\xfe\n",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	st := newFuzzStore()
	ctx := context.Background()

	f.Fuzz(func(t *testing.T, raw string) {
		const maxBlockSize = 4096

		// Exercise the bounded TCP line/block reader with a small internal buffer
		// so multi-fragment lines and size limits are thoroughly covered.
		block, _, readErr := readQueryBlock(bufio.NewReaderSize(strings.NewReader(raw), 64), maxBlockSize)
		if readErr == nil && len(block) > maxBlockSize+1 {
			t.Fatalf("readQueryBlock exceeded maxBlockSize (%d > %d)", len(block), maxBlockSize)
		}

		if len(raw) > 8192 {
			return
		}

		fixed16, _ := inspectRawHints(raw)
		_, _ = parseQuery(raw)

		res, err := Execute(ctx, st, raw)
		if err != nil {
			code := StatusCode(err)
			_ = FormatError(code, err.Error(), fixed16)
			return
		}
		_ = FormatResponse(res, res.OutputFormat, res.Fixed16)
		_ = FormatResponse(res, "csv", true)
		_ = FormatResponse(res, "json", false)
	})
}
