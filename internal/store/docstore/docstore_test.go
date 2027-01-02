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

	"github.com/cepalle/fushinban/internal/domain"
	"github.com/cepalle/fushinban/internal/store"
	"github.com/cepalle/fushinban/internal/store/docstore"
	"github.com/cepalle/fushinban/internal/store/docstore/enginetest"
	"github.com/cepalle/fushinban/internal/store/docstore/sqlengine"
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
	path := filepath.Join(t.TempDir(), "fushinban.db")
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

// A fenced or cursor-updating batch that exceeds MaxWrite() must fail cleanly inside the
// first transaction rather than leaking partial uncommitted-cursor state across split chunks.
func TestFencedBatchRefusesSplit(t *testing.T) {
	ctx := t.Context()
	open := openSQLite(t)
	eng := &faulty{Engine: open(), limit: 1}
	st, witness := enginetest.Open(t, eng), enginetest.Open(t, open())
	now := time.Now().UTC()

	lease, held, err := st.AcquireOrRenewLease(ctx, "broker:ingest:sched-split", "broker-1:inst1", time.Minute)
	if err != nil || !held {
		t.Fatalf("AcquireOrRenewLease: held=%v err=%v", held, err)
	}

	batch := []domain.Brok{
		brok(t, domain.BrokHostStatus, 1, domain.HostStatus{Name: "split-h1", Output: "one", UpdatedAt: now}),
		brok(t, domain.BrokHostStatus, 2, domain.HostStatus{Name: "split-h2", Output: "two", UpdatedAt: now}),
	}
	err = st.ApplyBroksBatchFenced(ctx, "sched-split", 1, "broker:ingest:sched-split", lease.Epoch, batch, 2)
	if !errors.Is(err, store.ErrValidation) {
		t.Fatalf("expected ErrValidation when fenced batch exceeds MaxWrite(), got %v", err)
	}

	// Witness reading directly from the underlying SQLite DB must see ZERO leaked hosts and no cursor.
	for _, name := range []string{"split-h1", "split-h2"} {
		if h, gerr := witness.GetHost(ctx, name); !errors.Is(gerr, store.ErrNotFound) {
			t.Fatalf("fenced split leaked partial host %s: %+v err=%v", name, h, gerr)
		}
	}
	if cur, cerr := witness.GetBrokCursor(ctx, "sched-split"); !errors.Is(cerr, store.ErrNotFound) {
		t.Fatalf("fenced split leaked cursor: %+v err=%v", cur, cerr)
	}
}

// RunRetentionMaintenance acquires a distributed lease so concurrent HA Brokers cannot
// stomp rollups, deletes, or metaMaintenance.
func TestRetentionMaintenanceLeaseGuard(t *testing.T) {
	ctx := t.Context()
	open := openSQLite(t)
	st := enginetest.Open(t, open())
	now := time.Now().UTC()

	oldStart := now.Add(-120 * 24 * time.Hour)
	if err := st.UpsertDowntime(ctx, domain.Downtime{
		ID: "dt-ret-guard", ObjectType: domain.ObjectHost, HostName: "ret-h", Author: "ops",
		StartTime: oldStart, EndTime: oldStart.Add(time.Hour), Active: false, CreatedAt: oldStart,
	}); err != nil {
		t.Fatal(err)
	}

	// Pre-hold the retention lease from another Broker instance -> RunRetentionMaintenance skips.
	if _, held, err := st.AcquireOrRenewLease(ctx, "docstore:retention", "other-broker", time.Minute); err != nil || !held {
		t.Fatalf("AcquireOrRenewLease docstore:retention: held=%v err=%v", held, err)
	}
	stats, err := st.RunRetentionMaintenance(ctx, store.DefaultRetentionPolicy())
	if err != nil {
		t.Fatalf("RunRetentionMaintenance while leased: %v", err)
	}
	if stats.LastRunAt != nil {
		t.Fatalf("expected skipped maintenance while lease held, got LastRunAt=%v", stats.LastRunAt)
	}
	if dts, err := st.ListDowntimes(ctx, "ret-h", "", false); err != nil || len(dts) != 1 {
		t.Fatalf("maintenance modified rows while lease held by peer: dts=%+v err=%v", dts, err)
	}

	// Release peer lease -> RunRetentionMaintenance now runs, prunes, and releases the lease cleanly.
	if err := st.ReleaseLease(ctx, "docstore:retention", "other-broker"); err != nil {
		t.Fatal(err)
	}
	stats, err = st.RunRetentionMaintenance(ctx, store.DefaultRetentionPolicy())
	if err != nil || stats.LastRunAt == nil {
		t.Fatalf("RunRetentionMaintenance after release: stats=%+v err=%v", stats, err)
	}
	if dts, err := st.ListDowntimes(ctx, "ret-h", "", false); err != nil || len(dts) != 0 {
		t.Fatalf("expected expired downtime pruned after acquiring lease, got %+v err=%v", dts, err)
	}
	if _, err := st.GetLease(ctx, "docstore:retention"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected retention lease released on completion, got err=%v", err)
	}
}

