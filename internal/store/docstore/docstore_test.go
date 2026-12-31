// SPDX-License-Identifier: AGPL-3.0-or-later

package docstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cepalle/shinken-go/internal/domain"
	"github.com/cepalle/shinken-go/internal/store"
	"github.com/cepalle/shinken-go/internal/store/docstore"
	"github.com/cepalle/shinken-go/internal/store/docstore/enginetest"
	"github.com/cepalle/shinken-go/internal/store/docstore/sqlengine"
)

// outcome is what happens to a transaction once its work is done.
type outcome int

const (
	commits outcome = iota
	// conflicts cancels it, and it runs again.
	conflicts
	// fails cancels it for good.
	fails
	// silent commits it, but the answer is lost.
	silent
)

var errLost = fmt.Errorf("%w: connection lost", store.ErrTransient)

// faulty is a database whose next transactions end as told.
type faulty struct {
	docstore.Engine
	limit int

	mu   sync.Mutex
	next []outcome
}

func (f *faulty) MaxWrite() int { return f.limit }

func (f *faulty) plan(next ...outcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next = next
}

func (f *faulty) Update(ctx context.Context, fn func(docstore.Tx) error) error {
	for {
		f.mu.Lock()
		end := commits
		if len(f.next) > 0 {
			end, f.next = f.next[0], f.next[1:]
		}
		f.mu.Unlock()
		var failure error
		if end == conflicts || end == fails {
			failure = errLost
		}
		err := f.Engine.Update(ctx, func(tx docstore.Tx) error { return errors.Join(fn(tx), failure) })
		switch {
		case end == conflicts && errors.Is(err, errLost):
			continue
		case end == silent && err == nil:
			return errLost
		}
		return err
	}
}

func openSQLite(t *testing.T) func() docstore.Engine {
	t.Helper()
	path := filepath.Join(t.TempDir(), "shinken.db")
	return func() docstore.Engine {
		eng, err := sqlengine.OpenSQLite("sqlite:" + path)
		if err != nil {
			t.Fatal(err)
		}
		return eng
	}
}

// The mirror must show what the database holds, however the transactions end.
func TestMirrorAfterFailures(t *testing.T) {
	t.Run("OneTransaction", func(t *testing.T) { testMirrorAfterFailures(t, 0) })
	// Every record is written in a transaction of its own.
	t.Run("ManyTransactions", func(t *testing.T) { testMirrorAfterFailures(t, 1) })
}

func testMirrorAfterFailures(t *testing.T, limit int) {
	ctx := t.Context()
	open := openSQLite(t)
	eng := &faulty{Engine: open(), limit: limit}
	st, witness := enginetest.Open(t, eng), enginetest.Open(t, open())
	now := time.Now().UTC()
	names := []string{"a", "b", "c"}
	same := func(step string) {
		t.Helper()
		for _, name := range names {
			got, gotErr := st.GetHost(ctx, name)
			want, wantErr := witness.GetHost(ctx, name)
			if !errors.Is(gotErr, wantErr) || (got != nil && got.Output != want.Output) {
				t.Fatalf("%s: host %s is %+v (%v), the database holds %+v (%v)", step, name, got, gotErr, want, wantErr)
			}
		}
	}
	sync := func(output string, hosts ...string) error {
		var list []domain.HostStatus
		for _, h := range hosts {
			list = append(list, domain.HostStatus{Name: h, Output: output, UpdatedAt: now})
		}
		return st.SyncSchedulerState(ctx, "sched", list, nil)
	}
	for i, end := range [][]outcome{{commits}, {conflicts, conflicts}, {fails}, {silent}, {conflicts, fails}, {conflicts, silent}, {commits, fails}, {commits, silent}, {commits, conflicts, commits, fails}, {commits}} {
		step := fmt.Sprintf("round %d %v", i, end)
		eng.plan(end...)
		// Each round changes, adds and removes hosts.
		err := sync(step, names[i%3], names[(i+1)%3])
		// Without a limit, there is one transaction and what follows its end is for the next one.
		if last := end[len(end)-1]; (limit > 0 || end[0] != commits) && (err != nil) != (last == fails || last == silent) {
			t.Fatalf("%s: %v", step, err)
		}
		eng.plan()
		same(step)
		// The Scheduler sends again what was not acknowledged.
		if err := sync(step, names[i%3], names[(i+1)%3]); err != nil {
			t.Fatal(err)
		}
		same(step + ", again")
		if hosts, err := st.ListHosts(ctx, store.HostFilter{}); err != nil || len(hosts) != 2 || hosts[0].Output != step {
			t.Fatalf("%s: %+v, %v", step, hosts, err)
		}
	}

	eng.plan(fails)
	if _, err := st.CreateUser(ctx, store.User{Username: "ghost", Role: "admin"}); !store.IsRetryable(err) {
		t.Fatalf("CreateUser returned %v", err)
	}
	if u, err := st.GetUserByUsername(ctx, "ghost"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a user that was not saved can sign in: %+v, %v", u, err)
	}
}

