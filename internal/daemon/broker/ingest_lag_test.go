// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/clock"
	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

// outageStore is a store whose database can stop answering, or whose lease another Broker holds.
type outageStore struct {
	*memory.Store
	down, taken atomic.Bool
}

func (s *outageStore) AcquireOrRenewLease(ctx context.Context, key, holder string, ttl time.Duration) (store.Lease, bool, error) {
	if s.down.Load() {
		return store.Lease{}, false, errors.New("database is down")
	}
	if s.taken.Load() {
		return store.Lease{Holder: "other"}, false, nil
	}
	return s.Store.AcquireOrRenewLease(ctx, key, holder, ttl)
}

func TestBroker_IngestLag(t *testing.T) {
	const tok = "lag-tok"
	clk := clock.NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	payload, err := json.Marshal(domain.HostStatus{Name: "h1", State: domain.HostUp, UpdatedAt: clk.Now()})
	if err != nil {
		t.Fatal(err)
	}
	broks := []domain.Brok{
		{Seq: 1, Type: domain.BrokHostStatus, Source: "sched-1", Timestamp: clk.Now(), Payload: payload},
		{Seq: 2, Type: "from_the_future", Source: "sched-1", Timestamp: clk.Now(), Payload: json.RawMessage(`{}`)},
		{Seq: 3, Type: "from_the_future", Source: "sched-1", Timestamp: clk.Now(), Payload: json.RawMessage(`{}`)},
	}
	var schedDown atomic.Bool
	schedSrv := httptest.NewServer(rpc.AuthMiddleware(tok, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if schedDown.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		resp := rpc.BrokBatchResponse{LastSeq: 3, SchedulerEpoch: 1}
		if r.URL.Query().Get("after") == "0" {
			resp.Broks = broks
		}
		rpc.WriteJSON(w, http.StatusOK, resp)
	})))
	defer schedSrv.Close()

	var logs bytes.Buffer
	st := &outageStore{Store: memory.New()}
	brk := mustNew(t, Options{Name: "broker-lag", Token: tok, Store: st, Clock: clk, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	host, port := hostPortOf(t, schedSrv)
	sched := rpc.PeerEndpoint{Name: "sched-1", Role: domain.RoleScheduler, Address: host, Port: port, Active: true}
	poll := func(times int) {
		for range times {
			brk.drainSchedulerBroks(t.Context(), sched)
			clk.Advance(time.Second)
		}
	}

	poll(2)
	if lag := brk.IngestLag(); lag != time.Second {
		t.Fatalf("lag = %s while everything answers, want the time since the last poll", lag)
	}
	if _, err := st.GetHost(t.Context(), "h1"); err != nil {
		t.Fatal(err)
	}
	if got := brk.UnknownBroks(); got != 2 || strings.Count(logs.String(), "from_the_future") != 1 {
		t.Fatalf("unknown events = %d, want 2 counted and logged once:\n%s", got, logs.String())
	}

	for _, outage := range []struct {
		what    *atomic.Bool
		problem string
	}{{&st.down, "lease acquire/renew failed"}, {&schedDown, "cannot read the events"}} {
		logs.Reset()
		outage.what.Store(true)
		poll(20)
		if lag := brk.Info().Stats.IngestLagSeconds; lag != 21 {
			t.Fatalf("%s: lag = %vs, want 21s", outage.problem, lag)
		}
		if n := strings.Count(logs.String(), outage.problem); n != 1 {
			t.Fatalf("%q logged %d times in 20 s, want once:\n%s", outage.problem, n, logs.String())
		}
		outage.what.Store(false)
		poll(1)
		if lag := brk.IngestLag(); lag != time.Second || !strings.Contains(logs.String(), "up to date again") {
			t.Fatalf("%s: lag = %s after the outage:\n%s", outage.problem, lag, logs.String())
		}
	}

	// Another Broker reads this Scheduler: its lag is not ours.
	st.taken.Store(true)
	poll(20)
	if lag := brk.IngestLag(); lag != 0 {
		t.Fatalf("lag = %s for a scheduler read by another broker", lag)
	}
}
