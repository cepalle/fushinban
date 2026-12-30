// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

type extendedMockStore struct {
	*memory.Store
	contacts      []domain.Contact
	contactGroups []domain.ContactGroup
	commands      []domain.Command
	timePeriods   []domain.TimePeriod
	status        map[string]any
	visibleHosts  map[string]map[string]bool
	extraLogs     []map[string]any
}

func (s *extendedMockStore) ListContacts(_ context.Context) ([]domain.Contact, error) {
	return s.contacts, nil
}
func (s *extendedMockStore) ListContactGroups(_ context.Context) ([]domain.ContactGroup, error) {
	return s.contactGroups, nil
}
func (s *extendedMockStore) ListCommands(_ context.Context) ([]domain.Command, error) {
	return s.commands, nil
}
func (s *extendedMockStore) ListTimePeriods(_ context.Context) ([]domain.TimePeriod, error) {
	return s.timePeriods, nil
}
func (s *extendedMockStore) ProgramStatus(_ context.Context) (map[string]any, error) {
	return s.status, nil
}
func (s *extendedMockStore) VisibleObjectsForContact(_ context.Context, contact string) (map[string]bool, map[domain.ServiceKey]bool, bool, error) {
	vh, ok := s.visibleHosts[contact]
	if !ok {
		return nil, nil, false, nil
	}
	return vh, nil, true, nil
}
func (s *extendedMockStore) ListExtraLogs(_ context.Context, _ int) ([]map[string]any, error) {
	return s.extraLogs, nil
}

