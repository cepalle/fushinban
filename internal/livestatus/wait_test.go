// SPDX-License-Identifier: AGPL-3.0-or-later

package livestatus

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cepalle/fushinban/internal/domain"
)

type countingGetHostStore struct {
	QueryStore
	gets atomic.Int32
}

func (c *countingGetHostStore) GetHost(ctx context.Context, name string) (*domain.HostStatus, error) {
	c.gets.Add(1)
	return c.QueryStore.GetHost(ctx, name)
}

func TestWaitCondition(t *testing.T) {
	const web02 = "GET hosts\nColumns: state\nFilter: name = web-02\nWaitObject: web-02\n"
	for _, tc := range []struct {
		name, headers string
		waited        time.Duration
		state         int
	}{
		{"already true", "WaitTrigger: state\nWaitCondition: state = 1\nWaitTimeout: 10000\n", 0, 1},
		{"becomes true", "WaitTrigger: all\nWaitCondition: state = 0\nWaitTimeout: 10000\n", 3 * time.Second, 0},
		{"never true", "WaitCondition: state = 2\nWaitTimeout: 1500\n", 1500 * time.Millisecond, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newConfiguredStore(t)
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				time.AfterFunc(3*time.Second-time.Millisecond, func() {
					_ = st.UpsertHostStatus(context.Background(), domain.HostStatus{Name: "web-02", State: domain.HostUp})
				})
				rows := query(t, st, web02+tc.headers)
				if waited := time.Since(start); waited != tc.waited || len(rows) != 1 || rows[0][0] != tc.state {
					t.Errorf("got %v after %v, want the state %d after %v", rows, waited, tc.state, tc.waited)
				}
				time.Sleep(5 * time.Second)
			})
		})
	}
	if _, err := Execute(t.Context(), newConfiguredStore(t), "GET hosts\nWaitTrigger: bogus\n"); StatusCode(err) != 400 {
		t.Errorf("an unknown WaitTrigger: %v", err)
	}
}

func TestWaitValidatesColumnsAndCapsPollsAndConcurrency(t *testing.T) {
	st := newConfiguredStore(t)

	// 1. Unknown WaitCondition column rejected with 400.
	if _, err := Execute(t.Context(), st, "GET hosts\nWaitObject: web-02\nWaitCondition: bogus_col = 1\nWaitTimeout: 100\n"); StatusCode(err) != 400 {
		t.Fatalf("expected 400 for unknown WaitCondition column on host, got %d (%v)", StatusCode(err), err)
	}
	if _, err := Execute(t.Context(), st, "GET hosts\nWaitObject: web-01;HTTP\nWaitCondition: nonexistent_svc_col = 1\nWaitTimeout: 100\n"); StatusCode(err) != 400 {
		t.Fatalf("expected 400 for unknown WaitCondition column on service, got %d (%v)", StatusCode(err), err)
	}

	// 2. Poll backoff reduces DB polls over a 10s wait well below 100ms polling (<=25 polls instead of 100).
	synctest.Test(t, func(t *testing.T) {
		cs := &countingGetHostStore{QueryStore: st}
		_, err := Execute(t.Context(), cs, "GET hosts\nColumns: state\nFilter: name = web-02\nWaitObject: web-02\nWaitCondition: state = 9\nWaitTimeout: 10000\n")
		if err != nil {
			t.Fatal(err)
		}
		if got := cs.gets.Load(); got > 25 {
			t.Fatalf("expected <= 25 polls over 10s with 250ms->500ms backoff, got %d", got)
		}
	})

	// 3. Concurrency cap returns 429 when waitSem is saturated.
	for range cap(waitSem) {
		waitSem <- struct{}{}
	}
	defer func() {
		for range cap(waitSem) {
			<-waitSem
		}
	}()
	if _, err := Execute(t.Context(), st, "GET hosts\nWaitObject: web-02\nWaitCondition: state = 2\nWaitTimeout: 100\n"); StatusCode(err) != 429 {
		t.Fatalf("expected 429 when concurrent wait limit reached, got %d (%v)", StatusCode(err), err)
	}
}

// H9 regression test: WaitCondition queries must bypass SnapshotReader / stateSnapshotCache
// so the response always returns fresh post-wait state rather than stale cached state.
func TestWaitCondition_BypassesSnapshotCacheForFreshState(t *testing.T) {
	t.Run("host_wait_returns_fresh_state", func(t *testing.T) {
		st := newConfiguredStore(t)
		staleSnap := &stubSnapshotReader{
			hosts: []domain.HostStatus{
				{Name: "web-02", State: domain.HostDown, Output: "stale-down"},
			},
		}
		synctest.Test(t, func(t *testing.T) {
			time.AfterFunc(1*time.Second, func() {
				_ = st.UpsertHostStatus(context.Background(), domain.HostStatus{
					Name:   "web-02",
					State:  domain.HostUp,
					Output: "fresh-up",
				})
			})
			res, err := ExecuteWithOptions(
				context.Background(),
				st,
				"GET hosts\nColumns: state output\nFilter: name = web-02\nWaitObject: web-02\nWaitCondition: state = 0\nWaitTimeout: 5000\n",
				ExecuteOptions{Role: "admin", SnapshotReader: staleSnap},
			)
			if err != nil {
				t.Fatalf("ExecuteWithOptions wait host: %v", err)
			}
			if staleSnap.calls != 0 {
				t.Fatalf("expected SnapshotReader bypassed on WaitCondition (0 calls), got %d", staleSnap.calls)
			}
			if res.Count != 1 || res.Rows[0][0] != int(domain.HostUp) || res.Rows[0][1] != "fresh-up" {
				t.Fatalf("expected fresh post-wait state [0 fresh-up], got %+v", res.Rows)
			}
			time.Sleep(2 * time.Second)
		})
	})

	t.Run("service_wait_returns_fresh_state", func(t *testing.T) {
		st := newConfiguredStore(t)
		_ = st.UpsertServiceStatus(context.Background(), domain.ServiceStatus{
			HostName:    "web-01",
			Description: "HTTP",
			State:       domain.ServiceCritical,
			Output:      "stale-crit",
		})
		staleSnap := &stubSnapshotReader{
			services: []domain.ServiceStatus{
				{HostName: "web-01", Description: "HTTP", State: domain.ServiceCritical, Output: "stale-crit"},
			},
		}
		synctest.Test(t, func(t *testing.T) {
			time.AfterFunc(1*time.Second, func() {
				_ = st.UpsertServiceStatus(context.Background(), domain.ServiceStatus{
					HostName:    "web-01",
					Description: "HTTP",
					State:       domain.ServiceOK,
					Output:      "fresh-ok",
				})
			})
			res, err := ExecuteWithOptions(
				context.Background(),
				st,
				"GET services\nColumns: state output\nFilter: host_name = web-01\nFilter: description = HTTP\nWaitObject: web-01;HTTP\nWaitCondition: state = 0\nWaitTimeout: 5000\n",
				ExecuteOptions{Role: "admin", SnapshotReader: staleSnap},
			)
			if err != nil {
				t.Fatalf("ExecuteWithOptions wait service: %v", err)
			}
			if staleSnap.calls != 0 {
				t.Fatalf("expected SnapshotReader bypassed on service WaitCondition (0 calls), got %d", staleSnap.calls)
			}
			if res.Count != 1 || res.Rows[0][0] != int(domain.ServiceOK) || res.Rows[0][1] != "fresh-ok" {
				t.Fatalf("expected fresh post-wait service state [0 fresh-ok], got %+v", res.Rows)
			}
			time.Sleep(2 * time.Second)
		})
	})
}
