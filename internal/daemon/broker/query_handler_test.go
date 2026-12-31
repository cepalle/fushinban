// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bufio"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
)

type queryClient struct {
	t    *testing.T
	conn net.Conn
	in   *bufio.Reader
}

func newQueryClient(t *testing.T, d *Daemon) *queryClient {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); NewQueryHandler(d, nil).ServeConn(t.Context(), server) }()
	t.Cleanup(func() { _ = client.Close(); <-done })
	if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return &queryClient{t, client, bufio.NewReader(client)}
}

func (c *queryClient) send(query string) {
	c.t.Helper()
	if _, err := io.WriteString(c.conn, query+"\x00"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *queryClient) read(delim byte) string {
	c.t.Helper()
	answer, err := c.in.ReadString(delim)
	if err != nil {
		c.t.Fatalf("after %q: %v", answer, err)
	}
	return strings.TrimSuffix(answer, "\x00")
}

func TestQueryHandler(t *testing.T) {
	brk, st, _ := newModuleBroker(t, map[string]any{"hash": "v1"})
	brk.arbiterURL, brk.arbiterURLs = "", nil
	soon := time.Now().Add(time.Minute)
	ctx := t.Context()
	for _, err := range []error{
		st.UpsertDaemon(ctx, domain.DaemonInfo{Name: "poller-1", Role: domain.RolePoller, Active: true, Healthy: true, Stats: domain.DaemonStats{ChecksInFlight: 3, ChecksExecuted: 12}}),
		st.UpsertDaemon(ctx, domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Active: true, Healthy: true}),
		st.UpsertHostStatus(ctx, domain.HostStatus{Name: "web", ActiveChecksEnabled: true, NextCheck: &soon}),
		st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "web", Description: "a", ActiveChecksEnabled: true, NextCheck: &soon}),
		st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "web", Description: "b", NextCheck: &soon}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	c := newQueryClient(t, brk)
	for query, wants := range map[string][]string{
		"@core programstatus": {"name=broker-1;"},
		"@core sinfo":         {"role=broker;"},
		"@core stats":         {"hosts=1;services=2;"},
		"@core loadctl":       {"jobs_max=0;", "jobs_running=3;", "changes=0;"},
		"@core squeuestats":   {"SERVICE_CHECK=1;COMMAND_CHECK=0;", ";HOST_CHECK=1;", ";SQUEUE_ENTRIES=2"},
		"@core help":          {"squeuestats"},
		"@help nerd":          {"unsubscribe <channel>"},
		"@wproc wpstats":      {"name=poller-1;pid=0;jobs_running=3;jobs_started=12\n"},
		"@nerd list":          {"hostchecks      Host check results\n", "opathchecks     Host and service checks in gource's log format\n"},
	} {
		c.send(query)
		wantIn(t, c.read(0), wants...)
	}
	for query, want := range map[string]string{
		"@core loadctl jobs_max=2": "403: Forbidden", // that is the business of the Pollers
		"@core restart":            "404: Not Found",
		"@wproc register name=x":   "404: Not Found",
		"@nerd subscribe nope":     "400: Bad Request",
	} {
		c := newQueryClient(t, brk)
		c.send(query)
		if got := c.read(0); got != want {
			t.Errorf("%s: %q", query, got)
		}
	}
}

func TestNERD(t *testing.T) {
	brk, st, _ := newModuleBroker(t, map[string]any{"hash": "v1"})
	ctx := t.Context()
	for _, h := range []domain.HostStatus{{Name: "gw"}, {Name: "sw", Parents: []string{"gw"}}, {Name: "db", Parents: []string{"sw", "gw"}}} {
		if err := st.UpsertHostStatus(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
	subscribed := func(channels ...string) func() bool {
		return func() bool {
			brk.nerd.mu.Lock()
			defer brk.nerd.mu.Unlock()
			n := 0
			for _, sub := range brk.nerd.subs {
				n += len(sub.channels)
			}
			return n == len(channels)
		}
	}
	wait := func(ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("too long")
			}
		}
	}
	c, paths := newQueryClient(t, brk), newQueryClient(t, brk)
	c.send("@nerd subscribe servicechecks")
	c.send("@nerd subscribe hostchecks")
	paths.send("@nerd subscribe opathchecks")
	wait(subscribed("servicechecks", "hostchecks", "opathchecks"))

	at := time.Unix(1700000000, 0)
	host := domain.HostStatus{Name: "db", State: domain.HostDown, LastState: domain.HostUp, Output: "lost", LastCheck: &at, CheckSource: "poller-1"}
	service := domain.ServiceStatus{HostName: "gw", Description: "Load", State: domain.ServiceWarning, LastState: domain.ServicePending, Output: "high", LastCheck: &at}
	brk.dispatchModules([]domain.Brok{mustBrok(t, 1, domain.BrokHostStatus, at, host)})
	brk.dispatchModules([]domain.Brok{mustBrok(t, 2, domain.BrokHostStatus, at, host), mustBrok(t, 3, domain.BrokServiceStatus, at, service)})
	for _, want := range []struct {
		c    *queryClient
		line string
	}{
		{c, "db from 0 -> 1: lost\n"},
		{c, "gw;Load from 0 -> 1: high\n"}, // the host did not have another check in between
		{paths, "1700000000|poller-1|M|/gw/sw/db/_HOST_|FFFF00\n"},
		{paths, "1700000000|(unknown engine)|M|gw/Load|AAAAAA\n"},
	} {
		if got := want.c.read('\n'); got != want.line {
			t.Errorf("got %q, want %q", got, want.line)
		}
	}
	c.send("@nerd unsubscribe hostchecks")
	wait(subscribed("servicechecks", "opathchecks"))
	_ = c.conn.Close()
	_ = paths.conn.Close()
	wait(func() bool { return subscribed()() && len(brk.Modules()) == 0 })
}
