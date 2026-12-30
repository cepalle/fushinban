// SPDX-License-Identifier: AGPL-3.0-or-later

package storetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
)

func outboxAlert(id, host string, attempt int) store.OutboxEntry {
	return store.OutboxEntry{
		ID:             id,
		IdempotencyKey: "key-" + id,
		SchedulerName:  "sched",
		MaxAttempts:    2,
		Attempts:       attempt,
		Request: domain.NotificationRequest{
			ID:               id,
			ObjectType:       domain.ObjectHost,
			HostName:         host,
			NotificationType: domain.NotificationProblem,
			State:            "DOWN",
			ContactName:      "oncall",
			CommandName:      "notify-email",
			CommandArgs:      []string{"/usr/bin/mail", "-s", "Alert"},
		},
	}
}

func takeOver(t *testing.T, st FullStore, owner domain.AlertOwner, known map[string]int64) domain.AlertTakeover {
	t.Helper()
	got, err := st.TakeOverAlerts(context.Background(), owner, known)
	if err != nil {
		t.Fatalf("TakeOverAlerts(%s): %v", owner.ID, err)
	}
	return got
}

func inTerm(term int64, e store.OutboxEntry) store.OutboxEntry {
	e.HostTerm = term
	return e
}

func mustEnqueue(t *testing.T, st FullStore, owner string, e store.OutboxEntry) {
	t.Helper()
	if err := st.EnqueueOutbox(context.Background(), owner, e); err != nil {
		t.Fatalf("EnqueueOutbox(%s): %v", e.ID, err)
	}
}

func claimIDs(t *testing.T, st FullStore, owner string, entries ...store.OutboxEntry) []string {
	t.Helper()
	claims, err := st.ClaimOutboxDispatch(context.Background(), owner, entries)
	if err != nil {
		t.Fatalf("ClaimOutboxDispatch(%s): %v", owner, err)
	}
	slices.Sort(claims.Granted)
	return claims.Granted
}

func pendingIDs(t *testing.T, st FullStore, hosts ...string) []string {
	t.Helper()
	entries, err := st.LoadPendingOutboxForHosts(context.Background(), hosts, 100)
	if err != nil {
		t.Fatalf("LoadPendingOutboxForHosts: %v", err)
	}
	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.ID
	}
	return ids
}

