// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestWave7_StateHist_PnpGraph_Python3_WaitHeaders(t *testing.T) {
	st := memory.New()
	ctx := context.Background()
	t0 := time.Unix(1700000000, 0).UTC()

	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:        "web-01",
		State:       domain.HostUp,
		PerfdataRaw: "rta=1.2ms;100;500;0",
		Output:      "OK - alive'n'well\nline2",
		UpdatedAt:   t0,
	})
	_ = st.UpsertHostStatus(ctx, domain.HostStatus{
		Name:      "db-01",
		State:     domain.HostDown,
		Output:    "DOWN",
		UpdatedAt: t0,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:    "web-01",
		Description: "HTTP",
		State:       domain.ServiceOK,
		Perfdata:    []domain.PerfMetric{{Label: "time", Value: 12.5, UOM: "ms"}},
		UpdatedAt:   t0,
	})
	_ = st.UpsertServiceStatus(ctx, domain.ServiceStatus{
		HostName:    "web-01",
		Description: "Banner",
		State:       domain.ServiceOK,
		UpdatedAt:   t0,
	})

	// Seed 2 state history segments over a 100s window [t0, t0+100s]: 60s OK, 40s CRITICAL.
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "web-01",
		ServiceDesc: "HTTP",
		State:       "OK",
		StateType:   domain.StateHard,
		Output:      "HTTP OK",
		OccurredAt:  t0,
	})
	_ = st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "web-01",
		ServiceDesc: "HTTP",
		State:       "CRITICAL",
		StateType:   domain.StateHard,
		Output:      "HTTP 500",
		OccurredAt:  t0.Add(60 * time.Second),
	})

	// 1. pnpgraph_present on hosts and services
	resH, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name pnpgraph_present\nSort: name asc\n", ExecuteOptions{Role: "admin"})
	if err != nil {
		t.Fatalf("hosts query failed: %v", err)
	}
	if len(resH.Rows) != 2 || resH.Rows[0][0] != "db-01" || resH.Rows[0][1] != 0 || resH.Rows[1][0] != "web-01" || resH.Rows[1][1] != 1 {
		t.Fatalf("unexpected pnpgraph_present on hosts: %+v", resH.Rows)
	}
	resS, err := ExecuteWithOptions(ctx, st, "GET services\nColumns: description pnpgraph_present\nSort: description asc\n", ExecuteOptions{Role: "admin"})
	if err != nil {
		t.Fatalf("services query failed: %v", err)
	}
	if len(resS.Rows) != 2 || resS.Rows[0][1] != 0 || resS.Rows[1][1] != 1 {
		t.Fatalf("unexpected pnpgraph_present on services: %+v", resS.Rows)
	}

	// 2. statehist table with duration & duration_part
	qHist := "GET statehist\nColumns: host_name service_description state state_type duration duration_part log_output from until\nFilter: host_name = web-01\nFilter: service_description = HTTP\nFilter: time >= 1700000000\nFilter: time <= 1700000100\n"
	resHist, err := ExecuteWithOptions(ctx, st, qHist, ExecuteOptions{Role: "admin"})
	if err != nil {
		t.Fatalf("statehist query failed: %v", err)
	}
	if len(resHist.Rows) != 2 {
		t.Fatalf("expected 2 statehist rows, got %d: %+v", len(resHist.Rows), resHist.Rows)
	}
	if resHist.Rows[0][2] != 0 || resHist.Rows[0][4] != int64(60) || resHist.Rows[0][5] != 0.6 {
		t.Fatalf("unexpected first statehist row: %+v", resHist.Rows[0])
	}
	if resHist.Rows[1][2] != 2 || resHist.Rows[1][4] != int64(40) || resHist.Rows[1][5] != 0.4 {
		t.Fatalf("unexpected second statehist row: %+v", resHist.Rows[1])
	}

	// 3. OutputFormat: python3
	resPy, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name state output\nFilter: name = web-01\nOutputFormat: python3\nColumnHeaders: on\n", ExecuteOptions{Role: "admin"})
	if err != nil {
		t.Fatalf("python3 query failed: %v", err)
	}
	formatted := string(FormatResponse(resPy, resPy.OutputFormat, false))
	wantSub := `[['name', 'state', 'output'], ['web-01', 0, 'OK - alive\'n\'well\nline2']]`
	if !strings.Contains(formatted, wantSub) {
		t.Fatalf("unexpected python3 output:\ngot:  %q\nwant: %q", formatted, wantSub)
	}

	// 4. WaitObject / WaitTrigger / WaitCondition / WaitTimeout
	// Immediate match returns fast.
	start := time.Now()
	resWaitOK, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name state\nWaitObject: web-01\nWaitTrigger: state\nWaitCondition: state = 0\nWaitTimeout: 1000\nFilter: name = web-01\n", ExecuteOptions{Role: "admin"})
	if err != nil || len(resWaitOK.Rows) != 1 || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("expected immediate WaitCondition match, err=%v rows=%v elapsed=%v", err, resWaitOK.Rows, time.Since(start))
	}

	// Background state flip unblocks WaitCondition before WaitTimeout.
	go func() {
		time.Sleep(80 * time.Millisecond)
		_ = st.UpsertHostStatus(context.Background(), domain.HostStatus{
			Name:      "db-01",
			State:     domain.HostUp,
			UpdatedAt: time.Now().UTC(),
		})
	}()
	start = time.Now()
	resWaitFlip, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name state\nWaitObject: db-01\nWaitTrigger: all\nWaitCondition: state = 0\nWaitTimeout: 2000\nFilter: name = db-01\n", ExecuteOptions{Role: "admin"})
	if err != nil || len(resWaitFlip.Rows) != 1 || resWaitFlip.Rows[0][1] != 0 || time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("expected WaitCondition to wake on state change, err=%v rows=%v elapsed=%v", err, resWaitFlip.Rows, time.Since(start))
	}

	// Timeout returns current state without error.
	start = time.Now()
	resWaitTO, err := ExecuteWithOptions(ctx, st, "GET hosts\nColumns: name state\nWaitObject: db-01\nWaitCondition: state = 2\nWaitTimeout: 120\nFilter: name = db-01\n", ExecuteOptions{Role: "admin"})
	if err != nil || len(resWaitTO.Rows) != 1 || time.Since(start) < 100*time.Millisecond {
		t.Fatalf("expected WaitTimeout to return cleanly after ~120ms, err=%v rows=%v elapsed=%v", err, resWaitTO.Rows, time.Since(start))
	}

	// Invalid WaitTrigger rejected.
	if _, err := ExecuteWithOptions(ctx, st, "GET hosts\nWaitTrigger: bogus\n", ExecuteOptions{Role: "admin"}); err == nil {
		t.Fatal("expected error for invalid WaitTrigger")
	}

	// Check table count in schema (17 + statehist = 18).
	if len(validTableColumns) != 18 {
		t.Fatalf("expected 18 Livestatus tables, got %d", len(validTableColumns))
	}
}