// An alert whose record may have been lost is not granted, and is never granted twice.
func TestAlertsAfterFailures(t *testing.T) {
	ctx := t.Context()
	eng := &faulty{Engine: openSQLite(t)()}
	st := enginetest.Open(t, eng)
	takeover, err := st.TakeOverAlerts(ctx, domain.AlertOwner{ID: "me", LeaderEpoch: 1}, map[string]int64{"h": 0})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		ends    []outcome
		granted []int // for each call
	}{
		"cancelled":      {[]outcome{fails}, []int{0, 1, 0}},
		"committed":      {[]outcome{commits}, []int{1, 0, 0}},
		"answer lost":    {[]outcome{silent}, []int{0, 0, 0}},
		"tried again":    {[]outcome{conflicts, conflicts, commits}, []int{1, 0, 0}},
		"tried and lost": {[]outcome{conflicts, silent}, []int{0, 0, 0}},
	} {
		eng.plan(tc.ends...)
		for call, want := range tc.granted {
			claims, err := st.ClaimOutboxDispatch(ctx, "me", []store.OutboxEntry{{
				ID: name, IdempotencyKey: name, SchedulerName: "s", Attempts: 1, HostTerm: takeover.Terms["h"],
				Request: domain.NotificationRequest{HostName: "h"},
			}})
			if len(claims.Granted) != want {
				t.Errorf("%s, call %d: granted %v (%v), want %d", name, call, claims.Granted, err, want)
			}
		}
	}
}

// A mirror that is late by more changes than those kept reads everything again.
func TestMirrorVeryLate(t *testing.T) {
	ctx := t.Context()
	open := openSQLite(t)
	writer, late := enginetest.Open(t, open()), enginetest.Open(t, open())
	if _, err := late.ListHosts(ctx, store.HostFilter{}); err != nil {
		t.Fatal(err)
	}
	if err := writer.UpsertComment(ctx, domain.Comment{ID: "first", HostName: "h"}); err != nil {
		t.Fatal(err)
	}
	for i := range 1300 {
		if err := writer.UpsertComment(ctx, domain.Comment{ID: fmt.Sprint(i % 7), HostName: "h", Content: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := late.ListComments(ctx, "", "")
	if err != nil || len(got) != 8 {
		t.Fatalf("read %d comments, %v", len(got), err)
	}
}

func brok(t *testing.T, kind domain.BrokType, seq uint64, payload any) domain.Brok {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Brok{Type: kind, Source: "s", Seq: seq, Timestamp: time.Now().UTC(), Payload: raw}
}

// Messages received again after a failure leave a single trace.
func TestReplayedMessages(t *testing.T) {
	ctx := t.Context()
	eng := &faulty{Engine: openSQLite(t)()}
	st := enginetest.Open(t, eng)
	at := time.Now().UTC().Truncate(time.Second)
	batch := []domain.Brok{
		brok(t, domain.BrokStateHistory, 1, domain.StateHistoryEntry{OccurredAt: at, HostName: "h", State: "DOWN"}),
		brok(t, domain.BrokStateHistory, 2, domain.StateHistoryEntry{OccurredAt: at, HostName: "h", State: "UP"}),
		brok(t, domain.BrokNotification, 3, store.NotificationLogEntry{OccurredAt: at, HostName: "h"}),
		brok(t, domain.BrokPerfdata, 4, domain.PerfdataBatchPayload{Points: []domain.PerfdataPoint{{Time: at, HostName: "h", Metric: "m", Value: 1}}}),
	}
	eng.plan(silent)
	for range 3 {
		err := st.ApplyBroksBatch(ctx, batch)
		if err != nil && !store.IsRetryable(err) {
			t.Fatal(err)
		}
	}
	stats, err := st.GetRetentionStats(ctx)
	if err != nil || stats.HistoryRows != 2 || stats.NotificationRows != 1 || stats.PerfdataRows != 1 {
		t.Fatalf("%+v, %v", stats, err)
	}
	entries, err := st.ListStateHistory(ctx, store.HistoryFilter{})
	if err != nil || len(entries) != 2 || entries[0].ID == entries[1].ID || entries[0].ID >= 1<<53 || entries[0].ID <= 0 {
		t.Fatalf("%+v, %v", entries, err)
	}
}

func TestOpenRefusals(t *testing.T) {
	ctx := t.Context()
	open := openSQLite(t)
	if _, err := docstore.Open(ctx, open(), docstore.Options{}); err == nil {
		t.Fatal("a database without tables was accepted")
	}
	enginetest.Open(t, open())
	st, err := docstore.Open(ctx, open(), docstore.Options{})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	eng := open()
	defer eng.Close()
	if err := eng.Update(ctx, func(tx docstore.Tx) error {
		return tx.Put(ctx, docstore.Tables()[0], []docstore.Doc{{Key: "schema", Body: []byte("99")}})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := docstore.Open(ctx, open(), docstore.Options{Create: true}); err == nil {
		t.Fatal("a database written by a newer version was accepted")
	}
}