func testNotificationOutbox(t *testing.T, st FullStore) {
	ctx := context.Background()
	owner := domain.AlertOwner{ID: "sched/boot-1", LeaderEpoch: 1, SchedulerEpoch: 1}
	takeOver(t, st, owner, map[string]int64{"db-1": 0})

	mustEnqueue(t, st, owner.ID, outboxAlert("a1", "db-1", 0))
	mustEnqueue(t, st, owner.ID, outboxAlert("a1", "db-1", 0))
	sameKey := outboxAlert("a1-bis", "db-1", 0)
	sameKey.IdempotencyKey = "key-a1"
	mustEnqueue(t, st, owner.ID, sameKey)

	pending, err := st.LoadPendingOutboxForHosts(ctx, []string{"db-1"}, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != "a1" || pending[0].Attempts != 0 {
		t.Fatalf("an alert recorded twice must be stored once: %+v err=%v", pending, err)
	}
	if !reflect.DeepEqual(pending[0].Request.CommandArgs, []string{"/usr/bin/mail", "-s", "Alert"}) {
		t.Fatalf("request did not round-trip: %+v", pending[0].Request)
	}

	// Handing an alert over works once per attempt.
	if got := claimIDs(t, st, owner.ID, outboxAlert("a1", "db-1", 1)); !slices.Equal(got, []string{"a1"}) {
		t.Fatalf("first claim = %v, want [a1]", got)
	}
	if got := claimIDs(t, st, owner.ID, outboxAlert("a1", "db-1", 1)); len(got) != 0 {
		t.Fatalf("the same attempt was granted twice: %v", got)
	}
	if got := pendingIDs(t, st, "db-1"); len(got) != 0 {
		t.Fatalf("a dispatched alert must not be pending: %v", got)
	}

	// The alert did not leave: it becomes pending again and a late report changes nothing.
	if err := st.MarkOutboxRetry(ctx, "a1", 1, "smtp refused", time.Now().Add(time.Minute), false); err != nil {
		t.Fatalf("MarkOutboxRetry: %v", err)
	}
	pending, err = st.LoadPendingOutboxForHosts(ctx, []string{"db-1"}, 10)
	if err != nil || len(pending) != 1 || pending[0].Attempts != 1 || pending[0].LastError != "smtp refused" {
		t.Fatalf("retried alert mismatch: %+v err=%v", pending, err)
	}
	if got := claimIDs(t, st, owner.ID, outboxAlert("a1", "db-1", 2)); !slices.Equal(got, []string{"a1"}) {
		t.Fatalf("second attempt = %v, want [a1]", got)
	}
	if err := st.MarkOutboxRetry(ctx, "a1", 1, "late", time.Now(), false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a late report about attempt 1 must not reopen attempt 2, got %v", err)
	}
	if err := st.MarkOutboxRetry(ctx, "a1", 2, "smtp refused", time.Now(), true); err != nil {
		t.Fatalf("MarkOutboxRetry last attempt: %v", err)
	}
	if got := pendingIDs(t, st, "db-1"); len(got) != 0 {
		t.Fatalf("expected a dead letter, still pending: %v", got)
	}

	// The next attempt may be claimed before the report of the previous one is written.
	claimIDs(t, st, owner.ID, outboxAlert("a2", "db-1", 1))
	if got := claimIDs(t, st, owner.ID, outboxAlert("a2", "db-1", 2)); !slices.Equal(got, []string{"a2"}) {
		t.Fatalf("own next attempt = %v, want [a2]", got)
	}

	// Closed alerts stay closed.
	for _, tc := range []struct {
		id    string
		close func(id string) error
	}{
		{"a3", func(id string) error { return st.MarkOutboxDelivered(ctx, id) }},
		{"a4", func(id string) error { return st.MarkOutboxUnconfirmed(ctx, id, "reactionner lost") }},
		{"a5", func(id string) error { return st.MarkOutboxRetry(ctx, id, 1, "rejected", time.Now(), true) }},
	} {
		claimIDs(t, st, owner.ID, outboxAlert(tc.id, "db-1", 1))
		if err := tc.close(tc.id); err != nil {
			t.Fatalf("close %s: %v", tc.id, err)
		}
		if got := claimIDs(t, st, owner.ID, outboxAlert(tc.id, "db-1", 2)); len(got) != 0 {
			t.Fatalf("closed alert %s was granted again: %v", tc.id, got)
		}
	}
	if err := st.MarkOutboxDelivered(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("MarkOutboxDelivered(missing) = %v, want ErrNotFound", err)
	}
	if _, err := st.ClaimOutboxDispatch(ctx, owner.ID, []store.OutboxEntry{outboxAlert("a6", "db-1", 0)}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("claiming attempt 0 = %v, want ErrValidation", err)
	}
}

func testAlertOwnership(t *testing.T, st FullStore) {
	ctx := context.Background()
	oldOwner := domain.AlertOwner{ID: "sched-1/boot-1", LeaderEpoch: 3, SchedulerEpoch: 7}
	newOwner := domain.AlertOwner{ID: "sched-2/boot-9", LeaderEpoch: 3, SchedulerEpoch: 8}
	if got := takeOver(t, st, oldOwner, map[string]int64{"web-1": 0, "web-2": 0}); got.Terms["web-1"] != 1 || got.Terms["web-2"] != 1 {
		t.Fatalf("first terms = %v, want 1", got.Terms)
	}

	down := inTerm(1, outboxAlert("sent", "web-1", 1))
	down.HostStatus = &domain.HostStatus{Name: "web-1", State: domain.HostDown, NotificationNumber: 1}
	claimIDs(t, st, oldOwner.ID, down)
	svc := inTerm(1, outboxAlert("svc", "web-1", 0))
	svc.Request.ServiceDesc = "HTTP"
	svc.ServiceStatus = &domain.ServiceStatus{HostName: "web-1", Description: "HTTP", State: domain.ServiceCritical, NotificationNumber: 4}
	mustEnqueue(t, st, oldOwner.ID, svc)
	mustEnqueue(t, st, oldOwner.ID, inTerm(1, outboxAlert("waiting", "web-1", 0)))
	// Written after the others because its first try failed, but raised long before.
	delayed := inTerm(1, outboxAlert("delayed", "web-1", 0))
	delayed.CreatedAt = time.Now().Add(-time.Hour)
	delayed.HostStatus = &domain.HostStatus{Name: "web-1", State: domain.HostUp}
	mustEnqueue(t, st, oldOwner.ID, delayed)

	// The new owner sees what was sent, what still has to be sent, and the state behind it.
	taken := takeOver(t, st, newOwner, map[string]int64{"web-1": 0})
	if taken.Terms["web-1"] != 2 || len(taken.Pending) != 3 || taken.Pending[0].ID != "delayed" ||
		taken.Pending[1].ID != "svc" || taken.Pending[2].ID != "waiting" {
		t.Fatalf("takeover = %+v, want term 2 with delayed, svc and waiting pending", taken)
	}
	if len(taken.Latest) != 2 {
		t.Fatalf("latest = %+v, want the host and its service", taken.Latest)
	}
	for _, e := range taken.Latest {
		switch {
		case e.HostStatus != nil && e.HostStatus.State == domain.HostDown && e.HostStatus.NotificationNumber == 1:
		case e.ServiceStatus != nil && e.ServiceStatus.State == domain.ServiceCritical && e.ServiceStatus.NotificationNumber == 4:
		default:
			t.Fatalf("object state did not round-trip: %+v", e)
		}
	}

	// The replaced owner can neither record nor send for the host it lost, only for the others.
	if err := st.EnqueueOutbox(ctx, oldOwner.ID, inTerm(1, outboxAlert("late", "web-1", 0))); !errors.Is(err, store.ErrNotOwner) {
		t.Fatalf("enqueue by the replaced owner = %v, want ErrNotOwner", err)
	}
	claims, err := st.ClaimOutboxDispatch(ctx, oldOwner.ID, []store.OutboxEntry{
		inTerm(1, outboxAlert("waiting", "web-1", 1)), inTerm(1, outboxAlert("late", "web-1", 1)), inTerm(1, outboxAlert("ok", "web-2", 1)),
	})
	if err != nil || !slices.Equal(claims.Granted, []string{"ok"}) || !slices.Equal(claims.NotOwned, []string{"waiting", "late"}) {
		t.Fatalf("claims of the replaced owner = %+v err=%v, want [ok] granted and the others not owned", claims, err)
	}
	if _, err := st.TakeOverAlerts(ctx, oldOwner, map[string]int64{"web-2": 1, "web-1": 1}); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("older epochs must not take the host back, got %v", err)
	}
	if got := claimIDs(t, st, newOwner.ID, inTerm(2, outboxAlert("sent", "web-1", 2)), inTerm(2, outboxAlert("waiting", "web-1", 1))); !slices.Equal(got, []string{"waiting"}) {
		t.Fatalf("claims of the new owner = %v, want [waiting]: it must not resend what its predecessor sent", got)
	}

	// Alerts the predecessor never confirmed are closed and reported, not resent.
	if early, err := st.ExpireForeignDispatches(ctx, newOwner.ID, []string{"web-1"}, time.Hour); err != nil || len(early) != 0 {
		t.Fatalf("nothing is an hour old yet: %+v err=%v", early, err)
	}
	expired, err := st.ExpireForeignDispatches(ctx, newOwner.ID, []string{"web-1"}, 0)
	if err != nil || len(expired) != 1 || expired[0].ID != "sent" || expired[0].Status != domain.OutboxUnconfirmed {
		t.Fatalf("ExpireForeignDispatches: %+v err=%v", expired, err)
	}

	// Equal (LeaderEpoch, SchedulerEpoch) by a distinct owner must fail with ErrStaleEpoch
	// (preventing equal-epoch ping-pong), while the SAME owner may re-takeover idempotently.
	rival := domain.AlertOwner{ID: "sched-rival/boot-9", LeaderEpoch: newOwner.LeaderEpoch, SchedulerEpoch: newOwner.SchedulerEpoch}
	if _, err := st.TakeOverAlerts(ctx, rival, map[string]int64{"web-1": 0}); !errors.Is(err, store.ErrStaleEpoch) {
		t.Fatalf("equal-epoch distinct owner takeover expected ErrStaleEpoch, got %v", err)
	}
	if sameAgain := takeOver(t, st, newOwner, map[string]int64{"web-1": 2}); sameAgain.Terms["web-1"] != 2 {
		t.Fatalf("idempotent same-owner equal-epoch takeover bumped term: %+v", sameAgain)
	}

	// Atomic validation in ClaimOutboxDispatch: a bad entry in the batch must reject the whole
	// batch without granting earlier valid entries.
	if _, err := st.ClaimOutboxDispatch(ctx, newOwner.ID, []store.OutboxEntry{
		inTerm(2, outboxAlert("atomic-valid-1", "web-1", 1)),
		inTerm(2, outboxAlert("atomic-invalid-0", "web-1", 0)),
	}); !errors.Is(err, store.ErrValidation) {
		t.Fatalf("mixed valid/invalid ClaimOutboxDispatch expected ErrValidation, got %v", err)
	}
	// If atomic-valid-1 was not mutated, claiming it cleanly now must be granted.
	if got := claimIDs(t, st, newOwner.ID, inTerm(2, outboxAlert("atomic-valid-1", "web-1", 1))); !slices.Equal(got, []string{"atomic-valid-1"}) {
		t.Fatalf("atomic-valid-1 should still be claimable after rejected mixed batch, got %v", got)
	}

	// Newer epochs of the same owner do not change the term, and there is nothing to catch up on.
	newOwner.SchedulerEpoch = 9
	if got := takeOver(t, st, newOwner, map[string]int64{"web-1": 2}); got.Terms["web-1"] != 2 || len(got.Latest)+len(got.Pending) != 0 {
		t.Fatalf("refreshed epochs = %+v, want term 2 and nothing else", got)
	}
	// The former owner gets the host back: what it had decided before is void, although it is
	// the same process.
	oldOwner.SchedulerEpoch = 10
	if got := takeOver(t, st, oldOwner, map[string]int64{"web-1": 1}); got.Terms["web-1"] != 3 || len(got.Latest) != 2 {
		t.Fatalf("regained host = %+v, want term 3 with its latest alerts", got)
	}
	if got := claimIDs(t, st, oldOwner.ID, inTerm(1, outboxAlert("old", "web-1", 1)), inTerm(3, outboxAlert("new", "web-1", 1))); !slices.Equal(got, []string{"new"}) {
		t.Fatalf("claims after regaining the host = %v, want [new]", got)
	}
	// What already happened is recorded whoever owns the host now.
	if got := claimIDs(t, st, "gone/1", outboxAlert("fact", "web-1", 1)); !slices.Equal(got, []string{"fact"}) {
		t.Fatalf("recording a fact = %v, want [fact]", got)
	}

	if err := st.SaveBrokCursor(ctx, store.BrokCursor{SchedulerName: "sched-1", SchedulerEpoch: 12, LastSeq: 5}); err != nil {
		t.Fatalf("SaveBrokCursor: %v", err)
	}
	leaderEpoch, schedEpoch, err := st.MaxFencingEpochs(ctx)
	if err != nil || leaderEpoch != 3 || schedEpoch != 12 {
		t.Fatalf("MaxFencingEpochs = %d, %d, %v, want 3, 12", leaderEpoch, schedEpoch, err)
	}

	// MaxFencingEpochs must also include ha_leases and canonical_config_files leader epochs.
	if _, err := st.PutCanonicalConfigFileFenced(ctx, store.CanonicalConfigFile{
		Path: "hosts/epoch-check.cfg", Content: "define host {}\n", UpdatedBy: "arbiter",
	}, "", "", 17); err != nil {
		t.Fatalf("PutCanonicalConfigFileFenced(epoch=17): %v", err)
	}
	leaderEpoch, schedEpoch, err = st.MaxFencingEpochs(ctx)
	if err != nil || leaderEpoch != 17 || schedEpoch != 12 {
		t.Fatalf("MaxFencingEpochs after canonical config = %d, %d, %v, want 17, 12", leaderEpoch, schedEpoch, err)
	}
	lease, _, err := st.AcquireOrRenewLease(ctx, "arbiter:leader", "arb-epoch", 5*time.Second)
	if err != nil {
		t.Fatalf("AcquireOrRenewLease: %v", err)
	}
	if lease.Epoch > 17 {
		leaderEpoch, _, err = st.MaxFencingEpochs(ctx)
		if err != nil || leaderEpoch != lease.Epoch {
			t.Fatalf("MaxFencingEpochs after lease = %d, err=%v, want %d", leaderEpoch, err, lease.Epoch)
		}
	}
}

