// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"reflect"
	"strings"
	"testing"
)

func TestTablesOfTheConfiguration(t *testing.T) {
	st := newConfiguredStore(t)
	for _, tc := range []struct {
		query string
		want  [][]any
	}{
		{"GET contacts\nColumns: name email\n", [][]any{{"alice", "alice@example.com"}, {"bob", ""}}},
		{"GET contactgroups\nColumns: name members\n", [][]any{{"ops", []string{"alice"}}, {"dba", []string(nil)}}},
		{"GET commands\nColumns: name line\n", [][]any{{"check_http", "check_http --password hunter2"}}},
		{"GET timeperiods\nColumns: name alias\n", [][]any{{"24x7", "Always"}}},
		{"GET status\nColumns: enable_notifications interval_length\n", [][]any{{0, 30}}},
		{"GET hosts\nColumns: name contacts\nFilter: name = web-01\n", [][]any{{"web-01", []string{"alice"}}}},
		{"GET hosts\nColumns: name pnpgraph_present\nSort: name asc\n", [][]any{{"db-01", 0}, {"web-01", 1}, {"web-02", 0}}},
		{"GET services\nColumns: description pnpgraph_present\n", [][]any{{"HTTP", 1}}},
	} {
		if got := query(t, st, tc.query); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q\n got %#v\nwant %#v", tc.query, got, tc.want)
		}
	}
	if line := queryAs(t, st, ExecuteOptions{Role: "operator"}, "GET commands\nColumns: line\n")[0][0].(string); strings.Contains(line, "hunter2") {
		t.Errorf("an operator reads the password of a command: %s", line)
	}
	if line := queryAs(t, st, ExecuteOptions{Role: "viewer"}, "GET commands\nColumns: line\n")[0][0]; line != "[REDACTED]" {
		t.Errorf("a viewer reads a command: %v", line)
	}
}

func TestTablesByGroup(t *testing.T) {
	st := newConfiguredStore(t)
	for _, tc := range []struct {
		query string
		want  [][]any
	}{
		{"GET hostsbygroup\nColumns: name hostgroup_name\nSort: name asc\n", [][]any{{"db-01", "db"}, {"web-01", "web"}, {"web-02", "web"}}},
		{"GET servicesbygroup\nColumns: host_name description servicegroup_name\n", [][]any{{"web-01", "HTTP", "http"}}},
		{"GET servicesbyhostgroup\nColumns: host_name description hostgroup_name\n", [][]any{{"web-01", "HTTP", "web"}}},
	} {
		if got := query(t, st, tc.query); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q\n got %#v\nwant %#v", tc.query, got, tc.want)
		}
	}
}

// Every column of every table is announced, and every table that is announced answers.
func TestColumnsTable(t *testing.T) {
	st := newConfiguredStore(t)
	announced := make(map[string]int)
	for _, row := range query(t, st, "GET columns\nColumns: table name\n") {
		announced[row[0].(string)]++
	}
	for table, columns := range validTableColumns {
		if announced[table] != len(columns) {
			t.Errorf("%d columns of %s announced, want %d", announced[table], table, len(columns))
		}
		query(t, st, "GET "+table+"\n")
	}
	if len(announced) != len(validTableColumns) {
		t.Errorf("%d tables announced, want %d", len(announced), len(validTableColumns))
	}
}

func TestAuthUser(t *testing.T) {
	st := newConfiguredStore(t)
	for _, tc := range []struct {
		query string
		want  [][]any
	}{
		{"GET hosts\nColumns: name\nAuthUser: alice\n", [][]any{{"web-01"}}},
		{"GET services\nColumns: host_name description\nAuthUser: bob\n", [][]any{{"web-01", "HTTP"}}},
		{"GET contacts\nColumns: name\nAuthUser: alice\n", [][]any{{"alice"}}},
		{"GET contactgroups\nColumns: name\nAuthUser: alice\n", [][]any{{"ops"}}},
		{"GET hosts\nColumns: name\nAuthUser: stranger\n", [][]any{}},
	} {
		if got := queryAs(t, st, ExecuteOptions{Role: "operator"}, tc.query); len(got) != len(tc.want) || (len(got) > 0 && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("%q: %v, want %v", tc.query, got, tc.want)
		}
	}
	pinned := ExecuteOptions{Role: "viewer", AuthUser: "alice"}
	if got := queryAs(t, st, pinned, "GET hosts\nColumns: name\n"); !reflect.DeepEqual(got, [][]any{{"web-01"}}) {
		t.Errorf("a caller tied to alice sees %v", got)
	}
	if _, err := ExecuteWithOptions(t.Context(), st, "GET hosts\nAuthUser: bob\n", pinned); StatusCode(err) != 403 {
		t.Errorf("a caller tied to alice asked as bob: %v", err)
	}
}
