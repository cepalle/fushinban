// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"context"
	"strings"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestQueryHandlerDispatch(t *testing.T) {
	st := memory.New()
	defer st.Close()
	_ = st.UpsertDaemon(context.Background(), domain.DaemonInfo{Name: "poller-1", Role: domain.RolePoller, Realm: "All", Active: true, Healthy: true})
	_ = st.UpsertDaemon(context.Background(), domain.DaemonInfo{Name: "react-1", Role: domain.RoleReactionner, Realm: "All", Active: true, Healthy: true})
	_ = st.UpsertDaemon(context.Background(), domain.DaemonInfo{Name: "sched-1", Role: domain.RoleScheduler, Realm: "All", Active: true, Healthy: true})

	brk, err := New(Options{Name: "broker-test", Realm: "All", Version: "7.0", Store: st})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	qh := NewQueryHandler(brk)

	if got := qh.Dispatch(context.Background(), "@echo hello world"); got != "hello world\x00" {
		t.Fatalf("@echo mismatch: %q", got)
	}
	if got := qh.Dispatch(context.Background(), "@core programstatus"); !strings.Contains(got, "name=broker-test") || !strings.HasSuffix(got, "\x00") {
		t.Fatalf("@core programstatus mismatch: %q", got)
	}
	if got := qh.Dispatch(context.Background(), "@core sinfo"); !strings.Contains(got, "role=broker") {
		t.Fatalf("@core sinfo mismatch: %q", got)
	}
	if got := qh.Dispatch(context.Background(), "@core stats"); !strings.Contains(got, "broks_processed=") {
		t.Fatalf("@core stats mismatch: %q", got)
	}
	if got := qh.Dispatch(context.Background(), "@core loadctl"); !strings.Contains(got, "distributed") {
		t.Fatalf("@core loadctl mismatch: %q", got)
	}
	if got := qh.Dispatch(context.Background(), "@core exit"); !strings.HasPrefix(got, "403:") {
		t.Fatalf("@core exit should be rejected: %q", got)
	}
	if got := qh.Dispatch(context.Background(), "@wproc status"); !strings.Contains(got, "poller-1") || !strings.Contains(got, "react-1") || strings.Contains(got, "sched-1") {
		t.Fatalf("@wproc mismatch: %q", got)
	}
	if got := qh.Dispatch(context.Background(), "@nerd list"); !strings.Contains(got, "hostchecks") || !strings.Contains(got, "servicechecks") || !strings.Contains(got, "opathchecks") {
		t.Fatalf("@nerd mismatch: %q", got)
	}
	if got := qh.Dispatch(context.Background(), "@nope"); !strings.HasPrefix(got, "404:") {
		t.Fatalf("unknown handler should return 404: %q", got)
	}
}
