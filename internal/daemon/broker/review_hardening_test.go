// SPDX-License-Identifier: AGPL-3.0-or-later

package broker

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/rpc"
	"github.com/cepalle/shinken-go/internal/store/memory"
)

func TestBroker_RejectsZeroSchedulerEpochWhenCurrentPositive(t *testing.T) {
	st := memory.New()
	d, err := New(Options{
		Name:   "broker-epoch",
		Token:  "tok",
		Store:  st,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("broker.New: %v", err)
	}
	d.mu.Lock()
	d.schedulerEpoch["sched-1"] = 5
	d.mu.Unlock()
	d.leaderEpoch.Store(3)

	h := d.Handler()

	// POST /rpc/config with SchedulerEpoch: 0 must fail closed with 409.
	cfgBody, _ := json.Marshal(rpc.PushConfigRequest{
		ConfigHash:     "h1",
		Active:         true,
		LeaderEpoch:    3,
		SchedulerEpoch: 0,
	})
	req := httptest.NewRequest(http.MethodPost, "/rpc/config", bytes.NewReader(cfgBody))
	req.Header.Set(rpc.TokenHeader, "tok")
	req.Header.Set(rpc.RoleHeader, string(domain.RoleArbiter))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on /rpc/config with zero scheduler_epoch, got %d: %s", rec.Code, rec.Body.String())
	}

	// POST /rpc/retention with SchedulerEpoch: 0 must fail closed with 409.
	retBody, _ := json.Marshal(rpc.RetentionRequest{
		SchedulerName:  "sched-1",
		HostNames:      []string{"web-01"},
		LeaderEpoch:    3,
		SchedulerEpoch: 0,
	})
	req = httptest.NewRequest(http.MethodPost, "/rpc/retention", bytes.NewReader(retBody))
	req.Header.Set(rpc.TokenHeader, "tok")
	req.Header.Set(rpc.RoleHeader, string(domain.RoleScheduler))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on /rpc/retention with zero scheduler_epoch, got %d: %s", rec.Code, rec.Body.String())
	}
}