// GetOverview computes daemon counts directly from ListDaemons without mutating the shared
// mirror, so removed daemons do not linger and concurrent calls never race.
func TestGetOverviewMatchesListDaemonsAndNoRace(t *testing.T) {
	ctx := t.Context()
	open := openSQLite(t)
	eng := open()
	st := enginetest.Open(t, eng)
	now := time.Now().UTC()

	for _, dm := range []domain.DaemonInfo{
		{Name: "broker-1", Role: domain.RoleBroker, Active: true, Healthy: true, LastHeartbeat: now},
		{Name: "poller-1", Role: domain.RolePoller, Active: true, Healthy: false, LastHeartbeat: now},
	} {
		if err := st.UpsertDaemon(ctx, dm); err != nil {
			t.Fatal(err)
		}
	}
	ov, err := st.GetOverview(ctx)
	if err != nil || ov.DaemonsTotal != 2 || ov.DaemonsHealthy != 1 {
		t.Fatalf("initial GetOverview daemon counts mismatch: total=%d healthy=%d err=%v", ov.DaemonsTotal, ov.DaemonsHealthy, err)
	}

	// Remove poller-1 directly from the daemons table (simulating cleanup/removal) and verify
	// GetOverview reflects the removal instead of showing stale mirrored counts.
	var daemonTbl docstore.Table
	for _, tbl := range docstore.Tables() {
		if tbl.Name == "daemons" {
			daemonTbl = tbl
			break
		}
	}
	docs, err := eng.Scan(ctx, daemonTbl, docstore.Range{Limit: 10})
	if err != nil || len(docs) != 2 {
		t.Fatalf("scan daemons: len=%d err=%v", len(docs), err)
	}
	if err := eng.Update(ctx, func(tx docstore.Tx) error {
		return tx.Delete(ctx, daemonTbl, []string{"poller-1"})
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dms, err := st.ListDaemons(ctx)
			if err != nil {
				errCh <- err
				return
			}
			ov2, err := st.GetOverview(ctx)
			if err != nil {
				errCh <- err
				return
			}
			if ov2.DaemonsTotal != len(dms) || ov2.DaemonsTotal != 1 || ov2.DaemonsHealthy != 1 {
				errCh <- fmt.Errorf("overview total=%d healthy=%d vs ListDaemons=%d", ov2.DaemonsTotal, ov2.DaemonsHealthy, len(dms))
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
}

type scanCountingEngine struct {
	docstore.Engine
	mu          sync.Mutex
	historyDocs int
}

func (e *scanCountingEngine) Scan(ctx context.Context, t docstore.Table, r docstore.Range) ([]docstore.Doc, error) {
	docs, err := e.Engine.Scan(ctx, t, r)
	if t.Name == "state_history" {
		e.mu.Lock()
		e.historyDocs += len(docs)
		e.mu.Unlock()
	}
	return docs, err
}

// LastStateChanges must bound reverse history lookback so healthy objects that never
// transitioned before `before` never trigger a scan back to epoch 0.
func TestLastStateChanges_BoundedLookbackSkipsAncientHistory(t *testing.T) {
	ctx := t.Context()
	open := openSQLite(t)
	eng := &scanCountingEngine{Engine: open()}
	st := enginetest.Open(t, eng)

	before := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)
	ancient := before.Add(-500 * 24 * time.Hour)
	recent := before.Add(-2 * time.Hour)

	if err := st.UpsertHostStatus(ctx, domain.HostStatus{Name: "h-quiet", UpdatedAt: before}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "h-quiet", Description: "Healthy", UpdatedAt: before}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "h-quiet", Description: "Active", UpdatedAt: before}); err != nil {
		t.Fatal(err)
	}
	// Seed 250 ancient entries (older than 366d lookback) plus 1 recent entry for Active.
	for i := range 250 {
		if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType:  domain.ObjectService,
			HostName:    "h-quiet",
			ServiceDesc: "Active",
			State:       "CRITICAL",
			StateType:   domain.StateHard,
			Output:      fmt.Sprintf("ancient-%d", i),
			OccurredAt:  ancient.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "h-quiet",
		ServiceDesc: "Active",
		State:       "OK",
		StateType:   domain.StateHard,
		Output:      "recent-ok",
		OccurredAt:  recent,
	}); err != nil {
		t.Fatal(err)
	}

	got, err := st.LastStateChanges(ctx, store.HistoryFilter{HostName: "h-quiet"}, before)
	if err != nil {
		t.Fatalf("LastStateChanges: %v", err)
	}
	if len(got) != 1 || got[0].ServiceDesc != "Active" || got[0].Output != "recent-ok" {
		t.Fatalf("unexpected LastStateChanges result: %+v", got)
	}
	eng.mu.Lock()
	scanned := eng.historyDocs
	eng.mu.Unlock()
	if scanned > 10 {
		t.Fatalf("LastStateChanges scanned %d history docs (should skip 250 ancient entries beyond lookback)", scanned)
	}

	// Explicit From older than the default lookback must still find ancient entries (never silently dropped).
	explicitFrom := ancient.Add(-time.Hour)
	gotAncient, err := st.LastStateChanges(ctx, store.HistoryFilter{HostName: "h-quiet", ServiceDesc: "Active", From: &explicitFrom}, ancient.Add(250*time.Minute))
	if err != nil {
		t.Fatalf("LastStateChanges explicit From: %v", err)
	}
	if len(gotAncient) != 1 || gotAncient[0].Output != "ancient-249" {
		t.Fatalf("expected ancient-249 with explicit From, got %+v", gotAncient)
	}
}

