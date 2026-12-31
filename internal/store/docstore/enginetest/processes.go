// SPDX-License-Identifier: AGPL-3.0-or-later

package enginetest

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/docstore"
)

// testSeveralProcesses checks what two processes see of each other through the database.
func testSeveralProcesses(t *testing.T, open func() docstore.Engine) {
	ctx := t.Context()
	a, b := Open(t, open()), Open(t, open())
	now := time.Now().UTC()

	t.Run("StateIsShared", func(t *testing.T) {
		for round, state := range []domain.HostState{domain.HostUp, domain.HostDown, domain.HostUp} {
			from, to := a, b
			if round%2 == 1 {
				from, to = b, a
			}
			if err := from.UpsertHostStatus(ctx, domain.HostStatus{Name: "web", State: state, Output: fmt.Sprint("round ", round), UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			if h, err := to.GetHost(ctx, "web"); err != nil || h.State != state || h.Output != fmt.Sprint("round ", round) {
				t.Fatalf("round %d: the other process reads %+v, %v", round, h, err)
			}
		}
		if err := a.SyncSchedulerState(ctx, "", nil, nil); err != nil {
			t.Fatal(err)
		}
		user, err := a.CreateUser(ctx, store.User{Username: "ops", Role: "admin", PasswordHash: "secret"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.CreateUser(ctx, store.User{Username: "ops", Role: "viewer"}); err == nil {
			t.Fatal("the same user was created twice")
		}
		if u, err := b.GetUserByUsername(ctx, "ops"); err != nil || u.ID != user.ID || u.PasswordHash != "secret" || u.TokenVersion != 1 {
			t.Fatalf("the other process reads the user %+v, %v", u, err)
		}
	})

	t.Run("StateSurvivesRestart", func(t *testing.T) {
		c := Open(t, open())
		if h, err := c.GetHost(ctx, "web"); err != nil || h.Output != "round 2" {
			t.Fatalf("a new process reads %+v, %v", h, err)
		}
		snap, err := c.LoadRetention(ctx, []string{"web"})
		if err != nil || len(snap.Hosts) != 1 || snap.Hosts[0].Output != "round 2" {
			t.Fatalf("a new process loads %+v, %v", snap, err)
		}
	})

	t.Run("DeletedRecord", func(t *testing.T) {
		for i := range 5 {
			if err := a.UpsertComment(ctx, domain.Comment{ID: fmt.Sprint("c", i), HostName: "web", Content: "hello"}); err != nil {
				t.Fatal(err)
			}
		}
		if err := a.DeleteComment(ctx, "c0"); err != nil {
			t.Fatal(err)
		}
		if list, err := b.ListComments(ctx, "web", ""); err != nil || len(list) != 4 {
			t.Fatalf("the other process reads %d comments, %v", len(list), err)
		}
	})

	t.Run("AlertIsGrantedOnce", func(t *testing.T) {
		for i, st := range []*docstore.Store{a, b} {
			if _, err := st.TakeOverAlerts(ctx, domain.AlertOwner{ID: fmt.Sprint("owner", i), LeaderEpoch: int64(i + 1)}, map[string]int64{"web": 0}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := a.TakeOverAlerts(ctx, domain.AlertOwner{ID: "owner0", LeaderEpoch: 1}, map[string]int64{"web": 0}); err == nil {
			t.Fatal("an older owner took the host back")
		}
		var granted atomic.Int64
		var wg sync.WaitGroup
		for i := range 16 {
			st := []*docstore.Store{a, b}[i%2]
			wg.Go(func() {
				claims, err := st.ClaimOutboxDispatch(ctx, "owner1", []store.OutboxEntry{{
					ID: "alert", IdempotencyKey: "alert", SchedulerName: "s", Attempts: 1, HostTerm: 2,
					Request: domain.NotificationRequest{HostName: "web"},
				}})
				if err != nil {
					t.Error(err)
				}
				granted.Add(int64(len(claims.Granted)))
			})
		}
		wg.Wait()
		if granted.Load() != 1 {
			t.Fatalf("the alert was granted %d times", granted.Load())
		}
		claims, err := a.ClaimOutboxDispatch(ctx, "owner0", []store.OutboxEntry{{
			ID: "late", IdempotencyKey: "late", SchedulerName: "s", Attempts: 1, HostTerm: 1, Request: domain.NotificationRequest{HostName: "web"},
		}})
		if err != nil || len(claims.Granted) != 0 || len(claims.NotOwned) != 1 {
			t.Fatalf("a replaced owner was answered %+v, %v", claims, err)
		}
	})

	t.Run("OneLeader", func(t *testing.T) {
		if _, held, err := a.AcquireOrRenewLease(ctx, "leader", "a", time.Minute); err != nil || !held {
			t.Fatalf("held=%v, %v", held, err)
		}
		if l, held, err := b.AcquireOrRenewLease(ctx, "leader", "b", time.Minute); err != nil || held || l.Holder != "a" {
			t.Fatalf("the lease was given twice: %+v, %v", l, err)
		}
	})

	t.Run("Events", func(t *testing.T) {
		if _, shared := a.Backend(); !shared {
			t.Skip("one process at a time")
		}
		listen, stop := context.WithCancel(ctx)
		defer stop()
		got := make(chan string, 100)
		go func() { _ = b.SubscribeEvents(listen, func(p []byte) { got <- string(p) }) }()
		deadline := time.After(20 * time.Second)
		for i := 0; ; i++ {
			// The first ones may be sent before the other process listens.
			if err := a.PublishEvent(ctx, fmt.Appendf(nil, `{"n":%d}`, i)); err != nil {
				t.Fatal(err)
			}
			select {
			case first := <-got:
				for len(got) > 0 {
					if next := <-got; next == first {
						t.Fatalf("%s was received twice", next)
					}
				}
				return
			case <-deadline:
				t.Fatal("the other process received nothing")
			case <-time.After(200 * time.Millisecond):
			}
		}
	})
}