func TestWave2_NewTablesStatsGroupByAuthUserCommandAndWrappedJSON(t *testing.T) {
	base := memory.New()
	ctx := context.Background()
	now := time.Now().UTC()

	_ = base.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-01", State: domain.HostUp, HostGroups: []string{"web"}, LatencyMs: 10, UpdatedAt: now,
	})
	_ = base.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "web-02", State: domain.HostDown, HostGroups: []string{"web"}, LatencyMs: 30, UpdatedAt: now,
	})
	_ = base.UpsertHostStatus(ctx, domain.HostStatus{
		Name: "db-01", State: domain.HostUp, HostGroups: []string{"db"}, LatencyMs: 5, UpdatedAt: now,
	})
	_ = base.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName: "web-01", Description: "HTTP", State: domain.ServiceOK, ServiceGroups: []string{"http"}, UpdatedAt: now,
	})

	st := &extendedMockStore{
		Store:         base,
		contacts:      []domain.Contact{{Name: "alice", Alias: "Alice", Email: "alice@example.com"}},
		contactGroups: []domain.ContactGroup{{Name: "ops", Alias: "Ops", Members: []string{"alice"}}},
		commands:      []domain.Command{{Name: "check_http", CommandLine: "builtin://check_http -H $HOSTADDRESS$"}},
		timePeriods:   []domain.TimePeriod{{Name: "24x7", Alias: "Always"}},
		status:        map[string]any{"enable_notifications": 0, "interval_length": 30},
		visibleHosts:  map[string]map[string]bool{"alice": {"web-01": true}},
		extraLogs:     []map[string]any{{"time": now.Unix(), "type": "HOST NOTIFICATION", "host_name": "web-01", "plugin_output": "notified"}},
	}

	// New tables
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"GET contacts\nColumns: name email\n", 1},
		{"GET contactgroups\nColumns: name members\n", 1},
		{"GET commands\nColumns: name line\n", 1},
		{"GET timeperiods\nColumns: name in\n", 1},
		{"GET hostsbygroup\nColumns: name hostgroup_name\n", 3},
		{"GET servicesbygroup\nColumns: host_name description servicegroup_name\n", 1},
		{"GET servicesbyhostgroup\nColumns: host_name description hostgroup_name\n", 1},
		{"GET columns\nFilter: table = contacts\n", 11},
	} {
		res, err := ExecuteWithOptions(ctx, st, tc.query, ExecuteOptions{Role: "admin"})
		if err != nil {
			t.Fatalf("query %q failed: %v", tc.query, err)
		}
		if res.Count != tc.want {
			t.Fatalf("query %q: count=%d, want %d (rows=%v)", tc.query, res.Count, tc.want, res.Rows)
		}
	}

	// Dynamic status
	sRes, err := ExecuteWithOptions(ctx, st, "GET status\nColumns: enable_notifications interval_length\n", ExecuteOptions{Role: "admin"})
	if err != nil || sRes.Rows[0][0] != 0 || sRes.Rows[0][1] != 30 {
		t.Fatalf("expected dynamic status (0, 30), got err=%v rows=%v", err, sRes.Rows)
	}

	// StatsGroupBy + sum/min/max/avg + Localtime
	aggRes, err := ExecuteWithOptions(ctx, st, "GET hosts\nStats: sum latency\nStats: min latency\nStats: max latency\nStats: avg latency\nStatsGroupBy: state\nLocaltime: 1700000000\nOutputFormat: wrapped_json\n", ExecuteOptions{Role: "admin"})
	if err != nil {
		t.Fatalf("stats query failed: %v", err)
	}
	if aggRes.Count != 2 {
		t.Fatalf("expected 2 grouped rows, got %v", aggRes.Rows)
	}
	code, wrapped := formatResponseParts(aggRes, "wrapped_json")
	if code != 200 {
		t.Fatalf("wrapped_json code=%d", code)
	}
	var parsed map[string]any
	if err := json.Unmarshal(wrapped, &parsed); err != nil {
		t.Fatalf("invalid wrapped_json: %v", err)
	}
	if int(parsed["total_count"].(float64)) != 2 {
		t.Fatalf("unexpected total_count: %v", parsed)
	}

	// AuthUser filtering
	authRes, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name\nAuthUser: alice\n", ExecuteOptions{Role: "operator"})
	if err != nil || authRes.Count != 1 || authRes.Rows[0][0] != "web-01" {
		t.Fatalf("expected AuthUser alice to see only web-01, got err=%v rows=%v", err, authRes.Rows)
	}

	// COMMAND requires admin/operator and calls CommandExecutor
	var gotCmd string
	cmdExec := func(_ context.Context, line, _ string) error {
		gotCmd = line
		return nil
	}
	if _, err := ExecuteWithOptions(ctx, st, "COMMAND [1700000000] ENABLE_NOTIFICATIONS\n", ExecuteOptions{Role: "viewer", CommandExecutor: cmdExec}); err == nil || StatusCode(err) != 403 {
		t.Fatalf("expected 403 for viewer COMMAND, got %v", err)
	}
	if _, err := ExecuteWithOptions(ctx, st, "COMMAND [1700000000] ENABLE_NOTIFICATIONS\n", ExecuteOptions{Role: "operator", CommandExecutor: cmdExec}); err != nil {
		t.Fatalf("expected operator COMMAND ok, got %v", err)
	}
	if !strings.Contains(gotCmd, "ENABLE_NOTIFICATIONS") {
		t.Fatalf("expected executor to receive command, got %q", gotCmd)
	}

	// Extra logs merged
	logRes, err := ExecuteWithOptions(ctx, st, "GET log\nFilter: type = HOST NOTIFICATION\n", ExecuteOptions{Role: "admin"})
	if err != nil || logRes.Count != 1 {
		t.Fatalf("expected extra log merged, got err=%v rows=%v", err, logRes.Rows)
	}

	// Unix socket stub on Windows returns an error
	if runtime.GOOS == "windows" {
		srv := NewTCPServer(TCPServerOptions{Store: st})
		if err := srv.ListenAndServeUnix(ctx, `\\invalid\live`); err == nil {
			t.Fatal("expected Windows ListenAndServeUnix stub to return error")
		}
	}
}