func TestLastStateChanges_NoisySiblingDoesNotDropPriorState(t *testing.T) {
	ctx := t.Context()
	open := openSQLite(t)
	st := enginetest.Open(t, open())

	before := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)
	if err := st.UpsertHostStatus(ctx, domain.HostStatus{Name: "h-noisy", UpdatedAt: before}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "h-noisy", Description: "Quiet", UpdatedAt: before}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "h-noisy", Description: "Flappy", UpdatedAt: before}); err != nil {
		t.Fatal(err)
	}

	if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "h-noisy",
		ServiceDesc: "Quiet",
		State:       "CRITICAL",
		StateType:   domain.StateHard,
		Output:      "quiet-prior-critical",
		OccurredAt:  before.Add(-24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType:  domain.ObjectService,
			HostName:    "h-noisy",
			ServiceDesc: "Flappy",
			State:       "WARNING",
			StateType:   domain.StateSoft,
			Output:      fmt.Sprintf("flappy-soft-%d", i),
			OccurredAt:  before.Add(-12*time.Hour + time.Duration(i)*time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}

	got, err := st.LastStateChanges(ctx, store.HistoryFilter{
		HostName:    "h-noisy",
		ServiceDesc: "Quiet",
		StateType:   "hard",
	}, before)
	if err != nil {
		t.Fatalf("LastStateChanges past noisy sibling: %v", err)
	}
	if len(got) != 1 || got[0].ServiceDesc != "Quiet" || got[0].Output != "quiet-prior-critical" {
		t.Fatalf("noisy sibling dropped Quiet prior state: got %+v", got)
	}
}