// testAlertClaimRace lets two processes race for the same alerts while ownership moves from
// one to the other: whatever the interleaving, every alert is granted exactly once.
func testAlertClaimRace(t *testing.T, st FullStore) {
	ctx := context.Background()
	const alerts = 40
	owners := []domain.AlertOwner{
		{ID: "a/1", LeaderEpoch: 1, SchedulerEpoch: 1},
		{ID: "b/1", LeaderEpoch: 1, SchedulerEpoch: 2},
	}
	takeOver(t, st, owners[0], map[string]int64{"race": 0})
	for i := range alerts {
		mustEnqueue(t, st, owners[0].ID, inTerm(1, outboxAlert(fmt.Sprintf("r%02d", i), "race", 0)))
	}

	var (
		mu     sync.Mutex
		grants = make(map[string]int)
		wg     sync.WaitGroup
	)
	for _, o := range owners {
		term := o.SchedulerEpoch // here the second owner is also the second term
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if o == owners[1] {
					if _, err := st.TakeOverAlerts(ctx, o, map[string]int64{"race": 0}); err != nil {
						t.Errorf("takeover: %v", err)
					}
				}
				for i := range alerts {
					claims, err := st.ClaimOutboxDispatch(ctx, o.ID, []store.OutboxEntry{inTerm(term, outboxAlert(fmt.Sprintf("r%02d", i), "race", 1))})
					if err != nil {
						t.Errorf("claim: %v", err)
					}
					mu.Lock()
					for _, id := range claims.Granted {
						grants[id]++
					}
					mu.Unlock()
				}
			}()
		}
	}
	wg.Wait()
	if len(grants) != alerts {
		t.Fatalf("%d alerts granted, want %d", len(grants), alerts)
	}
	for id, n := range grants {
		if n != 1 {
			t.Fatalf("alert %s was granted %d times", id, n)
		}
	}
}