func TestLastStateChangesBounded_NoisySiblingFallbackAndTruncationError(t *testing.T) {
	ctx := t.Context()
	open := openSQLite(t)
	st := enginetest.Open(t, open())

	before := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)
	const lookback = 366 * 24 * time.Hour

	// Seed 55 hosts (> maxHostScans=50) to exercise table-wide scan + targeted per-host fallback.
	for i := range 55 {
		h := fmt.Sprintf("h-%02d", i)
		if err := st.UpsertHostStatus(ctx, domain.HostStatus{Name: h, UpdatedAt: before}); err != nil {
			t.Fatal(err)
		}
		if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType: domain.ObjectHost,
			HostName:   h,
			State:      "DOWN",
			StateType:  domain.StateHard,
			Output:     "quiet-" + h,
			OccurredAt: before.Add(-10*time.Hour + time.Duration(i)*time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Seed noisy sibling services on h-00: 40 recent rows (both HARD and SOFT) after the quiet host transition.
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "h-00", Description: "Flappy", UpdatedAt: before}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertServiceStatus(ctx, domain.ServiceStatus{HostName: "h-00", Description: "Quiet", UpdatedAt: before}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
		ObjectType:  domain.ObjectService,
		HostName:    "h-00",
		ServiceDesc: "Quiet",
		State:       "CRITICAL",
		StateType:   domain.StateHard,
		Output:      "quiet-svc-prior",
		OccurredAt:  before.Add(-9 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		stType := domain.StateSoft
		if i%2 == 0 {
			stType = domain.StateHard
		}
		if err := st.AppendStateHistory(ctx, domain.StateHistoryEntry{
			ObjectType:  domain.ObjectService,
			HostName:    "h-00",
			ServiceDesc: "Flappy",
			State:       "WARNING",
			StateType:   stType,
			Output:      fmt.Sprintf("flappy-%d", i),
			OccurredAt:  before.Add(-2*time.Hour + time.Duration(i)*time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Table-wide scan hits maxTableRows=15 on h-00's noisy rows -> targeted per-host fallback
	// MUST still resolve every single quiet host h-01..h-54 (never silently drop prior state!).
	gotWide, err := st.LastStateChangesBoundedForTest(ctx, store.HistoryFilter{HostsOnly: true, StateType: "hard"}, before, lookback, 15, 10)
	if err != nil {
		t.Fatalf("table-wide fallback failed: %v", err)
	}
	if len(gotWide) != 55 {
		t.Fatalf("expected all 55 hosts resolved via table-wide + per-host fallback, got %d", len(gotWide))
	}

	// 2. Per-host scan counts MATCHING rows only: 40 Flappy rows do NOT match ServiceDesc="Quiet",
	// so maxHostRows=5 must STILL resolve Quiet without error or dropping it!
	gotQuiet, err := st.LastStateChangesBoundedForTest(ctx, store.HistoryFilter{HostName: "h-00", ServiceDesc: "Quiet", StateType: "hard"}, before, lookback, 15, 5)
	if err != nil {
		t.Fatalf("targeted service lookup failed past noisy sibling: %v", err)
	}
	if len(gotQuiet) != 1 || gotQuiet[0].Output != "quiet-svc-prior" {
		t.Fatalf("expected quiet-svc-prior, got %+v", gotQuiet)
	}

	// 3. Per-host HostsOnly scan counts MATCHING rows only: 40 Flappy service rows do NOT match
	// HostsOnly=true, so maxHostRows=5 must STILL resolve host h-00!
	gotHost, err := st.LastStateChangesBoundedForTest(ctx, store.HistoryFilter{HostName: "h-00", HostsOnly: true, StateType: "hard"}, before, lookback, 15, 5)
	if err != nil {
		t.Fatalf("HostsOnly lookup failed past noisy sibling: %v", err)
	}
	if len(gotHost) != 1 || gotHost[0].Output != "quiet-h-00" {
		t.Fatalf("expected quiet-h-00, got %+v", gotHost)
	}

	// 4. When matching rows on the same host truly exceed maxHostRows while another matching
	// object (Quiet) is still unresolved, LastStateChanges MUST return ErrLastStateChangesTruncated
	// instead of silently dropping Quiet's prior state!
	_, err = st.LastStateChangesBoundedForTest(ctx, store.HistoryFilter{HostName: "h-00", StateType: "hard"}, before, lookback, 15, 5)
	if !errors.Is(err, docstore.ErrLastStateChangesTruncated) {
		t.Fatalf("expected ErrLastStateChangesTruncated when matching rows exceed budget with unresolved siblings, got %v", err)
	}
}
